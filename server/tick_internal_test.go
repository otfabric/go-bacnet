// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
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

// Objects created through CreateObject whose Poll is slow (the pass takes
// 20 s for 200 of them) or does not return keep neither expiry nor event
// detection waiting: a COV subscription and a reassembly end at the first
// second after their time, and the application's own alarm object leaves
// normal at its time delay. The passes the Poll calls overlap are counted
// (TicksSkipped).
func TestTimeKeptWithManyPolledObjects(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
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
			poll := func() { time.Sleep(100 * time.Millisecond) }
			if i == 0 {
				poll = func() { <-gate }
			}
			return &slowPolled{Base: b, poll: poll}, nil
		})
		for i := range 200 {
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
		// subscription's lifetime 10 s; each happens at the first tick
		// after.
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
		if h.s.TicksSkipped() == 0 {
			t.Error("no tick counted as skipped while a Poll does not return")
		}
	})
}
