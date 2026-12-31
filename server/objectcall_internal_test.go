// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// The code of the application's objects (a property's Get or Set, a method
// of an object of the application's own type) does not hold a request
// worker past the request's deadline, whatever it does (CONC-R02). Up to
// v0.25.0 it ran on the worker, which waited for it without a bound.

// fullObject is an object of the application's own type with every
// optional interface; stop is called with the name of each method.
type fullObject struct {
	*object.Base
	stop func(method string)
}

var full1 = bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 9}

func newFullObject(t *testing.T, stop func(string)) *fullObject {
	t.Helper()
	b := object.NewBase(full1, "FULL")
	b.Define(bacnet.PropertyPresentValue, &object.Property{Required: true, Writable: true, Value: bacnet.RealValue(1), Kinds: []bacnet.ValueKind{bacnet.ValueReal}})
	return &fullObject{Base: b, stop: stop}
}

func (o *fullObject) ReadProperty(ctx context.Context, ref bacnet.PropertyReference) (bacnet.ApplicationValue, error) {
	o.stop("ReadProperty")
	return o.Base.ReadProperty(ctx, ref)
}

func (o *fullObject) WriteProperty(ctx context.Context, w object.Write) error {
	o.stop("WriteProperty")
	return o.Base.WriteProperty(ctx, w)
}

func (o *fullObject) Properties() ([]bacnet.PropertyIdentifier, map[bacnet.PropertyIdentifier]bool) {
	o.stop("Properties")
	return o.Base.Properties()
}
func (o *fullObject) Name() string    { o.stop("Name"); return o.Base.Name() }
func (o *fullObject) Deletable() bool { o.stop("Deletable"); return true }

func (o *fullObject) SetNotifier(n object.Notifier) {
	if n == nil {
		o.stop("SetNotifier")
	}
	o.Base.SetNotifier(n)
}

func (o *fullObject) ReadRange(context.Context, bacnet.PropertyReference, object.RangeQuery) (object.RangeResult, error) {
	o.stop("ReadRange")
	return object.RangeResult{Items: []bacnet.ApplicationValue{bacnet.RealValue(1)}, Position: 1, Total: 1}, nil
}

func (o *fullObject) AddListElements(context.Context, bacnet.PropertyReference, []bacnet.Element) error {
	o.stop("AddListElements")
	return nil
}

func (o *fullObject) RemoveListElements(context.Context, bacnet.PropertyReference, []bacnet.Element) error {
	o.stop("RemoveListElements")
	return nil
}

func (o *fullObject) StreamAccess() bool { o.stop("StreamAccess"); return true }
func (o *fullObject) ReadStream(int32, uint32) ([]byte, bool, error) {
	o.stop("ReadStream")
	return []byte{1}, true, nil
}
func (o *fullObject) WriteStream(int32, []byte) (int32, error) { o.stop("WriteStream"); return 0, nil }
func (o *fullObject) ReadRecords(int32, uint32) ([][]byte, bool, error) {
	return nil, true, nil
}
func (o *fullObject) WriteRecords(int32, [][]byte) (int32, error) { return 0, nil }
func (o *fullObject) EvaluateEvents(time.Time, func(uint32, int) bool) []object.EventTransition {
	return nil
}

func (o *fullObject) EventInfo() (object.EventInfo, bool) {
	o.stop("EventInfo")
	return object.EventInfo{Object: full1, EventState: object.EventStateOffnormal}, true
}

func (o *fullObject) AcknowledgeAlarm(uint32, service.TimeStamp) (object.EventTransition, error) {
	o.stop("AcknowledgeAlarm")
	return object.EventTransition{Object: full1}, nil
}

// errorBody reports whether p is an Error with class and code.
func errorBody(t *testing.T, p apdu.PDU, class, code uint16) bool {
	t.Helper()
	want, err := bacnet.EncodeBACnetError(nil, class, code)
	if err != nil {
		t.Fatal(err)
	}
	return p.Type == apdu.TypeError && bytes.Contains(p.Error.Payload, want)
}

// blockedObjectServes blocks the application's code of a request from more
// sources than there are workers and checks, in order: every one is
// answered with device/operational-problem once its deadline has passed; a
// request about another object is served; a second request of the same
// source is answered with device/busy at once, without calling the object;
// and once the code returned the object is served again. ok says how a
// request that is served is answered.
func blockedObjectServes(t *testing.T, h *harness, block *atomic.Bool, gate chan struct{}, svc uint8, payload []byte, ok apdu.PDUType) {
	t.Helper()
	const sources = 6
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	block.Store(true)
	for i := range sources {
		// One after the other: each is taken by a worker at once.
		h.confirmedFrom(sourceEP(i+1, 47808), 1, svc, payload)
		time.Sleep(time.Second)
	}
	idle()
	for i := range sources {
		got := h.answersTo(sourceEP(i+1, 47808))
		if len(got) != 1 || !errorBody(t, got[0], bacnet.ErrorClassDevice, bacnet.ErrorCodeOperationalProblem) {
			t.Fatalf("source %d: answers %+v, want device/operational-problem", i+1, got)
		}
	}
	other := sourceEP(77, 47808)
	h.confirmedFrom(other, 1, apdu.ServiceReadProperty, readPV(t))
	idle()
	if got := h.answersTo(other); len(got) != 1 || got[0].Type != apdu.TypeComplexACK {
		t.Fatalf("a request about another object while the code blocks: %+v", got)
	}
	if n := h.s.ObjectCallsOverrun(); n != sources || h.s.Abandoned().Running != sources {
		t.Fatalf("overrun %d, abandoned %+v, want %d running", n, h.s.Abandoned(), sources)
	}
	skipped := h.s.ObjectCallsSkipped()
	h.confirmedFrom(sourceEP(1, 47808), 2, svc, payload)
	idle() // at once: no time passes
	got := h.answersTo(sourceEP(1, 47808))
	if len(got) != 2 || !errorBody(t, got[1], bacnet.ErrorClassDevice, bacnet.ErrorCodeBusy) || h.s.ObjectCallsSkipped() == skipped {
		t.Fatalf("second request while the first is not back: %+v, skipped %d", got, h.s.ObjectCallsSkipped())
	}
	block.Store(false)
	release()
	idle()
	if a := h.s.Abandoned(); a.Running != 0 {
		t.Fatalf("abandoned %+v once the code returned", a)
	}
	h.confirmedFrom(sourceEP(1, 47808), 3, svc, payload)
	idle()
	if got := h.answersTo(sourceEP(1, 47808)); len(got) != 3 || got[2].Type != ok {
		t.Fatalf("after the code returned: %+v, want %v", got, ok)
	}
}

func TestBlockedObjectLeavesOtherPeersServed(t *testing.T) {
	stream := service.FileAccessStream
	const simple, complex = apdu.TypeSimpleACK, apdu.TypeComplexACK
	for _, tc := range []struct {
		method  string
		svc     uint8
		payload func(t *testing.T) []byte
		ok      apdu.PDUType
	}{
		{"ReadProperty", apdu.ServiceReadProperty, func(t *testing.T) []byte { return readOf(t, full1) }, complex},
		{"WriteProperty", apdu.ServiceWriteProperty, func(t *testing.T) []byte { return writeOf(t, full1, 2) }, simple},
		{"ReadRange", apdu.ServiceReadRange, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeReadRange(service.ReadRangeRequest{Object: full1, Property: pvRef}))
		}, complex},
		{"AddListElements", apdu.ServiceAddListElement, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeListElementRequest(service.ListElementRequest{Object: full1, Property: pvRef, Elements: []bacnet.Element{{Value: bacnet.RealValue(1)}}}))
		}, simple},
		{"RemoveListElements", apdu.ServiceRemoveListElement, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeListElementRequest(service.ListElementRequest{Object: full1, Property: pvRef, Elements: []bacnet.Element{{Value: bacnet.RealValue(1)}}}))
		}, simple},
		{"StreamAccess", apdu.ServiceAtomicReadFile, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeAtomicReadFile(service.AtomicReadFileRequest{File: full1, Access: stream, Count: 1}))
		}, complex},
		{"ReadStream", apdu.ServiceAtomicReadFile, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeAtomicReadFile(service.AtomicReadFileRequest{File: full1, Access: stream, Count: 1}))
		}, complex},
		{"WriteStream", apdu.ServiceAtomicWriteFile, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeAtomicWriteFile(service.AtomicWriteFileRequest{File: full1, Access: stream, Data: []byte{1}}))
		}, complex},
		{"EventInfo", apdu.ServiceGetAlarmSummary, func(*testing.T) []byte { return nil }, complex},
		{"EventInfo", apdu.ServiceGetEventInformation, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeGetEventInformation(service.GetEventInformationRequest{}))
		}, complex},
		{"EventInfo", apdu.ServiceGetEnrollmentSummary, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeGetEnrollmentSummary(service.GetEnrollmentSummaryRequest{}))
		}, complex},
		{"AcknowledgeAlarm", apdu.ServiceAcknowledgeAlarm, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeAcknowledgeAlarm(service.AcknowledgeAlarmRequest{
				EventObject: full1, EventStateAcked: object.EventStateOffnormal, TimeStamp: object.TimeStampOf(time.Now()),
				AcknowledgmentSource: bacnet.CharacterString{Value: "op"}, TimeOfAcknowledgment: object.TimeStampOf(time.Now()),
			}))
		}, simple},
		{"Deletable", apdu.ServiceDeleteObject, func(t *testing.T) []byte {
			return mustEncode(t)(service.EncodeDeleteObject(service.DeleteObjectRequest{Object: full1}))
		}, simple},
	} {
		t.Run(fmt.Sprintf("%s service %d", tc.method, tc.svc), func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				gate := make(chan struct{})
				var block atomic.Bool
				h := newHarness(t)
				if err := h.dev.Add(newFullObject(t, func(m string) {
					if m == tc.method && block.Load() {
						<-gate
					}
				})); err != nil {
					t.Fatal(err)
				}
				blockedObjectServes(t, h, &block, gate, tc.svc, tc.payload(t), tc.ok)
			})
		})
	}
}

// The same for the functions of a property the application defined, on an
// object of the library's own type.
func TestBlockedPropertyFunctionLeavesOtherPeersServed(t *testing.T) {
	bv := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeBinaryValue, Instance: 5}
	desc := bacnet.PropertyReference{Identifier: bacnet.PropertyDescription}
	for _, tc := range []struct {
		name string
		prop func(block func()) *object.Property
		set  bool
	}{
		{"Get", func(block func()) *object.Property {
			return &object.Property{Get: func() bacnet.ApplicationValue { block(); return object.CharString("x") }}
		}, false},
		{"GetContext", func(block func()) *object.Property {
			return &object.Property{GetContext: func(context.Context) bacnet.ApplicationValue { block(); return object.CharString("x") }}
		}, false},
		{"Set", func(block func()) *object.Property {
			return &object.Property{Writable: true, Set: func(object.Write) ([]bacnet.PropertyIdentifier, error) { block(); return nil, nil }}
		}, true},
		{"SetContext", func(block func()) *object.Property {
			return &object.Property{Writable: true, SetContext: func(context.Context, object.Write) ([]bacnet.PropertyIdentifier, error) {
				block()
				return nil, nil
			}}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				gate := make(chan struct{})
				var block atomic.Bool
				h := newHarness(t)
				p, err := object.NewBinaryValue(object.PointConfig{Instance: 5, Name: "BV-5"})
				if err != nil {
					t.Fatal(err)
				}
				p.Define(bacnet.PropertyDescription, tc.prop(func() {
					if block.Load() {
						<-gate
					}
				}))
				if err := h.dev.Add(p); err != nil {
					t.Fatal(err)
				}
				if !tc.set {
					blockedObjectServes(t, h, &block, gate, apdu.ServiceReadProperty,
						mustEncode(t)(service.EncodeReadProperty(service.ReadPropertyRequest{Object: bv, Property: desc})), apdu.TypeComplexACK)
					return
				}
				// One Set of an object runs at a time: the first source's
				// write runs, and the others meet it (object.ErrBusy).
				payload := mustEncode(t)(service.EncodeWriteProperty(service.WritePropertyRequest{Object: bv, Property: desc, Value: object.CharString("y")}))
				block.Store(true)
				for i := range 6 {
					h.confirmedFrom(sourceEP(i+1, 47808), 1, apdu.ServiceWriteProperty, payload)
				}
				time.Sleep(3 * time.Second)
				idle()
				overrun, busy := 0, 0
				for i := range 6 {
					for _, a := range h.answersTo(sourceEP(i+1, 47808)) {
						switch {
						case errorBody(t, a, bacnet.ErrorClassDevice, bacnet.ErrorCodeOperationalProblem):
							overrun++
						case errorBody(t, a, bacnet.ErrorClassDevice, bacnet.ErrorCodeBusy):
							busy++
						}
					}
				}
				if overrun != 1 || busy != 5 {
					t.Fatalf("%d writes not returned in time, %d busy, want 1 and 5", overrun, busy)
				}
				h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
				h.expectTypeTo(clientEP, apdu.TypeComplexACK)
				close(gate)
			})
		})
	}
}

// expectTypeTo checks the last answer to to.
func (h *harness) expectTypeTo(to bip.Endpoint, want apdu.PDUType) {
	h.t.Helper()
	idle()
	if got := h.answersTo(to); len(got) == 0 || got[len(got)-1].Type != want {
		h.t.Fatalf("answers %+v, want %v last", got, want)
	}
}

// A ReadPropertyMultiple with a property that does not return, and one with
// the ALL selector of an object that does not list its properties, end with
// their errors in place.
func TestReadPropertyMultipleWithBlockedObject(t *testing.T) {
	for _, method := range []string{"Properties", "ReadProperty"} {
		t.Run(method, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				gate := make(chan struct{})
				defer close(gate)
				h := newHarness(t)
				if err := h.dev.Add(newFullObject(t, func(m string) {
					if m == method {
						<-gate
					}
				})); err != nil {
					t.Fatal(err)
				}
				h.confirmed(1, apdu.ServiceReadPropertyMultiple, mustEncode(t)(service.EncodeReadPropertyMultiple([]service.ReadAccessSpecification{
					{Object: av1, Properties: []bacnet.PropertyReference{pvRef}},
					{Object: full1, Properties: []bacnet.PropertyReference{{Identifier: bacnet.PropertyAll}}},
				})))
				time.Sleep(3 * time.Second)
				idle()
				got := h.answersTo(clientEP)
				if len(got) != 1 || got[0].Type != apdu.TypeComplexACK {
					t.Fatalf("answers %+v", got)
				}
				res, err := service.DecodeReadPropertyMultipleACK(got[0].ComplexACK.Payload, bacnet.DefaultDecodeLimits())
				if err != nil {
					t.Fatal(err)
				}
				if res[0].Properties[0].Err != nil || res[0].Properties[0].Value.Real != 1 {
					t.Fatalf("the other object %+v", res[0])
				}
				for _, p := range res[1].Properties {
					if !isBACnetError(p.Err, bacnet.ErrorClassDevice, bacnet.ErrorCodeOperationalProblem) {
						t.Fatalf("%v: %+v, want device/operational-problem", p.Property, p.Err)
					}
				}
			})
		})
	}
}

// A factory that returns after the request's deadline creates nothing: its
// object is not added to the Device.
func TestLateFactoryAddsNothing(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t)
		h.dev.RegisterFactory(bacnet.ObjectTypeAnalogOutput, func(instance uint32, name string) (object.Object, error) {
			<-gate
			return object.NewBase(bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogOutput, Instance: instance}, name), nil
		})
		ao := bacnet.ObjectTypeAnalogOutput
		h.confirmed(1, apdu.ServiceCreateObject, mustEncode(t)(service.EncodeCreateObject(service.CreateObjectRequest{ObjectType: &ao})))
		time.Sleep(3 * time.Second)
		idle()
		if got := h.answersTo(clientEP); len(got) != 1 || !errorBody(t, got[0], bacnet.ErrorClassDevice, bacnet.ErrorCodeOperationalProblem) {
			t.Fatalf("answers %+v", got)
		}
		n := len(h.dev.ObjectIdentifiers())
		close(gate)
		idle()
		if got := h.dev.ObjectIdentifiers(); len(got) != n {
			t.Fatalf("objects %v: the late one was added", got)
		}
	})
}

// DeleteObject of an object whose SetNotifier does not return: the object is
// gone from the Device, so the request is acknowledged.
func TestDeleteObjectWithBlockedNotifierRemoval(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		h := newHarness(t)
		if err := h.dev.Add(newFullObject(t, func(m string) {
			if m == "SetNotifier" {
				<-gate
			}
		})); err != nil {
			t.Fatal(err)
		}
		h.confirmed(1, apdu.ServiceDeleteObject, mustEncode(t)(service.EncodeDeleteObject(service.DeleteObjectRequest{Object: full1})))
		time.Sleep(3 * time.Second)
		h.expectTypeTo(clientEP, apdu.TypeSimpleACK)
		if _, ok := h.dev.Object(full1); ok {
			t.Fatal("the object is still served")
		}
	})
}

// Who-Has about an object that does not give its name is not answered, and
// the workers go on.
func TestWhoHasWithBlockedName(t *testing.T) {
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
		block.Store(true)
		for range 8 {
			h.unconfirmed(apdu.ServiceWhoHas, mustEncode(t)(service.EncodeWhoHas(service.WhoHas{Object: &full1})))
			h.unconfirmed(apdu.ServiceWhoHas, mustEncode(t)(service.EncodeWhoHas(service.WhoHas{Name: &bacnet.CharacterString{Value: "FULL"}})))
		}
		time.Sleep(3 * time.Second)
		idle()
		if n := len(h.tr.Outbox()); n != 0 {
			t.Fatalf("%d packets sent", n)
		}
		h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
		h.expectTypeTo(clientEP, apdu.TypeComplexACK)
	})
}

// A COV subscription to several objects goes on with the others while one
// of them does not return.
func TestCOVGoesOnBesideABlockedObject(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		var block atomic.Bool
		h := newHarness(t)
		if err := h.dev.Add(newFullObject(t, func(m string) {
			if m == "ReadProperty" && block.Load() {
				<-gate
			}
		})); err != nil {
			t.Fatal(err)
		}
		lifetime := uint32(600)
		h.confirmed(1, apdu.ServiceSubscribeCOVPropertyMultiple, mustEncode(t)(service.EncodeSubscribeCOVPropertyMultiple(service.SubscribeCOVPropertyMultipleRequest{
			SubscriberProcessIdentifier: 1, LifetimeRemaining: &lifetime,
			Subscriptions: []service.COVMultipleSubscription{
				{Object: full1, Properties: []service.COVPropertyReference{{Property: pvRef}}},
				{Object: av1, Properties: []service.COVPropertyReference{{Property: pvRef}}},
			},
		})))
		idle()
		before := len(h.answersTo(clientEP))
		block.Store(true)
		for i := range 3 {
			if err := h.av.SetPresentValue(bacnet.RealValue(float32(10 + i))); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			idle()
			if n := len(h.answersTo(clientEP)); n != before+i+1 {
				t.Fatalf("%d notifications after %d changes of the other object", n-before, i+1)
			}
		}
	})
}

// objectCalls holds one object of one source once, a source and an object
// at objectCallShare, and the whole at objectCallLimit.
func TestObjectCallLimits(t *testing.T) {
	id := func(i int) bacnet.ObjectIdentifier {
		return bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: uint32(i)}
	}
	src := func(i int) objectCallKey { return objectCallKey{src: sourceOf(sourceEP(i, 1).Addr)} }
	key := func(s, o int) objectCallKey { k := src(s); k.id = id(o); return k }
	var c objectCalls
	c.hold(key(1, 1), 1)
	if c.admit(key(1, 1)) || !c.admit(key(1, 2)) || !c.admit(key(2, 1)) {
		t.Fatal("one object held for one source")
	}
	for o := 2; o <= objectCallShare; o++ {
		c.hold(key(1, o), 1)
	}
	if c.admit(key(1, 500)) || !c.admit(key(2, 500)) {
		t.Fatal("a source beyond its share, or another refused")
	}
	for s := 2; s <= objectCallShare; s++ {
		c.hold(key(s, 1), 1)
	}
	if c.admit(key(200, 1)) || !c.admit(key(200, 500)) {
		t.Fatal("an object beyond its share, or another refused")
	}
	own := objectCallKey{id: id(900)}
	for o := 0; c.n < objectCallLimit; o++ {
		if o < objectCallOwn {
			if !c.admit(objectCallKey{id: id(1000 + o)}) {
				t.Fatalf("the server's own call %d refused", o)
			}
			c.hold(objectCallKey{id: id(1000 + o)}, 1)
			continue
		}
		if c.admit(own) {
			t.Fatal("the server's own calls beyond their share")
		}
		c.hold(key(100+o%100, 2000+o), 1)
	}
	if c.admit(key(99, 5000)) {
		t.Fatal("a call beyond the limit")
	}
	for k, n := range c.by {
		for range n {
			c.hold(k, -1)
		}
	}
	if c.n != 0 || len(c.by)+len(c.src)+len(c.obj) != 0 {
		t.Fatalf("not given back: %d %v %v %v", c.n, c.by, c.src, c.obj)
	}
}

// AddListElement and RemoveListElement for a property of the application's
// end with the request: its GetContext gets the request's context, and an
// object whose function gives up then is served to the same source again.
func TestListChangeEndsWithTheRequest(t *testing.T) {
	for _, svc := range []uint8{apdu.ServiceAddListElement, apdu.ServiceRemoveListElement} {
		t.Run(fmt.Sprint(svc), func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				gate := make(chan struct{})
				defer close(gate)
				h := newHarness(t)
				c, err := object.NewCalendar(object.CalendarConfig{Instance: 3, Name: "CAL-3"})
				if err != nil {
					t.Fatal(err)
				}
				var asked atomic.Bool
				c.Define(bacnet.PropertyDescription, &object.Property{GetContext: func(ctx context.Context) bacnet.ApplicationValue {
					_, ok := RequesterOf(ctx)
					asked.Store(ok)
					select {
					case <-ctx.Done():
					case <-gate:
					}
					return object.CharString("d")
				}})
				if err := h.dev.Add(c); err != nil {
					t.Fatal(err)
				}
				el := mustEncode(t)(service.EncodeListElementRequest(service.ListElementRequest{Object: c.Identifier(),
					Property: bacnet.PropertyReference{Identifier: bacnet.PropertyDescription}, Elements: []bacnet.Element{{Value: bacnet.UnsignedValue(1)}}}))
				h.confirmed(1, svc, el)
				time.Sleep(350 * time.Millisecond) // past the 200 ms deadline and overrunGrace
				idle()
				h.expectType(apdu.TypeError)
				h.confirmed(2, apdu.ServiceReadProperty, mustEncode(t)(service.EncodeReadProperty(service.ReadPropertyRequest{
					Object: c.Identifier(), Property: bacnet.PropertyReference{Identifier: bacnet.PropertyDateList}})))
				if got := h.next(); got.pdu.Type != apdu.TypeComplexACK {
					t.Fatalf("Date_List read by the same source: %+v", got.pdu)
				}
				if n := h.s.ObjectCallsOverrun(); n != 0 || !asked.Load() {
					t.Fatalf("%d calls overran; the function saw the requester: %v", n, asked.Load())
				}
			})
		})
	}
}
