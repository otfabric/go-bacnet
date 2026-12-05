// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/goid"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// ObservationQueue is how many facts and diagnostics (WithObserver,
// WithDiagnosticFunc, WithLogger, and the facts of a BBMD's Observe) wait
// at most for the delivery goroutine. One that finds it full is dropped
// and counted (ObservationsDropped), and the next one delivered says how
// many were dropped just before it (Fact.LostBefore,
// Diagnostic.LostBefore, the log attribute lost_before).
const ObservationQueue = lane.DefaultLimit

// PasswordFactQueue is how many FactPassword the delivery goroutine's
// queue holds beyond ObservationQueue, in places no other fact or
// diagnostic takes. One source (an IPv4 address, or an IPv6 /64, of the
// datagram's sender) takes at most an eighth of them (4): a password check
// whose fact does not fit fails (see WithObserver), so a source that
// floods its checks makes only its own fail.
const PasswordFactQueue = 32

// startObservations sets up the delivery of facts and diagnostics. The
// observer, the diagnostic function and the logger's handler run on one
// goroutine of their own, one at a time, in the order the server reported
// to them; no other goroutine of the server waits for them.
//
// The server's context carries the lane (lane.WithContext), so that a BBMD
// (WithBBMD) queues its facts there too: every context the server hands
// to the BBMD derives from it.
func (s *Server) startObservations() {
	cfg := s.cfg
	s.diag = diag.Discard{}
	if cfg.observer == nil && cfg.diagFn == nil && cfg.logger == nil && cfg.bbmd == nil {
		return
	}
	s.lane = lane.New(ObservationQueue, func(fn func()) { s.deliveryCall(fn) })
	s.lane.Reserve(PasswordFactQueue)
	s.ctx = lane.WithContext(s.ctx, s.lane)
	if cfg.diagFn != nil || cfg.logger != nil {
		deliver := newDiagDelivery(cfg.logger, cfg.diagFn, s.deliveryCall)
		s.diag = diag.Func(func(e diag.Event) {
			s.lane.Submit(func(lost uint64) { deliver(e, lost) })
		})
	}
	s.laneDone = make(chan struct{})
	go func() {
		defer close(s.laneDone)
		s.lane.Run()
	}()
}

// deliveryCall runs fn, the application's code an observation is delivered
// to, on a goroutine of its own that Close stops waiting for at its bound,
// and notes that goroutine so that a Close called from it does not wait
// for the delivery goroutine.
func (s *Server) deliveryCall(fn func()) (r callResult) {
	g := s.gr.Call(func() {
		id := goid.ID()
		s.delivering.Store(id)
		defer s.delivering.CompareAndSwap(id, 0)
		fn()
	})
	return callResult{returned: g.Returned, abandoned: g.Abandoned, how: g.String(), stack: g.Stack}
}

// callResult is how the application's code an observation was delivered
// to ended.
type callResult struct {
	returned, abandoned bool
	how                 string
	stack               []byte
}

// failed reports whether the code did not return normally (and was not
// abandoned by Close).
func (r callResult) failed() bool { return !r.returned && !r.abandoned }

// closeObservations ends the delivery of facts and diagnostics once the
// server's other goroutines have stopped: what is queued is delivered
// until deadline, and what is left then is dropped. Called from the
// delivery itself (an observer or the diagnostic function calling Close),
// nothing more is delivered.
func (s *Server) closeObservations(deadline time.Time) {
	if s.lane == nil {
		return
	}
	if id := goid.ID(); id != 0 && s.delivering.Load() == id {
		s.lane.Discard()
		return
	}
	s.lane.Close()
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-s.laneDone:
		return
	case <-t.C:
	}
	s.gr.Abandon()
	s.lane.Discard()
	<-s.laneDone
}

// ObservationsDropped reports how many facts and diagnostics were not
// delivered because the delivery goroutine's queue (ObservationQueue) was
// full, or because they were reported after Close had ended the delivery
// or at its bound.
func (s *Server) ObservationsDropped() uint64 {
	if s.lane == nil {
		return 0
	}
	return s.lane.Dropped()
}

// newDiagDelivery returns the function that delivers a diagnostic to the
// diagnostic function and the logger, on the delivery goroutine. Each runs
// through call, on a goroutine of its own, so one that panics or calls
// runtime.Goexit is stopped there: the function's failure goes to the
// logger, the handler's to nobody.
func newDiagDelivery(l *slog.Logger, fn func(Diagnostic), call func(func()) callResult) func(diag.Event, uint64) {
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
	return func(e diag.Event, lost uint64) {
		if fn != nil {
			if r := call(func() {
				fn(Diagnostic{Kind: string(e.Kind), Message: e.Message, Fields: e.Fields, LostBefore: lost})
			}); r.failed() && l != nil {
				failed := callbackEvent("diagnostic function", r.how, r.stack, nil)
				_ = call(func() { log(failed, 0) })
			}
		}
		if l != nil {
			_ = call(func() { log(e, lost) })
		}
	}
}
