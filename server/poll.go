// SPDX-License-Identifier: MIT

package server

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/server/object"
)

// PollBound is how long housekeeping waits for one object's Poll. A Poll
// that has not returned by then goes on by itself; housekeeping goes on
// with the next object, and gives this one no tick until its Poll
// returned (PollsOverrun, PollsSkipped).
const PollBound = time.Second

// pollState is what housekeeping and the Poll calls it stopped waiting for
// share: the objects whose Poll still runs, and the counts.
type pollState struct {
	mu sync.Mutex
	// busy are the objects whose Poll housekeeping stopped waiting for and
	// that has not returned.
	busy    map[bacnet.ObjectIdentifier]struct{}
	overrun atomic.Uint64
	skipped atomic.Uint64
}

// pollRunner is the goroutine that runs the objects' Poll for
// housekeeping, one call at a time. Housekeeping waits for each call up to
// PollBound; at the bound it leaves the runner to that call, which ends
// the runner once it returns, and starts another for the next object.
type pollRunner struct {
	jobs chan pollJob
	// done receives, once a call housekeeping waits for has ended,
	// whether it ended the runner (runtime.Goexit).
	done chan bool
	// state of the current call: 0 running, 1 ended, 2 housekeeping went
	// on without it. Changed with pollState.mu held.
	state int
}

type pollJob struct {
	id  bacnet.ObjectIdentifier
	p   object.Poller
	now time.Time
}

// housekeeping gives the objects their tick (Poller), one pass for each
// second the timekeeping goroutine hands it. It runs none of the
// application's code itself: each Poll, and so a Schedule's writes (the
// BeforeWrite hook) and a Trend Log's source, runs on a runner goroutine,
// bounded by PollBound. A pass that outlasts a second costs the ticks it
// overlaps (TicksSkipped), nothing else.
func (s *Server) housekeeping() {
	var r *pollRunner
	t := s.clock.NewTimer(PollBound)
	stopTimer(t)
	defer func() {
		stopTimer(t)
		if r != nil {
			close(r.jobs)
		}
	}()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-s.pollKick:
			r = s.poll(now, r, t)
		}
	}
}

// poll gives each Poller its tick at now, waiting for each up to
// PollBound, and returns the runner that is free for the next pass (nil
// when there is none).
func (s *Server) poll(now time.Time, r *pollRunner, t clock.Timer) *pollRunner {
	for _, id := range s.dev.ObjectIdentifiers() {
		if s.ctx.Err() != nil {
			return r
		}
		o, ok := s.dev.Object(id)
		if !ok {
			continue
		}
		p, ok := o.(object.Poller)
		if !ok {
			continue
		}
		s.polls.mu.Lock()
		_, busy := s.polls.busy[id]
		s.polls.mu.Unlock()
		if busy {
			s.polls.skipped.Add(1)
			continue
		}
		if r == nil {
			if r = s.newPollRunner(); r == nil {
				return nil // Close began
			}
		}
		r.state = 0
		r.jobs <- pollJob{id: id, p: p, now: now}
		t.Reset(PollBound)
		var ended, left bool
		select {
		case ended = <-r.done:
			stopTimer(t)
		case <-t.C():
			ended, left = s.overrun(r, id)
		case <-s.ctx.Done():
			stopTimer(t)
			return r // Close waits for the call within its bound
		}
		if ended || left {
			r = nil
		}
	}
	return r
}

// overrun is housekeeping's part when the call r runs reached PollBound:
// unless the call ended meanwhile, housekeeping leaves r to it, marks the
// object busy, counts and reports it, and reports left. ended reports
// whether a call that ended meanwhile ended the runner.
func (s *Server) overrun(r *pollRunner, id bacnet.ObjectIdentifier) (ended, left bool) {
	s.polls.mu.Lock()
	if r.state != 0 {
		s.polls.mu.Unlock()
		return <-r.done, false
	}
	r.state = 2
	if s.polls.busy == nil {
		s.polls.busy = make(map[bacnet.ObjectIdentifier]struct{})
	}
	s.polls.busy[id] = struct{}{}
	s.polls.mu.Unlock()
	n := s.polls.overrun.Add(1)
	s.report(diag.KindCallback, "Poll did not return within its bound: the object gets no tick until it does", map[string]any{"callback": "Poller.Poll", "object": id.String(), "overrun": n})
	close(r.jobs) // the runner ends once the call returns
	return false, true
}

func (s *Server) newPollRunner() *pollRunner {
	r := &pollRunner{jobs: make(chan pollJob), done: make(chan bool, 1)}
	if !s.spawn(func() { s.runPolls(r) }) {
		return nil
	}
	return r
}

// runPolls runs the Poll calls housekeeping hands r until housekeeping
// goes on without one, or closes r.jobs.
func (s *Server) runPolls(r *pollRunner) {
	for j := range r.jobs {
		if !s.runPoll(r, j) {
			return
		}
	}
}

// runPoll runs one Poll and reports whether the runner takes the next.
func (s *Server) runPoll(r *pollRunner, j pollJob) (next bool) {
	returned := false
	defer func() {
		s.polls.mu.Lock()
		waited := r.state == 0
		if waited {
			r.state = 1
		} else {
			delete(s.polls.busy, j.id)
		}
		s.polls.mu.Unlock()
		if waited {
			r.done <- !returned
		}
		next = waited && returned
	}()
	// One object that does not return normally does not keep the others
	// from their tick.
	s.guard("Poller.Poll", map[string]any{"object": j.id.String()}, func() { j.p.Poll(s.ctx, j.now, s.dev) })
	returned = true
	return
}

// stopTimer stops t and empties its channel.
func stopTimer(t clock.Timer) {
	if !t.Stop() {
		select {
		case <-t.C():
		default:
		}
	}
}

// TicksSkipped reports how many of the once-a-second ticks of the
// objects (Poller) were not given because the previous pass of Poll calls
// had not ended.
func (s *Server) TicksSkipped() uint64 { return s.ticksSkipped.Load() }

// PollsOverrun reports how many Poll calls housekeeping stopped waiting
// for at PollBound.
func (s *Server) PollsOverrun() uint64 { return s.polls.overrun.Load() }

// PollsSkipped reports how many ticks objects did not get because their
// previous Poll, which housekeeping stopped waiting for, had not returned.
func (s *Server) PollsSkipped() uint64 { return s.polls.skipped.Load() }
