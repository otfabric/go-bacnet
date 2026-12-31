// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// notified is an object of an application's type that acts when the Device
// installs its notifier.
type notified struct {
	*object.Point
	install func()
}

func (o *notified) SetNotifier(n object.Notifier) {
	if n != nil {
		o.install()
	}
	o.Point.SetNotifier(n)
}

// createAV20 creates AV-20 with an initial Description.
func createAV20(t *testing.T) []byte {
	id := av20
	return mustEncode(t)(service.EncodeCreateObject(service.CreateObjectRequest{ObjectIdentifier: &id,
		InitialValues: []service.PropertyValue{{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyDescription}, Value: object.CharString("x")}}}))
}

// describedAV20 is AV-20 whose Description is written with set.
func describedAV20(t *testing.T, set func() error) *object.Point {
	o := newAV20(t)
	o.Define(bacnet.PropertyDescription, &object.Property{Writable: true, Value: object.CharString(""),
		SetContext: func(context.Context, object.Write) ([]bacnet.PropertyIdentifier, error) { return nil, set() }})
	return o
}

// A CreateObject that does not complete leaves no object, however it ends:
// the application's code that panics, or that returns after the request's
// deadline.
func TestCreateObjectThatDoesNotCompleteLeavesNoObject(t *testing.T) {
	for _, tc := range []struct {
		name   string
		make   func(t *testing.T) object.Object
		answer apdu.PDUType
	}{
		{"initial value panics", func(t *testing.T) object.Object {
			return describedAV20(t, func() error { panic("boom") })
		}, apdu.TypeAbort},
		{"notifier panics", func(t *testing.T) object.Object {
			return &notified{newAV20(t), func() { panic("boom") }}
		}, apdu.TypeAbort},
		{"notifier returns late", func(t *testing.T) object.Object {
			return &notified{newAV20(t), func() { time.Sleep(time.Second) }}
		}, apdu.TypeError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h := newHarness(t)
				h.dev.RegisterFactory(av20.Type, func(uint32, string) (object.Object, error) { return tc.make(t), nil })
				h.confirmed(1, apdu.ServiceCreateObject, createAV20(t))
				time.Sleep(2 * time.Second)
				idle()
				if got := h.answersTo(clientEP); len(got) != 1 || got[0].Type != tc.answer {
					t.Fatalf("CreateObject: %+v, want type %#x", got, tc.answer)
				}
				if _, ok := h.dev.Object(av20); ok {
					t.Fatal("the object was kept")
				}
				if _, ok := h.dev.ObjectByName("AV-20"); ok {
					t.Fatal("its name was kept")
				}
			})
		})
	}
}

// The rollback of a CreateObject takes away the object it made, not one
// that has its identifier since another node deleted it.
func TestCreateObjectRollbackSparesALaterObject(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		writing, gate := make(chan struct{}), make(chan struct{})
		first := describedAV20(t, func() error { close(writing); <-gate; return object.ErrValueOutOfRange })
		h.dev.RegisterFactory(av20.Type, func(uint32, string) (object.Object, error) { return first, nil })
		h.confirmedFrom(sourceEP(1, 47808), 1, apdu.ServiceCreateObject, createAV20(t))
		<-writing
		h.confirmedFrom(sourceEP(2, 47808), 1, apdu.ServiceDeleteObject, mustEncode(t)(service.EncodeDeleteObject(service.DeleteObjectRequest{Object: av20})))
		idle()
		later := newAV20(t)
		if err := h.dev.Add(later); err != nil {
			t.Fatal(err)
		}
		close(gate)
		idle()
		if got := h.answersTo(sourceEP(1, 47808)); len(got) != 1 || got[0].Type != apdu.TypeError {
			t.Fatalf("CreateObject: %+v", got)
		}
		if o, ok := h.dev.Object(av20); !ok || o != object.Object(later) {
			t.Fatal("the later object was removed")
		}
	})
}

// The rollback of an object whose notifier returns, or panics, after the
// deadline takes away that object, not the one another client created
// under its identifier meanwhile.
func TestLateRollbackSparesAnotherClientsObject(t *testing.T) {
	for _, panics := range []bool{false, true} {
		t.Run(fmt.Sprintf("panics %v", panics), func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h := newHarness(t)
				gate := make(chan struct{})
				var made atomic.Int32
				later := newAV20(t)
				h.dev.RegisterFactory(av20.Type, func(uint32, string) (object.Object, error) {
					if made.Add(1) > 1 {
						return later, nil
					}
					return &notified{newAV20(t), func() {
						<-gate
						if panics {
							panic("boom")
						}
					}}, nil
				})
				id := av20
				create := mustEncode(t)(service.EncodeCreateObject(service.CreateObjectRequest{ObjectIdentifier: &id}))
				first, second := sourceEP(1, 47808), sourceEP(2, 47808)
				h.confirmedFrom(first, 1, apdu.ServiceCreateObject, create)
				time.Sleep(time.Second)
				idle()
				h.confirmedFrom(second, 1, apdu.ServiceDeleteObject, mustEncode(t)(service.EncodeDeleteObject(service.DeleteObjectRequest{Object: av20})))
				time.Sleep(time.Second)
				idle()
				h.confirmedFrom(second, 2, apdu.ServiceCreateObject, create)
				idle()
				if got := h.answersTo(second); len(got) != 2 || got[0].Type != apdu.TypeSimpleACK || got[1].Type != apdu.TypeComplexACK {
					t.Fatalf("the second client got %+v", got)
				}
				close(gate)
				idle()
				if o, ok := h.dev.Object(av20); !ok || o != object.Object(later) {
					t.Fatal("the second client's object was removed")
				}
			})
		})
	}
}

// DeleteObject removes the object it was allowed for, not one that the
// application put in its place while BeforeDelete ran.
func TestDeleteObjectSparesAReplacement(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var h *harness
		later := newAV20(t) // not deletable
		h = newHarness(t, WithHooks(Hooks{BeforeDelete: func(context.Context, bacnet.ObjectIdentifier) error {
			if err := h.dev.Remove(av20); err != nil {
				return err
			}
			return h.dev.Add(later)
		}}))
		o := newAV20(t)
		o.SetDeletable(true)
		if err := h.dev.Add(o); err != nil {
			t.Fatal(err)
		}
		h.confirmed(1, apdu.ServiceDeleteObject, mustEncode(t)(service.EncodeDeleteObject(service.DeleteObjectRequest{Object: av20})))
		idle()
		if o, ok := h.dev.Object(av20); !ok || o != object.Object(later) {
			t.Fatal("the object that took its place was removed")
		}
		if got := h.answersTo(clientEP); len(got) != 1 || !errorBody(t, got[0], bacnet.ErrorClassObject, bacnet.ErrorCodeUnknownObject) {
			t.Fatalf("DeleteObject: %+v, want object/unknown-object", got)
		}
	})
}
