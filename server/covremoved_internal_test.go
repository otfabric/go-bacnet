// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// A COV subscription does not outlive its object, however the object goes
// and whatever the subscription was waiting for then: it would keep its
// place among the limits, and attach to a later object with the same
// identifier.

var av20 = bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 20}

func newAV20(t *testing.T) *object.Point {
	t.Helper()
	o, err := object.NewAnalogValue(object.PointConfig{Instance: av20.Instance, Name: "AV-20", Value: 1})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// subscribeAV20 is an indefinite subscription to AV-20.
func subscribeAV20(t *testing.T) []byte {
	return mustEncode(t)(service.EncodeSubscribeCOV(service.SubscribeCOVRequest{ProcessIdentifier: 1, MonitoredObject: av20}))
}

// wantSubscriptions checks how many subscriptions there are, and how many
// references they hold.
func (h *harness) wantSubscriptions(subs, refs int) {
	h.t.Helper()
	h.s.cov.mu.Lock()
	defer h.s.cov.mu.Unlock()
	if len(h.s.cov.subs) != subs || h.s.cov.refs != refs {
		h.t.Fatalf("%d subscriptions with %d references, want %d and %d", len(h.s.cov.subs), h.s.cov.refs, subs, refs)
	}
}

// A CreateObject whose initial value fails takes the object away again,
// and with it the subscription another node made in between.
func TestFailedCreateEndsSubscriptions(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		writing, gate := make(chan struct{}), make(chan struct{})
		h.dev.RegisterFactory(av20.Type, func(uint32, string) (object.Object, error) {
			o := newAV20(t)
			o.Define(bacnet.PropertyDescription, &object.Property{Writable: true, Value: object.CharString(""),
				SetContext: func(context.Context, object.Write) ([]bacnet.PropertyIdentifier, error) {
					close(writing)
					<-gate
					return nil, object.ErrValueOutOfRange
				}})
			return o, nil
		})
		creator, subscriber := sourceEP(1, 47808), sourceEP(2, 47808)
		id := av20
		h.confirmedFrom(creator, 1, apdu.ServiceCreateObject, mustEncode(t)(service.EncodeCreateObject(service.CreateObjectRequest{ObjectIdentifier: &id,
			InitialValues: []service.PropertyValue{{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyDescription}, Value: object.CharString("x")}}})))
		<-writing
		h.confirmedFrom(subscriber, 1, apdu.ServiceSubscribeCOV, subscribeAV20(t))
		idle()
		h.wantSubscriptions(1, 2)
		close(gate)
		idle()
		if got := h.answersTo(creator); len(got) != 1 || got[0].Type != apdu.TypeError {
			t.Fatalf("CreateObject: %+v", got)
		}
		if _, ok := h.dev.Object(id); ok {
			t.Fatal("the object was kept")
		}
		h.wantSubscriptions(0, 0)
	})
}

// The application takes an object out of the Device: its subscriptions
// end, as after DeleteObject, the place is free for another subscriber,
// and a later object with the identifier has none.
func TestApplicationRemovalEndsSubscriptions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(d *object.Device) error
	}{
		{"Remove", func(d *object.Device) error { return d.Remove(av20) }},
		{"Detach", func(d *object.Device) error { _, err := d.Detach(av20); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h := newHarness(t, WithCOVLimits(1, 0))
				if err := h.dev.Add(newAV20(t)); err != nil {
					t.Fatal(err)
				}
				h.confirmed(1, apdu.ServiceSubscribeCOV, subscribeAV20(t))
				h.expectType(apdu.TypeSimpleACK)
				h.notification(apdu.ServiceUnconfirmedCOV)
				h.wantSubscriptions(1, 2)
				if err := tc.remove(h.dev); err != nil {
					t.Fatal(err)
				}
				later := newAV20(t)
				if err := h.dev.Add(later); err != nil {
					t.Fatal(err)
				}
				if err := later.SetPresentValue(bacnet.RealValue(50)); err != nil {
					t.Fatal(err)
				}
				idle()
				if n := len(h.answersTo(clientEP)); n != 2 {
					t.Errorf("%d packets to the subscriber, want 2: none for the later object", n)
				}
				h.wantSubscriptions(0, 0)
				h.confirmedFrom(operatorEP, 1, apdu.ServiceSubscribeCOV, mustEncode(t)(service.EncodeSubscribeCOV(service.SubscribeCOVRequest{ProcessIdentifier: 1, MonitoredObject: av1})))
				idle()
				if got := h.answersTo(operatorEP); len(got) == 0 || got[0].Type != apdu.TypeSimpleACK {
					t.Fatalf("another subscriber got %+v, want the free place", got)
				}
			})
		})
	}
}

// A subscription whose check of the object ends after the object was
// deleted is refused as one for an unknown object, also when another
// object has the identifier by then: it was asked for the earlier one.
func TestSubscriptionAfterItsObjectWasDeleted(t *testing.T) {
	description := bacnet.PropertyReference{Identifier: bacnet.PropertyDescription}
	for _, tc := range []struct {
		name string
		svc  uint8
		req  []byte
	}{
		{"SubscribeCOVProperty", apdu.ServiceSubscribeCOVProperty, mustEncode(t)(service.EncodeSubscribeCOVProperty(service.SubscribeCOVPropertyRequest{
			SubscribeCOVRequest: service.SubscribeCOVRequest{ProcessIdentifier: 1, MonitoredObject: av20}, Property: description}))},
		{"SubscribeCOVPropertyMultiple", apdu.ServiceSubscribeCOVPropertyMultiple, mustEncode(t)(service.EncodeSubscribeCOVPropertyMultiple(service.SubscribeCOVPropertyMultipleRequest{
			SubscriberProcessIdentifier: 1, Subscriptions: []service.COVMultipleSubscription{
				{Object: av1, Properties: []service.COVPropertyReference{{Property: pvRef}}},
				{Object: av20, Properties: []service.COVPropertyReference{{Property: description}}},
			}}))},
	} {
		for _, replaced := range []bool{false, true} {
			name := tc.name
			if replaced {
				name += ", replaced"
			}
			t.Run(name, func(t *testing.T) {
				inBubble(t, func(t *testing.T) {
					h := newHarness(t)
					o := newAV20(t)
					reading, gate := make(chan struct{}, 1), make(chan struct{})
					o.Define(bacnet.PropertyDescription, &object.Property{GetContext: func(context.Context) bacnet.ApplicationValue {
						reading <- struct{}{}
						<-gate
						return object.CharString("d")
					}})
					o.SetDeletable(true)
					if err := h.dev.Add(o); err != nil {
						t.Fatal(err)
					}
					subscriber, other := sourceEP(1, 47808), sourceEP(2, 47808)
					h.confirmedFrom(subscriber, 1, tc.svc, tc.req)
					<-reading
					h.confirmedFrom(other, 1, apdu.ServiceDeleteObject, mustEncode(t)(service.EncodeDeleteObject(service.DeleteObjectRequest{Object: av20})))
					idle()
					if got := h.answersTo(other); len(got) != 1 || got[0].Type != apdu.TypeSimpleACK {
						t.Fatalf("DeleteObject: %+v", got)
					}
					if replaced {
						if err := h.dev.Add(newAV20(t)); err != nil {
							t.Fatal(err)
						}
					}
					close(gate)
					idle()
					h.wantSubscriptions(0, 0)
					got := h.answersTo(subscriber)
					if len(got) != 1 || !errorBody(t, got[0], bacnet.ErrorClassObject, bacnet.ErrorCodeUnknownObject) {
						t.Fatalf("the subscriber got %+v, want object/unknown-object", got)
					}
					if tc.svc != apdu.ServiceSubscribeCOVPropertyMultiple {
						return
					}
					// The error names the subscription that failed.
					want, err := (&covMultipleError{err: object.AsError(object.ErrUnknownObject), obj: av20, prop: description}).encode()
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(got[0].Error.Payload, want) {
						t.Fatalf("error body % x, want % x", got[0].Error.Payload, want)
					}
				})
			})
		}
	}
}

// An object of an application's type that cannot be compared is known by
// its identifier only.
func TestSameObject(t *testing.T) {
	type byValue struct {
		object.Object
		_ []int
	}
	a, b := newAV20(t), newAV20(t)
	if !sameObject(a, a) || sameObject(a, b) {
		t.Fatal("two objects with one identifier not told apart")
	}
	v := byValue{Object: a}
	if !sameObject(v, v) || sameObject(v, a) {
		t.Fatal("an object that cannot be compared")
	}
	for _, o := range []object.Object{a, v} {
		if sameObject(o, nil) || sameObject(nil, o) {
			t.Fatal("no object taken for one")
		}
	}
}

// beforeSignal runs fn between the removal of an object and the moment the
// server learns of it.
type beforeSignal struct {
	runtimeInfo
	fn func()
}

func (b *beforeSignal) ObjectRemoved(id bacnet.ObjectIdentifier, o object.Object) {
	if fn := b.fn; fn != nil {
		b.fn = nil
		fn()
	}
	b.runtimeInfo.ObjectRemoved(id, o)
}

// A subscription to a later object with the identifier is not ended by the
// removal of the earlier one, when the server learns of that after it.
func TestRemovalSparesTheLaterObject(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		if err := h.dev.Add(newAV20(t)); err != nil {
			t.Fatal(err)
		}
		h.dev.Bind(&beforeSignal{runtimeInfo: runtimeInfo{h.s}, fn: func() {
			if err := h.dev.Add(newAV20(t)); err != nil {
				t.Error(err)
			}
			h.confirmed(1, apdu.ServiceSubscribeCOV, subscribeAV20(t))
			idle()
		}})
		if err := h.dev.Remove(av20); err != nil {
			t.Fatal(err)
		}
		idle()
		if got := h.answersTo(clientEP); len(got) == 0 || got[0].Type != apdu.TypeSimpleACK {
			t.Fatalf("the subscriber got %+v, want a SimpleACK", got)
		}
		h.wantSubscriptions(1, 2)
	})
}

// An evaluation that runs while one of its objects is replaced does not
// send the later object's value.
func TestEvaluationLeavesOutAReplacedObject(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, WithTransactionOptions(2*time.Second, 1, 200*time.Millisecond))
		description := bacnet.PropertyReference{Identifier: bacnet.PropertyDescription}
		var wait atomic.Bool
		reading, gate := make(chan struct{}, 1), make(chan struct{})
		h.av.Define(bacnet.PropertyDescription, &object.Property{Get: func() bacnet.ApplicationValue {
			if !wait.Load() {
				return object.CharString("before")
			}
			reading <- struct{}{}
			<-gate
			return object.CharString("after")
		}})
		if err := h.dev.Add(newAV20(t)); err != nil {
			t.Fatal(err)
		}
		h.confirmed(1, apdu.ServiceSubscribeCOVPropertyMultiple, mustEncode(t)(service.EncodeSubscribeCOVPropertyMultiple(service.SubscribeCOVPropertyMultipleRequest{
			SubscriberProcessIdentifier: 1, Subscriptions: []service.COVMultipleSubscription{
				{Object: av1, Properties: []service.COVPropertyReference{{Property: description}}},
				{Object: av20, Properties: []service.COVPropertyReference{{Property: pvRef}}},
			}})))
		h.expectType(apdu.TypeSimpleACK)
		h.notification(apdu.ServiceUnconfirmedCOVNotificationMultiple)
		wait.Store(true)
		h.s.cov.changed(object.Change{Object: av1})
		<-reading
		if err := h.dev.Remove(av20); err != nil {
			t.Fatal(err)
		}
		later := newAV20(t)
		if err := later.SetPresentValue(bacnet.RealValue(777)); err != nil {
			t.Fatal(err)
		}
		if err := h.dev.Add(later); err != nil {
			t.Fatal(err)
		}
		close(gate)
		note, err := service.DecodeCOVNotificationMultiple(h.notification(apdu.ServiceUnconfirmedCOVNotificationMultiple), bacnet.DefaultDecodeLimits())
		if err != nil {
			t.Fatal(err)
		}
		if len(note.Objects) != 1 || note.Objects[0].Object != av1 {
			t.Fatalf("notified %+v, want the object that stayed only", note.Objects)
		}
		h.wantSubscriptions(1, 1)
	})
}

// Two servers on one Device are not supported (Device.Bind); the one that
// serves DeleteObject still ends its own subscriptions when the Device
// tells the other of the removal.
func TestDeleteObjectEndsTheSubscriptionsOfItsServer(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		o := newAV20(t)
		o.SetDeletable(true)
		if err := h.dev.Add(o); err != nil {
			t.Fatal(err)
		}
		other, err := New(h.dev, WithTransport(virtual.New(endpointN(9), nil, 16)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = other.Close() }()
		h.confirmed(1, apdu.ServiceSubscribeCOV, subscribeAV20(t))
		idle()
		h.wantSubscriptions(1, 2)
		h.confirmed(2, apdu.ServiceDeleteObject, mustEncode(t)(service.EncodeDeleteObject(service.DeleteObjectRequest{Object: av20})))
		idle()
		h.wantSubscriptions(0, 0)
	})
}
