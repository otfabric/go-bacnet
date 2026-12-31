// SPDX-License-Identifier: MIT

// Package lane delivers the application's observation callbacks (an
// observer, a diagnostic function, a log handler, a BBMD's Observe) on a
// goroutine of their own, in order, so that the goroutines that read,
// accept, decide and keep time never wait for them.
//
// A Lane is bounded: Submit never waits. An entry that does not fit is
// dropped and counted, and the next entry accepted carries the number
// dropped just before it (lostBefore), so that a gap in the sequence the
// application sees is visible where it happened.
package lane

import (
	"context"
	"sync"
)

// DefaultLimit is the number of entries a Lane holds when its limit is not
// positive.
const DefaultLimit = 256

// Lane is a bounded, ordered queue of application callbacks and the
// delivery loop that runs them (Run). An entry runs the application's
// code through Call.
type Lane struct {
	call func(func())

	mu      sync.Mutex
	q       []entry
	limit   int
	general int // entries queued by Submit and SubmitWithin
	within  int // those of them queued by SubmitWithin
	// reserve places are taken only by SubmitReserved, at most share of
	// them by one key; reserved counts those queued, held by key.
	reserve  int
	share    int
	reserved int
	held     map[any]int
	lost     uint64 // dropped since the last entry accepted
	dropped  uint64 // dropped in all
	closed   bool
	wake     chan struct{}
}

type entry struct {
	fn   func(lostBefore uint64)
	lost uint64
	// key is the key of an entry SubmitReserved queued; reserved says it
	// was.
	key      any
	reserved bool
	within   bool // queued by SubmitWithin
}

// New returns a Lane that holds at most limit entries (DefaultLimit when
// limit is not positive). call is how the owner runs the application's
// code (Call): a group.Group's Call, so that the owner's Close may stop
// waiting for it. A nil call runs the code directly.
func New(limit int, call func(func())) *Lane {
	if limit <= 0 {
		limit = DefaultLimit
	}
	if call == nil {
		call = func(fn func()) { fn() }
	}
	return &Lane{call: call, limit: limit, wake: make(chan struct{}, 1)}
}

// Submit queues fn without waiting and reports whether it was queued. A
// full Lane, or one that was closed, drops fn and counts it. fn is called
// with the number of entries dropped just before it.
func (l *Lane) Submit(fn func(lostBefore uint64)) bool {
	l.mu.Lock()
	if l.closed || l.general >= l.limit {
		return l.drop()
	}
	l.accept(entry{fn: fn})
	return true
}

// SubmitWithin is Submit for the entries that together take at most n of
// the Lane's places: one that finds n of them queued is dropped and
// counted, so that the other places stay free for Submit.
func (l *Lane) SubmitWithin(n int, fn func(lostBefore uint64)) bool {
	l.mu.Lock()
	if l.closed || l.general >= l.limit || l.within >= n {
		return l.drop()
	}
	l.within++
	l.accept(entry{fn: fn, within: true})
	return true
}

// accept queues e, an entry of Submit or SubmitWithin, and unlocks l.
func (l *Lane) accept(e entry) {
	l.general++
	e.lost = l.lost
	l.q = append(l.q, e)
	l.lost = 0
	l.mu.Unlock()
	l.signal()
}

// drop counts an entry dropped and unlocks l; it reports false.
func (l *Lane) drop() bool {
	l.lost++
	l.dropped++
	l.mu.Unlock()
	return false
}

// Reserve sets aside n places, beyond the limit of New, that only
// SubmitReserved takes, at most max(1, n/8) of them for one key, so that
// the entries Submit queues never take them and one key never takes them
// all. Call it before the first Submit.
func (l *Lane) Reserve(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reserve, l.share = n, max(1, n/8)
	l.held = make(map[any]int)
}

// SubmitReserved is Submit into the places Reserve set aside, for key. It
// drops fn, and counts it, when they are full or key holds its share of
// them. The entry keeps its place in the order of all entries.
func (l *Lane) SubmitReserved(key any, fn func(lostBefore uint64)) bool {
	l.mu.Lock()
	if l.closed || l.reserved >= l.reserve || l.held[key] >= l.share {
		return l.drop()
	}
	l.reserved++
	l.held[key]++
	l.q = append(l.q, entry{fn: fn, lost: l.lost, key: key, reserved: true})
	l.lost = 0
	l.mu.Unlock()
	l.signal()
	return true
}

// release gives back the place of e, which left the queue; l.mu is held.
func (l *Lane) release(e entry) {
	if !e.reserved {
		l.general--
		if e.within {
			l.within--
		}
		return
	}
	l.reserved--
	if l.held[e.key]--; l.held[e.key] == 0 {
		delete(l.held, e.key)
	}
}

func (l *Lane) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// Run delivers the queued entries one at a time, in the order they were
// queued, until Close was called and nothing is left. It has one caller.
func (l *Lane) Run() {
	for {
		l.mu.Lock()
		if len(l.q) == 0 {
			closed := l.closed
			l.mu.Unlock()
			if closed {
				return
			}
			<-l.wake
			continue
		}
		e := l.q[0]
		l.q[0] = entry{}
		l.q = l.q[1:]
		l.release(e)
		l.mu.Unlock()
		e.fn(e.lost)
	}
}

// Call runs fn, the application's code an entry delivers to, the way the
// owner runs it.
func (l *Lane) Call(fn func()) { l.call(fn) }

// Close makes Submit drop every later entry. Run delivers what is queued
// and returns.
func (l *Lane) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.signal()
}

// Discard closes the Lane and drops what is still queued, counted as
// dropped; it returns how many entries it dropped.
func (l *Lane) Discard() int {
	l.mu.Lock()
	n := len(l.q)
	l.dropped += uint64(n)
	for _, e := range l.q {
		l.release(e)
	}
	l.q = nil
	l.closed = true
	l.mu.Unlock()
	l.signal()
	return n
}

// Undelivered counts as dropped an entry that Run took and whose code the
// owner did not start.
func (l *Lane) Undelivered() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropped++
}

// Dropped returns how many entries the Lane dropped in all.
func (l *Lane) Dropped() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dropped
}

// Len returns how many entries are queued.
func (l *Lane) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.q)
}

type ctxKey struct{}

// WithContext returns ctx carrying l, for code of another package of the
// module (a BBMD) that runs on the owner's goroutine and must queue its
// observations rather than call them.
func WithContext(ctx context.Context, l *Lane) context.Context {
	return context.WithValue(ctx, ctxKey{}, l)
}

// FromContext returns the Lane ctx carries, or nil.
func FromContext(ctx context.Context) *Lane {
	l, _ := ctx.Value(ctxKey{}).(*Lane)
	return l
}
