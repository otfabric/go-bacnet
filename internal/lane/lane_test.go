// SPDX-License-Identifier: MIT

package lane

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
)

func TestLaneDeliversInOrderAndCountsWhatItDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		l := New(2, func(fn func()) { calls++; fn() })
		type got struct {
			n    int
			lost uint64
		}
		var seen []got
		add := func(n int) bool {
			return l.Submit(func(lost uint64) { l.Call(func() { seen = append(seen, got{n, lost}) }) })
		}
		if !add(1) || !add(2) {
			t.Fatal("Submit refused within the limit")
		}
		if add(3) || add(4) {
			t.Fatal("Submit accepted beyond the limit")
		}
		if l.Len() != 2 || l.Dropped() != 2 {
			t.Fatalf("Len %d Dropped %d", l.Len(), l.Dropped())
		}
		done := make(chan struct{})
		go func() { l.Run(); close(done) }()
		synctest.Wait()
		if !add(5) {
			t.Fatal("Submit refused after Run emptied the queue")
		}
		synctest.Wait()
		l.Close()
		<-done
		want := []got{{1, 0}, {2, 0}, {5, 2}}
		if len(seen) != len(want) {
			t.Fatalf("delivered %+v, want %+v", seen, want)
		}
		for i := range want {
			if seen[i] != want[i] {
				t.Fatalf("delivered %+v, want %+v", seen, want)
			}
		}
		if calls != 3 {
			t.Fatalf("call ran %d times, want 3", calls)
		}
		if add(6) || l.Dropped() != 3 {
			t.Fatalf("Submit after Close: Dropped %d", l.Dropped())
		}
	})
}

func TestLaneCloseDeliversWhatIsQueued(t *testing.T) {
	l := New(0, nil)
	if l.limit != DefaultLimit {
		t.Fatalf("limit %d", l.limit)
	}
	n := 0
	for range 3 {
		l.Submit(func(uint64) { l.Call(func() { n++ }) })
	}
	l.Close()
	l.Run()
	if n != 3 {
		t.Fatalf("delivered %d, want 3", n)
	}
}

func TestLaneDiscard(t *testing.T) {
	l := New(4, nil)
	ran := false
	l.Submit(func(uint64) { ran = true })
	l.Submit(func(uint64) { ran = true })
	if n := l.Discard(); n != 2 || l.Dropped() != 2 {
		t.Fatalf("Discard %d Dropped %d", n, l.Dropped())
	}
	l.Run()
	if ran {
		t.Fatal("a discarded entry ran")
	}
}

func TestLaneContext(t *testing.T) {
	if FromContext(context.Background()) != nil {
		t.Fatal("a Lane from an empty context")
	}
	l := New(1, nil)
	if FromContext(WithContext(context.Background(), l)) != l {
		t.Fatal("the Lane did not come back")
	}
}

// TestLaneReservedPlaces: the reserved places are not taken by Submit, one
// key takes its share of them only, they keep their place in the order,
// and they are given back when delivered or discarded.
func TestLaneReservedPlaces(t *testing.T) {
	l := New(1, nil)
	l.Reserve(16) // a share of 2
	var order []string
	add := func(name string) func(uint64) { return func(uint64) { order = append(order, name) } }
	if !l.Submit(add("g1")) || l.Submit(add("g2")) {
		t.Fatal("Submit beyond its limit, or refused within it")
	}
	if !l.SubmitReserved("a", add("a1")) || !l.SubmitReserved("a", add("a2")) {
		t.Fatal("a key refused within its share")
	}
	if l.SubmitReserved("a", add("a3")) {
		t.Fatal("a key beyond its share")
	}
	if !l.SubmitReserved("b", add("b1")) {
		t.Fatal("another key refused")
	}
	if l.Dropped() != 2 {
		t.Fatalf("Dropped %d", l.Dropped())
	}
	l.Close()
	l.Run()
	if got := fmt.Sprint(order); got != "[g1 a1 a2 b1]" {
		t.Fatalf("order %s", got)
	}
	if l.general != 0 || l.reserved != 0 || len(l.held) != 0 {
		t.Fatalf("places not given back: %d %d %v", l.general, l.reserved, l.held)
	}

	l = New(1, nil)
	l.Reserve(1) // a share of 1, the whole reserve
	l.SubmitReserved("a", add("x"))
	if l.SubmitReserved("b", add("y")) {
		t.Fatal("beyond the reserve")
	}
	l.Submit(add("z"))
	if n := l.Discard(); n != 2 || l.reserved != 0 || l.general != 0 || len(l.held) != 0 {
		t.Fatalf("Discard %d, places %d %d %v", n, l.general, l.reserved, l.held)
	}
}

// TestLaneSubmitWithin: the entries of SubmitWithin take at most their part
// of the places, the others stay free for Submit, and the part is given back
// when they are delivered or discarded.
func TestLaneSubmitWithin(t *testing.T) {
	l := New(4, nil)
	var order []string
	add := func(name string) func(uint64) {
		return func(lost uint64) { order = append(order, fmt.Sprint(name, lost)) }
	}
	if !l.SubmitWithin(2, add("w1")) || !l.SubmitWithin(2, add("w2")) || l.SubmitWithin(2, add("w3")) {
		t.Fatal("SubmitWithin beyond its part, or refused within it")
	}
	if !l.Submit(add("a")) || !l.Submit(add("b")) || l.Submit(add("c")) || l.SubmitWithin(9, add("w4")) {
		t.Fatal("beyond the limit, or refused within it")
	}
	if l.Dropped() != 3 {
		t.Fatalf("Dropped %d", l.Dropped())
	}
	l.Close()
	l.Run()
	if got := fmt.Sprint(order); got != "[w10 w20 a1 b0]" {
		t.Fatalf("order %s", got)
	}
	if l.within != 0 || l.general != 0 {
		t.Fatalf("places not given back: %d %d", l.within, l.general)
	}
	l = New(4, nil)
	l.SubmitWithin(1, add("x"))
	if l.Discard() != 1 || l.within != 0 {
		t.Fatalf("places %d after Discard", l.within)
	}
}
