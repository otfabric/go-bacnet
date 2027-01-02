// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// creationLog is an AfterCreate hook that records, and then runs then.
type creationLog struct {
	mu   sync.Mutex
	l    []Creation
	then func()
}

func (c *creationLog) hook(v Creation) {
	c.mu.Lock()
	c.l = append(c.l, v)
	c.mu.Unlock()
	if c.then != nil {
		c.then()
	}
}

func (c *creationLog) all() []Creation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.l)
}

// creating is a harness that creates analog values, each with set as what
// writes its Description.
func creating(t *testing.T, hooks Hooks, set func() error, opts ...Option) *harness {
	h := newHarness(t, append([]Option{WithHooks(hooks)}, opts...)...)
	h.dev.RegisterFactory(av20.Type, func(instance uint32, _ string) (object.Object, error) {
		o, err := object.NewAnalogValue(object.PointConfig{Instance: instance, Name: bacnet.ObjectIdentifier{Type: av20.Type, Instance: instance}.String()})
		if err != nil {
			return nil, err
		}
		o.SetDeletable(true)
		o.Define(bacnet.PropertyDescription, &object.Property{Writable: true, Value: object.CharString(""),
			Set: func(object.Write) ([]bacnet.PropertyIdentifier, error) { return nil, set() }})
		return o, nil
	})
	return h
}

func accept() error { return nil }

// create has the client create AV-instance with an initial Description.
func (h *harness) create(invokeID uint8, instance uint32) {
	h.t.Helper()
	id := bacnet.ObjectIdentifier{Type: av20.Type, Instance: instance}
	h.confirmedFrom(clientEP, invokeID, apdu.ServiceCreateObject, mustEncode(h.t)(service.EncodeCreateObject(service.CreateObjectRequest{ObjectIdentifier: &id,
		InitialValues: []service.PropertyValue{{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyDescription}, Value: object.CharString("x")}}})))
}

// wantAnswers expects one answer of each type, in order.
func (h *harness) wantAnswers(types ...apdu.PDUType) {
	h.t.Helper()
	got := h.answersTo(clientEP)
	if len(got) != len(types) {
		h.t.Fatalf("%d answers, want %d: %+v", len(got), len(types), got)
	}
	for i, w := range types {
		if got[i].Type != w {
			h.t.Fatalf("answer %d is %#x, want %#x", i, got[i].Type, w)
		}
	}
}

// AfterCreate learns of an object that stays, with who asked for it, and of
// no other: not of one the application adds, nor of a request that failed
// at the factory, at an initial value or in code that panics.
func TestAfterCreateOfCommittedObjects(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var log creationLog
		fail := accept
		h := creating(t, Hooks{AfterCreate: log.hook}, func() error { return fail() })
		if err := h.dev.Add(newAV20(t)); err != nil {
			t.Fatal(err)
		}
		h.create(1, 20) // the identifier is taken
		idle()
		fail = func() error { return object.ErrValueOutOfRange }
		h.create(2, 21)
		idle()
		fail = func() error { panic("boom") }
		h.create(3, 22)
		idle()
		if l := log.all(); len(l) != 0 {
			t.Fatalf("learned of %+v", l)
		}
		fail = accept
		h.create(4, 23)
		idle()
		h.wantAnswers(apdu.TypeError, apdu.TypeError, apdu.TypeAbort, apdu.TypeComplexACK)
		l := log.all()
		if len(l) != 1 || l[0].Object.Instance != 23 || l[0].Requester.Via != clientEP || l[0].RequestID == 0 || l[0].LostBefore != 0 {
			t.Fatalf("learned of %+v", l)
		}
		if _, ok := h.dev.Object(l[0].Object); !ok {
			t.Fatal("no such object")
		}
	})
}

// A hook that does not return holds up no request, password check, fact or
// other hook: each is answered as without it. What does not fit its queue
// is dropped and counted, and the next creation says how many were.
func TestAfterCreateThatBlocks(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		log := creationLog{then: func() { <-gate }}
		var facts decisions
		reinitialized, deleted := 0, 0
		h := creating(t, Hooks{AfterCreate: log.hook,
			Reinitialize: func(context.Context, service.ReinitializedStateOfDevice) error { reinitialized++; return nil },
			BeforeDelete: func(context.Context, bacnet.ObjectIdentifier) error { deleted++; return nil },
		}, accept, WithPassword("pw"), WithObserver(facts.observe))
		const lost = 3
		// One in the hook, a full queue, and lost more.
		const n = 1 + ObservationQueue + lost
		for i := range n {
			start := time.Now()
			h.create(uint8(i), uint32(100+i))
			idle()
			if d := time.Since(start); d != 0 {
				t.Fatalf("creation %d took %v", i, d)
			}
		}
		got := h.answersTo(clientEP)
		if len(got) != n || slices.ContainsFunc(got, func(p apdu.PDU) bool { return p.Type != apdu.TypeComplexACK }) {
			t.Fatalf("%d answers", len(got))
		}
		if d := h.s.CreationsDropped(); d != lost {
			t.Fatalf("%d dropped, want %d", d, lost)
		}
		if h.s.FactsDropped() != 0 || h.s.ObservationsDropped() != 0 {
			t.Fatal("other observations were dropped")
		}

		pw := bacnet.CharacterString{Value: "pw"}
		h.confirmedFrom(clientEP, 1, apdu.ServiceReinitializeDevice, mustEncode(t)(service.EncodeReinitializeDevice(
			service.ReinitializeDeviceRequest{State: service.ReinitializedWarmstart, Password: &pw})))
		h.confirmedFrom(clientEP, 2, apdu.ServiceDeleteObject, mustEncode(t)(service.EncodeDeleteObject(
			service.DeleteObjectRequest{Object: bacnet.ObjectIdentifier{Type: av20.Type, Instance: 100}})))
		idle()
		if got := h.answersTo(clientEP)[n:]; len(got) != 2 || got[0].Type != apdu.TypeSimpleACK || got[1].Type != apdu.TypeSimpleACK || reinitialized != 1 || deleted != 1 {
			t.Fatalf("beside the blocked hook: %+v, hooks %d %d", got, reinitialized, deleted)
		}
		if len(facts.factsOf(FactPassword)) != 1 {
			t.Fatal("no password fact")
		}

		close(gate)
		idle()
		h.create(7, 9000)
		idle()
		l := log.all()
		if len(l) != n-lost+1 {
			t.Fatalf("learned of %d, want %d", len(l), n-lost+1)
		}
		for i, c := range l[:n-lost] {
			if c.Object.Instance != uint32(100+i) || c.LostBefore != 0 {
				t.Fatalf("creation %d: %+v", i, c)
			}
		}
		if last := l[n-lost]; last.Object.Instance != 9000 || last.LostBefore != lost {
			t.Fatalf("after the loss: %+v", last)
		}
	})
}

// A hook that panics or ends its goroutine changes no answer, is reported,
// and is called for the next object.
func TestAfterCreateThatFails(t *testing.T) {
	for name, then := range map[string]func(){"panic": func() { panic("boom") }, "Goexit": runtime.Goexit} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				log := creationLog{then: then}
				h := creating(t, Hooks{AfterCreate: log.hook}, accept)
				h.create(1, 30)
				h.create(2, 31)
				idle()
				h.wantAnswers(apdu.TypeComplexACK, apdu.TypeComplexACK)
				if l := log.all(); len(l) != 2 {
					t.Fatalf("called %d times", len(l))
				}
				if d := h.diagnostics("callback"); len(d) != 2 || d[0].Fields["callback"] != "AfterCreate" || d[0].Fields["object"] == nil {
					t.Fatalf("diagnostics %+v", d)
				}
			})
		})
	}
}

// Close delivers what is queued, and stops waiting for a hook that does not
// return at its bound: what was queued behind it is counted.
func TestAfterCreateAtClose(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		log := creationLog{then: func() { time.Sleep(time.Millisecond) }}
		h := creating(t, Hooks{AfterCreate: log.hook}, accept)
		for i := range uint8(3) {
			h.create(i, 40+uint32(i))
		}
		idle()
		if err := h.s.Close(); err != nil {
			t.Fatal(err)
		}
		if l := log.all(); len(l) != 3 || h.s.CreationsDropped() != 0 {
			t.Fatalf("%d delivered, %d dropped", len(l), h.s.CreationsDropped())
		}
	})
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		log := creationLog{then: func() { <-gate }}
		h := creating(t, Hooks{AfterCreate: log.hook}, accept, WithCloseTimeout(time.Second))
		for i := range uint8(3) {
			h.create(i, 40+uint32(i))
		}
		idle()
		start := time.Now()
		_ = h.s.Close()
		if d := time.Since(start); d != time.Second {
			t.Fatalf("Close took %v", d)
		}
		if h.s.CreationsDropped() != 2 || h.s.Abandoned().Running != 1 {
			t.Fatalf("%d dropped, %+v", h.s.CreationsDropped(), h.s.Abandoned())
		}
		close(gate)
		idle()
	})
}
