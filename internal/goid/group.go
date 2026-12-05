// SPDX-License-Identifier: MIT

package goid

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet/internal/guard"
)

// Group counts the goroutines a component (a server, a BACnet/SC node or
// hub function) started and knows each by its goroutine identifier, so
// that the component's Close can leave out the one it is called on. It is
// the transitional form of a reentrant Close: Close called from the
// application's code that such a goroutine runs gives back that
// goroutine's count instead of waiting for it.
//
// A Close bounds its wait (WaitFor): what has not ended by then is
// abandoned. A goroutine of g waiting for the application's code it runs
// on a goroutine of its own (Call) stops waiting and ends; one that runs
// such code itself gives its count back and is counted (Abandonment) until
// it ends. Once g abandons, Call and Skip start no more of the
// application's code, and count what they did not start.
//
// The zero Group is ready to use.
type Group struct {
	wg      sync.WaitGroup
	mu      sync.Mutex
	byID    map[uint64]*Share
	closing bool

	// abandoning is set, and stop closed, when WaitFor's bound passed.
	abandoning atomic.Bool
	stop       chan struct{}
	running    atomic.Int64
	total      atomic.Uint64
	discarded  atomic.Uint64
}

// Share is the count one goroutine holds in its Group.
type Share struct {
	wg    *sync.WaitGroup
	once  sync.Once
	given atomic.Bool
	// calling counts the Calls the goroutine waits in, and its Park.
	calling atomic.Int32
	// abandoned: WaitFor gave the count back while the goroutine ran.
	abandoned atomic.Bool
}

// done gives the count back, once: when the goroutine ends, or earlier when
// Close is called on it.
func (sh *Share) done() {
	sh.once.Do(func() {
		sh.given.Store(true)
		sh.wg.Done()
	})
}

// Go runs fn on a new goroutine counted in g. It reports false, and starts
// nothing, once Stop was called: no goroutine is added while Wait waits.
// Once g abandoned (WaitFor), GoFrom starts nothing either.
func (g *Group) Go(fn func()) bool { return g.start(fn, false) }

// GoFrom is Go for a goroutine of g that starts the goroutines its own work
// needs (a connection's reader, once the connection is admitted). Once
// Stop was called it still starts fn when the calling goroutine holds its
// count: Wait already waits for that goroutine, and now for fn as well.
// Called anywhere else, or after the caller gave its count back
// (Release), it is Go.
func (g *Group) GoFrom(fn func()) bool { return g.start(fn, true) }

func (g *Group) start(fn func(), fromMember bool) bool {
	sh := &Share{wg: &g.wg}
	g.mu.Lock()
	if g.abandoning.Load() {
		g.mu.Unlock()
		return false
	}
	if g.closing {
		var caller *Share
		if fromMember {
			caller = g.byID[ID()]
		}
		// The caller's count, held, keeps the counter above zero: the
		// Add below cannot race with Wait.
		if caller == nil || caller.given.Load() {
			g.mu.Unlock()
			return false
		}
	}
	g.wg.Add(1)
	g.mu.Unlock()
	go func() {
		id := ID()
		if id != 0 {
			g.record(id, sh)
		}
		defer func() {
			if id != 0 {
				g.mu.Lock()
				delete(g.byID, id)
				g.mu.Unlock()
			}
			if sh.abandoned.Load() {
				g.running.Add(-1)
			}
			sh.done()
		}()
		fn()
	}()
	return true
}

// record makes the goroutine id stand for sh.
func (g *Group) record(id uint64, sh *Share) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byID == nil {
		g.byID = make(map[uint64]*Share)
	}
	g.byID[id] = sh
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

// Wait waits until every goroutine of g has ended or given its count back.
// Call Stop first.
func (g *Group) Wait() { g.wg.Wait() }

// Release gives back the count of the calling goroutine when it is one of
// g's, or stands for one (Adopt), so that a wait on g does not wait for
// itself. It returns that goroutine's share, nil when there is none: the
// component may have to end what that goroutine would have ended, since
// it cannot while it waits for the code that called Release.
func (g *Group) Release() *Share {
	sh := g.Current()
	if sh != nil {
		sh.done()
	}
	return sh
}

// Current returns the share of the calling goroutine, nil when it is not
// one of g's (Go never records identifier 0).
func (g *Group) Current() *Share {
	id := ID()
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.byID[id]
}

// Adopt makes the calling goroutine stand for sh until the returned
// function is called: Release called on it gives back sh's count.
func (g *Group) Adopt(sh *Share) (leave func()) {
	id := ID()
	if id == 0 || sh == nil {
		return func() {}
	}
	g.record(id, sh)
	return func() {
		g.mu.Lock()
		delete(g.byID, id)
		g.mu.Unlock()
	}
}

// Call runs fn, the application's code, on a goroutine of its own
// (guard.Call) and waits for it. That goroutine stands for the caller's,
// so that fn may call the component's Close as the caller could. Once g
// abandons (WaitFor), Call stops waiting, and starts nothing: the Result
// then has Abandoned set. A call it stopped waiting for is counted as
// abandoned until fn returns, one not started as discarded.
func (g *Group) Call(fn func()) guard.Result { return g.call(fn, false, nil) }

// CallLive is Call that also starts nothing, counted as discarded, on a
// goroutine of g that gave its count back (Release): one on which the
// component's Close was called, which that Close no longer waits for.
func (g *Group) CallLive(fn func()) guard.Result { return g.call(fn, true, nil) }

// CallWithin is Call that also stops waiting when deadline is closed: fn
// is then counted as abandoned (Abandonment) until it returns, as at the
// bound of WaitFor, and the caller goes on.
func (g *Group) CallWithin(deadline <-chan struct{}, fn func()) guard.Result {
	return g.call(fn, false, deadline)
}

func (g *Group) call(fn func(), live bool, deadline <-chan struct{}) guard.Result {
	if g.Skip() {
		return guard.Result{Abandoned: true}
	}
	sh := g.Current()
	if sh != nil {
		if live && sh.given.Load() {
			g.discarded.Add(1)
			return guard.Result{Abandoned: true}
		}
		sh.calling.Add(1)
		defer sh.calling.Add(-1)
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
		defer g.Adopt(sh)()
		fn()
	}, g.stopped(), deadline)
	if r.Abandoned {
		g.total.Add(1)
		g.running.Add(1 - int64(state.Swap(2)))
	}
	return r
}

// Done returns a channel closed when g abandons (WaitFor).
func (g *Group) Done() <-chan struct{} { return g.stopped() }

// Park marks the goroutine of sh as waiting in the library's own code for
// something that ends, or for Done: WaitFor's abandonment does not give its
// count back, and waits for it to end instead. Unpark undoes it. Both do
// nothing on a nil Share.
func (sh *Share) Park() {
	if sh != nil {
		sh.calling.Add(1)
	}
}

// Unpark undoes Park.
func (sh *Share) Unpark() {
	if sh != nil {
		sh.calling.Add(-1)
	}
}

// Abandoning reports whether g has abandoned (WaitFor). A goroutine of g
// that sees it set starts none of the application's code and ends.
func (g *Group) Abandoning() bool { return g.abandoning.Load() }

// Skip reports whether g has abandoned (WaitFor), and then counts the
// application's code the caller does not run as discarded.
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

// Abandon abandons g at once, as WaitFor does at its bound, for code the
// owner waited for outside g (a Call made from a goroutine that is not one
// of g's). It reports how many goroutines of g it abandoned.
func (g *Group) Abandon() int { return g.abandon() }

// WaitFor is Wait bounded by d. When some goroutine of g has not ended by
// then, g abandons: the goroutines waiting in Call stop waiting, and the
// others give their count back and are counted as abandoned until they
// end. WaitFor returns when the rest have ended, and reports how many it
// abandoned. Call Stop first.
func (g *Group) WaitFor(d time.Duration) (abandoned int) {
	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return 0
	case <-t.C:
	}
	abandoned = g.abandon()
	<-done
	return abandoned
}

// WaitForTail is WaitFor for a group with a tail: a goroutine that gave
// its count back (Release) and ends only after the others, once closeTail
// was called, such as the one that delivers what the others queued. It
// waits for the others, then calls closeTail and waits for tail to be
// closed, both within d. At d it abandons as WaitFor does; closeTail is
// called and tail waited for in any case.
func (g *Group) WaitForTail(d time.Duration, closeTail func(), tail <-chan struct{}) (abandoned int) {
	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		abandoned = g.abandon()
		<-done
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

// abandon makes g stop waiting, as WaitFor describes.
// abandonHook, when set (by tests), runs once the group is abandoning and
// before abandon examines its goroutines.
var abandonHook func()

func (g *Group) abandon() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	first := g.abandoning.CompareAndSwap(false, true)
	if abandonHook != nil {
		abandonHook()
	}
	// The goroutines are examined before the waiting ones are told to
	// stop (g.stop): a Call that stops waiting is counted by call, and
	// once it no longer waits its goroutine must not look like one left
	// in the application's code.
	n := 0
	for _, sh := range g.byID {
		// A goroutine that stands for another's share (Adopt) appears
		// twice; the share is given back once.
		if sh.given.Load() || sh.calling.Load() > 0 || !sh.abandoned.CompareAndSwap(false, true) {
			continue
		}
		g.running.Add(1)
		g.total.Add(1)
		n++
		sh.done()
	}
	if first {
		if g.stop == nil {
			g.stop = make(chan struct{})
		}
		close(g.stop)
	}
	return n
}

// Abandonment counts what g abandoned: the executions of the
// application's code it stopped waiting for that have not ended yet
// (running), those it ever stopped waiting for (total), and the calls of
// the application's code not started once it had (discarded). An
// execution is a goroutine of g that runs such code itself, or a Call
// whose function had not returned when its caller stopped waiting.
func (g *Group) Abandonment() (running int, total, discarded uint64) {
	return int(g.running.Load()), g.total.Load(), g.discarded.Load()
}
