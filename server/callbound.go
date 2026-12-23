// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
)

// overrunLimit is how many calls of the application's code for requests
// (hooks, decisions) the server stopped waiting for at their bound, and
// that have not returned, there are at most: past it the server calls no
// more of that code until one of them returns.
const overrunLimit = 64

// overruns counts the calls of the application's code for requests that
// the server stopped waiting for at their bound and that have not
// returned, by source (sourceOf). While a source has one, the server calls
// none of that code for its requests: they are refused without it
// (skipped), so that code that does not return holds one goroutine per
// source at most, and overrunLimit in all.
//
// The calls into the BBMD are counted apart (Server.bbmdCalls and
// bbmdLocal), so that a hook that does not return for a peer BBMD's source
// does not stop the forwarding of its broadcasts, nor the reverse.
type overruns struct {
	limit int // overrunLimit, or localOverrunLimit
	// left and refused are the diagnostics of a call that overran and of
	// the calls not made since.
	left, refused string

	mu sync.Mutex
	by map[netip.Prefix]int
	n  int
	// skipped counts the calls not made, reported the number reported so
	// far, and last is the source of the latest.
	skipped, reported uint64
	last              netip.Prefix
	total             atomic.Uint64
}

// admit reports whether code for a request of src may be called; it
// counts the call when it may not.
func (o *overruns) admit(src netip.Prefix) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.n < o.limit && (!src.IsValid() || o.by[src] == 0) {
		return true
	}
	o.skipped++
	o.last = src
	return false
}

// callOutcome is how a bounded call of the application's code ended.
type callOutcome uint8

const (
	callReturned callOutcome = iota
	// callFailed: the code panicked or called runtime.Goexit; a callback
	// diagnostic reported it.
	callFailed
	// callOverrun: the code had not returned at its bound; the server went
	// on without it.
	callOverrun
	// callSkipped: the code was not called, an earlier call for the same
	// source being still overrun (overruns).
	callSkipped
	// callClosed: Close abandoned the code, or had abandoned before it was
	// called.
	callClosed
)

// callBounded runs fn, the application's code named name for a request of
// src, on a goroutine of its own and waits for it until bound ends or
// Close abandons it. A call that has not returned at the bound is counted
// (Abandoned, and in overruns until it returns) and reported as a callback
// diagnostic; until it returns, the code is not called for src's requests
// (callSkipped).
//
// o counts the overruns of this kind of code. inside reports that the
// caller is a goroutine of the server within guard; it is false for the
// application's own (IAm).
func (s *Server) callBounded(o *overruns, inside bool, bound <-chan struct{}, src netip.Prefix, name string, fields map[string]any, fn func()) callOutcome {
	if !o.admit(src) {
		return callSkipped
	}
	// state: 0 while fn runs, 1 once it returned, 2 once the server went on
	// without it, counted in overruns until it returns.
	var state atomic.Int32
	call := s.gr.CallWithin
	if inside {
		call = s.gr.CallInlineWithin // guard put the goroutine inside Inline
	}
	r := call(bound, func() {
		defer func() {
			if state.Swap(1) == 2 {
				o.mu.Lock()
				o.n--
				if o.by[src]--; o.by[src] <= 0 {
					delete(o.by, src)
				}
				o.mu.Unlock()
			}
		}()
		fn()
	})
	switch {
	case r.Returned:
		return callReturned
	case !r.Abandoned:
		s.diag.Report(callbackEvent(name, r.String(), r.Stack, fields))
		return callFailed
	case s.gr.Abandoning():
		return callClosed
	}
	o.mu.Lock()
	if state.CompareAndSwap(0, 2) {
		o.n++
		if o.by == nil {
			o.by = make(map[netip.Prefix]int)
		}
		o.by[src]++
	}
	o.mu.Unlock()
	n := o.total.Add(1)
	f := map[string]any{"callback": name, "overrun": n}
	if src.IsValid() {
		f["source"] = src.String()
	}
	for k, v := range fields {
		f[k] = v
	}
	s.report(diag.KindCallback, name+o.left, f)
	return callOverrun
}

// reportSkipped reports the calls of the application's code not made since
// the last report (overruns), as one callback diagnostic of each kind. It runs on the
// expiry goroutine, once a second, as reportShare does.
func (s *Server) reportSkipped() {
	for _, o := range []*overruns{&s.overrun, &s.bbmdCalls, &s.bbmdLocal} {
		s.reportSkippedOf(o)
	}
}

func (s *Server) reportSkippedOf(o *overruns) {
	o.mu.Lock()
	n, last, total := o.skipped-o.reported, o.last, o.skipped
	o.reported = o.skipped
	o.mu.Unlock()
	if n == 0 {
		return
	}
	f := map[string]any{"skipped": n, "total": total}
	if last.IsValid() {
		f["last_source"] = last.String()
	}
	s.report(diag.KindCallback, o.refused, f)
}

// overrunGrace is how long past the deadline of its context the server
// waits for a hook or a decision: one that watches its context returns
// within it, and its late result is discarded as such (Server.late).
const overrunGrace = 100 * time.Millisecond

// boundOf returns a context that ends overrunGrace after ctx's deadline,
// but not when ctx is cancelled (Close, which abandons the code itself).
// Without a deadline it ends only when cancelled.
func boundOf(ctx context.Context) (context.Context, context.CancelFunc) {
	if d, ok := ctx.Deadline(); ok {
		return context.WithDeadline(context.Background(), d.Add(overrunGrace))
	}
	return context.WithCancel(context.Background())
}

// callBound returns the context whose end bounds the server's wait for
// code whose context ctx has the APDU timeout from now: overrunGrace after
// it, on the context package's clock and on the server's. Close does not
// end it: it abandons the code itself.
func (s *Server) callBound(ctx context.Context) (context.Context, context.CancelFunc) {
	bound, release := boundOf(ctx)
	bound, stop := clock.ContextWithTimeout(bound, s.clock, s.cfg.apduTimeout+overrunGrace)
	return bound, func() { stop(); release() }
}

// requestSource is the source (sourceOf) of the request whose context ctx
// is; it is not valid for any other context.
func requestSource(ctx context.Context) netip.Prefix {
	if r, ok := RequesterOf(ctx); ok {
		return sourceOf(r.Via.Addr)
	}
	return netip.Prefix{}
}

// reportedFailure is the panic hook raises for a hook that did not return
// normally, which it has reported: guard recovers it without another
// diagnostic, and the request ends as it did when the hook ran on the
// worker (a confirmed one is answered with Abort (other)).
type reportedFailure struct{}

// Errors of a hook the server did not wait for.
var (
	// errHookOverrun refuses what a hook was asked about when it did not
	// return by the request's deadline. It matches ErrLateDecision and is
	// answered with services/service-request-denied.
	errHookOverrun error = hookRefusal{msg: "server: the hook did not return by the request's deadline", late: true}
	// errHookSkipped refuses what a hook would have been asked about while
	// an earlier call for the same source has not returned (overruns).
	errHookSkipped error = hookRefusal{msg: "server: the hook was not called: an earlier call for the request's source has not returned", late: true}
)

// hookRefusal is an error of a hook the server did not wait for, answered
// with services/service-request-denied.
type hookRefusal struct {
	msg  string
	late bool
}

func (e hookRefusal) Error() string { return e.msg }

func (e hookRefusal) Is(target error) bool { return e.late && target == ErrLateDecision }

func (hookRefusal) As(target any) bool {
	if e, ok := target.(**bacnet.ErrorResponse); ok {
		*e = &bacnet.ErrorResponse{Class: bacnet.ErrorClassServices, Code: bacnet.ErrorCodeServiceRequestDenied}
		return true
	}
	return false
}

// hook runs fn, the hook named name, for the request whose context ctx
// is, and returns its error. fn gets ctx, with the APDU timeout as its
// deadline when ctx has none (an unconfirmed request). The server waits
// for it until that deadline at most (callBounded): one that has not
// returned by then refuses (errHookOverrun), and so does one not called
// because an earlier call for the same source has not returned
// (errHookSkipped). Once the deadline passed or after Close it is not
// called: it refuses (errLateHook). A hook that panics or calls
// runtime.Goexit is reported, and the request ends as when the hook ran on
// the worker: hook panics with reportedFailure.
func (s *Server) hook(ctx context.Context, name string, fn func(ctx context.Context) error) error {
	if _, ok := ctx.Deadline(); !ok {
		// The clock of the request's context, as for a confirmed request.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.cfg.apduTimeout)
		defer cancel()
	}
	if ctx.Err() != nil || s.closed.Load() {
		return errLateHook
	}
	bound, release := boundOf(ctx)
	defer release()
	fields := map[string]any{}
	if id, ok := RequestIDOf(ctx); ok {
		fields["request_id"] = id
	}
	var err error
	switch s.callBounded(&s.overrun, true, bound.Done(), requestSource(ctx), name, fields, func() { err = fn(ctx) }) {
	case callReturned:
		return err
	case callFailed:
		panic(reportedFailure{})
	case callOverrun:
		return errHookOverrun
	case callSkipped:
		return errHookSkipped
	default:
		return errLateHook
	}
}

// Errors of a decision the server did not wait for. Both match
// ErrLateDecision.
var (
	errDecisionOverrun = fmt.Errorf("%w: it did not return by its deadline", ErrLateDecision)
	errDecisionSkipped = fmt.Errorf("%w: not asked: an earlier call for the request's source has not returned", ErrLateDecision)
)

// isHookOverrun reports whether err is the refusal of a hook that had not
// returned by the request's deadline: what it did itself may still happen.
func isHookOverrun(err error) bool { return errors.Is(err, errHookOverrun) }
