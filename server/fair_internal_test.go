// SPDX-License-Identifier: MIT

package server

import (
	"net/netip"
	"testing"
	"testing/synctest"
)

func src(n byte) netip.Prefix {
	return sourceOf(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 2, 0, n}), 47808))
}

// take takes the next work, which must be queued.
func take(t *testing.T, q *fairQueue[int]) (netip.Prefix, int) {
	t.Helper()
	s, w, ok := q.next(nil)
	if !ok {
		t.Fatal("nothing taken")
	}
	return s, w
}

// The sources take turns, one work each, in the order their turns came;
// within a source the works keep their order.
func TestFairQueueTurns(t *testing.T) {
	q := newFairQueue[int](2, 64, 8, 0, 0, false)
	for i := range 4 {
		q.push(src(1), 10+i)
	}
	q.push(src(2), 20)
	q.push(src(3), 30)
	q.push(src(2), 21)
	var got []int
	for range 7 {
		s, w := take(t, q)
		got = append(got, w)
		q.finish(s)
	}
	want := []int{10, 20, 30, 11, 21, 12, 13}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("taken %v, want %v", got, want)
		}
	}
	if n := q.holders(); n != 0 {
		t.Fatalf("%d sources still held", n)
	}
	if n := q.held(src(1)); n != 0 {
		t.Fatalf("a source without work holds %d", n)
	}
}

// The next work is that of the source with the fewest works running.
func TestFairQueueFewestRunningFirst(t *testing.T) {
	q := newFairQueue[int](2, 64, 8, 0, 0, false)
	q.push(src(1), 10)
	q.push(src(1), 11)
	q.push(src(1), 12)
	s1, _ := take(t, q) // source 1 runs one
	q.push(src(2), 20)
	if _, w := take(t, q); w != 20 {
		t.Fatalf("took %d, want source 2's: source 1 has one running", w)
	}
	if _, w := take(t, q); w != 11 {
		t.Fatalf("took %d, want 11", w)
	}
	q.push(src(2), 21)
	q.push(src(3), 30)
	// Running: source 1 two, source 2 one; source 3 none.
	if _, w := take(t, q); w != 30 {
		t.Fatalf("took %d, want source 3's", w)
	}
	q.finish(s1)
	q.finish(s1)
	// Source 1 has none running, source 2 one.
	if _, w := take(t, q); w != 12 {
		t.Fatalf("took %d, want source 1's", w)
	}
}

// A source holds at most its share, counting what runs when withRunning
// is set; a source that is not valid holds none. The queue holds at most
// limit works.
func TestFairQueueShareAndLimit(t *testing.T) {
	for _, withRunning := range []bool{false, true} {
		q := newFairQueue[int](2, 5, 2, 0, 0, withRunning)
		for i := range 2 {
			if ok, over := q.push(src(1), i); !ok || over {
				t.Fatalf("push %d: %v %v", i, ok, over)
			}
		}
		if ok, over := q.push(src(1), 2); ok || !over {
			t.Fatalf("over the share: queued %v, over %v", ok, over)
		}
		s, _ := take(t, q)
		ok, over := q.push(src(1), 3)
		if ok == withRunning || over != withRunning {
			t.Fatalf("withRunning %v, one running: queued %v, over %v", withRunning, ok, over)
		}
		q.finish(s)
		for q.len() < 5 {
			if ok, over := q.push(netip.Prefix{}, 0); !ok || over {
				t.Fatalf("no source: queued %v, over %v", ok, over)
			}
		}
		if ok, over := q.push(src(2), 9); ok || over {
			t.Fatalf("full queue: queued %v, over %v", ok, over)
		}
		if n := q.held(netip.Prefix{}); n <= 2 {
			t.Fatalf("no source: %d held, want past the share", n)
		}
	}
}

// next takes nothing once done is closed, and the work stays queued.
func TestFairQueueNextAfterDone(t *testing.T) {
	q := newFairQueue[int](2, 4, 4, 0, 0, false)
	done := make(chan struct{})
	close(done)
	if _, _, ok := q.next(done); ok {
		t.Fatal("taken from an empty queue")
	}
	q.push(src(1), 1)
	for range 10 {
		if _, _, ok := q.next(done); ok {
			t.Fatal("taken once done")
		}
	}
	if _, w := take(t, q); w != 1 {
		t.Fatalf("took %d", w)
	}
	q.finish(netip.Prefix{}) // a source without work: nothing to count
}

// A work a goroutine waiting in next takes at once holds no share: a
// source over its share is refused only for work that would wait.
func TestFairQueueIdleTakesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newFairQueue[int](2, 8, 1, 0, 0, false)
		got := make(chan int, 2)
		for range 2 {
			go func() {
				_, w, _ := q.next(nil)
				got <- w
			}()
		}
		synctest.Wait()
		// Each push finds a goroutine waiting that has not taken a work
		// yet, whichever of them has run meanwhile: both are queued
		// whatever the share.
		for i := range 2 {
			if ok, over := q.push(src(1), i); !ok || over {
				t.Fatalf("push %d with goroutines waiting: queued %v, over %v", i, ok, over)
			}
		}
		synctest.Wait()
		if a, b := <-got, <-got; a+b != 1 {
			t.Fatalf("taken %d and %d, want 0 and 1", a, b)
		}
		// None waits now: the source holds its share of one, then no more.
		if ok, over := q.push(src(1), 2); !ok || over {
			t.Fatalf("push within the share with none waiting: queued %v, over %v", ok, over)
		}
		if ok, over := q.push(src(1), 3); ok || !over {
			t.Fatalf("push over the share with none waiting: queued %v, over %v", ok, over)
		}
	})
}

// Below bindAt works waiting, a source is not held to its share.
func TestFairQueueShareBindsAt(t *testing.T) {
	q := newFairQueue[int](2, 8, 1, 4, 0, false)
	for i := range 4 {
		if ok, over := q.push(src(1), i); !ok || over {
			t.Fatalf("push %d below bindAt: queued %v, over %v", i, ok, over)
		}
	}
	if ok, over := q.push(src(1), 4); ok || !over {
		t.Fatalf("push at bindAt: queued %v, over %v", ok, over)
	}
	if ok, over := q.push(src(2), 0); !ok || over {
		t.Fatalf("another source at bindAt: queued %v, over %v", ok, over)
	}
}
