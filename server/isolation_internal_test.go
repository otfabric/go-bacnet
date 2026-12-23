// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/server/object"
)

// stuckTransport is a transport whose Close does what stop does first.
type stuckTransport struct {
	*virtual.Transport
	stop func()
}

func (s stuckTransport) Close() error {
	s.stop()
	return errors.Join(s.Transport.Close(), errTransportClose)
}

var errTransportClose = errors.New("the transport's own error")

// Close waits for a transport's Close within the close timeout, together
// with everything else it waits for, and says so when it did not return.
func TestCloseBoundsTheTransportsClose(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(gate chan struct{})
		took time.Duration
		want error
	}{
		{"does not return", func(gate chan struct{}) { <-gate }, testCloseTimeout, context.DeadlineExceeded},
		{"returns within the bound", func(chan struct{}) { time.Sleep(time.Second) }, time.Second, errTransportClose},
		{"panics", func(chan struct{}) { panic("transport failed") }, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				gate := make(chan struct{})
				dev, err := object.NewDevice(object.DeviceConfig{Instance: 100, Name: "dev", VendorID: 999})
				if err != nil {
					t.Fatal(err)
				}
				tr := stuckTransport{virtual.New(serverEP, nil, 8), func() { tc.stop(gate) }}
				s, err := New(dev, WithTransport(tr), WithCloseTimeout(testCloseTimeout))
				if err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				done := make(chan error, 1)
				go func() { done <- s.Close() }()
				err = within(t, done, time.Hour, "Close")
				if took := time.Since(start); took != tc.took {
					t.Errorf("Close took %v, want %v", took, tc.took)
				}
				if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
					t.Errorf("Close: %v, want %v", err, tc.want)
				}
				if a := s.Abandoned(); tc.want == context.DeadlineExceeded && a.Total != 1 {
					t.Errorf("abandoned %+v, want the transport's Close", a)
				}
				close(gate)
				idle()
				if a := s.Abandoned(); a.Running != 0 {
					t.Errorf("abandoned %+v once it returned", a)
				}
			})
		})
	}
}

// A transport whose Close closes the server waits for the Close it is part
// of, which returns at its bound all the same. Not in a bubble: that wait is
// on a sync.Once, which a bubble does not count as blocked.
func TestCloseFromTheTransportsClose(t *testing.T) {
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 100, Name: "dev", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	var s *Server
	tr := stuckTransport{virtual.New(serverEP, nil, 8), func() { _ = s.Close() }}
	if s, err = New(dev, WithTransport(tr), WithCloseTimeout(50*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	if err := within(t, done, 10*time.Second, "Close"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close: %v", err)
	}
}

// A function given to Device.Observe that does not return holds up neither
// the event engine nor a request nor the COV sender.
func TestBlockedChangeNotifierHoldsNothing(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t)
		point := func(i uint32, name string) *object.Point {
			p, err := object.NewBinaryValue(object.PointConfig{Instance: i, Name: name, Events: &object.EventConfig{NotificationClass: 7, EventEnable: 7, AlarmValue: 1}})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.dev.Add(p); err != nil {
				t.Fatal(err)
			}
			return p
		}
		a, c := point(1, "a"), point(2, "c")
		idle()
		h.dev.Observe(func(object.Change) { <-gate })
		if err := a.SetPresentValue(bacnet.EnumValue(1)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		if err := c.SetPresentValue(bacnet.EnumValue(1)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		for _, p := range []*object.Point{a, c} {
			if v, _ := p.ReadProperty(context.Background(), bacnet.PropertyReference{Identifier: bacnet.PropertyEventState}); v.Enumerated == object.EventStateNormal {
				t.Errorf("%v: alarm not detected", p.Identifier())
			}
		}
		for i := range 6 {
			h.confirmedFrom(sourceEP(i+1, 47808), 1, apdu.ServiceWriteProperty, writeOf(t, av1, float32(i)))
		}
		idle()
		for i := range 6 {
			if got := h.answersTo(sourceEP(i+1, 47808)); len(got) != 1 || got[0].Type != apdu.TypeSimpleACK {
				t.Fatalf("write %d: %+v", i, got)
			}
		}
		close(gate)
	})
}

// A function given to Device.Observe that panics is reported by the server
// as a callback diagnostic, and the next change is delivered.
func TestFailedChangeNotifierIsReported(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		var n atomic.Int32
		h.dev.Observe(func(object.Change) {
			if n.Add(1) == 1 {
				panic("notifier failed")
			}
		})
		for i := range 2 {
			if err := h.av.SetPresentValue(bacnet.RealValue(float32(20 + i))); err != nil {
				t.Fatal(err)
			}
		}
		idle()
		ds := h.diagnostics("callback")
		if n.Load() != 2 || len(ds) != 1 || ds[0].Fields["callback"] != "change notifier" || ds[0].Fields["value"] != "notifier failed" {
			t.Fatalf("%d calls, diagnostics %+v", n.Load(), ds)
		}
	})
}

// A Schedule's write that the BeforeWrite hook allows after PollBound is
// not applied: the Poll's context ended at the bound. The references the
// Poll had not come to are written by the next one.
func TestLateScheduleWriteIsNotApplied(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var once sync.Once
		var deadline atomic.Bool
		h := newHarness(t, WithHooks(Hooks{BeforeWrite: func(ctx context.Context, id bacnet.ObjectIdentifier, _ object.Write) error {
			if id == av1 {
				once.Do(func() {
					_, ok := ctx.Deadline()
					deadline.Store(ok)
					<-gate // ignores its context
				})
			}
			return nil
		}}))
		av2, err := object.NewAnalogValue(object.PointConfig{Instance: 2, Name: "AV-2", Value: 1})
		if err != nil {
			t.Fatal(err)
		}
		sch, err := object.NewSchedule(object.ScheduleConfig{Instance: 1, Name: "sch", Default: bacnet.RealValue(5),
			References: []object.DeviceObjectPropertyReference{
				{Object: av1, Property: bacnet.PropertyPresentValue}, {Object: av2.Identifier(), Property: bacnet.PropertyPresentValue},
			}})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range []object.Object{av2, sch} {
			if err := h.dev.Add(o); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Minute)
		if h.s.PollsOverrun() != 1 || !deadline.Load() {
			t.Fatalf("overrun %d, deadline in the hook's context %v", h.s.PollsOverrun(), deadline.Load())
		}
		close(gate)
		idle()
		if v, _ := h.av.ReadProperty(context.Background(), pvRef); v.Real != 1 {
			t.Fatalf("the write allowed a minute late was applied: %v", v.Real)
		}
		time.Sleep(2 * time.Second)
		if v, _ := av2.ReadProperty(context.Background(), pvRef); v.Real != 5 {
			t.Fatalf("the second reference was not written by the next Poll: %v", v.Real)
		}
		if v, _ := h.av.ReadProperty(context.Background(), pvRef); v.Real != 1 {
			t.Fatalf("the late write was repeated: %v", v.Real)
		}
	})
}

// The recipients of a Notification Class whose Recipient_List is the
// application's are read with no lock of the event engine held, and not
// waited for past the request's deadline; the set read without them is not
// kept.
func TestRecipientListGetRunsWithoutTheLock(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var block atomic.Bool
		block.Store(true)
		h := newHarness(t)
		nc, err := object.NewNotificationClass(object.NotificationClassConfig{Instance: 7, Name: "NC-7"})
		if err != nil {
			t.Fatal(err)
		}
		id := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 5}
		nc.Define(bacnet.PropertyRecipientList, &object.Property{Get: func() bacnet.ApplicationValue {
			if block.Load() {
				<-gate
			}
			d := object.Destination{ValidDays: 0x7F, To: bacnet.Time{Hour: 23, Minute: 59}, Device: &id, Transitions: 7}
			return bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: d.Elements()}
		}})
		if err := h.dev.Add(nc); err != nil {
			t.Fatal(err)
		}
		ask := func() bool {
			var named bool
			h.s.guard("test", nil, func() { named = h.s.events.isNamed(context.Background(), 5) })
			return named
		}
		done := make(chan bool, 1)
		h.s.spawn(func() { done <- ask() })
		idle()
		if !h.s.events.nmu.TryLock() {
			t.Fatal("the application's Get runs with the event engine's lock held")
		}
		h.s.events.nmu.Unlock()
		if within(t, done, time.Second, "isNamed") {
			t.Fatal("named by a list that was not read")
		}
		block.Store(false)
		close(gate)
		idle()
		h.s.spawn(func() { done <- ask() })
		if !within(t, done, time.Second, "isNamed") {
			t.Fatal("not named once the list can be read")
		}
	})
}
