// SPDX-License-Identifier: MIT

// Package server is a BACnet/IP server: it serves one Device (package
// server/object) on one BACnet/IP endpoint.
//
// One receive loop parses every frame. Confirmed and unconfirmed requests
// are executed by a bounded pool of workers; the receive loop itself only
// answers what needs no handler (Reject, Abort, repeated requests) and
// drives segmentation. The BBMD, the Authorizer for BVLC functions and
// network layer messages and the route decision run on a link goroutine
// with a bounded queue of its own. COV and event notifications are sent by the server's
// own requester, with retries for confirmed ones.
//
// The server is silent unless WithLogger or WithDiagnosticFunc is given,
// keeps no package-level state, and Close waits for every goroutine it
// started.
//
// The application's code (Hooks, objects, the diagnostic function) runs on
// the server's goroutines. Code that does not return normally is stopped
// there, reported as a diagnostic with its stack, and the server goes on
// (see Hooks). Close may be called from such code.
package server

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/group"
	"github.com/otfabric/go-bacnet/internal/guard"
	"github.com/otfabric/go-bacnet/internal/lane"
	"github.com/otfabric/go-bacnet/server/object"
)

// ErrInvalidConfig wraps option errors returned by New.
var ErrInvalidConfig = bacnet.ErrInvalidConfig

// Server serves one Device.
type Server struct {
	cfg config
	dev *object.Device
	// detach takes one object out of dev; dev gives it when it is bound.
	detach func(id bacnet.ObjectIdentifier, want object.Object) (object.Object, error)
	tr     bip.Transport
	limits bacnet.DecodeLimits
	diag   diag.Sink
	clock  clock.Clock

	ctx    context.Context
	cancel context.CancelFunc
	// jobs queues the requests for the workers, by source (workerShare).
	jobs *fairQueue[func(ctx context.Context)]
	// links queues the link-layer work that asks the application's code
	// (the BBMD, the Authorizer for BVLC and network layer messages, the
	// route decision) for the link goroutine, by source (linkShare); nil
	// without any of them. share counts the work refused at a source's
	// share.
	links *fairQueue[func()]
	share linkShares
	// overrun counts the hooks and decisions the server stopped waiting
	// for at their bound, by source (callBounded).
	overrun overruns
	// bbmdCalls and bbmdLocal count the same for the BBMD's HandleBVLC, by
	// source, and LocalBroadcast (callBBMD).
	bbmdCalls, bbmdLocal overruns
	// objCalls counts the same for the calls into the application's
	// objects, by source and object (objectCalls).
	objCalls objectCalls
	closed   atomic.Bool
	once     sync.Once

	// gr counts the server's goroutines for Close, and stops new ones
	// once Close has begun, so that none is added while Close waits.
	gr group.Group

	// facts delivers the facts of the server and of its BBMD, lane the
	// diagnostics and log records, each on a goroutine of its own
	// (startObservations); facts is nil without an observer or a BBMD, lane
	// without a diagnostic function or a logger. factsDone and laneDone are
	// closed when those goroutines have ended.
	facts     *lane.Lane
	factsDone chan struct{}
	lane      *lane.Lane
	laneDone  chan struct{}
	// creations delivers to Hooks.AfterCreate, nil without one.
	creations     *lane.Lane
	creationsDone chan struct{}
	// pollKick hands the housekeeping goroutine its next pass of the
	// objects' ticks; ticksSkipped counts the seconds it was still busy
	// with the previous one.
	pollKick     chan time.Time
	ticksSkipped atomic.Uint64
	polls        boundedCalls

	resp   *responder
	req    *requester
	cov    *covEngine
	dcc    dccState
	events *eventEngine
	routes *routeTable
	// ids numbers the requests (Request.ID).
	ids atomic.Uint64
}

// New starts a server for dev. It opens a UDP socket unless WithTransport
// is given, and starts the receive loop and the workers.
func New(dev *object.Device, opts ...Option) (*Server, error) {
	if dev == nil {
		return nil, fmt.Errorf("%w: nil device", ErrInvalidConfig)
	}
	cfg := defaultConfig()
	for _, o := range opts {
		o(&cfg)
	}
	if len(cfg.errs) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrInvalidConfig, strings.Join(cfg.errs, "; "))
	}
	tr := cfg.transport
	if tr == nil {
		var err error
		tr, err = bip.ListenUDP(bip.UDPConfig{Port: cfg.port, LocalAddr: cfg.localAddr, Interface: cfg.iface, ReuseAddr: cfg.reuseAddr})
		if err != nil {
			return nil, err
		}
	}
	s := &Server{
		cfg:    cfg,
		dev:    dev,
		tr:     tr,
		limits: cfg.limits,
		clock:  cfg.clock,
		jobs:   newFairQueue[func(context.Context)](cfg.workers, cfg.queue, workerShare(cfg.queue), cfg.queue/2, cfg.runningShare(), false),

		pollKick: make(chan time.Time),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.overrun.limit = overrunLimit
	s.overrun.left = " did not return by the request's deadline: the server asks none of the application's code for its source until it does"
	s.overrun.refused = "requests refused without the application's code: an earlier call for their source did not return by its deadline"
	s.bbmdCalls.limit = overrunLimit
	s.bbmdCalls.left = " did not return by its deadline: the BBMD gets no message of the source until it does"
	s.bbmdCalls.refused = "BVLC messages refused without the BBMD: an earlier call for their source did not return by its deadline"
	s.bbmdLocal.limit = localOverrunLimit
	s.bbmdLocal.left = " did not return by its deadline: the server's own broadcasts are not forwarded until it does"
	s.bbmdLocal.refused = "the server's own broadcasts not forwarded by the BBMD: an earlier call did not return by its deadline"
	s.polls.s, s.polls.name, s.polls.bound = s, "Poller.Poll", PollBound
	s.startObservations()
	s.resp = newResponder(s)
	s.req = newRequester(s)
	s.cov = newCOVEngine(s)
	s.events = newEventEngine(s)
	s.routes = newRouteTable(cfg.recipLimits)
	dev.Bind(runtimeInfo{s}) // from here on Changed reports the changes of the objects

	if cfg.bbmd != nil || cfg.authorizer != nil || cfg.routeDecision != nil {
		s.links = newFairQueue[func()](1, linkQueue, linkShare, 0, 0, true)
		s.loop("link goroutine", s.linkLoop)
	}
	s.loop("receive loop", s.receiveLoop)
	for i := 0; i < cfg.workers; i++ {
		s.loop("request worker", s.worker)
	}
	s.loop("expiry", s.expiry)
	s.loop("housekeeping", s.housekeeping)
	s.loop("event engine", s.events.run)
	s.loop("event evaluation", s.events.applications)
	s.events.tick() // initial detection
	return s, nil
}

// call runs the application's code named name on a goroutine of its own
// and reports whether it returned. When it panics or calls runtime.Goexit,
// call reports a callback diagnostic and the server's goroutine goes on.
// The decision points are called this way, within guard.
func (s *Server) call(name string, fields map[string]any, fn func()) bool {
	// Called within guard: the goroutine is inside the group's Inline.
	r := s.gr.CallInline(fn)
	if !r.Returned && !r.Abandoned {
		s.diag.Report(callbackEvent(name, r.String(), r.Stack, fields))
	}
	return r.Returned
}

// loop runs fn, one of the server's long-lived goroutines, with spawn.
// When fn ends without returning, because application code it called ran
// runtime.Goexit, the goroutine is replaced, unless Close has begun: the
// server keeps its receive loop, workers, expiry, housekeeping and event
// engine.
func (s *Server) loop(name string, fn func()) {
	s.spawn(func() {
		returned := false
		defer func() {
			if !returned && s.ctx.Err() == nil {
				s.report(diag.KindCallback, "server goroutine replaced: application code ended it", map[string]any{"callback": name, "value": "runtime.Goexit"})
				s.loop(name, fn)
			}
		}()
		fn()
		returned = true
	})
}

// spawn runs fn on a goroutine that Close waits for. It reports false, and
// starts nothing, once Close has begun.
func (s *Server) spawn(fn func()) bool {
	return s.gr.Go(fn)
}

// guard runs fn, which calls the application's code named name (a hook, an
// object, a BBMD). When that code does not return normally, guard stops it
// here, reports a diagnostic with what it ended with and its stack, and
// returns false; the server's goroutine goes on after a panic. After
// runtime.Goexit the goroutine still ends once the diagnostic is reported:
// loop replaces it, and the callers that hold a transaction answer it in
// a deferred function. fn is called with no lock of the server held, and
// the objects of package object release theirs before guard sees the
// failure.
//
// Once Close has abandoned the server's goroutines (WithCloseTimeout),
// guard starts no more of the application's code: it counts fn as
// discarded (Abandoned) and returns false.
//
// guard is the outermost one on its goroutine, one of the server's: Inline
// counts what it runs as the application's code, which Close does not wait
// for past its bound. Within it, contain does the same without counting
// it again.
func (s *Server) guard(name string, fields map[string]any, fn func()) (ok bool) {
	s.gr.Inline(func() { ok = s.recovered(name, fields, fn) })
	return ok
}

// contain is guard within a guard on the same goroutine.
func (s *Server) contain(name string, fields map[string]any, fn func()) (ok bool) {
	if s.gr.Skip() {
		return false
	}
	guard.Inline(func() { ok = s.recovered(name, fields, fn) })
	return ok
}

// recovered runs fn, and reports whether it returned normally; when not,
// it reports the callback diagnostic.
func (s *Server) recovered(name string, fields map[string]any, fn func()) (ok bool) {
	defer func() {
		if ok {
			return
		}
		how := "runtime.Goexit"
		if v := recover(); v != nil {
			if _, reported := v.(reportedFailure); reported {
				return
			}
			how = guard.Describe(v)
		}
		s.diag.Report(callbackEvent(name, how, debug.Stack(), fields))
	}()
	fn()
	return true
}

// callbackEvent is the diagnostic for application code that did not return
// normally. It is built on the goroutine that ran the code, so the stack is
// the one that code ended on.
func callbackEvent(name, how string, stack []byte, fields map[string]any) diag.Event {
	f := map[string]any{"callback": name, "value": how, "stack": string(stack)}
	for k, v := range fields {
		f[k] = v
	}
	return diag.Event{Kind: diag.KindCallback, Message: "application code did not return normally", Fields: f}
}

// Device returns the served Device.
func (s *Server) Device() *object.Device { return s.dev }

// Local returns the local BACnet/IP endpoint.
func (s *Server) Local() bip.Endpoint { return s.tr.Local() }

// Close stops the server: it stops receiving, ends in-flight transactions
// and subscriptions, waits for every goroutine and closes the transport.
// Close is idempotent and safe to call from several goroutines; every call
// returns once the server is closed. After Close, IAm returns an error that
// matches bacnet.ErrClosed.
//
// The transport's Close runs on a goroutine of its own and is waited for
// within the close timeout too: one that has not returned by then is
// abandoned like the code below, and Close returns an error that matches
// context.DeadlineExceeded. Otherwise Close returns what it returned. It may match
// that too when the transport's Close returned a timeout of its own:
// Abandoned tells whether it is still running.
//
// Close cancels the context that hooks, the Authorizer, the route decision
// and the BBMD get, then waits for the server's goroutines and for the
// application's code they run (hooks, objects, the Authorizer, the route
// decision, the BBMD, the observer, the diagnostic function and the
// logger) up to the close timeout (WithCloseTimeout, DefaultCloseTimeout).
// Code that has not returned by then is abandoned: Close returns without
// it, and Abandoned counts it until it returns. No more of the
// application's code is started after that; Abandoned counts what is not.
// A request whose code was abandoned is not answered, and what its code
// allows once it returns is not applied (see Hooks).
//
// Close may be called from the application's code that the server runs: a
// hook, a method of an object, the Authorizer, the route decision, the
// BBMD, the diagnostic function, an observer. It then does not wait for the
// application's code in progress, the code that called it included: it
// abandons it at once, as at its bound, counted in Abandoned. The requests
// in progress are completed without an answer on the network (the
// transport is closed), no further request, poll or event evaluation is
// started, and the facts and diagnostics still queued are not delivered.
// Close recognises such code by the server's function that called it on
// the stack, whichever server, client, node or hub called it: a Close
// called there of another server abandons that server's code at once as
// well. Called from a goroutine that code started, Close waits as from any
// other goroutine, within its bound. Do not call Close from the function
// given to an object.Base's Update or View: it runs with the object's lock
// held, which the goroutines Close waits for may need.
func (s *Server) Close() error {
	if guard.OnCallback() {
		// The code that called Close is not waited for, nor any other
		// the server runs.
		s.gr.Abandon()
	}
	var err error
	s.once.Do(func() {
		s.closed.Store(true)
		s.gr.Stop()
		s.cancel()
		deadline := time.Now().Add(s.cfg.closeTimeout)
		bound := time.NewTimer(s.cfg.closeTimeout)
		defer bound.Stop()
		// The transport may be the application's: its Close runs apart,
		// while the server's goroutines end.
		var trErr error
		closing := s.gr.Release(func() { trErr = s.tr.Close() })
		s.gr.WaitFor(s.cfg.closeTimeout)
		s.closeObservations(deadline)
		if r := closing(bound.C); r.Returned {
			err = trErr
		} else {
			err = group.ReleaseError("server: transport", r)
		}
		s.resp.close()
		s.cov.close()
		s.dev.Bind(nil)
	})
	return err
}

// Abandonment is what Close left behind (Server.Abandoned), and the hooks,
// decisions and calls of objects and of the BBMD the server stopped waiting
// for at their deadline.
type Abandonment struct {
	// Running counts the executions of the application's code that Close,
	// or a request's deadline (Hooks, Authorizer, objects, BBMD), stopped the server
	// waiting for and that have not returned yet.
	Running int
	// Total counts the executions the server stopped waiting for, returned
	// or not.
	Total uint64
	// Discarded counts the calls of the application's code not made once
	// Close had abandoned the server's goroutines: hooks, objects,
	// decisions, facts for the observer, diagnostics.
	Discarded uint64
}

// Abandoned reports what Close left behind, and the hooks, decisions and
// calls of objects and of the BBMD the server stopped waiting for at their
// deadline (see Hooks and WithBBMD). It is zero until the server went on without some of the application's code.
func (s *Server) Abandoned() Abandonment {
	running, total, discarded := s.gr.Abandonment()
	return Abandonment{Running: running, Total: total, Discarded: discarded}
}

// errClosed is what the server's methods return after Close. It matches
// bacnet.ErrClosed and, as these methods returned the cancelled server
// context before v0.9.1, context.Canceled.
var errClosed error = closedError{}

type closedError struct{}

func (closedError) Error() string { return "server: closed" }

func (closedError) Is(target error) bool {
	return target == bacnet.ErrClosed || target == context.Canceled
}

func (s *Server) receiveLoop() {
	backoff := time.Duration(0)
	for {
		pkt, err := s.tr.Recv(s.ctx)
		if err != nil {
			if s.ctx.Err() != nil || s.closed.Load() || errors.Is(err, bacnet.ErrClosed) {
				return
			}
			s.report(diag.KindTransport, "receive failed", map[string]any{"error": err.Error()})
			// A failing socket must not spin: back off up to one second.
			if backoff == 0 {
				backoff = 10 * time.Millisecond
			} else if backoff < time.Second {
				backoff *= 2
			}
			select {
			case <-s.ctx.Done():
				return
			case <-s.clock.After(backoff):
			}
			continue
		}
		backoff = 0
		// A BBMD given with WithBBMD and the diagnostic function are called
		// from here.
		s.guard("packet handling", nil, func() { s.handlePacket(pkt) })
	}
}

func (s *Server) worker() {
	for {
		src, run, ok := s.jobs.next(s.ctx.Done())
		if !ok {
			return
		}
		s.runJob(src, run)
	}
}

// runJob runs a request of src and gives its place back, also when the
// application's code it runs calls runtime.Goexit.
func (s *Server) runJob(src netip.Prefix, run func(context.Context)) {
	defer s.jobs.finish(src)
	s.guard("request handling", nil, func() { run(s.ctx) })
}

// linkQueue is how many datagrams' link-layer work wait for the link
// goroutine; one more is refused (linkBusy).
const linkQueue = 64

// linkLoop runs the link-layer work that asks the application's code, one
// after the other, so that the receive loop does not wait for that code.
// The sources take turns (fairQueue): one work of each source that has
// work queued, in the order their turns came.
func (s *Server) linkLoop() {
	for {
		src, fn, ok := s.links.next(s.ctx.Done())
		if !ok {
			return
		}
		s.runLink(src, fn)
	}
}

// runLink runs fn, work of src, and gives its place in src's share back,
// also when fn's code panics or calls runtime.Goexit.
func (s *Server) runLink(src netip.Prefix, fn func()) {
	defer s.links.finish(src)
	s.guard("link-layer handling", nil, fn)
}

// toLink queues fn, the link-layer work of a datagram from the B/IP node
// from, for the link goroutine. It reports false when the queue is full,
// when the server is closing, or when from's source holds its share of the
// link goroutine's work (overShare true; such a refusal is only counted
// here, and reported by the expiry goroutine).
func (s *Server) toLink(from bip.Endpoint, fn func()) (queued, overShare bool) {
	if s.closed.Load() {
		return false, false
	}
	src := sourceOf(from.Addr)
	queued, overShare = s.links.push(src, fn)
	if overShare {
		s.share.mu.Lock()
		s.share.refused++
		s.share.last = src
		s.share.mu.Unlock()
	}
	return queued, overShare
}

// linkBusy reports link-layer work, what of r, refused at a full queue. A
// refusal at its source's share (overShare) is not reported here, on the
// receive loop: toLink counted it, and the expiry goroutine reports the count.
func (s *Server) linkBusy(what string, r Request, overShare bool) {
	if overShare {
		return
	}
	s.report(diag.KindQueueDrop, what+" dropped: link goroutine busy", map[string]any{"kind": r.Kind.String(), "from": r.Requester.Endpoint.String()})
	s.limitReached(context.Background(), r, ErrLinkBusy)
}

// workerShare is how many places of the workers' queue the requests of
// one source (sourceOf) hold at most once half of it is taken: an eighth
// of the queue, so that one source takes at most half of it, and the rest
// holds the share of four more sources at least. The workers take the
// requests of the sources with the fewest running first, the sources in
// turn (fairQueue).
func workerShare(queue int) int { return max(1, queue/8) }

// runningShare is how many workers run the requests of one source at a
// time at most (WithSourceWorkers): by default an eighth of the workers,
// at least one, and never more than all workers but one, so that one
// source leaves a worker to the others. A single worker serves the sources
// in turn.
func (c *config) runningShare() int {
	if c.sourceWorkers > 0 {
		return max(1, min(c.sourceWorkers, c.workers-1))
	}
	return max(1, c.workers/8)
}

// submit queues fn, a request from the B/IP node from, for a worker; it
// reports false when the queue is full, when from's source holds its share
// of it, or when the server is closing.
func (s *Server) submit(from bip.Endpoint, fn func(ctx context.Context)) bool {
	if s.closed.Load() {
		return false
	}
	queued, _ := s.jobs.push(sourceOf(from.Addr), fn)
	return queued
}

// expiry ends what has run out of time once a second: COV subscriptions,
// DCC durations and stale reassemblies; it marks the event-reporting
// objects for their time delays, reports the link-layer work refused at
// its source's share, and hands housekeeping the objects' tick. It runs
// none of the application's code, so that a Poller, an event evaluation or
// a hook that is slow or does not return never keeps a subscription, a
// DCC period or a reassembly alive, its place among the limits taken, or
// event detection waiting, however many objects the table holds.
func (s *Server) expiry() {
	behind := false
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.clock.After(time.Second):
			now := s.clock.Now()
			s.cov.expire(now)
			s.cov.retry(now)
			s.dcc.expire(now)
			s.resp.expire(now)
			s.events.tick()
			s.reportShare()
			s.reportSkipped()
			select {
			case s.pollKick <- now:
				behind = false
			default:
				// The previous pass has not ended: this second's tick is
				// not given (TicksSkipped), reported once until a pass is
				// handed over again.
				n := s.ticksSkipped.Add(1)
				if !behind {
					behind = true
					s.report(diag.KindCallback, "objects' tick skipped: the previous Poll pass has not ended", map[string]any{"skipped": n})
				}
			}
		}
	}
}

func (s *Server) report(kind diag.Kind, msg string, fields map[string]any) {
	s.diag.Report(diag.Event{Kind: kind, Message: msg, Fields: fields})
}
