// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// Close bounds its wait for the application's code that does not return
// (row C11 of the callback regression evidence, TESTING.md). Each test
// runs in a synctest bubble: the close timeout passes on the bubble's
// clock, and the bubble ends only when every goroutine started in it has
// ended, so that no goroutine of the server is left once the abandoned
// code returns.

const testCloseTimeout = 2 * time.Second

// withLongDeadline gives requests a deadline past the close timeout: the
// server then waits for their hooks, decisions and objects until Close
// abandons them.
var withLongDeadline = WithTransactionOptions(time.Minute, 1, 200*time.Millisecond)

func TestCloseAbandonsApplicationCode(t *testing.T) {
	for _, tc := range []struct {
		name string
		// arrange builds the server so that block runs on the named
		// goroutine once trigger is done.
		arrange func(t *testing.T, block func()) (h *harness, trigger func())
		// after checks what the abandoned code's return changed, if
		// anything.
		after func(t *testing.T, h *harness)
	}{
		{"hook BeforeWrite on a worker", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout), withLongDeadline, WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
				block()
				return nil // allows, after Close returned
			}}))
			return h, func() { h.confirmed(1, apdu.ServiceWriteProperty, writeOf(t, av1, 5)) }
		}, func(t *testing.T, h *harness) {
			if v, _ := h.av.ReadProperty(context.Background(), pvRef); v.Real != 1 {
				t.Errorf("the write the hook allowed after Close was applied: %v", v)
			}
		}},
		{"property Get on a worker", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout), withLongDeadline)
			h.av.Define(bacnet.PropertyDescription, &object.Property{Get: func() bacnet.ApplicationValue {
				block()
				return object.CharString("late")
			}})
			read := 0
			h.av.Define(bacnet.PropertyReliability, &object.Property{Get: func() bacnet.ApplicationValue {
				read++
				return object.CharString("p")
			}})
			t.Cleanup(func() {
				if read != 0 {
					t.Errorf("the next property's Get called %d times after Close", read)
				}
			})
			rpm := mustEncode(t)(service.EncodeReadPropertyMultiple([]service.ReadAccessSpecification{{Object: av1, Properties: []bacnet.PropertyReference{
				{Identifier: bacnet.PropertyDescription}, {Identifier: bacnet.PropertyReliability},
			}}}))
			return h, func() { h.confirmed(1, apdu.ServiceReadPropertyMultiple, rpm) }
		}, nil},
		{"property Set on a worker", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout), withLongDeadline)
			o := newAppObject(t, 2, "APP-2")
			o.Define(bacnet.PropertyPresentValue, &object.Property{Writable: true, Set: func(object.Write) ([]bacnet.PropertyIdentifier, error) {
				block()
				return nil, nil
			}})
			if err := h.dev.Add(o); err != nil {
				t.Fatal(err)
			}
			wpm := mustEncode(t)(service.EncodeWritePropertyMultiple([]service.WriteAccessSpecification{
				{Object: app2, Properties: []service.WritePropertyValue{{Property: pvRef, Value: bacnet.RealValue(5)}}},
				{Object: av1, Properties: []service.WritePropertyValue{{Property: pvRef, Value: bacnet.RealValue(6)}}},
			}))
			return h, func() { h.confirmed(1, apdu.ServiceWritePropertyMultiple, wpm) }
		}, func(t *testing.T, h *harness) {
			if v, _ := h.av.ReadProperty(context.Background(), pvRef); v.Real != 1 {
				t.Errorf("the next write was applied after Close: %v", v)
			}
		}},
		{"Authorizer on a worker", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout), withLongDeadline, WithAuthorizer(func(context.Context, Request) error {
				block()
				return nil
			}))
			return h, func() { h.confirmed(1, apdu.ServiceReadProperty, readPV(t)) }
		}, nil},
		{"observer on a worker", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout), WithPassword("secret"), WithObserver(func(f Fact) {
				if f.Kind == FactPassword {
					block()
				}
			}))
			return h, func() {
				h.confirmed(1, apdu.ServiceDeviceCommunicationControl, dcc(t, service.EnableDisableDisableInitiation, nil, "wrong"))
			}
		}, nil},
		{"diagnostic function on a worker", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout),
				WithHooks(Hooks{TimeSync: func(service.TimeSynchronization, bool) { panic("time sync failed") }}),
				WithDiagnosticFunc(func(d Diagnostic) {
					if d.Kind == "callback" {
						block()
					}
				}))
			return h, func() { h.unconfirmed(apdu.ServiceTimeSynchronization, timeSyncPayload(t)) }
		}, nil},
		{"object Poll on the housekeeping goroutine", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout))
			if err := h.dev.Add(&pollObject{appObject: newAppObject(t, 2, "APP-2"), poll: block}); err != nil {
				t.Fatal(err)
			}
			return h, func() { time.Sleep(time.Second) } // virtual: the next tick
		}, nil},
		{"object EvaluateEvents on the event goroutine", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout))
			armed := atomic.Bool{}
			o := &reportingObject{appObject: newAppObject(t, 2, "APP-2")}
			o.evaluate = func() {
				if armed.Load() {
					block()
				}
			}
			if err := h.dev.Add(o); err != nil {
				t.Fatal(err)
			}
			return h, func() {
				armed.Store(true)
				h.confirmed(1, apdu.ServiceWriteProperty, writeOf(t, app2, 5)) // the change marks the object
			}
		}, nil},
		{"object ReadProperty for a COV notification", func(t *testing.T, block func()) (*harness, func()) {
			h := newHarness(t, WithCloseTimeout(testCloseTimeout), withLongDeadline)
			armed := atomic.Bool{}
			reads := atomic.Int32{}
			o := newAppObject(t, 2, "APP-2")
			o.read = func(bacnet.PropertyReference) {
				if armed.Load() && reads.Add(1) == 1 {
					block()
				}
			}
			if err := h.dev.Add(o); err != nil {
				t.Fatal(err)
			}
			// Two monitored properties: two reads per notification.
			lifetime := uint32(60)
			h.confirmed(1, apdu.ServiceSubscribeCOVPropertyMultiple, mustEncode(t)(service.EncodeSubscribeCOVPropertyMultiple(service.SubscribeCOVPropertyMultipleRequest{
				SubscriberProcessIdentifier: 1, LifetimeRemaining: &lifetime,
				Subscriptions: []service.COVMultipleSubscription{{Object: app2, Properties: []service.COVPropertyReference{
					{Property: pvRef}, {Property: bacnet.PropertyReference{Identifier: bacnet.PropertyObjectName}},
				}}},
			})))
			h.expectType(apdu.TypeSimpleACK)
			h.expectType(apdu.TypeUnconfirmedRequest) // the initial notification
			idle()
			t.Cleanup(func() {
				if n := reads.Load(); n != 1 {
					t.Errorf("%d reads of the object for the notification, want 1: none after Close", n)
				}
			})
			return h, func() {
				armed.Store(true)
				if err := o.WriteProperty(context.Background(), object.Write{Property: pvRef, Value: bacnet.RealValue(7)}); err != nil {
					t.Error(err)
				}
			}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				gate := make(chan struct{})
				entered := make(chan struct{}, 1)
				h, trigger := tc.arrange(t, func() {
					entered <- struct{}{}
					<-gate // ignores every context
				})
				idle()
				trigger()
				within(t, entered, 30*time.Second, "the application's code is called")
				// What the server sends besides, such as the answer of the
				// request whose fact the observer holds, is sent before Close.
				idle()
				sent := len(h.tr.Outbox())
				start := time.Now()
				closed := make(chan error, 1)
				go func() { closed <- h.s.Close() }()
				if err := within(t, closed, time.Minute, "Close"); err != nil {
					t.Fatalf("Close: %v", err)
				}
				if d := time.Since(start); d != testCloseTimeout {
					t.Fatalf("Close returned after %v, want the close timeout %v", d, testCloseTimeout)
				}
				// The goroutine that waited for the code ends at once: what
				// stays is the code itself.
				idle()
				if a := h.s.Abandoned(); a.Running != 1 || a.Total != 1 {
					t.Fatalf("Abandoned after Close: %+v, want 1 running of 1", a)
				}
				close(gate)
				idle()
				if a := h.s.Abandoned(); a.Running != 0 || a.Total != 1 {
					t.Fatalf("Abandoned once the code returned: %+v, want 0 running of 1", a)
				}
				if n := len(h.tr.Outbox()); n != sent {
					t.Fatalf("%d packets sent after Close began", n-sent)
				}
				if tc.after != nil {
					tc.after(t, h)
				}
			})
		})
	}
}

// Once Close has abandoned the server's goroutines, none of the
// application's code is started: the worker went on without the hook at
// Close's bound, and the hook's return reports nothing.
func TestNoApplicationCodeAfterAbandonment(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		entered := make(chan struct{})
		h := newHarness(t, WithCloseTimeout(testCloseTimeout), withLongDeadline, WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
			close(entered)
			<-gate
			return nil
		}}))
		h.confirmed(1, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
		<-entered
		if err := h.s.Close(); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		before := len(h.diag)
		h.mu.Unlock()
		close(gate)
		idle()
		h.mu.Lock()
		after := h.diag[before:]
		h.mu.Unlock()
		if len(after) != 0 {
			t.Fatalf("diagnostics delivered after Close returned: %+v", after)
		}
		a := h.s.Abandoned()
		// guard, which every goroutine of the server runs the application's
		// code through, starts nothing more and counts what it skips.
		called := false
		if h.s.guard("after abandonment", nil, func() { called = true }) || called {
			t.Fatal("guard ran application code after Close abandoned the server's goroutines")
		}
		if b := h.s.Abandoned(); b.Discarded != a.Discarded+1 {
			t.Fatalf("Discarded after a skipped guard = %d, want %d", b.Discarded, a.Discarded+1)
		}
		// A server whose Close waited for everything abandons nothing.
		h2 := newHarness(t)
		if err := h2.s.Close(); err != nil {
			t.Fatal(err)
		}
		if a := h2.s.Abandoned(); a != (Abandonment{}) {
			t.Fatalf("Abandoned of a server that waited for everything: %+v", a)
		}
	})
}

func TestWithCloseTimeoutMustBePositive(t *testing.T) {
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 1, Name: "d", VendorID: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []time.Duration{0, -time.Second} {
		if _, err := New(dev, WithCloseTimeout(d)); !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "close timeout") {
			t.Errorf("WithCloseTimeout(%v): %v", d, err)
		}
	}
}

// panicValue is what an application panics with: its String must not run
// on the server's goroutine that reports the panic.
type panicValue struct{ gate chan struct{} }

func (p panicValue) String() string {
	<-p.gate
	return "never formatted"
}

// C10: the value a hook panics with is described without calling its
// methods, so the worker goes on to the next request.
func TestPanicValueDescribedWithoutApplicationCode(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		h := newHarness(t, WithWorkers(1, 4), WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
			panic(panicValue{gate})
		}}))
		h.confirmed(1, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
		h.expectAbort(bacnet.AbortReasonOther)
		h.confirmed(2, apdu.ServiceReadProperty, readPV(t))
		h.expectType(apdu.TypeComplexACK)
		d := h.diagnostics("callback")
		if len(d) != 1 || d[0].Fields["value"] != "panic value of type server.panicValue" {
			t.Fatalf("callback diagnostics: %+v", d)
		}
	})
}

// Once Close has abandoned the server's code, nothing more is sent. A
// Close from a hook abandons first: the worker that waited for the hook
// goes on before Close has marked the server closed and closed the
// transport, and does not answer its request. The hook abandons as such a
// Close does and holds that moment open.
func TestNothingSentOnceAbandoned(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		var srv atomic.Pointer[Server]
		h := newHarness(t, WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
			srv.Load().gr.Abandon()
			<-gate
			return nil
		}}))
		srv.Store(h.s)
		idle()
		sent := len(h.tr.Outbox())
		h.confirmed(1, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
		idle()
		if n := len(h.tr.Outbox()) - sent; n != 0 {
			t.Fatalf("%d packets sent once Close abandoned the server's code", n)
		}
	})
}
