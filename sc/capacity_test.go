// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/internal/lane"
)

// The facts a peer makes with every message it sends, and the limits it
// reaches, take three quarters of the observer's queue at most: the facts
// that say who is connected find a place behind any number of them, in
// order, and what was dropped is counted.
func TestConnectionFactsKeepTheirPlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		gate := make(chan struct{})
		var got []Fact
		cfg := hubConfig(p, l, nil)
		cfg.Observer = func(f Fact) {
			<-gate
			got = append(got, f)
		}
		h := mustHub(t, cfg)
		h.obs.observe(Fact{Kind: FactLimit, Err: ErrQueueFull})
		synctest.Wait() // delivered, and the observer waits
		kinds := []FactKind{FactLimit, FactMalformed, FactNAKSent, FactNAKReceived}
		for i := range 2 * lane.DefaultLimit {
			h.obs.observe(Fact{Kind: kinds[i%len(kinds)], Err: ErrQueueFull})
		}
		const places = lane.DefaultLimit / 4
		connection := []FactKind{FactDecided, FactRefused, FactAdmitted, FactClosed, FactVMAC}
		for i := range places {
			h.obs.observe(Fact{Kind: connection[i%len(connection)]})
		}
		dropped := uint64(2*lane.DefaultLimit - 3*places)
		if n := h.ObservationsDropped(); n != dropped {
			t.Errorf("dropped %d, want %d: none about a connection", n, dropped)
		}
		h.obs.observe(Fact{Kind: FactDecided}) // the queue is full now
		if n := h.ObservationsDropped(); n != dropped+1 {
			t.Errorf("dropped %d beyond the queue, want %d", n, dropped+1)
		}
		close(gate)
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1+lane.DefaultLimit {
			t.Fatalf("%d facts delivered, want %d", len(got), 1+lane.DefaultLimit)
		}
		first := got[len(got)-places]
		if first.Kind != FactDecided || first.LostBefore != dropped {
			t.Fatalf("first fact about a connection %+v, want LostBefore %d", first, dropped)
		}
	})
}

// stuckAcceptor is an Acceptor whose Close waits for gate first.
type stuckAcceptor struct {
	*pipeListener
	gate chan struct{}
}

func (a stuckAcceptor) Listen(r ListenRequest) (Acceptor, error) {
	if _, err := a.pipeListener.Listen(r); err != nil {
		return nil, err
	}
	return a, nil
}

func (a stuckAcceptor) Close() error {
	<-a.gate
	return errors.Join(a.pipeListener.Close(), errAcceptorClose)
}

var errAcceptorClose = errors.New("the acceptor's own error")

// The hub's Close waits for the Acceptor's Close within its bound.
func TestHubCloseBoundsTheAcceptorsClose(t *testing.T) {
	for _, returns := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			gate := make(chan struct{})
			cfg := hubConfig(newPKI(t), nil, nil)
			cfg.Listener = stuckAcceptor{newPipeListener(), gate}
			cfg.DisconnectWait, cfg.CloseTimeout = boundedDisconnectWait, boundedCloseTimeout
			h, err := NewHub(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if returns {
				time.AfterFunc(time.Second, func() { close(gate) })
			}
			start := time.Now()
			done := make(chan error, 1)
			go func() { done <- h.Close() }()
			select {
			case err = <-done:
			case <-time.After(time.Hour):
				t.Errorf("Close has not returned after an hour")
				close(gate)
				t.Logf("Close once released: %v", <-done)
				return
			}
			took, a := time.Since(start), h.Abandoned()
			if returns {
				if took != time.Second || !errors.Is(err, errAcceptorClose) || a.Total != 0 {
					t.Fatalf("Close: %v after %v, abandoned %+v", err, took, a)
				}
				return
			}
			if took != closeBound || !errors.Is(err, context.DeadlineExceeded) || a.Running != 1 {
				t.Fatalf("Close: %v after %v, abandoned %+v", err, took, a)
			}
			close(gate)
			synctest.Wait()
			if a := h.Abandoned(); a.Running != 0 {
				t.Fatalf("abandoned %+v once it returned", a)
			}
		})
	}
}
