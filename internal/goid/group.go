// SPDX-License-Identifier: MIT

package goid

import (
	"sync"
	"sync/atomic"

	"github.com/otfabric/go-bacnet/internal/guard"
)

// Group counts the goroutines a component (a server, a BACnet/SC node or
// hub function) started and knows each by its goroutine identifier, so
// that the component's Close can leave out the one it is called on. It is
// the transitional form of a reentrant Close: Close called from the
// application's code that such a goroutine runs gives back that
// goroutine's count instead of waiting for it.
//
// The zero Group is ready to use.
type Group struct {
	wg      sync.WaitGroup
	mu      sync.Mutex
	byID    map[uint64]*Share
	closing bool
}

// Share is the count one goroutine holds in its Group.
type Share struct {
	wg    *sync.WaitGroup
	once  sync.Once
	given atomic.Bool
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
// so that fn may call the component's Close as the caller could.
func (g *Group) Call(fn func()) guard.Result {
	sh := g.Current()
	return guard.Call(func() {
		defer g.Adopt(sh)()
		fn()
	})
}
