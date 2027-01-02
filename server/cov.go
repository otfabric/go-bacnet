// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/link"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// covEngine holds COV subscriptions (clauses 13.1, 13.14–13.17) and sends
// their notifications. A subscription is identified by subscriber address,
// process identifier and monitored object (and property); subscribing again
// replaces it, and a cancellation without a match succeeds (clause 13.14,
// as bacnet-stack implements it). After every successful subscription an
// initial notification is sent.
//
// The subscriptions are bounded in number (WithCOVLimits) and in the
// monitored references they hold together (WithCOVReferenceLimit), which
// also bounds the work of every change and of Active_COV_Subscriptions.
type covEngine struct {
	s    *Server
	mu   sync.Mutex
	subs map[string]*covSub
	refs int // monitored references of all subscriptions
}

type subKind int

const (
	subObject subKind = iota
	subProperty
	subMultiple
)

type covRef struct {
	prop        bacnet.PropertyReference
	increment   *float32
	timestamped bool
	last        bacnet.ApplicationValue
	haveLast    bool
	changedAt   bacnet.Time
}

type covTarget struct {
	obj  bacnet.ObjectIdentifier
	o    object.Object // the object the request was checked against
	refs []*covRef
}

type covSub struct {
	kind      subKind
	key       string
	to        bip.Endpoint
	dest      bacnet.Address
	recipient peer
	pid       uint32
	confirmed bool
	lifetime  uint32
	expires   time.Time // zero: indefinite
	targets   []*covTarget

	// ctx bounds the notifications of this subscription; stop cancels it
	// when the subscription is replaced, cancelled, expires or the server
	// closes, so that a confirmed notification waiting for an answer gives
	// its invoke ID back.
	ctx  context.Context
	stop context.CancelFunc

	mu      sync.Mutex
	dirty   bool
	initial bool
	running bool
	closed  bool
	// An evaluation that an object did not answer in time is made again:
	// waiting says that it waits for an overrun call to return, retryDelay
	// how long after that it is made, and retryAt when (zero: not due).
	waiting    bool
	retryDelay time.Duration
	retryAt    time.Time
	// misses counts the evaluations in a row in which an object overran.
	// Only run uses it.
	misses int
}

func newCOVEngine(s *Server) *covEngine {
	return &covEngine{s: s, subs: make(map[string]*covSub)}
}

// end marks sub closed and cancels its in-flight notification. The
// caller holds e.mu or owns sub.
func (sub *covSub) end() {
	sub.mu.Lock()
	sub.closed = true
	sub.mu.Unlock()
	if sub.stop != nil {
		sub.stop()
	}
}

// refCount is the number of monitored references of sub. The caller
// holds sub.mu or owns sub.
func (sub *covSub) refCount() int {
	n := 0
	for _, t := range sub.targets {
		n += len(t.refs)
	}
	return n
}

func (e *covEngine) close() {
	e.mu.Lock()
	for _, sub := range e.subs {
		sub.end()
	}
	e.subs = make(map[string]*covSub)
	e.refs = 0
	e.mu.Unlock()
}

func subKey(kind subKind, p peer, pid uint32, obj bacnet.ObjectIdentifier, prop *bacnet.PropertyReference) string {
	k := fmt.Sprintf("%d|%s|%s|%d|%v", kind, p.origin, p.source, pid, obj)
	if prop != nil {
		k += fmt.Sprintf("|%d", prop.Identifier)
		if prop.ArrayIndex != nil {
			k += fmt.Sprintf("[%d]", *prop.ArrayIndex)
		}
	}
	return k
}

var (
	errCOVNotSupported = object.Err(bacnet.ErrorClassObject, bacnet.ErrorCodeOptionalFunctionalityNotSupported)
	errCOVNoSpace      = object.Err(bacnet.ErrorClassResources, bacnet.ErrorCodeNoSpaceToAddListElement)
	errCOVLifetime     = object.Err(bacnet.ErrorClassServices, bacnet.ErrorCodeParameterOutOfRange)
)

// upsert adds or replaces a subscription. It returns the subscription to
// notify initially.
func (e *covEngine) upsert(sub *covSub) (*covSub, error) {
	s := e.s
	if s.cfg.maxLifetime > 0 && (sub.lifetime == 0 || time.Duration(sub.lifetime)*time.Second > s.cfg.maxLifetime) {
		return nil, errCOVLifetime
	}
	if sub.lifetime > 0 {
		sub.expires = s.clock.Now().Add(time.Duration(sub.lifetime) * time.Second)
	}
	refs := sub.refCount()
	e.mu.Lock()
	defer e.mu.Unlock()
	// An object that left the Device since the request was checked has no
	// subscription: objectRemoved, which waits for e.mu, may have run.
	for _, t := range sub.targets {
		if o, ok := s.dev.Object(t.obj); !ok || !sameObject(o, t.o) {
			return nil, sub.unknownObject(t)
		}
	}
	old, replacing := e.subs[sub.key]
	held := 0
	if replacing {
		old.mu.Lock()
		held = old.refCount()
		old.mu.Unlock()
	} else if len(e.subs) >= s.cfg.maxCOV {
		return nil, errCOVNoSpace
	}
	if e.refs-held+refs > s.cfg.maxCOVRefs {
		return nil, errCOVNoSpace
	}
	if replacing {
		old.end()
	}
	e.refs += refs - held
	sub.ctx, sub.stop = context.WithCancel(s.ctx)
	e.subs[sub.key] = sub
	return sub, nil
}

// unknownObject is the error for the subscription sub, whose target t is
// not in the Device any more.
func (sub *covSub) unknownObject(t *covTarget) error {
	if sub.kind != subMultiple {
		return object.ErrUnknownObject
	}
	err := &covMultipleError{err: object.AsError(object.ErrUnknownObject), obj: t.obj}
	if len(t.refs) > 0 {
		err.prop = t.refs[0].prop
	}
	return err
}

// sameObject reports whether a and b are the same object; nil is none. Two
// values of one type that cannot be compared are taken to be the same.
func sameObject(a, b object.Object) bool {
	if a == nil || b == nil || reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	if !reflect.ValueOf(a).Comparable() || !reflect.ValueOf(b).Comparable() {
		return true
	}
	return a == b
}

func (e *covEngine) cancel(key string) {
	e.mu.Lock()
	if sub, ok := e.subs[key]; ok {
		sub.end()
		e.dropLocked(key, sub)
	}
	e.mu.Unlock()
}

// CancelSubscriptions ends every COV subscription whose subscriber match
// reports true for, as a cancellation from the subscriber would, and
// returns how many it ended: the way the application takes back the grant
// it gave a SubscribeCOV, SubscribeCOVProperty or
// SubscribeCOVPropertyMultiple. match runs on the caller's goroutine with
// no lock of the server held. The subscriber may subscribe again.
func (s *Server) CancelSubscriptions(match func(Requester) bool) int {
	e := s.cov
	e.mu.Lock()
	subs := make(map[string]Requester, len(e.subs))
	for k, sub := range e.subs {
		subs[k] = sub.recipient.requester()
	}
	e.mu.Unlock()
	n := 0
	for k, r := range subs {
		if !match(r) {
			continue
		}
		e.mu.Lock()
		if sub, ok := e.subs[k]; ok {
			sub.end()
			e.dropLocked(k, sub)
			n++
		}
		e.mu.Unlock()
	}
	return n
}

func (e *covEngine) expire(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, sub := range e.subs {
		if !sub.expires.IsZero() && !now.Before(sub.expires) {
			sub.end()
			e.dropLocked(k, sub)
		}
	}
}

// objectRemoved drops o, which left the Device, from the subscriptions; one
// that has no object left ends. A later object with its identifier id keeps
// the subscriptions it has.
func (e *covEngine) objectRemoved(id bacnet.ObjectIdentifier, o object.Object) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, sub := range e.subs {
		sub.mu.Lock()
		kept := sub.targets[:0:0]
		for _, t := range sub.targets {
			if t.obj != id || !sameObject(t.o, o) {
				kept = append(kept, t)
			} else {
				e.refs -= len(t.refs)
			}
		}
		sub.targets = kept
		empty := len(kept) == 0
		if empty {
			sub.closed = true
			delete(e.subs, k)
		}
		sub.mu.Unlock()
		if empty && sub.stop != nil {
			sub.stop()
		}
	}
}

// dropLocked removes sub and its references. The caller holds e.mu.
func (e *covEngine) dropLocked(key string, sub *covSub) {
	sub.mu.Lock()
	e.refs -= sub.refCount()
	sub.mu.Unlock()
	delete(e.subs, key)
}

func (e *covEngine) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.subs)
}

// changed is the Device observer: it marks subscriptions on the changed
// object and starts their senders. It never blocks.
func (e *covEngine) changed(c object.Change) {
	e.mu.Lock()
	var hit []*covSub
	for _, sub := range e.subs {
		for _, t := range sub.targets {
			if t.obj == c.Object {
				hit = append(hit, sub)
				break
			}
		}
	}
	e.mu.Unlock()
	for _, sub := range hit {
		e.kick(sub, false)
	}
}

// covRetryMax is the longest an evaluation that an object keeps failing to
// answer in time waits before it is made again.
const covRetryMax = time.Minute

// await has sub evaluated again, because an object did not answer: a change
// it may have made was not seen, and nothing else would mark sub for it.
// overrun says that a call was made and took too long, else it was not
// made. gen is objectCalls.releases before the evaluation, and pending
// whether the call that was in the way is still to return.
//
// The first time that is as soon as an overrun call returned. While the
// object goes on overrunning, the next evaluation waits a second, then twice
// as long each time, up to covRetryMax: an object that is always too slow is
// not called without pause.
func (e *covEngine) await(sub *covSub, gen uint64, overrun, pending bool) {
	var delay time.Duration
	if overrun {
		if sub.misses++; sub.misses > 1 {
			delay = min(time.Second<<min(sub.misses-2, 6), covRetryMax)
		}
	}
	sub.mu.Lock()
	sub.waiting, sub.retryDelay = true, delay
	sub.mu.Unlock()
	// A call that returned before waiting was set found nothing to do.
	if !pending || e.s.objCalls.releases.Load() != gen {
		e.resume(sub)
	}
}

// resume ends the wait of sub for an overrun call: it is evaluated now, or
// at the first tick after its delay.
func (e *covEngine) resume(sub *covSub) {
	sub.mu.Lock()
	waiting, delay := sub.waiting, sub.retryDelay
	sub.waiting = false
	if waiting && delay > 0 {
		sub.retryAt = e.s.clock.Now().Add(delay)
	}
	sub.mu.Unlock()
	if waiting && delay == 0 {
		e.kick(sub, false)
	}
}

// released has the subscriptions that wait for an overrun call evaluated
// again: one has returned. It never blocks.
func (e *covEngine) released() {
	for _, sub := range e.which(func(sub *covSub) bool { return sub.waiting }) {
		e.resume(sub)
	}
}

// retry has the subscriptions evaluated whose delay has passed.
func (e *covEngine) retry(now time.Time) {
	for _, sub := range e.which(func(sub *covSub) bool { return !sub.retryAt.IsZero() && !now.Before(sub.retryAt) }) {
		e.kick(sub, false)
	}
}

// which returns the subscriptions match reports true for; it is called
// with their lock held.
func (e *covEngine) which(match func(*covSub) bool) []*covSub {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []*covSub
	for _, sub := range e.subs {
		sub.mu.Lock()
		if match(sub) {
			out = append(out, sub)
		}
		sub.mu.Unlock()
	}
	return out
}

// kick schedules an evaluation of sub; initial forces a notification.
func (e *covEngine) kick(sub *covSub, initial bool) {
	sub.mu.Lock()
	if sub.closed {
		sub.mu.Unlock()
		return
	}
	sub.dirty = true
	sub.initial = sub.initial || initial
	if sub.running {
		sub.mu.Unlock()
		return
	}
	sub.running = true
	sub.mu.Unlock()
	e.s.req.async(func() { e.run(sub) })
}

// run evaluates and sends until nothing is pending: notifications of one
// subscription go out in order, and changes made meanwhile coalesce.
func (e *covEngine) run(sub *covSub) {
	for {
		sub.mu.Lock()
		if !sub.dirty || sub.closed {
			sub.running = false
			sub.mu.Unlock()
			return
		}
		sub.dirty = false
		sub.waiting, sub.retryAt = false, time.Time{} // this is it
		initial := sub.initial
		sub.initial = false
		sub.mu.Unlock()
		// evaluate reads the monitored objects, which may be the
		// application's: one that does not return normally costs this
		// notification, and the subscription goes on with the next change.
		e.s.guard("COV notification", map[string]any{"to": sub.to.String()}, func() { e.evaluate(sub, initial) })
	}
}

// covIncrement is what an object's COVIncrement returned.
type covIncrement struct {
	inc    float32
	analog bool
}

func (e *covEngine) evaluate(sub *covSub, initial bool) {
	s := e.s
	ctx := sub.ctx
	if ctx == nil {
		ctx = s.ctx
	}
	now := s.clock.Now()
	type objValues struct {
		obj    bacnet.ObjectIdentifier
		values []service.PropertyValue
		refs   []*covRef
	}
	var send []objValues
	trigger := initial
	// An object that did not answer is left out, and what was read of it
	// not used: sub is evaluated again for it (await).
	gen := s.objCalls.releases.Load()
	missed, overrun, pending := false, false, false
	miss := func(u *objectUnanswered) {
		missed = true
		overrun = overrun || u.called
		pending = pending || u.pending
	}
	sub.mu.Lock()
	targets := sub.targets // replaced, never changed in place
	sub.mu.Unlock()
	for _, t := range targets {
		o, ok := s.dev.Object(t.obj)
		if !ok || !sameObject(o, t.o) {
			continue // it left the Device
		}
		ov := objValues{obj: t.obj}
		inc, analog := float32(0), false
		if r, ok := o.(object.COVReporter); ok {
			if runsApplicationCode(o) {
				got, err := callObject(ctx, s, true, t.obj, func(context.Context) (covIncrement, error) {
					inc, analog := r.COVIncrement()
					return covIncrement{inc, analog}, nil
				})
				if err != nil {
					if u := unanswered(err); u != nil {
						miss(u)
					}
					continue // the subscription's others go on
				}
				inc, analog = got.inc, got.analog
			} else {
				inc, analog = r.COVIncrement()
			}
		}
		changed, answered := false, true
		for _, ref := range t.refs {
			if ctx.Err() != nil {
				return // the object may be the application's: not called after Close began
			}
			v, err := s.readObject(ctx, t.obj, o, ref.prop)
			if u := unanswered(err); u != nil {
				miss(u)
				answered = false
				break
			}
			if err != nil {
				continue
			}
			if !ref.haveLast || significant(ref, v, inc, analog) {
				changed = true
				ref.changedAt = timeOfDay(now)
			}
			ov.values = append(ov.values, service.PropertyValue{Property: ref.prop, Value: v})
			ov.refs = append(ov.refs, ref)
		}
		if answered {
			trigger = trigger || changed
			send = append(send, ov)
		}
	}
	if missed {
		if ctx.Err() != nil {
			return // Close ended the call
		}
		e.await(sub, gen, overrun, pending)
		if len(send) == 0 {
			return
		}
	} else {
		sub.misses = 0
	}
	if !trigger || !s.dcc.mayInitiate(now) {
		return
	}
	for _, ov := range send {
		for i, ref := range ov.refs {
			ref.last, ref.haveLast = ov.values[i].Value, true
		}
	}
	remaining := uint32(0)
	if !sub.expires.IsZero() {
		if d := sub.expires.Sub(now); d > 0 {
			remaining = uint32(math.Ceil(d.Seconds()))
		}
	}
	var payload []byte
	var err error
	var confirmedSvc, unconfirmedSvc uint8
	if sub.kind == subMultiple {
		note := service.COVNotificationMultiple{
			SubscriberProcessIdentifier: sub.pid, InitiatingDevice: s.dev.Identifier(), TimeRemaining: remaining,
			Timestamp: &service.DateTime{Date: dateOfDay(now), Time: timeOfDay(now)},
		}
		for _, ov := range send {
			obj := service.COVNotificationMultipleObject{Object: ov.obj}
			for i, v := range ov.values {
				mv := service.COVNotificationMultipleValue{Property: v.Property, Value: v.Value}
				if ov.refs[i].timestamped {
					t := ov.refs[i].changedAt
					mv.TimeOfChange = &t
				}
				obj.Values = append(obj.Values, mv)
			}
			note.Objects = append(note.Objects, obj)
		}
		payload, err = service.EncodeCOVNotificationMultiple(note)
		confirmedSvc, unconfirmedSvc = apdu.ServiceConfirmedCOVNotificationMultiple, apdu.ServiceUnconfirmedCOVNotificationMultiple
	} else {
		if len(send) == 0 {
			return
		}
		payload, err = service.EncodeCOVNotification(service.COVNotification{
			ProcessIdentifier: sub.pid, InitiatingDevice: s.dev.Identifier(), MonitoredObject: send[0].obj,
			TimeRemaining: remaining, Values: send[0].values,
		})
		confirmedSvc, unconfirmedSvc = apdu.ServiceConfirmedCOVNotification, apdu.ServiceUnconfirmedCOV
	}
	if err != nil {
		s.report(diag.KindCOV, "COV notification not encodable", map[string]any{"error": err.Error()})
		return
	}
	// Notifications are never segmented: one that does not fit one APDU
	// (4 header octets confirmed, 2 unconfirmed) is not sent.
	header := 2
	if sub.confirmed {
		header = 4
	}
	if header+len(payload) > int(s.cfg.maxAPDU) {
		s.report(diag.KindCOV, "COV notification larger than the maximum APDU not sent", map[string]any{"octets": header + len(payload), "max_apdu": int(s.cfg.maxAPDU), "to": sub.to.String()})
		return
	}
	if sub.confirmed {
		if err := s.req.invoke(ctx, sub.to, sub.dest, confirmedSvc, payload, true); err != nil && ctx.Err() == nil {
			s.report(diag.KindCOV, "confirmed COV notification failed", map[string]any{"error": err.Error(), "to": sub.to.String()})
		}
		return
	}
	sctx, cancel := clock.ContextWithTimeout(ctx, s.clock, s.cfg.apduTimeout)
	defer cancel()
	_ = s.sendAPDU(sctx, sub.to, false, sub.dest, false, apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: unconfirmedSvc, Payload: payload}))
}

// significant reports whether v differs enough from the value last sent:
// for REAL values by at least the increment (clause 13.1), else any change.
func significant(ref *covRef, v bacnet.ApplicationValue, objInc float32, analog bool) bool {
	if v.Kind == bacnet.ValueReal && ref.last.Kind == bacnet.ValueReal {
		inc := float32(0)
		switch {
		case ref.increment != nil:
			inc = *ref.increment
		case analog && ref.prop.Identifier == bacnet.PropertyPresentValue:
			inc = objInc
		}
		now, last := float64(v.Real), float64(ref.last.Real)
		if now == last || math.IsNaN(now) && math.IsNaN(last) {
			return false
		}
		d := math.Abs(float64(v.Real - ref.last.Real))
		if math.IsNaN(d) {
			return true // from a number to NaN, or back
		}
		return d >= float64(inc)
	}
	a, err1 := bacnet.AppendApplicationValue(nil, v)
	b, err2 := bacnet.AppendApplicationValue(nil, ref.last)
	return err1 != nil || err2 != nil || string(a) != string(b)
}

func timeOfDay(t time.Time) bacnet.Time {
	return bacnet.Time{Hour: uint8(t.Hour()), Minute: uint8(t.Minute()), Second: uint8(t.Second()), Hundredths: uint8(t.Nanosecond() / 1e7)}
}

func dateOfDay(t time.Time) bacnet.Date {
	wd := uint8(t.Weekday())
	if wd == 0 {
		wd = 7
	}
	return bacnet.Date{Year: uint8(t.Year() - 1900), Month: uint8(t.Month()), Day: uint8(t.Day()), Weekday: wd}
}

// activeSubscriptions encodes Active_COV_Subscriptions: a list of
// BACnetCOVSubscription (recipient [0], monitoredPropertyReference [1],
// issueConfirmedNotifications [2], timeRemaining [3], covIncrement [4]).
func (e *covEngine) activeSubscriptions() []bacnet.Element {
	e.mu.Lock()
	subs := make([]*covSub, 0, len(e.subs))
	for _, sub := range e.subs {
		subs = append(subs, sub)
	}
	e.mu.Unlock()
	sort.Slice(subs, func(i, j int) bool { return subs[i].key < subs[j].key })
	now := e.s.clock.Now()
	// Encoding stops once the list passes the largest reply the server can
	// send: such a list is never sent, and the reply to it is an Abort.
	budget, size := e.s.maxReply(), 0
	var scratch []byte
	var out []bacnet.Element
	for _, sub := range subs {
		if size > budget {
			break
		}
		remaining := uint64(0)
		if !sub.expires.IsZero() {
			if d := sub.expires.Sub(now); d > 0 {
				remaining = uint64(math.Ceil(d.Seconds()))
			}
		}
		network, mac := recipientAddress(sub)
		recipient := []bacnet.Element{
			ctxConstructed(0, ctxConstructed(1,
				bacnet.Element{Value: bacnet.UnsignedValue(uint64(network))},
				bacnet.Element{Value: bacnet.ApplicationValue{Kind: bacnet.ValueOctetString, OctetString: mac}},
			)),
			ctxUnsigned(1, uint64(sub.pid)),
		}
		sub.mu.Lock()
		targets := sub.targets
		sub.mu.Unlock()
		for _, t := range targets {
			for i, ref := range t.refs {
				// SubscribeCOV monitors Present_Value; SubscribeCOVProperty its
				// first reference. The Status_Flags reference that rides along
				// for the notification content is not a monitored property.
				if (sub.kind == subObject && ref.prop.Identifier != bacnet.PropertyPresentValue) || (sub.kind == subProperty && i > 0) {
					continue
				}
				mpr := []bacnet.Element{ctxObjectID(0, t.obj), ctxUnsigned(1, uint64(ref.prop.Identifier))}
				if ref.prop.ArrayIndex != nil {
					mpr = append(mpr, ctxUnsigned(2, uint64(*ref.prop.ArrayIndex)))
				}
				group := []bacnet.Element{
					ctxConstructed(0, recipient...),
					ctxConstructed(1, mpr...),
					ctxBool(2, sub.confirmed),
					ctxUnsigned(3, remaining),
				}
				if ref.increment != nil {
					group = append(group, ctxReal(4, *ref.increment))
				}
				out = append(out, group...)
				for _, el := range group {
					scratch, _ = bacnet.AppendTag(scratch[:0], el)
					size += len(scratch)
				}
				if size > budget {
					return out
				}
			}
		}
	}
	return out
}

func recipientAddress(sub *covSub) (uint16, []byte) {
	if sub.dest.Scope() == bacnet.AddressRemoteStation {
		return sub.dest.Network(), sub.dest.MAC().Bytes()
	}
	mac, _ := link.MAC(sub.to)
	return 0, mac.Bytes()
}

func ctxConstructed(tag uint8, els ...bacnet.Element) bacnet.Element {
	return bacnet.Element{Context: true, TagNumber: tag, Value: bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: els}}
}

func ctxUnsigned(tag uint8, u uint64) bacnet.Element {
	return bacnet.Element{Context: true, TagNumber: tag, Value: bacnet.UnsignedValue(u)}
}

func ctxBool(tag uint8, b bool) bacnet.Element {
	return bacnet.Element{Context: true, TagNumber: tag, Value: bacnet.BoolValue(b)}
}

func ctxReal(tag uint8, f float32) bacnet.Element {
	return bacnet.Element{Context: true, TagNumber: tag, Value: bacnet.RealValue(f)}
}

func ctxObjectID(tag uint8, id bacnet.ObjectIdentifier) bacnet.Element {
	return bacnet.Element{Context: true, TagNumber: tag, Value: bacnet.ObjectIDValue(id)}
}

// subscribeCOV serves SubscribeCOV (clause 13.14).
func (s *Server) subscribeCOV(ctx context.Context, req *apdu.ConfirmedRequest, p peer) result {
	r, err := service.DecodeSubscribeCOV(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	o, ok := s.dev.Object(r.MonitoredObject)
	if !ok {
		return fail(object.ErrUnknownObject)
	}
	if _, ok := o.(object.COVReporter); !ok {
		return fail(errCOVNotSupported)
	}
	id := s.canonical(r.MonitoredObject)
	key := subKey(subObject, p, r.ProcessIdentifier, id, nil)
	if r.Cancellation {
		s.cov.cancel(key)
		return ack()
	}
	sub := &covSub{
		kind: subObject, key: key, to: p.immediate, dest: p.source, recipient: p, pid: r.ProcessIdentifier,
		confirmed: r.IssueConfirmed, lifetime: r.Lifetime,
		targets: []*covTarget{{obj: id, o: o, refs: []*covRef{
			{prop: bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}},
			{prop: bacnet.PropertyReference{Identifier: bacnet.PropertyStatusFlags}},
		}}},
	}
	return s.startSubscription(ctx, req, sub)
}

func (s *Server) startSubscription(ctx context.Context, req *apdu.ConfirmedRequest, sub *covSub) result {
	sub, err := s.cov.upsert(sub)
	if err != nil {
		if errors.Is(err, errCOVNoSpace) {
			s.limitReached(ctx, Request{Kind: RequestConfirmed, Service: req.ServiceChoice, InvokeID: req.InvokeID}, ErrCOVLimit)
		}
		return fail(err)
	}
	res := ack()
	res.after = func() { s.cov.kick(sub, true) }
	return res
}

// subscribeCOVProperty serves SubscribeCOVProperty (clause 13.15). The
// notification carries the monitored property and, where the object has
// it, Status_Flags.
func (s *Server) subscribeCOVProperty(ctx context.Context, req *apdu.ConfirmedRequest, p peer) result {
	r, err := service.DecodeSubscribeCOVProperty(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	o, ok := s.dev.Object(r.MonitoredObject)
	if !ok {
		return fail(object.ErrUnknownObject)
	}
	id := s.canonical(r.MonitoredObject)
	key := subKey(subProperty, p, r.ProcessIdentifier, id, &r.Property)
	if r.Cancellation {
		s.cov.cancel(key)
		return ack()
	}
	if _, err := s.readObject(ctx, id, o, r.Property); err != nil {
		return fail(err)
	}
	if r.COVIncrement != nil && (*r.COVIncrement < 0 || math.IsNaN(float64(*r.COVIncrement))) {
		return fail(object.ErrValueOutOfRange)
	}
	refs := []*covRef{{prop: r.Property, increment: r.COVIncrement}}
	if r.Property.Identifier != bacnet.PropertyStatusFlags {
		switch _, err := s.readObject(ctx, id, o, bacnet.PropertyReference{Identifier: bacnet.PropertyStatusFlags}); {
		case err == nil:
			refs = append(refs, &covRef{prop: bacnet.PropertyReference{Identifier: bacnet.PropertyStatusFlags}})
		case unanswered(err) != nil:
			// Whether the object has it is not known: a subscription without
			// it would never report it.
			return fail(err)
		}
	}
	sub := &covSub{
		kind: subProperty, key: key, to: p.immediate, dest: p.source, recipient: p, pid: r.ProcessIdentifier,
		confirmed: r.IssueConfirmed, lifetime: r.Lifetime,
		targets: []*covTarget{{obj: id, o: o, refs: refs}},
	}
	return s.startSubscription(ctx, req, sub)
}

// subscribeCOVPropertyMultiple serves SubscribeCOVPropertyMultiple
// (clause 13.16): one subscription, keyed by subscriber and process
// identifier, over every listed object and property.
func (s *Server) subscribeCOVPropertyMultiple(ctx context.Context, req *apdu.ConfirmedRequest, p peer) result {
	r, err := service.DecodeSubscribeCOVPropertyMultiple(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	key := subKey(subMultiple, p, r.SubscriberProcessIdentifier, bacnet.ObjectIdentifier{}, nil)
	if r.Cancellation {
		s.cov.cancel(key)
		return ack()
	}
	sub := &covSub{
		kind: subMultiple, key: key, to: p.immediate, dest: p.source, recipient: p,
		pid: r.SubscriberProcessIdentifier, confirmed: r.IssueConfirmedNotifications,
	}
	if r.LifetimeRemaining != nil {
		sub.lifetime = *r.LifetimeRemaining
	}
	perSub, refs := s.covRefsPerSubscription(), 0
	for _, spec := range r.Subscriptions {
		o, ok := s.dev.Object(spec.Object)
		if !ok {
			return fail(&covMultipleError{err: object.AsError(object.ErrUnknownObject), obj: spec.Object, prop: firstProp(spec)})
		}
		t := &covTarget{obj: s.canonical(spec.Object), o: o}
		for _, ref := range spec.Properties {
			if refs++; refs > perSub {
				// The notification of every reference must fit one APDU.
				s.limitReached(ctx, Request{Kind: RequestConfirmed, Service: req.ServiceChoice, InvokeID: req.InvokeID}, ErrCOVLimit)
				return fail(&covMultipleError{err: object.AsError(errCOVNoSpace), obj: spec.Object, prop: ref.Property})
			}
			if _, err := s.readObject(ctx, t.obj, o, ref.Property); err != nil {
				return fail(&covMultipleError{err: object.AsError(err), obj: spec.Object, prop: ref.Property})
			}
			// As SubscribeCOVProperty: an increment is a distance, not
			// negative and a number.
			if inc := ref.COVIncrement; inc != nil && (*inc < 0 || math.IsNaN(float64(*inc))) {
				return fail(&covMultipleError{err: object.AsError(object.ErrValueOutOfRange), obj: spec.Object, prop: ref.Property})
			}
			t.refs = append(t.refs, &covRef{prop: ref.Property, increment: ref.COVIncrement, timestamped: ref.Timestamped})
		}
		sub.targets = append(sub.targets, t)
	}
	return s.startSubscription(ctx, req, sub)
}

// covRefsPerSubscription bounds the references of one
// SubscribeCOVPropertyMultiple so that a notification of numeric values
// fits one APDU: at most 24 octets per timestamped REAL value on its own
// object, after a 40-octet header (58 references at Max APDU 1476).
// Larger values (strings) can still exceed it; such a notification is not
// sent (see evaluate).
func (s *Server) covRefsPerSubscription() int {
	return max(1, (int(s.cfg.maxAPDU)-40)/24)
}

func firstProp(spec service.COVMultipleSubscription) bacnet.PropertyReference {
	if len(spec.Properties) > 0 {
		return spec.Properties[0].Property
	}
	return bacnet.PropertyReference{}
}

// covMultipleError is a SubscribeCOVPropertyMultiple-Error: errorType [0]
// and firstFailedSubscription [1] { monitoredObjectIdentifier [0],
// monitoredPropertyReference [1], errorType [2] } (clause 13.16).
type covMultipleError struct {
	err  *bacnet.ErrorResponse
	obj  bacnet.ObjectIdentifier
	prop bacnet.PropertyReference
}

func (e *covMultipleError) Error() string { return "subscribe COV property multiple failed" }

func (e *covMultipleError) encode() ([]byte, error) {
	errBody, err := bacnet.EncodeBACnetError(nil, e.err.Class, e.err.Code)
	if err != nil {
		return nil, err
	}
	dst := append([]byte{0x0E}, errBody...)
	dst = append(dst, 0x0F, 0x1E)
	if dst, err = bacnet.AppendContextObjectID(dst, 0, e.obj); err != nil {
		return nil, err
	}
	dst = append(dst, 0x1E)
	if dst, err = bacnet.AppendContextUnsigned(dst, 0, uint64(e.prop.Identifier)); err != nil {
		return nil, err
	}
	if e.prop.ArrayIndex != nil {
		if dst, err = bacnet.AppendContextUnsigned(dst, 1, uint64(*e.prop.ArrayIndex)); err != nil {
			return nil, err
		}
	}
	dst = append(dst, 0x1F, 0x2E)
	dst = append(dst, errBody...)
	return append(dst, 0x2F, 0x1F), nil
}
