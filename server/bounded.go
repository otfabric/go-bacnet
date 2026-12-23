// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/server/object"
)

// boundedCalls runs calls into objects' code (Poll, EvaluateEvents) for
// one goroutine of the server, its owner, which runs none of that code
// itself. Each call runs on a runner goroutine, one at a time; the owner
// waits for it up to bound. A call that has not returned by then goes on
// by itself: the owner leaves the runner to it, counts it (overrun) and
// gives the object no call until it returned (skipped), so that code that
// blocks delays only its own object. Only the owner calls call and end.
type boundedCalls struct {
	s     *Server
	name  string // the callback, for diagnostics
	bound time.Duration
	// again, when set, is called once a call the owner left at the bound
	// has returned, with its object.
	again func(bacnet.ObjectIdentifier)

	r     *runner
	timer clock.Timer
	// cancel ends the context of the current call at the bound. When the
	// call returns before, its context goes on until the bound: the code
	// may have handed it to a goroutine of its own.
	cancel context.CancelFunc

	mu sync.Mutex
	// busy are the objects whose call the owner left and that has not
	// returned.
	busy    map[bacnet.ObjectIdentifier]struct{}
	overrun atomic.Uint64
	skipped atomic.Uint64
}

// runner is the goroutine that runs the calls of a boundedCalls. At the
// bound the owner leaves it to its call, and it ends once that returns.
type runner struct {
	jobs chan runJob
	// done receives, once a call the owner waits for has ended, whether it
	// ended the runner (runtime.Goexit).
	done chan bool
	// state of the current call: 0 running, 1 ended, 2 the owner went on
	// without it. Changed with boundedCalls.mu held.
	state int
}

type runJob struct {
	id bacnet.ObjectIdentifier
	fn func()
}

// call runs fn, the code of the object id, and waits for it up to the
// bound; it skips, and counts, an object whose earlier call it left. Once
// Close began it starts nothing. fn's context ends at the bound and
// with Close, not when fn returns.
func (b *boundedCalls) call(id bacnet.ObjectIdentifier, fn func(ctx context.Context)) {
	b.mu.Lock()
	_, busy := b.busy[id]
	b.mu.Unlock()
	if busy {
		b.skipped.Add(1)
		return
	}
	if b.r == nil {
		if b.r = b.newRunner(); b.r == nil {
			return // Close began
		}
	}
	if b.timer == nil {
		b.timer = b.s.clock.NewTimer(b.bound)
	} else {
		b.timer.Reset(b.bound)
	}
	r := b.r
	r.state = 0
	// The deadline is on the context package's clock; what ends the call is
	// the owner's timer, which cancels it (reachedBound). The context of a
	// call that returned gives back its timer at that deadline, at most a
	// bound later, or with the server's context.
	var ctx context.Context
	ctx, b.cancel = context.WithTimeout(b.s.ctx, b.bound)
	r.jobs <- runJob{id: id, fn: func() { fn(ctx) }}
	var ended, left bool
	select {
	case ended = <-r.done:
		stopTimer(b.timer)
	case <-b.timer.C():
		// Close does not cut this wait short: it ends at the bound.
		ended, left = b.reachedBound(r, id)
	}
	if ended || left {
		b.r = nil
	}
}

// reachedBound is the owner's part when the call r runs reached the bound:
// unless the call ended meanwhile, the owner leaves r to it, marks the
// object busy, counts and reports it, and reports left. ended reports
// whether a call that ended meanwhile ended the runner.
func (b *boundedCalls) reachedBound(r *runner, id bacnet.ObjectIdentifier) (ended, left bool) {
	b.mu.Lock()
	if r.state != 0 {
		b.mu.Unlock()
		return <-r.done, false
	}
	r.state = 2
	b.cancel()
	if b.busy == nil {
		b.busy = make(map[bacnet.ObjectIdentifier]struct{})
	}
	b.busy[id] = struct{}{}
	b.mu.Unlock()
	n := b.overrun.Add(1)
	b.s.report(diag.KindCallback, b.name+" did not return within its bound: the object gets no call until it does", map[string]any{"callback": b.name, "object": id.String(), "overrun": n})
	close(r.jobs) // the runner ends once the call returns
	return false, true
}

// end ends the runner that waits for a call.
func (b *boundedCalls) end() {
	if b.r != nil {
		close(b.r.jobs)
		b.r = nil
	}
	if b.timer != nil {
		stopTimer(b.timer)
	}
}

func (b *boundedCalls) newRunner() *runner {
	r := &runner{jobs: make(chan runJob), done: make(chan bool, 1)}
	if !b.s.spawn(func() { b.runCalls(r) }) {
		return nil
	}
	return r
}

// runCalls runs the calls the owner hands r until the owner goes on
// without one, or ends r.
func (b *boundedCalls) runCalls(r *runner) {
	for j := range r.jobs {
		if !b.runCall(r, j) {
			return
		}
	}
}

// runCall runs one call and reports whether the runner takes the next.
func (b *boundedCalls) runCall(r *runner, j runJob) (next bool) {
	returned := false
	defer func() {
		b.mu.Lock()
		waited := r.state == 0
		if waited {
			r.state = 1
		} else {
			delete(b.busy, j.id)
		}
		b.mu.Unlock()
		if waited {
			r.done <- !returned
		} else if b.again != nil {
			b.again(j.id)
		}
		next = waited && returned
	}()
	// One object that does not return normally does not keep the others
	// from their call.
	b.s.guard(b.name, map[string]any{"object": j.id.String()}, j.fn)
	returned = true
	return
}

// stopTimer stops t and empties its channel.
func stopTimer(t clock.Timer) {
	if !t.Stop() {
		select {
		case <-t.C():
		default:
		}
	}
}

// objectPackage is the import path of package object.
var objectPackage = reflect.TypeFor[object.Base]().PkgPath()

// libraryObject reports whether o is one of package object's own types,
// whose methods are the library's code, not an application's type (one
// that embeds a type of package object included).
func libraryObject(o object.Object) bool {
	t := reflect.TypeOf(o)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.PkgPath() == objectPackage
}
