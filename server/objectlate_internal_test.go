// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// What the server does once a call it stopped waiting for has returned, and
// what it does without the object meanwhile: no change is lost, and no
// request about something else is refused.

// covValues are the values of property 85 in the notifications sent to the
// client, and how many notifications had no value at all.
func covValues(t *testing.T, h *harness) (got []float32, empty int) {
	t.Helper()
	idle()
	for _, a := range h.answersTo(clientEP) {
		if a.UnconfirmedRequest == nil {
			continue
		}
		var values []service.PropertyValue
		switch a.UnconfirmedRequest.ServiceChoice {
		case apdu.ServiceUnconfirmedCOV:
			n, err := service.DecodeCOVNotification(a.UnconfirmedRequest.Payload, bacnet.DefaultDecodeLimits())
			if err != nil {
				t.Fatal(err)
			}
			values = n.Values
		default:
			continue
		}
		if len(values) == 0 {
			empty++
			continue
		}
		got = append(got, values[0].Value.Real)
	}
	return got, empty
}

func subscribeFull(t *testing.T, h *harness, pid uint32) {
	t.Helper()
	h.confirmed(uint8(pid), apdu.ServiceSubscribeCOVProperty, mustEncode(t)(service.EncodeSubscribeCOVProperty(service.SubscribeCOVPropertyRequest{
		SubscribeCOVRequest: service.SubscribeCOVRequest{ProcessIdentifier: pid, MonitoredObject: full1, Lifetime: 100000}, Property: pvRef})))
	time.Sleep(time.Second)
	idle()
}

func setFull(t *testing.T, o *fullObject, v float32) {
	t.Helper()
	if err := o.Base.WriteProperty(context.Background(), object.Write{Property: pvRef, Value: bacnet.RealValue(v)}); err != nil {
		t.Fatal(err)
	}
}

// A change whose read overran is notified once the overrun call returned,
// and so is one whose read was skipped because of the overrun call of
// another subscription.
func TestCOVAfterAnOverrun(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var block atomic.Bool
		h := newHarness(t)
		o := newFullObject(t, func(m string) {
			if m == "ReadProperty" && block.Load() {
				<-gate
			}
		})
		if err := h.dev.Add(o); err != nil {
			t.Fatal(err)
		}
		subscribeFull(t, h, 1)
		subscribeFull(t, h, 2)
		before, _ := covValues(t, h)
		block.Store(true)
		setFull(t, o, 42)
		time.Sleep(3 * time.Second)
		idle()
		setFull(t, o, 43) // the reads for this change are skipped
		time.Sleep(3 * time.Second)
		if h.s.ObjectCallsOverrun() == 0 || h.s.ObjectCallsSkipped() == 0 {
			t.Fatalf("overrun %d, skipped %d", h.s.ObjectCallsOverrun(), h.s.ObjectCallsSkipped())
		}
		if got, _ := covValues(t, h); len(got) != len(before) {
			t.Fatalf("notified %v while the object blocks", got)
		}
		block.Store(false)
		close(gate)
		idle() // at once: no time passes
		got, empty := covValues(t, h)
		if got = got[len(before):]; len(got) != 2 || got[0] != 43 || got[1] != 43 || empty != 0 {
			t.Fatalf("notified %v, %d without a value, want 43 for both subscriptions", got, empty)
		}
		time.Sleep(10 * time.Minute)
		if all, _ := covValues(t, h); len(all) != len(before)+2 {
			t.Fatalf("notified %v later on", all)
		}
	})
}

// The initial notification of an object that does not answer waits for it: no
// notification without values is sent.
func TestCOVInitialAfterAnOverrun(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var reads atomic.Int32
		h := newHarness(t)
		o := newFullObject(t, func(m string) {
			if m == "ReadProperty" && reads.Add(1) == 3 { // after the two of the subscription
				<-gate
			}
		})
		if err := h.dev.Add(o); err != nil {
			t.Fatal(err)
		}
		subscribeFull(t, h, 1)
		time.Sleep(3 * time.Second)
		if got, empty := covValues(t, h); len(got)+empty != 0 {
			t.Fatalf("notified %v, %d without a value, while the object blocks", got, empty)
		}
		close(gate)
		if got, empty := covValues(t, h); len(got) != 1 || got[0] != 1 || empty != 0 {
			t.Fatalf("notified %v, %d without a value", got, empty)
		}
	})
}

// An object that takes longer than the deadline on every read is asked again
// at growing intervals, not without pause, and a change is notified once it
// is fast again. The same for one that gives up as its context ends, whose
// call is no overrun.
func TestCOVRetriesBackOff(t *testing.T) {
	for _, tc := range []struct {
		name string
		slow time.Duration
	}{{"overrun", time.Second}, {"gives up at the deadline", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				var slow atomic.Bool
				var reads atomic.Int32
				h := newHarness(t)
				b := object.NewBase(full1, "FULL")
				b.Define(bacnet.PropertyPresentValue, &object.Property{Value: bacnet.RealValue(1), Writable: true, Kinds: []bacnet.ValueKind{bacnet.ValueReal}})
				o := &slowRead{Base: b, read: func(ctx context.Context) error {
					reads.Add(1)
					if !slow.Load() {
						return nil
					}
					if tc.slow > 0 {
						time.Sleep(tc.slow)
						return nil
					}
					<-ctx.Done()
					return ctx.Err()
				}}
				if err := h.dev.Add(o); err != nil {
					t.Fatal(err)
				}
				subscribeFull(t, h, 1)
				before, _ := covValues(t, h)
				slow.Store(true)
				reads.Store(0)
				if err := b.WriteProperty(context.Background(), object.Write{Property: pvRef, Value: bacnet.RealValue(42)}); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Hour)
				idle()
				// 1, 2, 4 ... 60 s, then one a minute.
				if n := reads.Load(); n < 55 || n > 75 {
					t.Fatalf("%d reads in an hour", n)
				}
				slow.Store(false)
				time.Sleep(2 * time.Minute)
				got, empty := covValues(t, h)
				if got = got[len(before):]; len(got) != 1 || got[0] != 42 || empty != 0 {
					t.Fatalf("notified %v, %d without a value, want 42", got, empty)
				}
			})
		})
	}
}

type slowRead struct {
	*object.Base
	read func(ctx context.Context) error
}

func (o *slowRead) ReadProperty(ctx context.Context, ref bacnet.PropertyReference) (bacnet.ApplicationValue, error) {
	if ref.Identifier == bacnet.PropertyPresentValue {
		if err := o.read(ctx); err != nil {
			return bacnet.ApplicationValue{}, err
		}
	}
	return o.Base.ReadProperty(ctx, ref)
}

// A subscription whose Status_Flags could not be read in time is refused,
// not made without them.
func TestSubscribeCOVPropertyWithoutStatusFlagsInTime(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		var reads atomic.Int32
		h := newHarness(t)
		if err := h.dev.Add(newFullObject(t, func(m string) {
			if m == "ReadProperty" && reads.Add(1) == 2 {
				<-gate
			}
		})); err != nil {
			t.Fatal(err)
		}
		subscribeFull(t, h, 1)
		time.Sleep(3 * time.Second)
		idle()
		if got := h.answersTo(clientEP); len(got) != 1 || !errorBody(t, got[0], bacnet.ErrorClassDevice, bacnet.ErrorCodeOperationalProblem) {
			t.Fatalf("answers %+v", got)
		}
		if n := h.s.cov.count(); n != 0 {
			t.Fatalf("%d subscriptions", n)
		}
	})
}

// An acknowledgment the object made after the server had answered the
// request with an error is still notified to the recipients.
func TestLateAcknowledgmentIsNotified(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t)
		nc, err := object.NewNotificationClass(object.NotificationClassConfig{Instance: 7, Name: "NC-7", Recipients: []object.Destination{{
			ValidDays: 0x7F, To: bacnet.Time{Hour: 23, Minute: 59, Second: 59, Hundredths: 99}, Transitions: 7,
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.dev.Add(nc); err != nil {
			t.Fatal(err)
		}
		if err := h.dev.Add(&ackObject{newFullObject(t, func(m string) {
			if m == "AcknowledgeAlarm" {
				<-gate
			}
		})}); err != nil {
			t.Fatal(err)
		}
		h.confirmed(1, apdu.ServiceAcknowledgeAlarm, mustEncode(t)(service.EncodeAcknowledgeAlarm(service.AcknowledgeAlarmRequest{
			EventObject: full1, EventStateAcked: object.EventStateOffnormal, TimeStamp: object.TimeStampOf(time.Now()),
			AcknowledgmentSource: bacnet.CharacterString{Value: "op"}, TimeOfAcknowledgment: object.TimeStampOf(time.Now()),
		})))
		time.Sleep(3 * time.Second)
		idle()
		sent := len(h.tr.Outbox())
		close(gate)
		idle()
		if n := len(h.tr.Outbox()); n != sent+1 {
			t.Fatalf("%d packets once the acknowledgment was made, want the notification", n-sent)
		}
	})
}

type ackObject struct{ *fullObject }

func (o *ackObject) AcknowledgeAlarm(state uint32, at service.TimeStamp) (object.EventTransition, error) {
	tr, err := o.fullObject.AcknowledgeAlarm(state, at)
	tr.NotificationClass, tr.NotifyType, tr.TimeStamp = 7, object.NotifyAckNotification, time.Now()
	return tr, err
}

// CreateObject whose initial value the new object does not take in time is
// answered with an error, and leaves no object, whatever the object does.
func TestCreateObjectRollbackWithABlockedObject(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t)
		var mu sync.Mutex
		detached := 0
		h.dev.RegisterFactory(bacnet.ObjectTypeFile, func(uint32, string) (object.Object, error) {
			return newFullObject(t, func(m string) {
				switch m {
				case "WriteProperty":
					<-gate
				case "SetNotifier":
					mu.Lock()
					detached++
					mu.Unlock()
				}
			}), nil
		})
		n := len(h.dev.ObjectIdentifiers())
		file := bacnet.ObjectTypeFile
		create := mustEncode(t)(service.EncodeCreateObject(service.CreateObjectRequest{ObjectType: &file,
			InitialValues: []service.PropertyValue{{Property: pvRef, Value: bacnet.RealValue(3)}}}))
		h.confirmed(1, apdu.ServiceCreateObject, create)
		time.Sleep(3 * time.Second)
		idle()
		if got := h.answersTo(clientEP); len(got) != 1 || !errorBody(t, got[0], bacnet.ErrorClassDevice, bacnet.ErrorCodeOperationalProblem) {
			t.Fatalf("answers %+v", got)
		}
		if got := h.dev.ObjectIdentifiers(); len(got) != n {
			t.Fatalf("objects %v: the one not created stays", got)
		}
		mu.Lock()
		if detached != 1 {
			t.Errorf("SetNotifier(nil) called %d times", detached)
		}
		mu.Unlock()
		close(gate)
		idle()
		if got := h.dev.ObjectIdentifiers(); len(got) != n {
			t.Fatalf("objects %v once the write returned", got)
		}
	})
}

type ctxPoller struct {
	*object.Base
	poll func(ctx context.Context)
}

func (o *ctxPoller) Poll(ctx context.Context, _ time.Time, _ *object.Device) { o.poll(ctx) }

// The context of a Poll that returned goes on until PollBound, for what the
// Poll left running, and ends then and with Close.
func TestPollContextOutlivesThePoll(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		var ctx atomic.Pointer[context.Context]
		if err := h.dev.Add(&ctxPoller{Base: object.NewBase(full1, "P"), poll: func(c context.Context) {
			ctx.CompareAndSwap(nil, &c)
		}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		idle()
		c := *ctx.Load()
		time.Sleep(PollBound - time.Millisecond)
		if err := c.Err(); err != nil {
			t.Fatalf("ended before the bound: %v", err)
		}
		time.Sleep(time.Millisecond)
		idle()
		if c.Err() == nil {
			t.Fatal("not ended at the bound")
		}
		ctx.Store(nil)
		time.Sleep(time.Second)
		idle()
		c = *ctx.Load()
		if c.Err() != nil {
			t.Fatal("ended")
		}
		if err := h.s.Close(); err != nil {
			t.Fatal(err)
		}
		if c.Err() == nil {
			t.Fatal("not ended by Close")
		}
	})
}

// A Who-Has by the name of an object that does not answer concerns that
// object only: analog-input 0, whose identifier is the zero value, is
// served.
func TestWhoHasByNameConcernsItsObject(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		var block atomic.Bool
		h := newHarness(t)
		if err := h.dev.Add(newFullObject(t, func(m string) {
			if m == "Name" && block.Load() {
				<-gate
			}
		})); err != nil {
			t.Fatal(err)
		}
		ai, err := object.NewAnalogInput(object.PointConfig{Instance: 0, Name: "AI-0"})
		if err != nil {
			t.Fatal(err)
		}
		ai.Define(bacnet.PropertyDescription, &object.Property{Get: func() bacnet.ApplicationValue { return object.CharString("x") }})
		if err := h.dev.Add(ai); err != nil {
			t.Fatal(err)
		}
		block.Store(true)
		h.unconfirmed(apdu.ServiceWhoHas, mustEncode(t)(service.EncodeWhoHas(service.WhoHas{Name: &bacnet.CharacterString{Value: "FULL"}})))
		time.Sleep(3 * time.Second)
		h.confirmed(1, apdu.ServiceReadProperty, readOf(t, ai.Identifier()))
		h.expectTypeTo(clientEP, apdu.TypeComplexACK)
		h.confirmed(2, apdu.ServiceReadProperty, readOf(t, full1))
		idle()
		got := h.answersTo(clientEP)
		if last := got[len(got)-1]; !errorBody(t, last, bacnet.ErrorClassDevice, bacnet.ErrorCodeBusy) {
			t.Fatalf("the object itself: %+v, want device/busy", last)
		}
	})
}

// A Poll of a Schedule that ends late writes no reference that was taken
// from the list meanwhile, nor does the next; one that stayed is written.
func TestLateScheduleKeepsToTheListNow(t *testing.T) {
	for _, inTime := range []bool{false, true} {
		inBubble(t, func(t *testing.T) {
			gate := make(chan struct{})
			var once sync.Once
			h := newHarness(t, WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
				once.Do(func() { <-gate })
				return nil
			}}))
			point := func(i uint32) object.DeviceObjectPropertyReference {
				p, err := object.NewAnalogValue(object.PointConfig{Instance: i, Name: "AV-" + string(rune('A'+i))})
				if err != nil {
					t.Fatal(err)
				}
				if err := h.dev.Add(p); err != nil {
					t.Fatal(err)
				}
				return object.DeviceObjectPropertyReference{Object: p.Identifier(), Property: bacnet.PropertyPresentValue}
			}
			first, removed, kept := point(11), point(12), point(13)
			sch, err := object.NewSchedule(object.ScheduleConfig{Instance: 1, Name: "sch", Default: bacnet.RealValue(5),
				References: []object.DeviceObjectPropertyReference{first, removed, kept}})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.dev.Add(sch); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			idle()
			if !inTime {
				time.Sleep(4 * time.Second)
			}
			other, err := object.NewSchedule(object.ScheduleConfig{Instance: 2, Name: "other", Default: bacnet.RealValue(5), References: []object.DeviceObjectPropertyReference{kept}})
			if err != nil {
				t.Fatal(err)
			}
			list := bacnet.PropertyReference{Identifier: bacnet.PropertyListOfObjectPropertyReferences}
			v, err := other.ReadProperty(context.Background(), list)
			if err != nil {
				t.Fatal(err)
			}
			if err := sch.WriteProperty(context.Background(), object.Write{Property: list, Value: v}); err != nil {
				t.Fatal(err)
			}
			close(gate)
			time.Sleep(5 * time.Second)
			value := func(r object.DeviceObjectPropertyReference) float32 {
				o, _ := h.dev.Object(r.Object)
				v, err := o.ReadProperty(context.Background(), pvRef)
				if err != nil {
					t.Fatal(err)
				}
				return v.Real
			}
			if value(removed) != 0 || value(kept) != 5 {
				t.Fatalf("in time %v: removed reference %v, kept %v, want 0 and 5", inTime, value(removed), value(kept))
			}
		})
	}
}

// errPLC is a timeout of the application's own.
var errPLC = fmt.Errorf("plc: read: %w", context.DeadlineExceeded)

// timeoutObject answers at once, with errPLC for the properties in fail.
type timeoutObject struct {
	*object.Base
	pv, flags atomic.Bool
}

func (o *timeoutObject) ReadProperty(ctx context.Context, ref bacnet.PropertyReference) (bacnet.ApplicationValue, error) {
	if ref.Identifier == bacnet.PropertyPresentValue && o.pv.Load() || ref.Identifier == bacnet.PropertyStatusFlags && o.flags.Load() {
		return bacnet.ApplicationValue{}, errPLC
	}
	return o.Base.ReadProperty(ctx, ref)
}

func newTimeoutObject() *timeoutObject {
	b := object.NewBase(full1, "FULL")
	b.Define(bacnet.PropertyPresentValue, &object.Property{Value: bacnet.RealValue(1), Writable: true, Kinds: []bacnet.ValueKind{bacnet.ValueReal}})
	b.Define(bacnet.PropertyStatusFlags, &object.Property{Value: flagsValue(false), Writable: true, Kinds: []bacnet.ValueKind{bacnet.ValueBitString}})
	return &timeoutObject{Base: b}
}

func flagsValue(fault bool) bacnet.ApplicationValue {
	bits := byte(0)
	if fault {
		bits = 0x40
	}
	return bacnet.ApplicationValue{Kind: bacnet.ValueBitString, BitString: bacnet.BitString{UnusedBits: 4, Bytes: []byte{bits}}}
}

// An object that answers with a timeout of its own has answered: its fault
// is notified, with the properties that can be read.
func TestCOVWithAnApplicationTimeout(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		o := newTimeoutObject()
		if err := h.dev.Add(o); err != nil {
			t.Fatal(err)
		}
		subscribeFull(t, h, 1)
		o.pv.Store(true)
		if err := o.WriteProperty(context.Background(), object.Write{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyStatusFlags}, Value: flagsValue(true)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		idle()
		var last []service.PropertyValue
		for _, a := range h.answersTo(clientEP) {
			if a.UnconfirmedRequest != nil && a.UnconfirmedRequest.ServiceChoice == apdu.ServiceUnconfirmedCOV {
				n, err := service.DecodeCOVNotification(a.UnconfirmedRequest.Payload, bacnet.DefaultDecodeLimits())
				if err != nil {
					t.Fatal(err)
				}
				last = n.Values
			}
		}
		if len(last) != 1 || last[0].Property.Identifier != bacnet.PropertyStatusFlags || last[0].Value.BitString.Bytes[0] != 0x40 {
			t.Fatalf("last notification %+v, want Status_Flags with the fault", last)
		}
	})
}

// A Status_Flags that fails with the application's own timeout does not
// refuse the subscription.
func TestSubscribeCOVPropertyWithAnApplicationTimeout(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		o := newTimeoutObject()
		o.flags.Store(true)
		if err := h.dev.Add(o); err != nil {
			t.Fatal(err)
		}
		subscribeFull(t, h, 1)
		if n := h.s.cov.count(); n != 1 {
			t.Fatalf("%d subscriptions, answers %+v", n, h.answersTo(clientEP))
		}
	})
}

// Whether an object answered is decided by the call's own bound, whatever
// error the object returns.
func TestUnansweredIsTheBoundsDecision(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		call := func(ctx context.Context, app bool, fn func(ctx context.Context) error) error {
			_, err := callObject(ctx, h.s, app, full1, func(ctx context.Context) (int, error) { return 0, fn(ctx) })
			return err
		}
		bg := context.Background()
		for _, own := range []error{errPLC, context.DeadlineExceeded, context.Canceled, fmt.Errorf("x: %w", errObjectOverrun), fmt.Errorf("x: %w", errObjectSkipped)} {
			if err := call(bg, true, func(context.Context) error { return own }); err != own || unanswered(err) != nil {
				t.Errorf("%v: got %v, taken for an unanswered call", own, err)
			}
		}
		own := errors.New("gave up")
		err := call(bg, true, func(ctx context.Context) error { <-ctx.Done(); return own })
		if u := unanswered(err); u == nil || !u.called || u.pending || !errors.Is(err, own) {
			t.Errorf("gave up at the deadline: %#v", err)
		}
		ended, cancel := context.WithCancel(bg)
		cancel()
		for _, app := range []bool{true, false} {
			err := call(ended, app, func(context.Context) error { t.Error("called"); return nil })
			if u := unanswered(err); u == nil || u.called || !errors.Is(err, context.Canceled) {
				t.Errorf("app %v, context ended before: %#v", app, err)
			}
		}
	})
}

// A Trend Log reads a source that is always too slow a bounded number of
// times per interval.
func TestTrendLogOfASlowSource(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var reads atomic.Int32
		h := newHarness(t)
		b := object.NewBase(full1, "FULL")
		b.Define(bacnet.PropertyPresentValue, &object.Property{Value: bacnet.RealValue(1)})
		o := &slowRead{Base: b, read: func(context.Context) error {
			reads.Add(1)
			time.Sleep(1500 * time.Millisecond)
			return nil
		}}
		src := full1
		tl, err := object.NewTrendLog(object.TrendLogConfig{Instance: 1, Name: "TL", Source: &src, SourceProperty: bacnet.PropertyPresentValue, LogInterval: 15 * time.Minute, Enable: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range []object.Object{o, tl} {
			if err := h.dev.Add(x); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Hour)
		idle()
		if n := reads.Load(); n < 4 || n > 10 {
			t.Fatalf("%d reads in an hour of four intervals", n)
		}
	})
}

// Several subscriptions to an object that is always too slow do not have
// it read without pause: each backs off.
func TestCOVRetriesOfSeveralSubscriptionsBackOff(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var slow atomic.Bool
		var reads atomic.Int32
		h := newHarness(t)
		b := object.NewBase(full1, "FULL")
		b.Define(bacnet.PropertyPresentValue, &object.Property{Value: bacnet.RealValue(1), Writable: true, Kinds: []bacnet.ValueKind{bacnet.ValueReal}})
		if err := h.dev.Add(&slowRead{Base: b, read: func(context.Context) error {
			reads.Add(1)
			if slow.Load() {
				time.Sleep(1500 * time.Millisecond)
			}
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		const subs = 5
		for i := range subs {
			subscribeFull(t, h, uint32(i+1))
		}
		slow.Store(true)
		reads.Store(0)
		if err := b.WriteProperty(context.Background(), object.Write{Property: pvRef, Value: bacnet.RealValue(42)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		idle()
		if n := reads.Load(); n > subs*75 {
			t.Fatalf("%d reads in an hour", n)
		} else {
			t.Logf("%d reads", n)
		}
	})
}
