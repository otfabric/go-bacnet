// SPDX-License-Identifier: MIT

package server

import (
	"net/netip"
	"slices"
	"sync"
)

// fairQueue queues work by source (sourceOf) for the goroutines that run
// it. Each takes the work of the source that has the fewest works running,
// and among those the source whose turn is next: sources take turns, one
// work each. A source runs at most runShare works at a time; its other
// work waits while other sources' work is taken. One source's work,
// however slow its code, then delays another source's by no more than the
// work already running, whatever it queued.
type fairQueue[W any] struct {
	mu sync.Mutex
	// limit is how many works wait at most, beyond those the goroutines
	// waiting in next take at once; share how many one source
	// holds at most once bindAt works wait: queued ones, and running ones
	// too when withRunning is set. runShare is how many works of one source
	// run at most at a time (0: no limit). A source that is not valid holds
	// no share and has no running share.
	limit, share, bindAt, runShare int
	withRunning                    bool
	queued                         int
	// idle counts the goroutines waiting in next: as many works as there
	// are of them are taken at once, and hold no share while queued.
	idle    int
	sources map[netip.Prefix]*fairSource[W]
	// turn are the sources with queued work, the next turn first.
	turn []netip.Prefix
	// wake wakes a goroutine waiting in next once a work was queued or one
	// ended; it looks again for one it may take.
	wake chan struct{}
}

// fairSource is the work of one source: queued, oldest first, and how
// many of its works run.
type fairSource[W any] struct {
	queue   []W
	running int
}

// newFairQueue returns a queue for takers goroutines.
func newFairQueue[W any](takers, limit, share, bindAt, runShare int, withRunning bool) *fairQueue[W] {
	return &fairQueue[W]{
		limit:       limit,
		share:       share,
		bindAt:      bindAt,
		runShare:    runShare,
		withRunning: withRunning,
		sources:     make(map[netip.Prefix]*fairSource[W]),
		wake:        make(chan struct{}, takers),
	}
}

// push queues w, work of src. It reports false when src holds its share
// and bindAt works wait (overShare true), or when limit works wait. A work
// that a goroutine waiting in next takes at once is not refused at the
// share.
func (q *fairQueue[W]) push(src netip.Prefix, w W) (queued, overShare bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	fs := q.sources[src]
	if fs != nil && src.IsValid() && q.queued >= q.idle && q.queued >= q.bindAt && q.heldLocked(fs) >= q.share {
		return false, true
	}
	if q.queued >= q.limit+q.idle {
		return false, false
	}
	if fs == nil {
		fs = &fairSource[W]{}
		q.sources[src] = fs
	}
	if len(fs.queue) == 0 {
		q.turn = append(q.turn, src)
	}
	fs.queue = append(fs.queue, w)
	q.queued++
	q.signalLocked()
	return true, false
}

func (q *fairQueue[W]) heldLocked(fs *fairSource[W]) int {
	if q.withRunning {
		return len(fs.queue) + fs.running
	}
	return len(fs.queue)
}

// signalLocked wakes a goroutine waiting in next, if there is one.
func (q *fairQueue[W]) signalLocked() {
	if q.idle == 0 {
		return
	}
	select {
	case q.wake <- struct{}{}:
	default: // as many wakes are pending as goroutines may wait
	}
}

// next waits for a work it may take until done is closed, and takes it:
// the caller runs it, then calls finish. ok is false once done is closed;
// nothing is taken then.
func (q *fairQueue[W]) next(done <-chan struct{}) (src netip.Prefix, w W, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		select {
		case <-done:
			return src, w, false
		default:
		}
		if at := q.pickLocked(); at >= 0 {
			return q.takeLocked(at)
		}
		q.idle++
		q.mu.Unlock()
		select {
		case <-done:
		case <-q.wake:
		}
		q.mu.Lock()
		q.idle--
	}
}

// pickLocked returns the index in turn of the source whose work is taken
// next, or -1 when every source with queued work runs its running share.
func (q *fairQueue[W]) pickLocked() int {
	at := -1
	for i, s := range q.turn {
		fs := q.sources[s]
		if q.runShare > 0 && s.IsValid() && fs.running >= q.runShare {
			continue
		}
		if at < 0 || fs.running < q.sources[q.turn[at]].running {
			at = i
		}
	}
	return at
}

func (q *fairQueue[W]) takeLocked(at int) (netip.Prefix, W, bool) {
	src := q.turn[at]
	fs := q.sources[src]
	w := fs.queue[0]
	var zero W
	fs.queue[0] = zero
	fs.queue = fs.queue[1:]
	fs.running++
	q.queued--
	q.turn = slices.Delete(q.turn, at, at+1)
	if len(fs.queue) > 0 {
		q.turn = append(q.turn, src) // its next work waits for the others' turn
	}
	return src, w, true
}

// finish counts the end of a work of src that next returned.
func (q *fairQueue[W]) finish(src netip.Prefix) {
	q.mu.Lock()
	defer q.mu.Unlock()
	fs := q.sources[src]
	if fs == nil {
		return
	}
	fs.running--
	if len(fs.queue) > 0 {
		q.signalLocked() // its work may be taken now
	} else if fs.running <= 0 {
		delete(q.sources, src)
	}
}

// held reports how many works src holds (its share).
func (q *fairQueue[W]) held(src netip.Prefix) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	if fs := q.sources[src]; fs != nil {
		return q.heldLocked(fs)
	}
	return 0
}

// holders reports how many sources have work queued or running.
func (q *fairQueue[W]) holders() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.sources)
}

// len reports how many works are queued.
func (q *fairQueue[W]) len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.queued
}
