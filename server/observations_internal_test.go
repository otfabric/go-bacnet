// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bbmd"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/server/object"
)

// The observer, the diagnostic function and the logger's handler run on
// the server's delivery goroutine: the receive loop, the link goroutine and
// the workers queue what they report and go on. Up to v0.22.0 each ran on
// the goroutine that reported, which waited for it. The tests run in a
// synctest bubble: the bounds pass on the bubble's clock.

var secondEP = bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.9:47808"))

// malformedFrame is a BVLC header whose length is shorter than the header.
var malformedFrame = []byte{0x81, 0x0a, 0x00, 0x03}

// answeredWithin reports whether the server sends anything within d of
// virtual time once before packets were sent.
func answeredWithin(h *harness, before int, d time.Duration) bool {
	time.Sleep(d)
	idle()
	return len(h.tr.Outbox()) > before
}

// readWhileHeld injects a malformed frame from secondEP, which makes the
// server report a fact and a diagnostic, and reports whether a ReadProperty
// from clientEP is then answered within 5 s.
func readWhileHeld(t *testing.T, h *harness) bool {
	t.Helper()
	h.tr.Inject(bip.InboundPacket{Data: malformedFrame, ImmediatePeer: secondEP})
	idle()
	before := len(h.tr.Outbox())
	h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
	return answeredWithin(h, before, 5*time.Second)
}

func TestObserverDoesNotHoldTheReceiveLoop(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t, WithObserver(func(f Fact) {
			if f.Kind == FactMalformed {
				<-gate
			}
		}))
		if !readWhileHeld(t, h) {
			t.Error("ReadProperty not answered while the observer runs")
		}
		close(gate)
	})
}

func TestDiagnosticFunctionDoesNotHoldTheReceiveLoop(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t, WithDiagnosticFunc(func(d Diagnostic) {
			if d.Kind == "malformed" {
				<-gate
			}
		}))
		if !readWhileHeld(t, h) {
			t.Error("ReadProperty not answered while the diagnostic function runs")
		}
		close(gate)
	})
}

// gatedHandler is a slog handler that waits for gate on records of kind
// "malformed" and records the others' attributes.
type gatedHandler struct {
	gate chan struct{}
	mu   sync.Mutex
	recs []map[string]slog.Value
}

func (g *gatedHandler) Enabled(context.Context, slog.Level) bool { return true }
func (g *gatedHandler) WithAttrs([]slog.Attr) slog.Handler       { return g }
func (g *gatedHandler) WithGroup(string) slog.Handler            { return g }

func (g *gatedHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]slog.Value{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value
		return true
	})
	if g.gate != nil && attrs["kind"].String() == "malformed" {
		<-g.gate
	}
	g.mu.Lock()
	g.recs = append(g.recs, attrs)
	g.mu.Unlock()
	return nil
}

func TestLogHandlerDoesNotHoldTheReceiveLoop(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		g := &gatedHandler{gate: make(chan struct{})}
		h := newHarness(t, WithLogger(slog.New(g)))
		if !readWhileHeld(t, h) {
			t.Error("ReadProperty not answered while the log handler runs")
		}
		close(g.gate)
	})
}

// TestObserverDoesNotHoldTheLinkGoroutine: an observer that does not
// return from the fact of a route decision, made on the link goroutine,
// does not stop the next route decision.
func TestObserverDoesNotHoldTheLinkGoroutine(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var d decisions
		h := newHarness(t, WithRouteDecision(d.authorizer(func(context.Context, Request) error { return nil })),
			WithObserver(func(f Fact) {
				if f.Kind == FactDecided && f.Request.Network == 7 {
					<-gate
				}
			}))
		h.iAmRouter(endpointN(1), 7)
		idle()
		h.iAmRouter(endpointN(2), 8)
		time.Sleep(5 * time.Second)
		idle()
		asked := d.requests()
		if len(asked) != 2 || asked[1].Network != 8 {
			t.Errorf("route decisions while the observer runs: %+v", asked)
		}
		close(gate)
	})
}

// TestObserverDoesNotHoldAWorker: with one worker, an observer that does
// not return from the decision of one request does not stop the next.
func TestObserverDoesNotHoldAWorker(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var d decisions
		var once sync.Once
		h := newHarness(t, WithWorkers(1, 4), WithAuthorizer(d.authorizer(func(context.Context, Request) error { return nil })),
			WithObserver(func(f Fact) {
				if f.Kind == FactDecided {
					once.Do(func() { <-gate })
				}
			}))
		h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
		h.expectType(apdu.TypeComplexACK)
		idle()
		before := len(h.tr.Outbox())
		h.confirmed(2, apdu.ServiceReadProperty, readPV(t))
		if !answeredWithin(h, before, 5*time.Second) {
			t.Error("second ReadProperty not answered while the observer runs")
		}
		close(gate)
	})
}

// TestObservationsDroppedWhenTheQueueIsFull: while the observer does not
// return, ObservationQueue facts wait; the next ones are dropped and
// counted, and the first one delivered after them says how many.
func TestObservationsDroppedWhenTheQueueIsFull(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var mu sync.Mutex
		var got []Fact
		var once sync.Once
		h := newHarness(t, WithObserver(func(f Fact) {
			once.Do(func() { <-gate })
			mu.Lock()
			got = append(got, f)
			mu.Unlock()
		}))
		h.s.observe(Fact{Kind: FactLimit, Err: ErrWorkersBusy})
		idle() // the first is delivered, and waits
		const extra = 3
		for range ObservationQueue + extra {
			h.s.observe(Fact{Kind: FactLimit, Err: ErrSegmentLimit})
		}
		if n := h.s.ObservationsDropped(); n != extra {
			t.Fatalf("dropped %d, want %d", n, extra)
		}
		close(gate)
		idle() // delivered, without queueing a marker that would carry the count
		h.s.observe(Fact{Kind: FactPassword, Err: ErrPasswordFailure})
		h.flush()
		mu.Lock()
		defer mu.Unlock()
		if len(got) != ObservationQueue+2 {
			t.Fatalf("%d facts delivered", len(got))
		}
		for i, f := range got[:len(got)-1] {
			if f.LostBefore != 0 {
				t.Fatalf("fact %d: LostBefore %d", i, f.LostBefore)
			}
		}
		if last := got[len(got)-1]; last.Kind != FactPassword || last.LostBefore != extra {
			t.Fatalf("last fact %+v", last)
		}
	})
}

// TestLostBeforeInDiagnosticsAndLog: a diagnostic and its log record say
// how many observations were dropped just before them.
func TestLostBeforeInDiagnosticsAndLog(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		g := &gatedHandler{}
		var once sync.Once
		h := newHarness(t, WithLogger(slog.New(g)), WithObserver(func(Fact) { once.Do(func() { <-gate }) }))
		h.s.observe(Fact{Kind: FactLimit, Err: ErrWorkersBusy})
		idle()
		for range ObservationQueue + 2 {
			h.s.observe(Fact{Kind: FactLimit, Err: ErrSegmentLimit})
		}
		close(gate)
		idle()
		h.tr.Inject(bip.InboundPacket{Data: malformedFrame, ImmediatePeer: secondEP})
		idle()
		ds := h.diagnostics("malformed")
		if len(ds) != 1 || ds[0].LostBefore != 2 {
			t.Fatalf("diagnostics %+v", ds)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		var lost []uint64
		for _, r := range g.recs {
			if r["kind"].String() == "malformed" {
				v, ok := r["lost_before"]
				if !ok {
					t.Fatalf("log record without lost_before: %v", r)
				}
				lost = append(lost, v.Uint64())
			}
		}
		if len(lost) != 1 || lost[0] != 2 {
			t.Fatalf("lost_before %v", lost)
		}
	})
}

// TestCloseDeliversWhatIsQueued: Close delivers the queued facts, in
// order, when they are delivered within WithCloseTimeout.
func TestCloseDeliversWhatIsQueued(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var mu sync.Mutex
		var got []FactKind
		h := newHarness(t, WithObserver(func(f Fact) {
			time.Sleep(100 * time.Millisecond)
			mu.Lock()
			got = append(got, f.Kind)
			mu.Unlock()
		}))
		kinds := []FactKind{FactLimit, FactPassword, FactMalformed, FactDecided, FactLimit}
		for _, k := range kinds {
			h.s.observe(Fact{Kind: k})
		}
		start := time.Now()
		if err := h.s.Close(); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(got) != len(kinds) || time.Since(start) >= DefaultCloseTimeout {
			t.Fatalf("delivered %v in %v", got, time.Since(start))
		}
		for i := range kinds {
			if got[i] != kinds[i] {
				t.Fatalf("delivered %v, want %v", got, kinds)
			}
		}
		if n := h.s.ObservationsDropped(); n != 0 {
			t.Fatalf("dropped %d", n)
		}
	})
}

// TestCloseBoundsTheDelivery: Close waits for the delivery at most
// WithCloseTimeout; the observer that does not return is abandoned, and
// what is still queued is dropped and counted in ObservationsDropped.
func TestCloseBoundsTheDelivery(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t, WithCloseTimeout(time.Second), WithObserver(func(f Fact) {
			if f.Kind == FactLimit {
				<-gate
			}
		}))
		h.s.observe(Fact{Kind: FactLimit})
		idle()
		for range 4 {
			h.s.observe(Fact{Kind: FactPassword})
		}
		start := time.Now()
		if err := h.s.Close(); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("Close took %v", d)
		}
		if n := h.s.ObservationsDropped(); n != 4 {
			t.Fatalf("dropped %d, want 4", n)
		}
		if a := h.s.Abandoned(); a.Running != 1 {
			t.Fatalf("abandoned %+v", a)
		}
		h.s.observe(Fact{Kind: FactPassword})
		if n := h.s.ObservationsDropped(); n != 5 {
			t.Fatalf("dropped %d after Close, want 5", n)
		}
		close(gate)
	})
}

var (
	foreignOne = bip.NewEndpoint(netip.MustParseAddrPort("10.0.7.1:47808"))
	foreignTwo = bip.NewEndpoint(netip.MustParseAddrPort("10.0.7.2:47808"))
)

func registerFD(h *harness, from bip.Endpoint) {
	h.injectBVLC(from, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60})
}

// TestBBMDObserveDoesNotHoldTheLinkGoroutine: a BBMD's Observe that does
// not return from the fact of one registration does not stop the next.
func TestBBMDObserveDoesNotHoldTheLinkGoroutine(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		b, err := bbmd.New(bbmd.Config{Self: serverEP, Observe: func(f bbmd.Fact) {
			if f.Kind == bbmd.FactRegistered && f.Entry == foreignOne {
				<-gate
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		h := newHarness(t, WithBBMD(b))
		registerFD(h, foreignOne)
		idle()
		before := len(h.tr.Outbox())
		registerFD(h, foreignTwo)
		if !answeredWithin(h, before, 5*time.Second) {
			t.Error("second registration not answered while Observe runs")
		}
		close(gate)
	})
}

// TestBBMDFactsShareTheDeliveryQueue: a BBMD's facts wait in the server's
// delivery queue, and the first one delivered after a drop says how many
// were dropped before it.
func TestBBMDFactsShareTheDeliveryQueue(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		var mu sync.Mutex
		var got []bbmd.Fact
		b, err := bbmd.New(bbmd.Config{Self: serverEP, Observe: func(f bbmd.Fact) {
			mu.Lock()
			got = append(got, f)
			mu.Unlock()
		}})
		if err != nil {
			t.Fatal(err)
		}
		var once sync.Once
		h := newHarness(t, WithBBMD(b), WithObserver(func(Fact) { once.Do(func() { <-gate }) }))
		h.s.observe(Fact{Kind: FactLimit})
		idle()
		for range ObservationQueue + 2 {
			h.s.observe(Fact{Kind: FactLimit})
		}
		close(gate)
		idle()
		registerFD(h, foreignOne)
		idle()
		h.flush()
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 1 || got[0].Kind != bbmd.FactRegistered || got[0].LostBefore != 2 {
			t.Fatalf("BBMD facts %+v", got)
		}
		if n := h.s.ObservationsDropped(); n != 2 {
			t.Fatalf("dropped %d", n)
		}
	})
}

// TestBBMDAloneHasADeliveryGoroutine: without an observer, a diagnostic
// function or a logger, a BBMD's Observe still runs on the delivery
// goroutine.
func TestBBMDAloneHasADeliveryGoroutine(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		b, err := bbmd.New(bbmd.Config{Self: serverEP, Observe: func(f bbmd.Fact) {
			if f.Entry == foreignOne {
				<-gate
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		dev, err := object.NewDevice(object.DeviceConfig{Instance: 100, Name: "dev", VendorID: 999})
		if err != nil {
			t.Fatal(err)
		}
		tr := virtual.New(serverEP, nil, 64)
		s, err := New(dev, WithTransport(tr), WithBBMD(b))
		if err != nil {
			t.Fatal(err)
		}
		h := &harness{t: t, synced: true, dev: dev, tr: tr, s: s}
		registerFD(h, foreignOne)
		idle()
		before := len(tr.Outbox())
		registerFD(h, foreignTwo)
		if !answeredWithin(h, before, 5*time.Second) {
			t.Error("second registration not answered while Observe runs")
		}
		close(gate)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

// TestNoDeliveryGoroutineWithoutObservers: without an observer, a
// diagnostic function, a logger or a BBMD the server starts no delivery
// goroutine and drops nothing.
func TestNoDeliveryGoroutineWithoutObservers(t *testing.T) {
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 100, Name: "dev", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(dev, WithTransport(virtual.New(serverEP, nil, 8)))
	if err != nil {
		t.Fatal(err)
	}
	s.observe(Fact{Kind: FactLimit})
	if s.lane != nil || s.ObservationsDropped() != 0 {
		t.Fatalf("lane %v, dropped %d", s.lane, s.ObservationsDropped())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
