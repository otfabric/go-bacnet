// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"time"

	"github.com/otfabric/go-bacnet/server/object"
)

// PollBound is how long housekeeping waits for one object's Poll. A Poll
// that has not returned by then goes on by itself, with its context ended,
// so that nothing it still allows is applied; housekeeping goes on
// with the next object, and gives this one no tick until its Poll
// returned (PollsOverrun, PollsSkipped).
const PollBound = time.Second

// housekeeping gives the objects their tick (Poller), one pass for each
// second the timekeeping goroutine hands it. It runs none of the
// application's code itself: each Poll, and so a Schedule's writes (the
// BeforeWrite hook) and a Trend Log's source, runs on a runner goroutine,
// bounded by PollBound (s.polls). A pass that outlasts a second costs the
// ticks it overlaps (TicksSkipped), nothing else.
func (s *Server) housekeeping() {
	defer s.polls.end()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-s.pollKick:
			s.poll(now)
		}
	}
}

// poll gives each Poller its tick at now.
func (s *Server) poll(now time.Time) {
	for _, id := range s.dev.ObjectIdentifiers() {
		if s.ctx.Err() != nil {
			return
		}
		o, ok := s.dev.Object(id)
		if !ok {
			continue
		}
		p, ok := o.(object.Poller)
		if !ok {
			continue
		}
		s.polls.call(id, func(ctx context.Context) { p.Poll(ctx, now, s.dev) })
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
