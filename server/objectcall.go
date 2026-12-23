// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// Bounds on the calls into the application's objects that the server
// stopped waiting for at the request's deadline and that have not
// returned. Past objectCallShare of one source or of one object, past
// objectCallOwn of the server itself (a COV sender, no source) and past
// objectCallLimit in all, the server makes no more.
const (
	objectCallLimit = 256
	objectCallShare = objectCallLimit / 8
	objectCallOwn   = objectCallLimit / 2
)

// objectCalls counts those calls, by source (sourceOf) and object. While a
// source has one for an object, the server does not call that object for
// the source again: an object that does not return costs a source its own
// requests about that object, and a goroutine for each it had in progress.
type objectCalls struct {
	mu  sync.Mutex
	n   int
	by  map[objectCallKey]int
	src map[netip.Prefix]int
	obj map[bacnet.ObjectIdentifier]int
	// overrun counts the calls the server stopped waiting for, skipped the
	// ones it did not make.
	overrun, skipped atomic.Uint64
}

type objectCallKey struct {
	src netip.Prefix
	id  bacnet.ObjectIdentifier
}

// admit reports whether the object of k may be called; it counts the call
// when it may not.
func (c *objectCalls) admit(k objectCallKey) bool {
	share := objectCallShare
	if !k.src.IsValid() {
		share = objectCallOwn
	}
	c.mu.Lock()
	ok := c.by[k] == 0 && c.n < objectCallLimit && c.src[k.src] < share && c.obj[k.id] < objectCallShare
	c.mu.Unlock()
	if !ok {
		c.skipped.Add(1)
	}
	return ok
}

// hold adds d (1 or -1) to the counts of k; c.mu is held.
func (c *objectCalls) hold(k objectCallKey, d int) {
	if c.by == nil {
		c.by, c.src, c.obj = make(map[objectCallKey]int), make(map[netip.Prefix]int), make(map[bacnet.ObjectIdentifier]int)
	}
	c.n += d
	count(c.by, k, d)
	count(c.src, k.src, d)
	count(c.obj, k.id, d)
}

func count[K comparable](m map[K]int, k K, d int) {
	if m[k] += d; m[k] == 0 {
		delete(m, k)
	}
}

// ObjectCallsOverrun reports how many calls into objects that run the
// application's code (a property's Get or Set function, a method of an
// object of the application's own type) the server stopped waiting for at
// the request's deadline.
func (s *Server) ObjectCallsOverrun() uint64 { return s.objCalls.overrun.Load() }

// ObjectCallsSkipped reports how many such calls the server did not make,
// because an earlier one for the same object and the same source, which it
// had stopped waiting for, had not returned, or because too many such calls
// had not. What needed them was answered with device/busy.
func (s *Server) ObjectCallsSkipped() uint64 { return s.objCalls.skipped.Load() }

// runsApplicationCode reports whether calling the methods of o may run the
// application's code: o is of a type of the application's, or a property
// of it has a Get or Set function of the application's.
func runsApplicationCode(o object.Object) bool {
	if !libraryObject(o) {
		return true
	}
	b, ok := o.(interface{ RunsApplicationCode() bool })
	return ok && b.RunsApplicationCode()
}

// Errors of an object's code the server did not wait for.
var (
	// errObjectOverrun answers a request whose object had not returned by
	// the request's deadline with device/operational-problem (clause 18),
	// as any failure of an object's code that is not a BACnet error is
	// (object.AsError). What a write did itself is not known.
	errObjectOverrun error = objectRefusal{"server: the object did not return by the request's deadline", bacnet.ErrorCodeOperationalProblem}
	// errObjectSkipped answers a request about an object not called because
	// an earlier call has not returned with device/busy, as a write that
	// meets another write in the application's Set function (object.ErrBusy).
	errObjectSkipped error = objectRefusal{"server: the object was not called: an earlier call has not returned", bacnet.ErrorCodeBusy}
)

type objectRefusal struct {
	msg  string
	code uint16
}

func (e objectRefusal) Error() string { return e.msg }

func (e objectRefusal) As(target any) bool {
	if p, ok := target.(**bacnet.ErrorResponse); ok {
		*p = &bacnet.ErrorResponse{Class: bacnet.ErrorClassDevice, Code: e.code}
		return true
	}
	return false
}

// callObject runs fn, which calls methods of the object id, for what ctx is
// the context of (a request, a COV notification), and returns its result.
// When app, the object may run the application's code (runsApplicationCode):
// fn then runs on a goroutine of its own, and the server waits for it until
// the deadline of ctx (the APDU timeout when it has none) at most. One that
// has not returned by then is left (errObjectOverrun), counted in Abandoned
// and reported, and its result is discarded; until it returns the object is
// not called for the same source (errObjectSkipped). Code that panics or
// calls runtime.Goexit is reported, and ends the request as it does for a
// hook (reportedFailure). Without app, fn runs on the caller's goroutine.
//
// It is called within guard, with no lock of the server held.
func callObject[T any](ctx context.Context, s *Server, app bool, id bacnet.ObjectIdentifier, fn func(ctx context.Context) (T, error)) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, err
	}
	if !app {
		return fn(ctx)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.cfg.apduTimeout)
		defer cancel()
	}
	k := objectCallKey{src: requestSource(ctx), id: id}
	if !s.objCalls.admit(k) {
		return none, errObjectSkipped
	}
	bound, release := boundOf(ctx)
	defer release()
	// v and err are read only once fn returned.
	var v T
	var err error
	switch s.runObject(bound.Done(), k, func() { v, err = fn(ctx) }) {
	case callReturned:
		return v, err
	case callFailed:
		panic(reportedFailure{})
	case callOverrun:
		return none, errObjectOverrun
	default:
		return none, errClosed
	}
}

// runObject is callBounded for the object of k.
func (s *Server) runObject(bound <-chan struct{}, k objectCallKey, fn func()) callOutcome {
	c := &s.objCalls
	// state: 0 while fn runs, 1 once it returned, 2 once the server went on
	// without it, counted in c until it returns. Changed with c.mu held.
	state := 0
	r := s.gr.CallInlineWithin(bound, func() {
		defer func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if state == 2 {
				c.hold(k, -1)
			}
			state = 1
		}()
		fn()
	})
	fields := map[string]any{"object": k.id.String()}
	switch {
	case r.Returned:
		return callReturned
	case !r.Abandoned:
		s.diag.Report(callbackEvent("object", r.String(), r.Stack, fields))
		return callFailed
	case s.gr.Abandoning():
		return callClosed
	}
	c.mu.Lock()
	if state == 0 {
		state = 2
		c.hold(k, 1)
	}
	c.mu.Unlock()
	fields["callback"], fields["overrun"] = "object", c.overrun.Add(1)
	if k.src.IsValid() {
		fields["source"] = k.src.String()
	}
	s.report(diag.KindCallback, "an object did not return by the request's deadline: the server does not call it for the same source until it does", fields)
	return callOverrun
}

// canonical is the identifier the object found as id is served under: the
// Device's own for the wildcard instance, else id. It asks the object
// nothing.
func (s *Server) canonical(id bacnet.ObjectIdentifier) bacnet.ObjectIdentifier {
	if id.Type == bacnet.ObjectTypeDevice && id.Instance == bacnet.WildcardInstance {
		return s.dev.Identifier()
	}
	return id
}

// readObject is o.ReadProperty through callObject. It is apart so that a
// read of the library's own objects makes no closure.
func (s *Server) readObject(ctx context.Context, id bacnet.ObjectIdentifier, o object.Object, ref bacnet.PropertyReference) (bacnet.ApplicationValue, error) {
	if !runsApplicationCode(o) {
		if err := ctx.Err(); err != nil {
			return bacnet.ApplicationValue{}, err
		}
		return o.ReadProperty(ctx, ref)
	}
	return s.readApplication(ctx, id, o, ref)
}

func (s *Server) readApplication(ctx context.Context, id bacnet.ObjectIdentifier, o object.Object, ref bacnet.PropertyReference) (bacnet.ApplicationValue, error) {
	return callObject(ctx, s, true, id, func(ctx context.Context) (bacnet.ApplicationValue, error) { return o.ReadProperty(ctx, ref) })
}

// writeObject is o.WriteProperty through callObject.
func (s *Server) writeObject(ctx context.Context, id bacnet.ObjectIdentifier, o object.Object, w object.Write) error {
	_, err := callObject(ctx, s, runsApplicationCode(o), id, func(ctx context.Context) (struct{}, error) { return struct{}{}, o.WriteProperty(ctx, w) })
	return err
}

// readOne is readObject for one property of a ReadPropertyMultiple.
func (s *Server) readOne(ctx context.Context, id bacnet.ObjectIdentifier, o object.Object, ref bacnet.PropertyReference) service.PropertyResult {
	v, err := s.readObject(ctx, id, o, ref)
	if err != nil {
		return service.PropertyResult{Property: ref, Err: object.AsError(err)}
	}
	return service.PropertyResult{Property: ref, Value: v}
}
