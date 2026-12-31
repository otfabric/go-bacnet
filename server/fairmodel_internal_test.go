// SPDX-License-Identifier: MIT

package server

import (
	"math/rand/v2"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
)

type modelWork struct{ src, id int }

// modelSource is source i of the model; 0 has no share.
func modelSource(i int) netip.Prefix {
	if i == 0 {
		return netip.Prefix{}
	}
	return src(byte(i))
}

// modelTakeable counts what the takers may take now, by the definition.
// Hold q.mu.
func modelTakeable(q *fairQueue[modelWork]) (n int) {
	for s, fs := range q.sources {
		c := len(fs.queue)
		if q.runShare > 0 && s.IsValid() {
			c = min(c, max(0, q.runShare-fs.running))
		}
		n += c
	}
	return n
}

// TestFairQueueModel compares fairQueue with a model of what it promises,
// over random queues and operations: which work is queued and why another is
// not, how much waits, that no source runs more than its running share, that
// no goroutine waits while a work may be taken, and that each work queued
// runs once.
func TestFairQueueModel(t *testing.T) {
	for seed := range uint64(300) {
		synctest.Test(t, func(t *testing.T) { runFairQueueModel(t, seed) })
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

func runFairQueueModel(t *testing.T, seed uint64) {
	r := rand.New(rand.NewPCG(seed, 1))
	takers := 1 + r.IntN(8)
	limit := []int{0, 0, 1, 2, 5, 16}[r.IntN(6)]
	runShare := r.IntN(4)
	share := max(1, limit/8+r.IntN(2))
	bindAt := []int{0, limit / 2}[r.IntN(2)]
	withRunning := r.IntN(3) == 0
	q := newFairQueue[modelWork](takers, limit, share, bindAt, runShare, withRunning)
	done := make(chan struct{})
	var mu sync.Mutex
	running := make(map[modelWork]chan bool) // true: again before finish
	var order []modelWork
	for range takers {
		go func() {
			for {
				s, w, ok := q.next(done)
				if !ok {
					return
				}
				end := make(chan bool)
				mu.Lock()
				running[w] = end
				order = append(order, w)
				mu.Unlock()
				if <-end {
					q.again(s, modelWork{w.src, w.id + 1_000_000})
				}
				q.finish(s)
			}
		}()
	}
	queued, continued, ended := 0, 0, 0
	// endOne ends the running work that started first, or a later one.
	endOne := func(again bool) bool {
		mu.Lock()
		var end chan bool
		var which modelWork
		for _, w := range order {
			if running[w] != nil && (end == nil || r.IntN(2) == 0) {
				which, end = w, running[w]
			}
		}
		delete(running, which)
		mu.Unlock()
		if end == nil {
			return false
		}
		ended++
		if again {
			continued++
		}
		end <- again
		synctest.Wait()
		return true
	}
	againWaits := 0 // continuations keep their place beyond the limit
	check := func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		takeable, n := modelTakeable(q), 0
		for s, fs := range q.sources {
			n += len(fs.queue)
			if runShare > 0 && s.IsValid() && fs.running > runShare {
				t.Errorf("a source runs %d works, share %d", fs.running, runShare)
			}
		}
		if n != q.queued || q.idle > 0 && takeable > 0 {
			t.Errorf("queued %d, counted %d; %d goroutines wait while %d works may be taken", q.queued, n, q.idle, takeable)
		}
		behind := 0 // the first behind a source's running works
		if runShare > 0 {
			behind = takers / runShare
		}
		waiting := q.queued - min(takeable, q.idle)
		if waiting > limit+behind+againWaits {
			t.Errorf("%d works wait, limit %d", waiting, limit)
		}
		if waiting <= limit {
			againWaits = 0
		}
	}
	synctest.Wait()
	for id := range 120 {
		if r.IntN(10) >= 6 {
			again := r.IntN(3) == 0
			if endOne(again) && again {
				againWaits++
			}
			check()
			continue
		}
		s := r.IntN(5)
		q.mu.Lock()
		takeable, idle := modelTakeable(q), q.idle
		waiting := q.queued - min(takeable, idle)
		var ran, queue int
		if fs := q.sources[modelSource(s)]; fs != nil {
			ran, queue = fs.running, len(fs.queue)
		}
		q.mu.Unlock()
		held := queue
		if withRunning {
			held += ran
		}
		atOnce := idle > takeable && (queue == 0 || runShare == 0 || s == 0 || ran+queue < runShare)
		wantOver := !atOnce && s != 0 && ran+queue > 0 && waiting >= bindAt && held >= share
		want := atOnce || !wantOver && waiting < limit
		ok, over := q.push(modelSource(s), modelWork{s, id})
		if ok != want || over != wantOver {
			t.Errorf("work of source %d: queued %v, over its share %v, want %v, %v", s, ok, over, want, wantOver)
		}
		if ok {
			queued++
		}
		synctest.Wait()
		check()
	}
	for endOne(false) {
		check()
	}
	if q.len() != 0 || q.holders() != 0 || ended != queued+continued {
		t.Errorf("%d queued and %d sources left; %d works ended, want %d", q.len(), q.holders(), ended, queued+continued)
	}
	close(done)
}
