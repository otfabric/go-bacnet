// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bbmd"
	"github.com/otfabric/go-bacnet/bip"
)

const queuedEach = 20

// queueBoth has the observer and the diagnostic function each hold one
// entry, with queuedEach more behind it.
func queueBoth(h *harness) {
	h.s.observe(Fact{Kind: FactLimit})
	h.s.report("transport", "held", nil)
	idle()
	for range queuedEach {
		h.s.observe(Fact{Kind: FactLimit})
		h.s.report("transport", "queued", nil)
	}
}

func wantDropped(t *testing.T, h *harness, facts, diagnostics uint64) {
	t.Helper()
	f := h.s.FactsDropped()
	if d := h.s.ObservationsDropped() - f; f != facts || d != diagnostics {
		t.Errorf("dropped %d facts, want %d; %d diagnostics, want %d", f, facts, d, diagnostics)
	}
}

// TestCloseCountsBothQueues: with the observer and the diagnostic function
// both held at the close timeout, what is queued for either is counted.
func TestCloseCountsBothQueues(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t, WithCloseTimeout(time.Second),
			WithObserver(func(Fact) { <-gate }), WithDiagnosticFunc(func(Diagnostic) { <-gate }))
		queueBoth(h)
		start := time.Now()
		if err := h.s.Close(); err != nil {
			t.Error(err)
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("Close took %v", d)
		}
		wantDropped(t, h, queuedEach, queuedEach)
		close(gate)
	})
}

// TestCloseCountsBehindAHeldDecision: as before, with an Authorizer that
// does not return either, so that Close abandons the application's code
// before it comes to the queues.
func TestCloseCountsBehindAHeldDecision(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := newHarness(t, WithCloseTimeout(time.Second),
			WithTransactionOptions(time.Minute, 1, time.Minute),
			WithAuthorizer(func(context.Context, Request) error { <-gate; return nil }),
			WithObserver(func(Fact) { <-gate }), WithDiagnosticFunc(func(Diagnostic) { <-gate }))
		queueBoth(h)
		h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
		idle()
		if err := h.s.Close(); err != nil {
			t.Error(err)
		}
		idle() // the abandoned decision's FactDecided
		wantDropped(t, h, queuedEach+1, queuedEach)
		close(gate)
	})
}

// TestCloseFromObserverCounts: Close called from the observer delivers
// nothing more, and counts it.
func TestCloseFromObserverCounts(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate, closed := make(chan struct{}), make(chan struct{})
		var h *harness
		h = newHarness(t, WithObserver(func(Fact) { <-gate; _ = h.s.Close(); close(closed) }),
			WithDiagnosticFunc(func(Diagnostic) { <-closed }))
		queueBoth(h)
		close(gate)
		<-closed
		wantDropped(t, h, queuedEach, queuedEach)
	})
}

// TestCloseCountsBBMDFacts: the facts of a BBMD's Observe that Close leaves
// undelivered count as those of the observer do. Close is called from the
// diagnostic function, so that it abandons the application's code at once.
func TestCloseCountsBBMDFacts(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate, stop, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
		b, err := bbmd.New(bbmd.Config{Self: serverEP, Observe: func(bbmd.Fact) { <-gate }})
		if err != nil {
			t.Fatal(err)
		}
		var h *harness
		h = newHarness(t, WithBBMD(b), WithDiagnosticFunc(func(Diagnostic) { <-stop; _ = h.s.Close(); close(closed) }))
		h.s.report("transport", "held", nil)
		for i := range byte(5) {
			registerFD(h, bip.NewEndpoint(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, 7, i + 1}), 47808)))
			idle()
		}
		close(stop)
		<-closed
		wantDropped(t, h, 4, 0)
		close(gate)
	})
}

// TestLateDecisionDoesNotReplaceTheRefusal: an Authorizer that allows as the
// server stops waiting for it refuses (ErrLateDecision), whatever the order
// of the two. The race detector finds a decision that shares its result.
func TestLateDecisionDoesNotReplaceTheRefusal(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var allowed, late atomic.Int64
		h := newHarness(t, WithTransactionOptions(time.Second, 1, time.Second),
			WithAuthorizer(func(context.Context, Request) error {
				time.Sleep(time.Second + overrunGrace)
				return nil
			}))
		var wg sync.WaitGroup
		for i := range 200 {
			from := bip.NewEndpoint(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 9, byte(i), 1}), 47808))
			wg.Go(func() {
				time.Sleep(time.Duration(i) * time.Microsecond)
				switch err := h.s.authorize(context.Background(), Request{Kind: RequestConfirmed, Requester: Requester{Via: from}}); {
				case err == nil:
					allowed.Add(1)
				case errors.Is(err, ErrLateDecision):
					late.Add(1)
				}
			})
		}
		wg.Wait()
		if allowed.Load() != 0 || late.Load() != 200 {
			t.Errorf("%d allowed, %d refused as late, of 200", allowed.Load(), late.Load())
		}
	})
}
