// SPDX-License-Identifier: MIT

package goid

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/internal/guard"
)

// Release on a goroutine of the group, or on one that stands for it
// (Call), gives back its count, so that Wait does not wait for it; on any
// other goroutine it gives back nothing.
func TestGroupRelease(t *testing.T) {
	var g Group
	if g.Release() != nil {
		t.Fatal("Release on a goroutine of no group returned a share")
	}
	entered := make(chan *Share)
	gate := make(chan struct{})
	if !g.Go(func() {
		entered <- g.Current()
		<-gate
	}) {
		t.Fatal("Go refused before Stop")
	}
	sh := <-entered
	if sh == nil {
		t.Fatal("no share on the group's goroutine")
	}
	released := make(chan *Share)
	if !g.Go(func() { g.Call(func() { released <- g.Release() }) }) {
		t.Fatal("Go refused before Stop")
	}
	if got := <-released; got == nil || got == sh {
		t.Fatalf("Release from Call returned %p, want the calling goroutine's share", got)
	}
	if !g.Stop() || g.Stop() {
		t.Fatal("Stop: want true once, then false")
	}
	if g.Go(func() {}) {
		t.Fatal("Go started a goroutine after Stop")
	}
	close(gate)
	g.Wait()
}

// Call on a goroutine of no group runs the function on a goroutine that
// stands for none: Release there returns nil.
func TestGroupCallOutsideTheGroup(t *testing.T) {
	var g Group
	var got *Share
	r := g.Call(func() { got = g.Release() })
	if !r.Returned || got != nil {
		t.Fatalf("Call: %+v, Release %p", r, got)
	}
}

// After Stop, GoFrom starts a goroutine for a goroutine of the group that
// holds its count, and Wait waits for both; it refuses on a goroutine of no
// group and on one that gave its count back.
func TestGroupGoFromAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		if !g.GoFrom(func() {}) {
			t.Fatal("GoFrom refused before Stop")
		}
		stopped := make(chan struct{})
		child := make(chan struct{})
		childStarted := make(chan bool)
		afterRelease := make(chan bool)
		if !g.Go(func() {
			<-stopped
			childStarted <- g.GoFrom(func() { <-child })
			g.Release()
			afterRelease <- g.GoFrom(func() {})
		}) {
			t.Fatal("Go refused before Stop")
		}
		g.Stop()
		if g.GoFrom(func() {}) {
			t.Fatal("GoFrom started a goroutine for a goroutine of no group after Stop")
		}
		close(stopped)
		if !<-childStarted {
			t.Fatal("GoFrom refused a goroutine of the group that holds its count")
		}
		if <-afterRelease {
			t.Fatal("GoFrom started a goroutine after the caller gave its count back")
		}
		waited := make(chan struct{})
		go func() {
			g.Wait()
			close(waited)
		}()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("Wait returned before the goroutine GoFrom started ended")
		default:
		}
		close(child)
		<-waited
	})
}

// WaitFor returns at once when every goroutine has ended, and abandons
// nothing.
func TestGroupWaitForInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		g.Go(func() { time.Sleep(time.Second) })
		g.Stop()
		if n := g.WaitFor(5 * time.Second); n != 0 {
			t.Fatalf("abandoned %d", n)
		}
		if r, tot, d := g.Abandonment(); r != 0 || tot != 0 || d != 0 {
			t.Fatalf("abandonment %d %d %d", r, tot, d)
		}
		if g.Skip() {
			t.Fatal("Skip before any abandonment")
		}
	})
}

// At the bound, WaitFor abandons the goroutine that runs the application's
// code itself, counted until it ends; one that waits in Call stops waiting
// and ends, its call counted until it returns; and Call and Skip start
// nothing more, counted as discarded, and neither do Go and GoFrom.
func TestGroupWaitForAbandons(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		inline := make(chan struct{})
		inCall := make(chan struct{})
		entered := make(chan struct{}, 2)
		var callResult guard.Result
		g.Go(func() {
			entered <- struct{}{}
			<-inline
			if g.Call(func() { t.Error("Call ran after the group abandoned") }).Abandoned != true {
				t.Error("Call after abandonment not reported as abandoned")
			}
		})
		g.Go(func() {
			callResult = g.Call(func() {
				entered <- struct{}{}
				<-inCall
			})
		})
		<-entered
		<-entered
		g.Stop()
		start := time.Now()
		if n := g.WaitFor(5 * time.Second); n != 1 {
			t.Fatalf("abandoned %d, want 1 (the inline one)", n)
		}
		if d := time.Since(start); d != 5*time.Second {
			t.Fatalf("WaitFor took %v", d)
		}
		if !callResult.Abandoned || callResult.String() != "abandoned" {
			t.Fatalf("waiting Call: %+v", callResult)
		}
		// The inline goroutine and the call whose wait was abandoned.
		if r, tot, _ := g.Abandonment(); r != 2 || tot != 2 {
			t.Fatalf("running %d total %d, want 2 2", r, tot)
		}
		if !g.Skip() || !g.Abandoning() {
			t.Fatal("Skip or Abandoning false after abandonment")
		}
		if g.GoFrom(func() {}) {
			t.Fatal("GoFrom started a goroutine after abandonment")
		}
		close(inline)
		close(inCall)
		synctest.Wait()
		if r, tot, d := g.Abandonment(); r != 0 || tot != 2 || d != 2 {
			t.Fatalf("after release: running %d total %d discarded %d, want 0 2 2", r, tot, d)
		}
	})
}

// A call that returns just as its wait is abandoned is counted once at
// most and not left running: whichever of the two comes second accounts
// for it.
func TestGroupCallAbandonedAfterReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		gate := make(chan struct{})
		entered := make(chan struct{})
		res := make(chan guard.Result, 1)
		g.Go(func() { res <- g.Call(func() { close(entered); <-gate }) })
		<-entered
		g.Stop()
		g.WaitFor(time.Second)
		if r := <-res; !r.Abandoned {
			t.Fatalf("Call: %+v", r)
		}
		close(gate)
		synctest.Wait()
		if r, tot, _ := g.Abandonment(); r != 0 || tot != 1 {
			t.Fatalf("running %d total %d, want 0 1", r, tot)
		}
	})
}

// WaitFor abandons a goroutine that never called Call.
func TestGroupWaitForAbandonsWithoutCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		gate := make(chan struct{})
		g.Go(func() { <-gate })
		g.Stop()
		if n := g.WaitFor(time.Second); n != 1 {
			t.Fatalf("abandoned %d", n)
		}
		close(gate)
		synctest.Wait()
		if r, tot, _ := g.Abandonment(); r != 0 || tot != 1 {
			t.Fatalf("running %d total %d, want 0 1", r, tot)
		}
	})
}

// A parked goroutine is not abandoned: WaitFor waits for it to see Done
// and end.
func TestGroupParked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		var nilShare *Share
		nilShare.Park()
		nilShare.Unpark()
		gate := make(chan struct{})
		parked := make(chan struct{})
		g.Go(func() { <-gate })
		g.Go(func() {
			sh := g.Current()
			sh.Park()
			defer sh.Unpark()
			close(parked)
			<-g.Done()
		})
		<-parked
		g.Stop()
		if n := g.WaitFor(time.Second); n != 1 {
			t.Fatalf("abandoned %d, want 1 (not the parked one)", n)
		}
		close(gate)
		synctest.Wait()
		if r, tot, _ := g.Abandonment(); r != 0 || tot != 1 {
			t.Fatalf("running %d total %d, want 0 1", r, tot)
		}
	})
}

// Once a goroutine gave its count back (Release, as a Close called on it
// does), CallLive starts nothing more on it, and counts it as discarded;
// Call still does.
func TestGroupCallLiveAfterRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		var live, plain atomic.Bool
		got := make(chan guard.Result, 1)
		g.Go(func() {
			if r := g.CallLive(func() { g.Release() }); !r.Returned {
				t.Errorf("CallLive before Release: %+v", r)
			}
			g.Call(func() { plain.Store(true) })
			got <- g.CallLive(func() { live.Store(true) })
		})
		g.Stop()
		g.Wait()
		if r := <-got; live.Load() || !r.Abandoned || !plain.Load() {
			t.Fatalf("after Release: CallLive ran %v (%+v), Call ran %v", live.Load(), r, plain.Load())
		}
		if _, _, d := g.Abandonment(); d != 1 {
			t.Fatalf("discarded %d, want 1", d)
		}
	})
}

// A Call whose wait WaitFor abandons is counted once: its goroutine,
// which goes on once the wait ends, is not also counted as a goroutine
// left in the application's code.
func TestGroupWaitForCountsAnAbandonedCallOnce(t *testing.T) {
	const calls = 20
	var g Group
	release := make(chan struct{})
	var entered sync.WaitGroup
	entered.Add(calls)
	for range calls {
		g.Go(func() {
			g.Call(func() {
				entered.Done()
				<-release
			})
		})
	}
	entered.Wait()
	// Time for the goroutines that stop waiting to run before abandon
	// examines the group, were they told to.
	abandonHook = func() { time.Sleep(50 * time.Millisecond) }
	defer func() { abandonHook = nil }()
	g.Stop()
	g.WaitFor(10 * time.Millisecond)
	if _, total, _ := g.Abandonment(); total != calls {
		t.Errorf("total %d, want %d: a Call counted twice", total, calls)
	}
	close(release)
	deadline := time.Now().Add(10 * time.Second)
	for {
		running, _, _ := g.Abandonment()
		if running == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("running %d after every call returned", running)
		}
		time.Sleep(time.Millisecond)
	}
}

// Abandon stops a Call waited for from a goroutine that is not one of the
// group's, as WaitFor would at its bound.
func TestGroupAbandon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		release := make(chan struct{})
		entered := make(chan struct{})
		var r guard.Result
		done := make(chan struct{})
		go func() {
			r = g.Call(func() {
				close(entered)
				<-release
			})
			close(done)
		}()
		<-entered
		if n := g.Abandon(); n != 0 {
			t.Fatalf("Abandon abandoned %d goroutines of the group, want 0", n)
		}
		<-done
		if !r.Abandoned {
			t.Fatalf("Call after Abandon: %+v", r)
		}
		if running, total, _ := g.Abandonment(); running != 1 || total != 1 {
			t.Fatalf("running %d total %d, want 1 1", running, total)
		}
		close(release)
		synctest.Wait()
		if running, _, _ := g.Abandonment(); running != 0 {
			t.Fatalf("running %d after the call returned", running)
		}
	})
}

// CallWithin stops waiting at its deadline: the call is counted as
// abandoned until it returns, and the group goes on.
func TestGroupCallWithin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		gate := make(chan struct{})
		res := make(chan guard.Result, 1)
		g.Go(func() {
			d, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			res <- g.CallWithin(d.Done(), func() { <-gate })
		})
		if r := <-res; !r.Abandoned {
			t.Fatalf("CallWithin: %+v", r)
		}
		if r, tot, d := g.Abandonment(); r != 1 || tot != 1 || d != 0 || g.Abandoning() {
			t.Fatalf("running %d total %d discarded %d abandoning %v", r, tot, d, g.Abandoning())
		}
		close(gate)
		synctest.Wait()
		if r, tot, _ := g.Abandonment(); r != 0 || tot != 1 {
			t.Fatalf("after return: running %d total %d, want 0 1", r, tot)
		}
		if r := g.CallWithin(nil, func() {}); !r.Returned {
			t.Fatalf("CallWithin without a deadline: %+v", r)
		}
		g.Stop()
		if n := g.WaitFor(time.Second); n != 0 {
			t.Fatalf("abandoned %d", n)
		}
	})
}

// WaitForTail waits for the group, then for the tail once closeTail was
// called, within one bound; at the bound it abandons and still waits for
// the tail, which ends once it no longer waits for the application's code.
func TestGroupWaitForTail(t *testing.T) {
	// tail returns a goroutine that gave its count back and ends once
	// closed; it delivers through g's Call while gate is open.
	type tailer struct {
		closed chan struct{}
		done   chan struct{}
	}
	tail := func(g *Group, work func()) tailer {
		tl := tailer{closed: make(chan struct{}), done: make(chan struct{})}
		g.Go(func() {
			defer close(tl.done)
			g.Release()
			<-tl.closed
			g.Call(work)
		})
		return tl
	}
	t.Run("in time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var g Group
			g.Go(func() { time.Sleep(time.Second) })
			tl := tail(&g, func() { time.Sleep(time.Second) })
			g.Stop()
			start := time.Now()
			if n := g.WaitForTail(5*time.Second, func() { close(tl.closed) }, tl.done); n != 0 {
				t.Fatalf("abandoned %d", n)
			}
			if d := time.Since(start); d != 2*time.Second {
				t.Fatalf("WaitForTail took %v", d)
			}
		})
	})
	t.Run("tail past the bound", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var g Group
			gate := make(chan struct{})
			tl := tail(&g, func() { <-gate })
			g.Stop()
			start := time.Now()
			if n := g.WaitForTail(5*time.Second, func() { close(tl.closed) }, tl.done); n != 0 {
				t.Fatalf("abandoned %d", n)
			}
			if d := time.Since(start); d != 5*time.Second {
				t.Fatalf("WaitForTail took %v", d)
			}
			if r, tot, _ := g.Abandonment(); r != 1 || tot != 1 {
				t.Fatalf("running %d total %d, want 1 1", r, tot)
			}
			close(gate)
		})
	})
	t.Run("group past the bound", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var g Group
			gate := make(chan struct{})
			g.Go(func() { <-gate })
			tl := tail(&g, func() { t.Error("the tail delivered after abandonment") })
			g.Stop()
			start := time.Now()
			if n := g.WaitForTail(5*time.Second, func() { close(tl.closed) }, tl.done); n != 1 {
				t.Fatalf("abandoned %d, want 1", n)
			}
			if d := time.Since(start); d != 5*time.Second {
				t.Fatalf("WaitForTail took %v", d)
			}
			if _, _, d := g.Abandonment(); d != 1 {
				t.Fatalf("discarded %d, want 1", d)
			}
			close(gate)
		})
	})
}
