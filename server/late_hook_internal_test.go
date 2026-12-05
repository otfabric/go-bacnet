// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// Row C7 of the callback regression evidence (TESTING.md) for the hooks: a
// hook whose request's deadline passed, or whose server was closed, while
// it ran has its result discarded. What it allowed is not applied, and
// what it did itself (a reinitialization, a text message, a private
// transfer) is not acknowledged: the server cannot know whether that
// happened before the requester gave up. A "transaction" diagnostic says
// so. Up to v0.20.0 the allowed change was applied. The tests run in a
// synctest bubble: the APDU timeout (200 ms in the harness) passes on the
// bubble's clock.

// listRecorder is an object with a list property that records whether a
// list change reached it.
type listRecorder struct {
	*object.Base
	changed atomic.Bool
}

func (o *listRecorder) AddListElements(context.Context, bacnet.PropertyReference, []bacnet.Element) error {
	o.changed.Store(true)
	return nil
}

func (o *listRecorder) RemoveListElements(context.Context, bacnet.PropertyReference, []bacnet.Element) error {
	o.changed.Store(true)
	return nil
}

// lateDiagnostic reports whether a late result of the hook named name was
// reported, with uncertain and reason.
func (h *harness) lateDiagnostic(name string, uncertain bool, reason string) bool {
	for _, d := range h.diagnostics("transaction") {
		if d.Message == "late result of a hook discarded" && d.Fields["callback"] == name &&
			d.Fields["uncertain"] == uncertain && d.Fields["reason"] == reason {
			return true
		}
	}
	return false
}

var lateFile = bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 7}
var lateList = bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeStructuredView, Instance: 9}

// lateCase is one hook whose result comes too late.
type lateCase struct {
	name string
	// hook is the name in the diagnostic; uncertain whether the hook's
	// own action may have happened.
	hook      string
	uncertain bool
	// hooks are the server's hooks: the one under test calls wait, then
	// allows (returns nil).
	hooks func(wait func(context.Context)) Hooks
	// send adds what the request needs to h, sends it with invoke ID 1,
	// and returns whether what it would change is unchanged.
	send func(t *testing.T, h *harness) (unchanged func() bool)
	// answered is the answer to expect when the request's deadline
	// passed: an Error, or nothing.
	answered bool
}

func lateCases() []lateCase {
	beforeWrite := func(wait func(context.Context)) Hooks {
		return Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error { wait(ctx); return nil }}
	}
	return []lateCase{
		{name: "WriteProperty", hook: "BeforeWrite", hooks: beforeWrite, answered: true,
			send: func(t *testing.T, h *harness) func() bool {
				h.confirmed(1, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
				return func() bool {
					v, err := h.av.ReadProperty(context.Background(), pvRef)
					return err == nil && v.Real == 1
				}
			}},
		{name: "AddListElement", hook: "BeforeWrite", hooks: beforeWrite, answered: true,
			send: func(t *testing.T, h *harness) func() bool {
				o := &listRecorder{Base: object.NewBase(lateList, "LIST-9")}
				if err := h.dev.Add(o); err != nil {
					t.Fatal(err)
				}
				idle() // the server has evaluated the new object
				h.confirmed(1, apdu.ServiceAddListElement, mustEncode(t)(service.EncodeListElementRequest(service.ListElementRequest{
					Object: lateList, Property: bacnet.PropertyReference{Identifier: bacnet.PropertySubordinateList},
					Elements: []bacnet.Element{{Value: bacnet.UnsignedValue(1)}},
				})))
				return func() bool { return !o.changed.Load() }
			}},
		{name: "AtomicWriteFile", hook: "BeforeWrite", hooks: beforeWrite, answered: true,
			send: func(t *testing.T, h *harness) func() bool {
				f, err := object.NewFile(object.FileConfig{Instance: 7, Name: "cfg", Data: []byte("original")})
				if err != nil {
					t.Fatal(err)
				}
				if err := h.dev.Add(f); err != nil {
					t.Fatal(err)
				}
				idle() // the server has evaluated the new object
				h.confirmed(1, apdu.ServiceAtomicWriteFile, mustEncode(t)(service.EncodeAtomicWriteFile(service.AtomicWriteFileRequest{
					File: lateFile, Access: service.FileAccessStream, StartPosition: -1, Data: []byte("+X")})))
				return func() bool { return bytes.Equal(f.Data(), []byte("original")) }
			}},
		{name: "DeleteObject", hook: "BeforeDelete", answered: true,
			hooks: func(wait func(context.Context)) Hooks {
				return Hooks{BeforeDelete: func(ctx context.Context, _ bacnet.ObjectIdentifier) error { wait(ctx); return nil }}
			},
			send: func(t *testing.T, h *harness) func() bool {
				o := newAppObject(t, 2, "APP-2")
				o.SetDeletable(true)
				if err := h.dev.Add(o); err != nil {
					t.Fatal(err)
				}
				idle() // the server has evaluated the new object
				h.confirmed(1, apdu.ServiceDeleteObject, mustEncode(t)(service.EncodeDeleteObject(service.DeleteObjectRequest{Object: app2})))
				return func() bool { _, ok := h.dev.Object(app2); return ok }
			}},
		{name: "ReinitializeDevice", hook: "Reinitialize", uncertain: true,
			hooks: func(wait func(context.Context)) Hooks {
				return Hooks{Reinitialize: func(ctx context.Context, _ service.ReinitializedStateOfDevice) error { wait(ctx); return nil }}
			},
			send: func(t *testing.T, h *harness) func() bool {
				h.confirmed(1, apdu.ServiceReinitializeDevice, mustEncode(t)(service.EncodeReinitializeDevice(service.ReinitializeDeviceRequest{State: service.ReinitializedWarmstart})))
				return func() bool { return true }
			}},
		{name: "ConfirmedTextMessage", hook: "TextMessage", uncertain: true,
			hooks: func(wait func(context.Context)) Hooks {
				return Hooks{TextMessage: func(ctx context.Context, _ service.TextMessage, _ bool) error { wait(ctx); return nil }}
			},
			send: func(t *testing.T, h *harness) func() bool {
				h.confirmed(1, apdu.ServiceConfirmedTextMessage, mustEncode(t)(service.EncodeTextMessage(service.TextMessage{
					TextMessageSourceDevice: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 5}, Message: "hi"})))
				return func() bool { return true }
			}},
		{name: "ConfirmedPrivateTransfer", hook: "PrivateTransfer", uncertain: true,
			hooks: func(wait func(context.Context)) Hooks {
				return Hooks{PrivateTransfer: func(ctx context.Context, _ service.PrivateTransfer, _ bool) ([]bacnet.Element, error) {
					wait(ctx)
					return nil, nil
				}}
			},
			send: func(t *testing.T, h *harness) func() bool {
				h.confirmed(1, apdu.ServiceConfirmedPrivateTransfer, mustEncode(t)(service.EncodePrivateTransfer(service.PrivateTransfer{VendorID: 999, ServiceNumber: 7})))
				return func() bool { return true }
			}},
	}
}

// C7: the hook allows after the request's deadline. Nothing is applied;
// a write is answered with services/service-request-denied, a hook's own
// action with nothing.
func TestLateHookAllowAfterDeadline(t *testing.T) {
	for _, tc := range lateCases() {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h := newHarness(t, WithHooks(tc.hooks(func(ctx context.Context) { <-ctx.Done() })))
				unchanged := tc.send(t, h)
				if tc.answered {
					got := h.expectType(apdu.TypeError)
					if !bytes.Contains(got.pdu.Error.Payload, []byte{0x91, byte(bacnet.ErrorClassServices), 0x91, byte(bacnet.ErrorCodeServiceRequestDenied)}) {
						t.Fatalf("error % X, want services/service-request-denied", got.pdu.Error.Payload)
					}
				} else {
					h.silent(time.Second)
				}
				if !unchanged() {
					t.Fatal("the late allow was applied")
				}
				if !h.lateDiagnostic(tc.hook, tc.uncertain, context.DeadlineExceeded.Error()) {
					t.Fatalf("no late-result diagnostic: %+v", h.diagnostics("transaction"))
				}
			})
		})
	}
}

// C7: the hook calls Server.Close, then allows. Close does not wait for
// the hook that called it: the server stops waiting for it at once, and
// counts it in Abandoned until it returns. Nothing is applied, nothing is
// sent, and its late result is not looked at.
func TestLateHookAllowAfterClose(t *testing.T) {
	for _, tc := range lateCases() {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				var srv atomic.Pointer[Server]
				h := newHarness(t, WithHooks(tc.hooks(func(context.Context) {
					if err := srv.Load().Close(); err != nil {
						t.Error(err)
					}
				})))
				srv.Store(h.s)
				// The server's first event detection has ended: what Close
				// abandons is the hook alone.
				idle()
				unchanged := tc.send(t, h)
				h.silent(time.Second)
				if !unchanged() {
					t.Fatal("the allow after Close was applied")
				}
				if h.lateDiagnostic(tc.hook, tc.uncertain, "closed") {
					t.Fatalf("late-result diagnostic after Close: delivered %v", h.diagnostics("transaction"))
				}
				if a := h.s.Abandoned(); a.Total != 1 || a.Running != 0 {
					t.Fatalf("Abandoned %+v, want the hook counted once, returned", a)
				}
			})
		})
	}
}

// C7: a Schedule's write, whose BeforeWrite allows after the context the
// Schedule passed ended, is not made.
func TestLateHookAllowScheduleWrite(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
			<-ctx.Done()
			return nil
		}}))
		sch, err := object.NewSchedule(object.ScheduleConfig{Instance: 1, Name: "sch", Default: bacnet.RealValue(5),
			References: []object.DeviceObjectPropertyReference{{Object: av1, Property: bacnet.PropertyPresentValue}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.dev.Add(sch); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		sch.Poll(ctx, time.Now(), h.dev)
		if v, err := h.av.ReadProperty(context.Background(), pvRef); err != nil || v.Real != 1 {
			t.Fatalf("Present_Value %v (%v), want 1: the late allow was applied", v.Real, err)
		}
		err = (runtimeInfo{h.s}).BeforeWrite(ctx, av1, object.Write{Property: pvRef, Value: bacnet.RealValue(6)})
		if !errors.Is(err, ErrLateDecision) || err.Error() != ErrLateDecision.Error() {
			t.Fatalf("BeforeWrite: %v, want ErrLateDecision", err)
		}
		if !h.lateDiagnostic("BeforeWrite", false, context.Canceled.Error()) {
			t.Fatalf("no late-result diagnostic: %+v", h.diagnostics("transaction"))
		}
	})
}

// A request's deadline counts from when it arrived, not from when a worker
// took it: a request that waited in the queue gets what is left of its
// APDU timeout, and one that waited for all of it is dropped unanswered
// (the requester has given up on it); its retransmission is then served.
// A queued-request variant of TestSlowHookHoldsOnlyItsWorker.
func TestQueuedRequestDeadlineFromArrival(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		release := make(chan struct{})
		var deadline atomic.Value
		h := newHarness(t, WithWorkers(1, 2), WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, w object.Write) error {
			if w.Value.Real == 1 {
				<-release // holds the only worker, whatever the deadline
				return object.ErrWriteAccessDenied
			}
			d, _ := ctx.Deadline()
			deadline.Store(d)
			return nil
		}}))
		const timeout = 200 * time.Millisecond // the harness's APDU timeout
		h.confirmed(1, apdu.ServiceWriteProperty, writeOf(t, av1, 1))
		idle()
		arrived := time.Now()
		h.confirmed(2, apdu.ServiceWriteProperty, writeOf(t, av1, 2)) // waits in the queue
		idle()
		time.Sleep(timeout / 2)
		close(release)
		if got := h.expectType(apdu.TypeError); got.pdu.Error.InvokeID != 1 {
			t.Fatalf("answer %+v", got.pdu)
		}
		if got := h.expectType(apdu.TypeSimpleACK); got.pdu.SimpleACK.InvokeID != 2 {
			t.Fatalf("answer %+v", got.pdu)
		}
		if d, _ := deadline.Load().(time.Time); !d.Equal(arrived.Add(timeout)) {
			t.Fatalf("deadline %v after arrival, want %v", d.Sub(arrived), timeout)
		}

		// A request that waits in the queue for its whole APDU timeout.
		release = make(chan struct{})
		h.confirmed(3, apdu.ServiceWriteProperty, writeOf(t, av1, 1))
		idle()
		h.confirmed(4, apdu.ServiceReadProperty, readPV(t))
		idle()
		time.Sleep(timeout)
		close(release)
		if got := h.expectType(apdu.TypeError); got.pdu.Error.InvokeID != 3 {
			t.Fatalf("answer %+v", got.pdu)
		}
		h.silent(0)
		dropped := false
		for _, d := range h.diagnostics("queue_drop") {
			dropped = dropped || d.Message == "confirmed request dropped: its APDU timeout passed in the queue"
		}
		if !dropped {
			t.Fatalf("no diagnostic for the dropped request: %+v", h.diagnostics("queue_drop"))
		}
		h.confirmed(4, apdu.ServiceReadProperty, readPV(t)) // the retransmission
		if got := h.expectType(apdu.TypeComplexACK); got.pdu.ComplexACK.InvokeID != 4 {
			t.Fatalf("answer %+v", got.pdu)
		}
	})
}
