// SPDX-License-Identifier: MIT

package lane

import (
	"context"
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
