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
	"github.com/otfabric/go-bacnet/internal/goid"
	"github.com/otfabric/go-bacnet/internal/guard"
	"github.com/otfabric/go-bacnet/internal/lane"
	"github.com/otfabric/go-bacnet/server/object"
)

// ErrInvalidConfig wraps option errors returned by New.
var ErrInvalidConfig = bacnet.ErrInvalidConfig

// Server serves one Device.
type Server struct {
	cfg    config
	dev    *object.Device
	tr     bip.Transport
	limits bacnet.DecodeLimits
	diag   diag.Sink
	clock  clock.Clock

	ctx    context.Context
	cancel context.CancelFunc
	jobs   chan job
	// links queues the link-layer work that asks the application's code
	// (the BBMD, the Authorizer for BVLC and network layer messages, the
	// route decision) for the link goroutine; nil without any of them.
	// share counts that work by source (linkShare).
	links  chan linkWork
	share  linkShares
	closed atomic.Bool
	once   sync.Once

	// gr counts the server's goroutines for Close, and stops new ones
	// once Close has begun, so that none is added while Close waits.
	gr goid.Group

	// lane delivers facts and diagnostics on a goroutine of its own
	// (startObservations); nil without an observer, a diagnostic function,
	// a logger or a BBMD. laneDone is closed when that goroutine has ended, and
	// delivering is the goroutine running the application's code an
	// observation is delivered to.
	lane     *lane.Lane
	laneDone chan struct{}
	// pollKick hands the housekeeping goroutine its next pass of the
	// objects' ticks; ticksSkipped counts the seconds it was still busy
	// with the previous one.
	pollKick     chan time.Time
	ticksSkipped atomic.Uint64
	delivering   atomic.Uint64

	resp   *responder
	req    *requester
	cov    *covEngine
	dcc    dccState
	events *eventEngine
	routes *routeTable
	unobs  func()
	// ids numbers the requests (Request.ID).
	ids atomic.Uint64
}

type job struct {
	run func(ctx context.Context)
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
		tr, err = bip.ListenUDP(bip.UDPConfig{Port: cfg.port, LocalAddr: cfg.localAddr, Interface: cfg.iface})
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
		jobs:   make(chan job, cfg.queue),

		pollKick: make(chan time.Time),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.startObservations()
	s.resp = newResponder(s)
	s.req = newRequester(s)
	s.cov = newCOVEngine(s)
	s.events = newEventEngine(s)
	s.routes = newRouteTable(cfg.recipLimits)
	dev.Bind(runtimeInfo{s})
	unCOV := dev.Observe(s.cov.changed)
	unEvents := dev.Observe(s.events.changed)
	s.unobs = func() { unCOV(); unEvents() }

	if cfg.bbmd != nil || cfg.authorizer != nil || cfg.routeDecision != nil {
		s.links = make(chan linkWork, linkQueue)
		s.share.held = make(map[netip.Prefix]int)
		s.loop("link goroutine", s.linkLoop)
	}
	s.loop("receive loop", s.receiveLoop)
	for i := 0; i < cfg.workers; i++ {
		s.loop("request worker", s.worker)
	}
	s.loop("expiry", s.expiry)
	s.loop("housekeeping", s.housekeeping)
	s.loop("event engine", s.events.run)
	s.events.tick() // initial detection
	return s, nil
}

// call runs the application's code named name on a goroutine of its own
// and reports whether it returned. When it panics or calls runtime.Goexit,
// call reports a callback diagnostic and the server's goroutine goes on.
// The decision points, the event observer and the diagnostic sink are
// called this way.
func (s *Server) call(name string, fields map[string]any, fn func()) bool {
	r := s.gr.Call(fn)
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
func (s *Server) guard(name string, fields map[string]any, fn func()) (ok bool) {
	if s.gr.Skip() {
		return false
	}
	defer func() {
		if ok {
			return
		}
		how := "runtime.Goexit"
		if v := recover(); v != nil {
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
// hook, a method of an object, the diagnostic function, an observer. It
// then waits for every goroutine of the server but the one it was called
// on, and returns. That goroutine ends by itself when the code that called
// Close returns: the request it was serving is completed without an answer
// on the network (the transport is closed), and no further request, poll
// or event evaluation is started on it. Do not call Close from the function
// given to an object.Base's Update or View: it runs with the object's lock
// held, which the goroutines Close waits for may need.
func (s *Server) Close() error {
	// On one of the server's own goroutines: give its count back first, so
	// that the wait below (in this call or in a Close that is already
	// waiting) does not include it.
	s.gr.Release()
	var err error
	s.once.Do(func() {
		s.closed.Store(true)
		s.gr.Stop()
		s.unobs()
		s.cancel()
		err = s.tr.Close()
		deadline := time.Now().Add(s.cfg.closeTimeout)
		s.gr.WaitFor(s.cfg.closeTimeout)
		s.closeObservations(deadline)
		s.resp.close()
		s.cov.close()
		s.dev.Bind(nil)
	})
	return err
}

// Abandonment is what Close left behind (Server.Abandoned).
type Abandonment struct {
	// Running counts the executions of the application's code that Close
	// stopped waiting for and that have not returned yet.
	Running int
	// Total counts the executions Close stopped waiting for, returned or
	// not.
	Total uint64
	// Discarded counts the calls of the application's code not made once
	// Close had abandoned the server's goroutines: hooks, objects,
	// decisions, facts for the observer, diagnostics.
	Discarded uint64
}

// Abandoned reports what Close left behind. It is zero until Close has
// returned without waiting for some of the application's code.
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
		select {
		case <-s.ctx.Done():
			return
		case j := <-s.jobs:
			// Both cases can be ready: nothing is started once the server
			// is closing.
			if s.ctx.Err() != nil {
				return
			}
			s.guard("request handling", nil, func() { j.run(s.ctx) })
		}
	}
}

// linkQueue is how many datagrams' link-layer work wait for the link
// goroutine; one more is refused (linkBusy).
const linkQueue = 64

// linkLoop runs the link-layer work that asks the application's code, one
// after the other in the order the datagrams arrived, so that the receive
// loop does not wait for that code.
func (s *Server) linkLoop() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case w := <-s.links:
			if s.ctx.Err() != nil {
				return
			}
			s.runLink(w)
		}
	}
}

// runLink runs w and gives its place in its source's share back, also when
// w's code panics or calls runtime.Goexit.
func (s *Server) runLink(w linkWork) {
	defer s.share.release(w.src)
	s.guard("link-layer handling", nil, w.fn)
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
	w := linkWork{fn: fn, src: sourceOf(from.Addr)}
	s.share.mu.Lock()
	defer s.share.mu.Unlock()
	if w.src.IsValid() && s.share.held[w.src] >= linkShare {
		s.share.refused++
		s.share.last = w.src
		return false, true
	}
	select {
	case s.links <- w:
		if w.src.IsValid() {
			s.share.held[w.src]++
		}
		return true, false
	default:
		return false, false
	}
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

// submit queues work for a worker; it reports false when the queue is full
// or the server is closing.
func (s *Server) submit(fn func(ctx context.Context)) bool {
	if s.closed.Load() {
		return false
	}
	select {
	case s.jobs <- job{run: fn}:
		return true
	default:
		return false
	}
}

// poll gives objects that act on time (polled Trend Logs, event time
// delays) their tick.
func (s *Server) poll(now time.Time) {
	for _, id := range s.dev.ObjectIdentifiers() {
		if s.ctx.Err() != nil {
			return
		}
		if o, ok := s.dev.Object(id); ok {
			if p, ok := o.(object.Poller); ok {
				// One object that does not return normally does not keep
				// the others from their tick.
				s.guard("Poller.Poll", map[string]any{"object": id.String()}, func() { p.Poll(s.ctx, now, s.dev) })
			}
		}
	}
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
			s.dcc.expire(now)
			s.resp.expire(now)
			s.events.tick()
			s.reportShare()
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

// housekeeping gives the objects their tick (Poller), one pass for each
// second expiry hands it, on a goroutine of its own: the application's
// Poll, a Schedule's writes (and so the BeforeWrite hook) and a Trend
// Log's source run here and nowhere else. A pass that outlasts a second
// costs the ticks it overlaps (TicksSkipped), nothing else.
func (s *Server) housekeeping() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-s.pollKick:
			s.poll(now)
		}
	}
}

// TicksSkipped reports how many of the once-a-second ticks of the
// objects (Poller) were not given because the previous pass of Poll calls
// had not ended.
func (s *Server) TicksSkipped() uint64 { return s.ticksSkipped.Load() }

func (s *Server) report(kind diag.Kind, msg string, fields map[string]any) {
	s.diag.Report(diag.Event{Kind: kind, Message: msg, Fields: fields})
}
