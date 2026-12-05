// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// evaluated is an object of the application's own type, made by a
// factory, whose EvaluateEvents is the application's code.
type evaluated struct {
	*object.Base
	eval func()
}

func (o *evaluated) EvaluateEvents(time.Time, func(uint32, int) bool) []object.EventTransition {
	o.eval()
	return nil
}
func (o *evaluated) EventInfo() (object.EventInfo, bool) { return object.EventInfo{}, false }
func (o *evaluated) AcknowledgeAlarm(uint32, service.TimeStamp) (object.EventTransition, error) {
	return object.EventTransition{}, nil
}

// alarmWith creates n objects through CreateObject from a peer, each with
// the EvaluateEvents that eval returns for its instance, and returns how
// long after its Present_Value reaches the alarm value the application's
// own alarm object (time delay 1 s) leaves normal, waiting at most limit.
func alarmWith(t *testing.T, h *harness, n int, eval func(instance uint32) func(), limit time.Duration) time.Duration {
	t.Helper()
	nc, err := object.NewNotificationClass(object.NotificationClassConfig{Instance: 7, Name: "NC-7"})
	if err != nil {
		t.Fatal(err)
	}
	alarm, err := object.NewBinaryValue(object.PointConfig{Instance: 900, Name: "alarm", Events: &object.EventConfig{
		NotificationClass: 7, EventEnable: 7, AlarmValue: 1, TimeDelay: 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []object.Object{nc, alarm} {
		if err := h.dev.Add(o); err != nil {
			t.Fatal(err)
		}
	}
	h.dev.RegisterFactory(bacnet.ObjectTypeMultiStateValue, func(i uint32, name string) (object.Object, error) {
		b := object.NewBase(bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeMultiStateValue, Instance: i}, name)
		b.Define(bacnet.PropertyPresentValue, &object.Property{Required: true, Value: bacnet.UnsignedValue(1), Kinds: []bacnet.ValueKind{bacnet.ValueUnsigned}})
		return &evaluated{Base: b, eval: eval(i)}, nil
	})
	for i := range n {
		id := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeMultiStateValue, Instance: uint32(i)}
		h.confirmed(uint8(i), apdu.ServiceCreateObject, mustEncode(t)(service.EncodeCreateObject(service.CreateObjectRequest{ObjectIdentifier: &id})))
		h.expectType(apdu.TypeComplexACK)
	}
	time.Sleep(10 * time.Second)
	idle()
	start := time.Now()
	if err := alarm.SetPresentValue(bacnet.EnumValue(1)); err != nil {
		t.Fatal(err)
	}
	state := func() uint32 {
		v, err := alarm.ReadProperty(context.Background(), bacnet.PropertyReference{Identifier: bacnet.PropertyEventState})
		if err != nil {
			t.Fatal(err)
		}
		return v.Enumerated
	}
	for state() == 0 && time.Since(start) < limit {
		time.Sleep(100 * time.Millisecond)
		idle()
	}
	return time.Since(start)
}

// TestAlarmOnTimeWithManyEvaluatedObjects: 10000 objects created through
// CreateObject whose EvaluateEvents takes 1 ms do not delay the
// application's own alarm: it leaves normal by the first second after its
// time delay. The evaluations a pass has no time for are counted.
func TestAlarmOnTimeWithManyEvaluatedObjects(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		took := alarmWith(t, h, 10000, func(uint32) func() { return func() { time.Sleep(time.Millisecond) } }, 30*time.Second)
		if took > 2*time.Second {
			t.Errorf("the alarm left normal after %v, want by 2s", took)
		}
		if h.s.EvaluationsDeferred() == 0 {
			t.Error("no evaluation counted as deferred")
		}
	})
}

// TestBlockedEvaluationDelaysOnlyItsObject: an EvaluateEvents that does
// not return delays neither the application's own alarm nor the other
// objects' evaluations; it is counted, its object is not evaluated until
// it returned, and then is again.
func TestBlockedEvaluationDelaysOnlyItsObject(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		gate := make(chan struct{})
		var blocked, other atomic.Int32
		took := alarmWith(t, h, 2, func(i uint32) func() {
			if i == 0 {
				return func() {
					if blocked.Add(1) == 1 {
						<-gate
					}
				}
			}
			return func() { other.Add(1) }
		}, 30*time.Second)
		if took > 2*time.Second {
			t.Errorf("the alarm left normal after %v, want by 2s", took)
		}
		if n := other.Load(); n < 8 {
			t.Errorf("the other object evaluated %d times in 10 s", n)
		}
		if blocked.Load() != 1 || h.s.EvaluationsOverrun() != 1 || h.s.EvaluationsSkipped() < 8 {
			t.Errorf("blocked evaluated %d times; overrun %d, skipped %d", blocked.Load(), h.s.EvaluationsOverrun(), h.s.EvaluationsSkipped())
		}
		close(gate)
		time.Sleep(2 * time.Second)
		idle()
		if n := blocked.Load(); n < 2 {
			t.Errorf("the released object evaluated %d times", n)
		}
	})
}

// reporting is an object of the application's own type whose
// EvaluateEvents returns a transition of a Notification Class the device
// does not have.
type reporting struct {
	evaluated
	id bacnet.ObjectIdentifier
}

func (o *reporting) EvaluateEvents(time.Time, func(uint32, int) bool) []object.EventTransition {
	return []object.EventTransition{{Object: o.id, NotificationClass: 99}}
}

// TestApplicationTransitionsReported: the transitions an EvaluateEvents of
// the application's type returns are reported by the event goroutine; an
// object removed before its evaluation is not evaluated.
func TestApplicationTransitionsReported(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		id := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeMultiStateValue, Instance: 5}
		b := object.NewBase(id, "reporting")
		o := &reporting{evaluated: evaluated{Base: b}, id: id}
		if err := h.dev.Add(o); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond)
		idle()
		found := false
		for _, d := range h.diagnostics("event") {
			if d.Fields["object"] == id.String() {
				found = true
			}
		}
		if !found {
			t.Fatal("the transition was not reported")
		}
		gone := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeMultiStateValue, Instance: 6}
		h.s.events.markApp(gone)
		idle()
		if n := h.s.EvaluationsOverrun(); n != 0 {
			t.Fatalf("overrun %d", n)
		}
	})
}
