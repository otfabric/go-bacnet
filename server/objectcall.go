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
// objectCallLimit in all, the server makes no more. Calls in progress are not
// counted: those running when a bound is reached, one for each worker and COV
// subscription at most, can exceed it.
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
	// releases counts the overrun calls that have returned: what was read
	// from no object because of one is read again once it changes
	// (covEngine.await).
	releases atomic.Uint64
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
	errObjectOverrun error = &objectUnanswered{err: objectRefusal{"server: the object did not return by the request's deadline", bacnet.ErrorCodeOperationalProblem}, called: true, pending: true}
	// errObjectSkipped answers a request about an object not called because
	// an earlier call has not returned with device/busy, as a write that
	// meets another write in the application's Set function (object.ErrBusy).
	errObjectSkipped error = &objectUnanswered{err: objectRefusal{"server: the object was not called: an earlier call has not returned", bacnet.ErrorCodeBusy}, pending: true}
)

// objectUnanswered is the result of a call into an object that the server's
// own bound decided: the object did not answer in time or was not asked,
// rather than that it answered with an error. What the call was for is
// still to be learnt. callObjectLate alone makes it, from the state of the
// call and never from the error the object returned: a timeout of the
// application's own (context.DeadlineExceeded included) is an answer.
type objectUnanswered struct {
	err error
	// called: the object was called and took too long; else it was not
	// called. pending: a call into it has still to return.
	called, pending bool
}

func (e *objectUnanswered) Error() string { return e.err.Error() }
func (e *objectUnanswered) Unwrap() error { return e.err }

// unanswered returns err as the objectUnanswered it is, or nil when the
// object answered. It looks at err itself only, not at what err wraps.
func unanswered(err error) *objectUnanswered {
	if u, ok := err.(*objectUnanswered); ok {
		return u
	}
	return nil
}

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
// not called for the same source (errObjectSkipped). An error returned once
// the context had ended is an objectUnanswered too. Code that panics or
// calls runtime.Goexit is reported, and ends the request as it does for a
// hook (reportedFailure). Without app, fn runs on the caller's goroutine.
//
// It is called within guard, with no lock of the server held.
func callObject[T any](ctx context.Context, s *Server, app bool, id bacnet.ObjectIdentifier, fn func(ctx context.Context) (T, error)) (T, error) {
	return callObjectLate(ctx, s, app, id, fn, nil)
}

// callObjectLate is callObject for code that changes what others are to
// learn of: late, when not nil, gets the result of a call that returned
// after the server had stopped waiting for it, on the call's goroutine.
// It must not block.
func callObjectLate[T any](ctx context.Context, s *Server, app bool, id bacnet.ObjectIdentifier, fn func(ctx context.Context) (T, error), late func(T, error)) (T, error) {
	var none T
	if err := ctx.Err(); err != nil {
		return none, &objectUnanswered{err: err}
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
	var after func()
	if late != nil {
		after = func() { late(v, err) }
	}
	switch s.runObject(bound.Done(), k, func() { v, err = fn(ctx) }, after) {
	case callReturned:
		if err != nil && ctx.Err() != nil {
			// It gave up because its context had ended, or failed after that.
			return none, &objectUnanswered{err: err, called: true}
		}
		return v, err
	case callFailed:
		panic(reportedFailure{})
	case callOverrun:
		return none, errObjectOverrun
	default:
		return none, errClosed
	}
}

// runObject is callBounded for the object of k. late, when not nil, runs
// after fn returned, once the server had gone on without it.
func (s *Server) runObject(bound <-chan struct{}, k objectCallKey, fn, late func()) callOutcome {
	c := &s.objCalls
	// state: 0 while fn runs, 1 once it ended, 2 once the server went on
	// without it, counted in c until it ends; returned: fn returned
	// normally. Both are changed with c.mu held.
	state, returned := 0, false
	r := s.gr.CallInlineWithin(bound, func() {
		ok := false
		defer func() {
			c.mu.Lock()
			left := state == 2
			if left {
				c.hold(k, -1)
			}
			state, returned = 1, ok
			c.mu.Unlock()
			if !left {
				return
			}
			if ok && late != nil && !s.closed.Load() {
				late()
			}
			s.objectReleased()
		}()
		fn()
		ok = true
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
	ended, inTime := state != 0, returned
	if !ended {
		state = 2
		c.hold(k, 1)
	}
	c.mu.Unlock()
	if ended {
		// It ended as the server was about to go on.
		if inTime {
			return callReturned
		}
		s.objectReleased()
	}
	fields["callback"], fields["overrun"] = "object", c.overrun.Add(1)
	if k.src.IsValid() {
		fields["source"] = k.src.String()
	}
	s.report(diag.KindCallback, "an object did not return by the request's deadline: the server does not call it for the same source until it does", fields)
	return callOverrun
}

// objectReleased records that an overrun call has ended, and has what
// waits for one evaluated again.
func (s *Server) objectReleased() {
	s.objCalls.releases.Add(1)
	s.cov.released()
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
			return bacnet.ApplicationValue{}, &objectUnanswered{err: err}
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
