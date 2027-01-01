// SPDX-License-Identifier: MIT

package group

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/internal/guard"
)

// After Stop, GoFrom starts a goroutine for a goroutine of the group, and
// Wait waits for both; Go refuses, and so does GoFrom once no goroutine of
// the group is left.
func TestGroupGoFromAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		if !g.GoFrom(func() {}) {
			t.Fatal("GoFrom refused before Stop")
		}
		stopped := make(chan struct{})
		child := make(chan struct{})
		childStarted := make(chan bool)
		if !g.Go(func() {
			<-stopped
			childStarted <- g.GoFrom(func() { <-child })
		}) {
			t.Fatal("Go refused before Stop")
		}
		g.Stop()
		if g.Go(func() {}) {
			t.Fatal("Go started a goroutine after Stop")
		}
		close(stopped)
		if !<-childStarted {
			t.Fatal("GoFrom refused a goroutine of the group")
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
		if g.GoFrom(func() {}) {
			t.Fatal("GoFrom started a goroutine once the group had none left")
		}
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

// At the bound, WaitFor abandons the application's code a goroutine runs
// itself (Inline), counted until it returns; a goroutine that waits in
// Call stops waiting and ends, its call counted until it returns; and
// Call, Inline and Skip start nothing more, counted as discarded, and
// neither do Go and GoFrom.
func TestGroupWaitForAbandons(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		inline := make(chan struct{})
		inCall := make(chan struct{})
		entered := make(chan struct{}, 2)
		var callResult guard.Result
		g.Go(func() {
			g.Inline(func() {
				entered <- struct{}{}
				<-inline
			})
			if g.Call(func() { t.Error("Call ran after the group abandoned") }).Abandoned != true {
				t.Error("Call after abandonment not reported as abandoned")
			}
			if g.Inline(func() { t.Error("Inline ran after the group abandoned") }) {
				t.Error("Inline after abandonment reported as run")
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
		if r, tot, d := g.Abandonment(); r != 0 || tot != 2 || d != 3 {
			t.Fatalf("after release: running %d total %d discarded %d, want 0 2 3", r, tot, d)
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

// A goroutine that waits for Done in the library's own code is not
// abandoned: WaitFor waits for it to end. One that does not end once the
// group abandoned runs code the library did not mark: WaitFor waits for it
// once more within its bound, and counts it as abandoned until it ends.
func TestGroupWaitForLibraryCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		gate := make(chan struct{})
		g.Go(func() { <-g.Done() })
		g.Go(func() { <-gate })
		g.Go(func() { g.Inline(func() { <-gate }) })
		g.Stop()
		start := time.Now()
		if n := g.WaitFor(time.Second); n != 1 {
			t.Fatalf("abandoned %d, want 1 (the one inside Inline)", n)
		}
		if d := time.Since(start); d != 2*time.Second {
			t.Fatalf("WaitFor took %v, want both bounds", d)
		}
		if r, tot, _ := g.Abandonment(); r != 2 || tot != 2 {
			t.Fatalf("running %d total %d, want 2 2", r, tot)
		}
		close(gate)
		synctest.Wait()
		if r, tot, _ := g.Abandonment(); r != 0 || tot != 2 {
			t.Fatalf("running %d total %d, want 0 2", r, tot)
		}
	})
}

// The end of a goroutine abandoned inside Inline does not take a stray, one
// left in code the library did not mark, off running, and the other way
// round: each is counted until it ends itself.
func TestGroupCountsStraysApart(t *testing.T) {
	for _, strayFirst := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var g Group
			stray, inline := make(chan struct{}), make(chan struct{})
			g.Go(func() { <-stray })
			g.Go(func() { g.Inline(func() { <-inline }) })
			g.Stop()
			g.WaitFor(time.Second)
			first, second := inline, stray
			if strayFirst {
				first, second = stray, inline
			}
			for i, gate := range []chan struct{}{first, second} {
				if r, tot, _ := g.Abandonment(); r != 2-i || tot != 2 {
					t.Errorf("stray first %v, %d ended: running %d total %d, want %d 2", strayFirst, i, r, tot, 2-i)
				}
				close(gate)
				synctest.Wait()
			}
			if r, tot, _ := g.Abandonment(); r != 0 || tot != 2 {
				t.Errorf("stray first %v, both ended: running %d total %d, want 0 2", strayFirst, r, tot)
			}
		})
	}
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
	// tail returns a goroutine that is not one of g's and ends once
	// closed; it delivers through g's Call while gate is open.
	type tailer struct {
		closed chan struct{}
		done   chan struct{}
	}
	tail := func(g *Group, work func()) tailer {
		tl := tailer{closed: make(chan struct{}), done: make(chan struct{})}
		go func() {
			defer close(tl.done)
			<-tl.closed
			g.Call(work)
		}()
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
			g.Go(func() { g.Inline(func() { <-gate }) })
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

// A goroutine inside Inline that waits in CallInline is counted once when
// the group abandons: as the call, not also as inside Inline. Back inside
// Inline once the wait ended, it is not waited for, and the end of Inline
// takes it off running. Outside Inline, CallInline is Call; once the group
// abandoned, it runs nothing.
func TestGroupCallInline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		if r := g.CallInline(func() {}); !r.Returned {
			t.Fatalf("CallInline outside Inline: %+v", r)
		}
		gate := make(chan struct{})
		after := make(chan struct{})
		entered := make(chan struct{})
		res := make(chan guard.Result, 1)
		g.Go(func() {
			g.Inline(func() {
				res <- g.CallInline(func() {
					close(entered)
					<-gate
				})
				<-after // the application's code after the call
			})
		})
		<-entered
		g.Stop()
		start := time.Now()
		if n := g.WaitFor(time.Second); n != 0 {
			t.Fatalf("abandoned %d inside Inline, want 0: it waited in CallInline", n)
		}
		if d := time.Since(start); d != time.Second {
			t.Fatalf("WaitFor took %v, want the bound", d)
		}
		if r := <-res; !r.Abandoned {
			t.Fatalf("CallInline: %+v", r)
		}
		if r, tot, _ := g.Abandonment(); r != 2 || tot != 1 {
			t.Fatalf("running %d total %d, want 2 1: the call, and the Inline it returned to", r, tot)
		}
		close(gate)
		close(after)
		synctest.Wait()
		if r, tot, _ := g.Abandonment(); r != 0 || tot != 1 {
			t.Fatalf("after release: running %d total %d, want 0 1", r, tot)
		}
		if r := g.CallInline(func() { t.Error("CallInline ran after abandonment") }); !r.Abandoned {
			t.Fatalf("CallInline after abandonment: %+v", r)
		}
		if _, _, d := g.Abandonment(); d != 1 {
			t.Fatalf("discarded %d, want 1", d)
		}
	})
}

// Final runs the application's code that releases what a goroutine holds
// also once the group abandoned, and is then waited for as the library's
// own code; before, it is counted as Inline is.
func TestGroupFinal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		ran := 0
		g.Final(func() { ran++ })
		gate := make(chan struct{})
		g.Go(func() { g.Inline(func() { <-gate }) })
		g.Stop()
		g.WaitFor(time.Second)
		g.Final(func() { ran++ })
		if ran != 2 {
			t.Fatalf("Final ran %d times, want 2", ran)
		}
		if _, tot, d := g.Abandonment(); tot != 1 || d != 0 {
			t.Fatalf("total %d discarded %d, want 1 0: Final after abandonment is not counted", tot, d)
		}
		close(gate)
	})
}

// Release runs the code that releases what the owner holds also once the
// group abandoned, and waits for it as long as its caller says: code left
// then is counted until it ends.
func TestGroupRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g Group
		after := func(d time.Duration) <-chan time.Time { return time.After(d) }
		if r := g.Release(func() { time.Sleep(time.Second) })(after(2 * time.Second)); !r.Returned {
			t.Fatalf("result %+v", r)
		}
		g.Abandon()
		done := g.Release(func() {})
		synctest.Wait()
		if r := done(after(0)); !r.Returned {
			t.Fatalf("after abandonment: %+v", r)
		}
		r := g.Release(func() { panic("close failed") })(after(time.Second))
		if err := ReleaseError("x", r); r.Returned || r.Abandoned || err.Error() != "x: Close did not return normally: close failed" {
			t.Fatalf("%+v: %v", r, err)
		}
		if n, tot, _ := g.Abandonment(); n != 0 || tot != 0 {
			t.Fatalf("running %d total %d", n, tot)
		}
		gate := make(chan struct{})
		r = g.Release(func() { <-gate })(after(time.Second))
		if err := ReleaseError("x", r); !r.Abandoned || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%+v: %v", r, err)
		}
		if n, tot, _ := g.Abandonment(); n != 1 || tot != 1 {
			t.Fatalf("running %d total %d, want 1 1", n, tot)
		}
		close(gate)
		synctest.Wait()
		if n, tot, _ := g.Abandonment(); n != 0 || tot != 1 {
			t.Fatalf("running %d total %d, want 0 1", n, tot)
		}
	})
}

// The code Release runs is not seen as called from the application's code,
// unless Release was called from it, on another goroutine too; OnRelease
// is true there for the group that releases only.
func TestGroupReleaseOnCallback(t *testing.T) {
	var g, other Group
	in := func() (callback, own, foreign bool) {
		g.Release(func() { callback, own, foreign = guard.OnCallback(), g.OnRelease(), other.OnRelease() })(nil)
		return callback, own, foreign
	}
	if callback, own, foreign := in(); callback || !own || foreign {
		t.Errorf("OnCallback %v, OnRelease %v, of another group %v; want false, true, false", callback, own, foreign)
	}
	guard.Call(func() {
		if callback, _, _ := in(); !callback {
			t.Error("OnCallback false in a Release called from a callback")
		}
	})
	if g.OnRelease() {
		t.Error("OnRelease on the test's goroutine")
	}
}

// Pending: code whose wait ended before it started never runs; code whose
// wait ended while it ran is held (hold) until it ends (release), in that
// order however it ends; code that ended before the wait did is neither.
func TestPending(t *testing.T) {
	t.Run("wait ended before the start", func(t *testing.T) {
		var p Pending
		var calls []string
		if p.End(func() { calls = append(calls, "hold") }, func() { calls = append(calls, "release") }) {
			t.Fatal("End reported code that had not started as run")
		}
		p.Run(func() { calls = append(calls, "fn") })
		if len(calls) != 0 {
			t.Fatalf("calls %v, want none", calls)
		}
	})
	t.Run("ended before the wait", func(t *testing.T) {
		var p Pending
		var calls []string
		p.Run(func() { calls = append(calls, "fn") })
		if !p.End(func() { calls = append(calls, "hold") }, func() { calls = append(calls, "release") }) {
			t.Fatal("End reported code that ran as not run")
		}
		if len(calls) != 1 || calls[0] != "fn" {
			t.Fatalf("calls %v, want [fn]", calls)
		}
	})
	for _, ending := range []struct {
		name string
		end  func()
	}{
		{"returns", func() {}},
		{"panics", func() { panic("code") }},
		{"Goexit", runtime.Goexit},
	} {
		t.Run("wait ended while it ran, "+ending.name, func(t *testing.T) {
			var p Pending
			var mu sync.Mutex
			var calls []string
			record := func(s string) func() {
				return func() { mu.Lock(); calls = append(calls, s); mu.Unlock() }
			}
			entered, gate := make(chan struct{}), make(chan struct{})
			done := make(chan guard.Result)
			go func() {
				done <- guard.Call(func() {
					p.Run(func() {
						close(entered)
						<-gate
						record("fn")()
						ending.end()
					})
				})
			}()
			<-entered
			if !p.End(record("hold"), record("release")) {
				t.Fatal("End reported running code as not run")
			}
			close(gate)
			<-done
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"hold", "fn", "release"}; !slices.Equal(calls, want) {
				t.Fatalf("calls %v, want %v", calls, want)
			}
		})
	}
}
