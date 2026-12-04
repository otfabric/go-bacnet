// SPDX-License-Identifier: MIT

package goid

import (
	"testing"
	"testing/synctest"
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
