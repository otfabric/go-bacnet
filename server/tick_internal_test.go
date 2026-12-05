// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// slowPolled is an object a factory makes whose Poll calls the
// application's code: slow, or held until gate closes.
type slowPolled struct {
	*object.Base
	poll func()
}

func (o *slowPolled) Poll(context.Context, time.Time, *object.Device) { o.poll() }

// timeKept creates n objects through CreateObject from a peer, each
// with the Poll that poll returns for its instance, and checks that a COV
// subscription, a reassembly and the application's own alarm's time delay
// still end at the first second after their time. It returns the server's
// harness.
func timeKept(t *testing.T, n int, poll func(instance uint32) func()) *harness {
	t.Helper()
	h := newHarness(t, WithMaxAPDU(128), WithSegmentation(8, 4), WithTransactionOptions(3*time.Second, 1, 2*time.Second))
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
		return &slowPolled{Base: b, poll: poll(i)}, nil
	})
	for i := range n {
		id := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeMultiStateValue, Instance: uint32(i)}
		h.confirmed(uint8(i), apdu.ServiceCreateObject, mustEncode(t)(service.EncodeCreateObject(service.CreateObjectRequest{ObjectIdentifier: &id})))
		h.expectType(apdu.TypeComplexACK)
	}
	time.Sleep(10 * time.Second)
	idle()
	start := time.Now()
	h.confirmed(1, apdu.ServiceSubscribeCOV, subscribeAV1(t, 10))
	h.firstSegment(bip.NewEndpoint(netip.MustParseAddrPort("10.1.1.1:47808")), 1, 3, []byte{0x0c, 0x00})
	if err := alarm.SetPresentValue(bacnet.EnumValue(1)); err != nil {
		t.Fatal(err)
	}
	idle()
	if h.covSubscriptions() != 1 {
		t.Fatalf("%d subscriptions", h.covSubscriptions())
	}
	if open, _, _ := h.reassembly(); open != 1 {
		t.Fatalf("%d reassemblies open", open)
	}
	eventState := func() uint32 {
		v, err := alarm.ReadProperty(context.Background(), bacnet.PropertyReference{Identifier: bacnet.PropertyEventState})
		if err != nil {
			t.Fatal(err)
		}
		return v.Enumerated
	}
	// The time delay is 1 s, the reassembly's deadline 4 s, the
	// subscription's lifetime 10 s; each happens at the first tick after.
	for _, c := range []struct {
		at   time.Duration
		name string
		done func() bool
	}{
		{2 * time.Second, "alarm off normal", func() bool { return eventState() != 0 }},
		{5 * time.Second, "reassembly ended", func() bool { open, _, _ := h.reassembly(); return open == 0 }},
		{11 * time.Second, "subscription ended", func() bool { return h.covSubscriptions() == 0 }},
	} {
		time.Sleep(c.at - time.Since(start))
		idle()
		if !c.done() {
			t.Errorf("%s: not by %v", c.name, c.at)
		}
	}
	return h
}

// TestTimeKeptWithManyPolledObjects: 10000 objects created through
// CreateObject whose Poll takes 1 ms (a pass of 10 s) keep neither expiry
// nor event detection waiting: each ends within a second of its time, and
// the ticks the passes overlap are counted (TicksSkipped).
func TestTimeKeptWithManyPolledObjects(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := timeKept(t, 10000, func(uint32) func() { return func() { time.Sleep(time.Millisecond) } })
		if h.s.TicksSkipped() == 0 {
			t.Error("no tick counted as skipped while a pass outlasts a second")
		}
	})
}

// TestTimeKeptWithABlockedPoll: among 200 objects created through
// CreateObject whose Poll is slow (100 ms), one whose Poll does not return
// keeps neither expiry nor event detection waiting; housekeeping stops
// waiting for it at PollBound and counts it (PollsOverrun).
func TestTimeKeptWithABlockedPoll(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		h := timeKept(t, 200, func(i uint32) func() {
			if i == 0 {
				return func() { <-gate }
			}
			return func() { time.Sleep(100 * time.Millisecond) }
		})
		if n := h.s.PollsOverrun(); n != 1 {
			t.Errorf("PollsOverrun %d", n)
		}
	})
}

// TestBlockedPollDelaysOnlyItsObject: while one object's Poll does not
// return, the other objects get their tick every second; the blocked
// object gets none until its Poll returned, and then gets it again.
func TestBlockedPollDelaysOnlyItsObject(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		gate := make(chan struct{})
		var blocked, other atomic.Int32
		first := &pollObject{appObject: newAppObject(t, 801, "blocked"), poll: func() {
			if blocked.Add(1) == 1 {
				<-gate
			}
		}}
		second := &pollObject{appObject: newAppObject(t, 802, "other"), poll: func() { other.Add(1) }}
		for _, o := range []object.Object{first, second} {
			if err := h.dev.Add(o); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(10*time.Second + time.Second/2)
		idle()
		if n := other.Load(); n < 8 {
			t.Fatalf("the other object polled %d times in 10 s", n)
		}
		if n := blocked.Load(); n != 1 {
			t.Fatalf("the blocked object polled %d times", n)
		}
		if h.s.PollsOverrun() != 1 || h.s.PollsSkipped() < 8 {
			t.Fatalf("PollsOverrun %d, PollsSkipped %d", h.s.PollsOverrun(), h.s.PollsSkipped())
		}
		close(gate)
		time.Sleep(2 * time.Second)
		idle()
		if n := blocked.Load(); n < 2 {
			t.Fatalf("the released object polled %d times", n)
		}
	})
}

// TestPollThatEndsAtItsBound: a Poll that ends as housekeeping reaches
// PollBound is not counted as overrun, and its runner takes the next call.
func TestPollThatEndsAtItsBound(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		r := &pollRunner{jobs: make(chan pollJob), done: make(chan bool, 1), state: 1}
		r.done <- false
		id := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1}
		if ended, left := h.s.overrun(r, id); ended || left {
			t.Fatalf("ended %v, left %v", ended, left)
		}
		if n := h.s.PollsOverrun(); n != 0 {
			t.Fatalf("PollsOverrun %d", n)
		}
	})
}

// TestPassEndsWhenCloseBegins: once Close began, a pass gives no more
// objects their tick.
func TestPassEndsWhenCloseBegins(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		var polled atomic.Int32
		for i := range uint32(2) {
			o := &pollObject{appObject: newAppObject(t, 801+i, fmt.Sprint("p", i)), poll: func() {
				polled.Add(1)
				h.s.cancel()
			}}
			if err := h.dev.Add(o); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(3 * time.Second)
		idle()
		if n := polled.Load(); n != 1 {
			t.Fatalf("%d objects polled", n)
		}
	})
}

// TestObjectRemovedDuringAPass: an object removed while the pass runs gets
// no tick.
func TestObjectRemovedDuringAPass(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		var polled atomic.Int32
		ids := []bacnet.ObjectIdentifier{}
		for i := range uint32(2) {
			o := &pollObject{appObject: newAppObject(t, 801+i, fmt.Sprint("p", i))}
			other := 1 - i
			o.poll = func() {
				polled.Add(1)
				_ = h.dev.Remove(ids[other])
			}
			ids = append(ids, o.Identifier())
			if err := h.dev.Add(o); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(1500 * time.Millisecond)
		idle()
		if n := polled.Load(); n != 1 {
			t.Fatalf("%d objects polled", n)
		}
	})
}

// TestNoPollOnceTheServerStopsStarting: a pass that would start a runner
// after Close stopped the server's goroutines from starting gives no tick.
func TestNoPollOnceTheServerStopsStarting(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		var polled atomic.Int32
		if err := h.dev.Add(&pollObject{appObject: newAppObject(t, 801, "p"), poll: func() { polled.Add(1) }}); err != nil {
			t.Fatal(err)
		}
		h.s.gr.Stop()
		tm := h.s.clock.NewTimer(PollBound)
		stopTimer(tm)
		if r := h.s.poll(time.Now(), nil, tm); r != nil {
			t.Fatal("a runner after Stop")
		}
		if n := polled.Load(); n != 0 {
			t.Fatalf("%d polls", n)
		}
	})
}

// TestStopTimerEmptiesAFiredTimer: a timer that fired is left with nothing
// to receive.
func TestStopTimerEmptiesAFiredTimer(t *testing.T) {
	clk := clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	tm := clk.NewTimer(time.Second)
	clk.Advance(2 * time.Second)
	stopTimer(tm)
	select {
	case <-tm.C():
		t.Fatal("a value left")
	default:
	}
}
