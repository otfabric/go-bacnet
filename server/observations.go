// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// ObservationQueue is how many entries each of the server's two
// observation queues holds: the facts (WithObserver and a BBMD's Observe)
// wait in one, the diagnostics (WithDiagnosticFunc, WithLogger) in the
// other, each for a delivery goroutine of its own, so that diagnostics and
// log records, however many and however slow their consumer, take no place
// of a fact and hold up none. An entry that finds its queue full is
// dropped and counted (FactsDropped, ObservationsDropped), and the next one
// delivered from that queue says how many were dropped just before it
// (Fact.LostBefore, Diagnostic.LostBefore, the log attribute lost_before).
const ObservationQueue = lane.DefaultLimit

// PasswordFactQueue is how many FactPassword the queue of the facts holds
// beyond ObservationQueue, in places no other fact takes. One source (an
// IPv4 address, or an IPv6 /64, of the datagram's sender) takes at most an
// eighth of them (4): a password check whose fact does not fit fails (see
// WithObserver), so the checks of one address leave places to the others.
// That binds only a sender that does not forge its address, which over UDP
// it can: the checks of 8 addresses take every place, and until the observer
// has received some of them every check fails. A slow observer is enough for
// that; it need not have stopped.
const PasswordFactQueue = 32

// startObservations sets up the delivery of facts and diagnostics, each on
// a goroutine of its own: the observer and a BBMD's Observe on one, the
// diagnostic function and the logger's handler on the other, one call at a
// time on each, in the order the server reported to it. No other goroutine
// of the server waits for them, nor one of the two for the other.
//
// The server's context carries the lane of the facts (lane.WithContext),
// so that a BBMD (WithBBMD) queues its facts there: every context the
// server hands to the BBMD derives from it.
func (s *Server) startObservations() {
	cfg := s.cfg
	s.diag = diag.Discard{}
	if cfg.observer != nil || cfg.bbmd != nil {
		s.facts = lane.New(ObservationQueue, func(fn func()) {
			if s.deliveryCall(fn).skipped {
				s.facts.Undelivered()
			}
		})
		s.facts.Reserve(PasswordFactQueue)
		s.ctx = lane.WithContext(s.ctx, s.facts)
		s.factsDone = run(s.facts)
	}
	if cfg.diagFn != nil || cfg.logger != nil {
		s.lane = lane.New(ObservationQueue, func(fn func()) { s.deliveryCall(fn) })
		deliver := newDiagDelivery(cfg.logger, cfg.diagFn, s.deliveryCall)
		s.diag = diag.Func(func(e diag.Event) {
			s.lane.Submit(func(lost uint64) {
				if !deliver(e, lost) {
					s.lane.Undelivered()
				}
			})
		})
		s.laneDone = run(s.lane)
	}
	s.startCreations()
}

// run starts the delivery goroutine of l and returns the channel closed
// when it has ended.
func run(l *lane.Lane) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Run()
	}()
	return done
}

// deliveryCall runs fn, the application's code an observation is delivered
// to, on a goroutine of its own that Close stops waiting for at its bound.
func (s *Server) deliveryCall(fn func()) (r callResult) {
	g := s.gr.Call(fn)
	return callResult{returned: g.Returned, abandoned: g.Abandoned, skipped: g.Skipped, how: g.String(), stack: g.Stack}
}

// callResult is how the application's code an observation was delivered
// to ended.
type callResult struct {
	returned, abandoned bool
	// skipped: not called, because Close had abandoned the server's code.
	skipped bool
	how     string
	stack   []byte
}

// failed reports whether the code did not return normally (and was not
// abandoned by Close).
func (r callResult) failed() bool { return !r.returned && !r.abandoned }

// closeObservations ends the delivery of facts, creations and diagnostics once the
// server's other goroutines have stopped: what is queued is delivered
// until deadline, and what is left then is dropped. Once Close abandoned
// the server's code (called from that code), nothing more is delivered.
//
// The diagnostics end last: an observer or an AfterCreate hook that failed
// reports one. All queues are delivered meanwhile, so that a consumer of the one that does
// not return costs the other nothing before the deadline.
func (s *Server) closeObservations(deadline time.Time) {
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	s.closeLane(s.facts, s.factsDone, t.C)
	s.closeLane(s.creations, s.creationsDone, t.C)
	s.closeLane(s.lane, s.laneDone, t.C)
}

// closeLane is closeObservations for one queue, nil when the server has
// none.
func (s *Server) closeLane(l *lane.Lane, done <-chan struct{}, deadline <-chan time.Time) {
	if l == nil {
		return
	}
	if !s.gr.Abandoning() {
		l.Close()
		select {
		case <-done:
			return
		case <-deadline:
		}
		s.gr.Abandon()
	}
	l.Discard()
	<-done
}

// FactsDropped reports how many facts, of the server (WithObserver) and of
// its BBMD (bbmd.Config.Observe), were not delivered because their queue
// (ObservationQueue, PasswordFactQueue) was full, or because they were
// reported after Close had ended the delivery or at its bound. Diagnostics
// and log records are not counted here and never cause a fact to be
// dropped.
func (s *Server) FactsDropped() uint64 { return droppedOf(s.facts) }

// ObservationsDropped reports how many facts and diagnostics in all were
// not delivered: FactsDropped, and the diagnostics whose own queue
// (ObservationQueue) was full or that were reported after Close had ended
// the delivery or at its bound.
func (s *Server) ObservationsDropped() uint64 { return droppedOf(s.facts) + droppedOf(s.lane) }

func droppedOf(l *lane.Lane) uint64 {
	if l == nil {
		return 0
	}
	return l.Dropped()
}

// newDiagDelivery returns the function that delivers a diagnostic to the
// diagnostic function and the logger, on the delivery goroutine. Each runs
// through call, on a goroutine of its own, so one that panics or calls
// runtime.Goexit is stopped there: the function's failure goes to the
// logger, the handler's to nobody.
func newDiagDelivery(l *slog.Logger, fn func(Diagnostic), call func(func()) callResult) func(diag.Event, uint64) bool {
	log := func(e diag.Event, lost uint64) {
		level := slog.LevelDebug
		switch e.Kind {
		case diag.KindTransport, diag.KindQueueDrop, diag.KindRegistryEviction:
			level = slog.LevelWarn
		case diag.KindCallback:
			level = slog.LevelError
		default:
		}
		if !l.Enabled(context.Background(), level) {
			return
		}
		keys := make([]string, 0, len(e.Fields))
		for k := range e.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		attrs := []slog.Attr{slog.String("kind", string(e.Kind))}
		for _, k := range keys {
			attrs = append(attrs, slog.Any(k, e.Fields[k]))
		}
		if lost > 0 {
			attrs = append(attrs, slog.Uint64("lost_before", lost))
		}
		l.LogAttrs(context.Background(), level, e.Message, attrs...)
	}
	return func(e diag.Event, lost uint64) (called bool) {
		if fn != nil {
			r := call(func() {
				fn(Diagnostic{Kind: string(e.Kind), Message: e.Message, Fields: e.Fields, LostBefore: lost})
			})
			called = !r.skipped
			if r.failed() && l != nil {
				failed := callbackEvent("diagnostic function", r.how, r.stack, nil)
				_ = call(func() { log(failed, 0) })
			}
		}
		if l != nil {
			if r := call(func() { log(e, lost) }); !r.skipped {
				called = true
			}
		}
		return called
	}
}
