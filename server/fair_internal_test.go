// SPDX-License-Identifier: MIT

package server

import (
	"net/netip"
	"sync"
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

// holdTakers starts n goroutines that take the works of q and hold each
// until release is closed. The function it returns reports how many works
// of a source were taken so far.
func holdTakers(q *fairQueue[int], n int, done, release <-chan struct{}) func(netip.Prefix) int {
	var mu sync.Mutex
	taken := make(map[netip.Prefix]int)
	for range n {
		go func() {
			for {
				s, _, ok := q.next(done)
				if !ok {
					return
				}
				mu.Lock()
				taken[s]++
				mu.Unlock()
				<-release
				q.finish(s)
			}
		}()
	}
	return func(s netip.Prefix) int {
		mu.Lock()
		defer mu.Unlock()
		return taken[s]
	}
}

// The places the waiting goroutines give are for work they may take: a
// source that runs its running share does not use them up, and other
// sources' work is queued and taken while goroutines wait.
func TestFairQueueIdleCreditRespectsRunShare(t *testing.T) {
	t.Run("no places", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			q := newFairQueue[int](4, 0, 1, 0, 1, false)
			done, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			defer close(done)
			taken := holdTakers(q, 4, done, release)
			synctest.Wait()
			admitted := 0
			for i := range 4 {
				if ok, _ := q.push(src(1), i); ok {
					admitted++
				}
				synctest.Wait()
			}
			for n := byte(2); n <= 4; n++ {
				if ok, over := q.push(src(n), 0); !ok || over {
					t.Fatalf("source %d with goroutines waiting: queued %v, over %v", n, ok, over)
				}
				synctest.Wait()
				if taken(src(n)) != 1 {
					t.Fatalf("source %d's work not taken", n)
				}
			}
			if admitted != 2 || taken(src(1)) != 1 {
				t.Fatalf("source 1: %d admitted, %d running, want 2 and 1: one waits behind the running one", admitted, taken(src(1)))
			}
			// None waits any more, and there is no place.
			if ok, over := q.push(src(5), 0); ok || over {
				t.Fatalf("with every goroutine busy: queued %v, over %v", ok, over)
			}
		})
	})
	t.Run("fewer places than goroutines", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			q := newFairQueue[int](64, 16, 2, 8, 8, false)
			done, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			defer close(done)
			taken := holdTakers(q, 64, done, release)
			synctest.Wait()
			// All at once, whichever goroutines have run meanwhile.
			admitted := 0
			for i := range 100 {
				if ok, _ := q.push(src(1), i); ok {
					admitted++
				}
			}
			synctest.Wait()
			if n := taken(src(1)); n != 8 || admitted != 16 || q.len() != 8 {
				t.Fatalf("source 1: %d admitted, %d running, %d queued; want 16, 8 and half of the queue", admitted, n, q.len())
			}
			for n := byte(2); n <= 8; n++ {
				for i := range 8 {
					if ok, over := q.push(src(n), i); !ok || over {
						t.Fatalf("source %d's work %d: queued %v, over %v", n, i, ok, over)
					}
				}
			}
			synctest.Wait()
			for n := byte(2); n <= 8; n++ {
				if taken(src(n)) != 8 {
					t.Fatalf("source %d runs %d, want 8", n, taken(src(n)))
				}
			}
		})
	})
}

// A work is answered before its goroutine calls finish, so the next one of
// a source that sends one at a time may come while the source still runs
// its running share: with a goroutine idle it is queued, also without
// places, and taken once the first ends.
func TestFairQueueNextWorkBeforeFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newFairQueue[int](4, 0, 1, 0, 1, false)
		done, release := make(chan struct{}), make(chan struct{})
		end := sync.OnceFunc(func() { close(release) })
		defer end()
		defer close(done)
		taken := holdTakers(q, 4, done, release)
		synctest.Wait()
		for i := range 2 {
			if ok, over := q.push(src(1), i); !ok || over {
				t.Fatalf("work %d with goroutines waiting: queued %v, over %v", i, ok, over)
			}
			synctest.Wait()
		}
		if n := taken(src(1)); n != 1 {
			t.Fatalf("%d run, want the running share of 1", n)
		}
		end()
		synctest.Wait()
		if n := taken(src(1)); n != 2 || q.holders() != 0 {
			t.Fatalf("%d taken, %d sources left", n, q.holders())
		}
	})
}
