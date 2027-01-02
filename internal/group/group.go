// SPDX-License-Identifier: MIT

// Package group counts the goroutines a component (a server, a client, a
// BACnet/SC node or hub function) starts, so that its Close waits for them
// within a bound, and runs the application's code they call so that the
// Close can stop waiting for it.
//
// The library's goroutines run the application's code in one of two ways:
// on a goroutine of its own (Call, CallWithin), which the caller stops
// waiting for once the group abandons, or on the calling goroutine (Inline),
// for code such as a transport's read that the goroutine exists to run.
// When the bound of a Close passes, the group abandons: the code in either
// is counted until it returns and is no longer waited for; the library's
// own code is, and ends at once. Nothing identifies a goroutine: a Close
// that must not wait for the code that called it recognises that code by
// its frame on the stack (guard.OnCallback) and abandons at once (Abandon).
package group

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet/internal/guard"
)

// Group counts the goroutines of a component.
//
// The zero Group is ready to use.
type Group struct {
	mu sync.Mutex
	// live counts the goroutines started and not ended; inline those of
	// them inside Inline.
	live, inline int
	// strays counts the goroutines that had neither ended nor were inside
	// Inline at the second bound of WaitFor (settle); each that ends
	// afterwards is taken off running (leave).
	strays  int
	changed chan struct{} // closed and replaced when live falls or g abandons
	closing bool

	// abandoning is set, and stop closed, once g abandoned.
	abandoning atomic.Bool
	stop       chan struct{}
	running    atomic.Int64
	total      atomic.Uint64
	discarded  atomic.Uint64
	// releasing counts the calls of Release that have not ended.
	releasing atomic.Int32
}

// Go runs fn on a new goroutine counted in g. It reports false, and starts
// nothing, once Stop was called or g abandoned: no goroutine is added while
// Wait waits.
func (g *Group) Go(fn func()) bool { return g.start(fn, false) }

// GoFrom is Go for a goroutine of g that starts the goroutines its own work
// needs (a connection's reader, once the connection is admitted). Once Stop
// was called it still starts fn, until g abandons: the calling goroutine
// is counted, so Wait has not returned, and now waits for fn as well. Call
// it only on a goroutine of g.
func (g *Group) GoFrom(fn func()) bool { return g.start(fn, true) }

func (g *Group) start(fn func(), fromMember bool) bool {
	g.mu.Lock()
	if g.abandoning.Load() || (g.closing && (!fromMember || g.live == 0)) {
		g.mu.Unlock()
		return false
	}
	g.live++
	g.mu.Unlock()
	go g.member(fn)
	return true
}

// member is a goroutine of g.
func (g *Group) member(fn func()) {
	defer g.leave()
	fn()
}

// leave counts the end of a goroutine of g. It is a stray's only when fewer
// goroutines than strays are then left outside Inline: one abandoned inside
// Inline was taken off running as Inline returned, and is not again.
func (g *Group) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.live--
	if outside := g.live - g.inline; outside < g.strays {
		g.running.Add(int64(outside - g.strays))
		g.strays = outside
	}
	g.signal()
}

// signal wakes the waits on g; g.mu is held.
func (g *Group) signal() {
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}
}

// Stop makes Go start nothing more. It reports whether this call stopped
// the group, false when it was already stopped.
func (g *Group) Stop() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing {
		return false
	}
	g.closing = true
	return true
}

// Wait waits until every goroutine of g has ended, or, once g abandoned,
// until those left are inside Inline. Call Stop first.
func (g *Group) Wait() { g.waitUntil(nil) }

// waitUntil waits as Wait does, until timeout fires; it reports whether
// the wait ended before.
func (g *Group) waitUntil(timeout <-chan time.Time) bool {
	for {
		g.mu.Lock()
		if g.live == 0 || (g.abandoning.Load() && g.live == g.inline) {
			g.mu.Unlock()
			return true
		}
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		ch := g.changed
		g.mu.Unlock()
		select {
		case <-ch:
		case <-timeout:
			return false
		}
	}
}

// Inline runs fn, the application's code, on the calling goroutine, which
// must be one of g's, and reports whether it ran. Once g abandons, Inline
// is no longer waited for: fn is counted as abandoned (Abandonment) until
// it returns, and the goroutine ends once it does. Once g abandoned, Inline
// runs nothing and counts fn as discarded. fn must not call Call.
func (g *Group) Inline(fn func()) bool { return g.inlineRun(fn, false) }

// Final is Inline for the application's code that releases what the
// goroutine holds, such as a connection's Close: it runs fn once g
// abandoned as well, and then waits for it as for the library's own code,
// within the second bound of WaitFor (settle).
func (g *Group) Final(fn func()) { g.inlineRun(fn, true) }

func (g *Group) inlineRun(fn func(), always bool) bool {
	g.mu.Lock()
	if g.abandoning.Load() {
		g.mu.Unlock()
		if !always {
			g.discarded.Add(1)
			return false
		}
		guard.Inline(fn)
		return true
	}
	g.inline++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.inline--
		if g.abandoning.Load() {
			// Counted by abandon, which found it inside.
			g.running.Add(-1)
		}
	}()
	guard.Inline(fn)
	return true
}

// Call runs fn, the application's code, on a goroutine of its own
// (guard.Call) and waits for it. Once g abandons, Call stops waiting, and
// starts nothing: the Result then has Abandoned set. A call it stopped
// waiting for is counted as abandoned until fn returns, one not started as
// discarded.
func (g *Group) Call(fn func()) guard.Result { return g.call(fn, nil) }

// CallInline is Call for a goroutine inside Inline, such as the server's
// worker asking the Authorizer while it serves a request: while it waits
// for fn it is counted as waiting, not as inside Inline, so that Close
// counts what it abandons there once, as fn. Once g abandoned it runs
// nothing, as Call does.
func (g *Group) CallInline(fn func()) guard.Result { return g.callInline(fn, nil) }

// CallInlineWithin is CallInline that also stops waiting when deadline is
// closed, as CallWithin does.
func (g *Group) CallInlineWithin(deadline <-chan struct{}, fn func()) guard.Result {
	return g.callInline(fn, deadline)
}

func (g *Group) callInline(fn func(), deadline <-chan struct{}) guard.Result {
	g.mu.Lock()
	if g.abandoning.Load() {
		g.mu.Unlock()
		g.discarded.Add(1)
		return guard.Result{Abandoned: true, Skipped: true}
	}
	if g.inline <= 0 {
		// No goroutine is inside Inline: neither is the caller.
		g.mu.Unlock()
		return g.call(fn, deadline)
	}
	g.inline--
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.inline++
		if g.abandoning.Load() {
			// Abandoned while it waited, not counted as inside Inline:
			// the end of Inline takes it off running.
			g.running.Add(1)
		}
		g.signal() // back inside Inline: the waits need not wait for it
	}()
	return g.call(fn, deadline)
}

// CallWithin is Call that also stops waiting when deadline is closed: fn
// is then counted as abandoned (Abandonment) until it returns, as at the
// bound of WaitFor, and the caller goes on.
func (g *Group) CallWithin(deadline <-chan struct{}, fn func()) guard.Result {
	return g.call(fn, deadline)
}

func (g *Group) call(fn func(), deadline <-chan struct{}) guard.Result {
	if g.Skip() {
		return guard.Result{Abandoned: true, Skipped: true}
	}
	// state: 0 while fn runs, 1 once it ended, 2 once the caller stopped
	// waiting for it: fn is then counted as abandoned until it ends (one
	// that ended meanwhile is counted in the total only).
	var state atomic.Int32
	r := guard.CallWithin(func() {
		defer func() {
			if state.Swap(1) == 2 {
				g.running.Add(-1)
			}
		}()
		fn()
	}, g.stopped(), deadline)
	if r.Abandoned {
		g.total.Add(1)
		g.running.Add(1 - int64(state.Swap(2)))
	}
	return r
}

// Release runs fn, the application's code that releases what the owner
// holds, such as a transport's Close, on a goroutine of its own, also once
// g abandoned, and returns the function that waits for it. The owner calls
// wait once, with what bounds the wait: a call that has not ended when
// timeout fires is counted as abandoned (Abandonment) until it ends, and
// the Result has Abandoned set.
//
// Call it on the goroutine of the owner's Close. fn may close another
// component of the library, such as a BACnet/SC node that is a client's
// transport: that Close waits as usual, unless the owner's own Close was
// called from the application's code (guard.OnCallback); then it does not
// wait either.
func (g *Group) Release(fn func()) (wait func(timeout <-chan time.Time) guard.Result) {
	// state: 0 while fn runs, 1 once it ended, 2 once the owner stopped
	// waiting for it.
	var state atomic.Int32
	ended := make(chan guard.Result, 1)
	run := guard.Release
	if guard.OnCallback() {
		run = guard.Call // seen as the application's code there too
	}
	g.releasing.Add(1)
	go func() {
		r := run(fn)
		g.releasing.Add(-1)
		if state.Swap(1) == 2 {
			g.running.Add(-1)
		}
		ended <- r
	}()
	return func(timeout <-chan time.Time) guard.Result {
		select {
		case r := <-ended:
			return r
		default:
		}
		select {
		case r := <-ended:
			return r
		case <-timeout:
		}
		g.total.Add(1)
		g.running.Add(1 - int64(state.Swap(2)))
		return guard.Result{Abandoned: true}
	}
}

// OnRelease reports whether the calling goroutine runs the code of a
// Release while one of g's runs: the owner's Close, called from the Close
// of what the owner releases, does not wait for the code that called it.
func (g *Group) OnRelease() bool { return g.releasing.Load() > 0 && guard.OnRelease() }

// ReleaseError is the error of a Close whose Release of what (a transport,
// an acceptor) ended in r without returning. One that did not end within
// the bound matches context.DeadlineExceeded.
func ReleaseError(what string, r guard.Result) error {
	if r.Abandoned {
		return fmt.Errorf("%s: Close did not return within the close timeout: %w", what, context.DeadlineExceeded)
	}
	return fmt.Errorf("%s: Close did not return normally: %s", what, r.String())
}

// Done returns a channel closed when g abandons.
func (g *Group) Done() <-chan struct{} { return g.stopped() }

// Abandoning reports whether g has abandoned. A goroutine of g that sees
// it set starts none of the application's code and ends.
func (g *Group) Abandoning() bool { return g.abandoning.Load() }

// Skip reports whether g has abandoned, and then counts the application's
// code the caller does not run as discarded.
func (g *Group) Skip() bool {
	if !g.abandoning.Load() {
		return false
	}
	g.discarded.Add(1)
	return true
}

// stopped returns the channel closed when g abandons.
func (g *Group) stopped() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stop == nil {
		g.stop = make(chan struct{})
	}
	return g.stop
}

// Abandon abandons g at once, as WaitFor does at its bound: for a Close
// called from the application's code (guard.OnCallback), which does not
// wait for the code that called it, and for code the owner waited for
// outside g. It reports how many goroutines of g it found inside Inline.
func (g *Group) Abandon() int { return g.abandon() }

// WaitFor is Wait bounded by d. When some goroutine of g has not ended by
// then, g abandons: the goroutines waiting in Call stop waiting, and those
// inside Inline are no longer waited for. WaitFor then waits for the rest,
// the library's own code, once more within d, and reports how many it
// found inside Inline. Call Stop first.
func (g *Group) WaitFor(d time.Duration) (abandoned int) {
	t := time.NewTimer(d)
	defer t.Stop()
	if g.waitUntil(t.C) {
		return 0
	}
	abandoned = g.abandon()
	g.settle(d)
	return abandoned
}

// settle waits, within d, for the goroutines of g that are not inside
// Inline once g abandoned: the library's own code, which ends at once.
// Those that have not ended by then run code the library did not mark;
// they are counted as abandoned until they end.
func (g *Group) settle(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	if g.waitUntil(t.C) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if n := g.live - g.inline - g.strays; n > 0 {
		g.strays += n
		g.running.Add(int64(n))
		g.total.Add(uint64(n))
	}
}

// WaitForTail is WaitFor for a group with a tail: a goroutine that is not
// one of g's and ends only after them, once closeTail was called, such as
// the one that delivers what the others queued. It waits for g, then calls
// closeTail and waits for tail to be closed, both within d. At d it
// abandons as WaitFor does; closeTail is called and tail waited for in any
// case.
func (g *Group) WaitForTail(d time.Duration, closeTail func(), tail <-chan struct{}) (abandoned int) {
	t := time.NewTimer(d)
	defer t.Stop()
	if !g.waitUntil(t.C) {
		abandoned = g.abandon()
		g.settle(d)
		closeTail()
		<-tail
		return abandoned
	}
	closeTail()
	select {
	case <-tail:
		return 0
	case <-t.C:
	}
	abandoned = g.abandon()
	<-tail
	return abandoned
}

// abandon makes g stop waiting, as WaitFor describes. Only the first call
// counts.
func (g *Group) abandon() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.abandoning.CompareAndSwap(false, true) {
		return 0
	}
	n := g.inline
	g.running.Add(int64(n))
	g.total.Add(uint64(n))
	if g.stop == nil {
		g.stop = make(chan struct{})
	}
	close(g.stop)
	g.signal()
	return n
}

// Abandonment counts what g abandoned: the executions of the
// application's code it stopped waiting for that have not ended yet
// (running), those it ever stopped waiting for (total), and the calls of
// the application's code not started once it had (discarded). An
// execution is a call of Inline or of Call that had not returned when g
// stopped waiting for it, or a goroutine of g still running past the
// second bound of WaitFor.
func (g *Group) Abandonment() (running int, total, discarded uint64) {
	return int(g.running.Load()), g.total.Load(), g.discarded.Load()
}

// Pending is one call of the application's code on a goroutine of its own
// (CallWithin) whose caller may stop waiting for it before it starts: the
// code then never runs. The zero Pending is ready to use, for one call.
type Pending struct {
	mu      sync.Mutex
	state   pendingState
	release func()
}

type pendingState uint8

const (
	pendingWaiting pendingState = iota // not started
	pendingRunning                     // running, waited for
	pendingEnded                       // ended
	pendingSkipped                     // the wait ended before it started
	pendingOverrun                     // the wait ended while it ran
)

// Run runs fn, on the goroutine of the call, unless the wait for it ended
// before it started (End): fn then never runs. When the wait ended while
// fn ran, the release given to End runs once fn ends, however it ends.
func (p *Pending) Run(fn func()) {
	p.mu.Lock()
	if p.state == pendingSkipped {
		p.mu.Unlock()
		return
	}
	p.state = pendingRunning
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.state == pendingOverrun {
			p.release()
		}
		p.state = pendingEnded
	}()
	fn()
}

// End records that the caller stopped waiting for the call, and reports
// whether its code ran or runs: false when it had not started, and then
// never does. When the code still runs, End calls hold, and Run calls
// release once the code ends: release always runs after hold. Call it
// once, once the wait ended.
func (p *Pending) End(hold, release func()) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch p.state {
	case pendingWaiting:
		p.state = pendingSkipped
		return false
	case pendingRunning:
		p.state = pendingOverrun
		p.release = release
		hold()
	default:
		// Ended before the wait did: nothing to hold.
	}
	return true
}
