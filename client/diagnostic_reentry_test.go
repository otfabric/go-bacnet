// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/service"
)

// Rows C2 and C4 of the callback regression evidence (TESTING.md) for the
// two places the client reports a drop: a COV notification its consumer
// had no room for, and an event notification the event dispatcher had no
// room for. The diagnostic function runs on the receive loop. Up to
// v0.20.0 it ran while the subscription's or the dispatcher's lock was
// held, and a diagnostic function that closed the subscription, or the
// client, waited for that lock: the receive loop was wedged for good. The
// tests run in a testing/synctest bubble: a deadlock fails the test, and
// the APDU timeout passes on the bubble's clock.

// closeSignal is a transport that says when Client.Close has reached it:
// Close closes the transport after the subscriptions and the event
// dispatcher.
type closeSignal struct {
	*virtual.Transport
	once   sync.Once
	closed chan struct{}
}

func (c *closeSignal) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Transport.Close()
}

// reentryPair is bubblePair with a transport that signals Close.
func reentryPair(t *testing.T, opts ...Option) (*virtualPair, *closeSignal) {
	t.Helper()
	local := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
	peerEP := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.2:47808"))
	clientTr := virtual.New(local, nil, 32)
	peerTr := virtual.New(peerEP, nil, 32)
	virtual.Link(clientTr, peerTr)
	sig := &closeSignal{Transport: clientTr, closed: make(chan struct{})}
	c, err := New(append([]Option{
		WithTransport(sig),
		WithTransactionOptions(contractAPDUTimeout, 0, contractAPDUTimeout),
	}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &virtualPair{
		Client: c, ClientTr: clientTr, PeerTr: peerTr, Local: local, Peer: peerEP,
		Target: Target{Address: bacnet.LocalStation(bacnet.MustMAC([]byte{10, 0, 0, 2, 0xBA, 0xC0})), Endpoint: peerEP, MaxAPDU: 480},
	}, sig
}

// injectCOV sends the client a COV notification for subscription 1.
func injectCOV(t *testing.T, env *virtualPair, v float32) {
	t.Helper()
	payload := encodeCOVNotification(t, service.COVNotification{
		ProcessIdentifier: 1,
		InitiatingDevice:  bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 1},
		MonitoredObject:   contractObject,
		TimeRemaining:     45,
		Values:            []service.PropertyValue{{Property: contractProperty, Value: bacnet.RealValue(v)}},
	})
	injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{
		ServiceChoice: apdu.ServiceUnconfirmedCOV, Payload: payload,
	}))
}

// drainClosed reads ev until it is closed and reports whether the last
// event was Closed.
func drainClosed(ev <-chan SubscriptionEvent) bool {
	last := SubscriptionEvent{}
	for e := range ev {
		last = e
	}
	return last.State == SubscriptionClosed
}

// C2: the diagnostic function of a dropped COV notification closes the
// subscription, to subscribe again. Close returns on the receive loop: the
// cancellation it sends cannot be answered while that loop runs the
// diagnostic function, so it ends at the APDU timeout. The subscription's
// events end with Closed, and the client serves the next subscription.
func TestDiagnosticClosesSubscriptionOnDrop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var sub atomic.Pointer[Subscription]
		type outcome struct {
			err     error
			elapsed time.Duration
		}
		closed := make(chan outcome, 1)
		var once sync.Once
		env, _ := reentryPair(t, WithDiagnosticFunc(func(d Diagnostic) {
			if d.Kind != "queue_drop" {
				return
			}
			once.Do(func() {
				start := time.Now()
				err := (*sub.Load()).Close()
				closed <- outcome{err, time.Since(start)}
			})
		}))
		go serveSimpleACK(ctx, env.PeerTr, env.Local)
		s, err := env.Client.SubscribeCOV(ctx, env.Target, contractObject, COVOptions{Lifetime: 60, BufferSize: 1})
		if err != nil {
			t.Fatal(err)
		}
		sub.Store(&s)
		// The Active event fills the one place: the notification is dropped.
		injectCOV(t, env, 1)
		got := <-closed
		if !errors.Is(got.err, bacnet.ErrTimeout) || got.elapsed != contractAPDUTimeout {
			t.Fatalf("Subscription.Close from the diagnostic function: %v after %v; want ErrTimeout after %v", got.err, got.elapsed, contractAPDUTimeout)
		}
		if !drainClosed(s.Events()) {
			t.Fatal("the events did not end with Closed")
		}
		again, err := env.Client.SubscribeCOV(ctx, env.Target, contractObject, COVOptions{Lifetime: 60})
		if err != nil {
			t.Fatalf("SubscribeCOV after the diagnostic function returned: %v", err)
		}
		if ev := <-again.Events(); ev.State != SubscriptionActive {
			t.Fatalf("new subscription: %+v", ev)
		}
	})
}

// C4: the diagnostic function of a drop starts Client.Close on another
// goroutine and waits until Close has closed the subscriptions and the
// event dispatcher, that is, until it reached the transport. Close then
// returns once the diagnostic function has returned. (Called on the
// diagnostic function's own goroutine, Close waits for the receive loop
// that runs it: TestCallbackCallsClose.)
func TestDiagnosticClosesClientOnDrop(t *testing.T) {
	for _, tc := range []struct {
		name string
		// arrange builds the client with diag as its diagnostic function
		// and returns what makes it report a drop.
		arrange func(t *testing.T, diag func(Diagnostic)) (*virtualPair, *closeSignal, func())
	}{
		{"COV notification dropped", func(t *testing.T, diag func(Diagnostic)) (*virtualPair, *closeSignal, func()) {
			env, sig := reentryPair(t, WithDiagnosticFunc(diag))
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go serveSimpleACK(ctx, env.PeerTr, env.Local)
			s, err := env.Client.SubscribeCOV(ctx, env.Target, contractObject, COVOptions{Lifetime: 60, BufferSize: 1})
			if err != nil {
				t.Fatal(err)
			}
			return env, sig, func() {
				injectCOV(t, env, 1)
				t.Cleanup(func() {
					if !drainClosed(s.Events()) {
						t.Error("the events did not end with Closed")
					}
				})
			}
		}},
		{"event dispatcher overflow", func(t *testing.T, diag func(Diagnostic)) (*virtualPair, *closeSignal, func()) {
			// One worker, one place: the worker holds the first
			// notification until Close, the second waits, the third
			// overflows.
			gate := make(chan struct{})
			var first atomic.Bool
			env, sig := reentryPair(t, WithDiagnosticFunc(diag), WithEventDispatcher(EventDispatcherConfig{
				Workers: 1, BufferSize: 1,
				Handler: func(EventNotificationDelivery) {
					if first.CompareAndSwap(false, true) {
						<-gate
					}
				},
			}))
			return env, sig, func() {
				injectEventNotification(t, env)
				synctest.Wait()
				injectEventNotification(t, env)
				synctest.Wait()
				injectEventNotification(t, env)
				// The diagnostic function waits for Close, and Close for
				// the worker.
				synctest.Wait()
				close(gate)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var env *virtualPair
				var sig *closeSignal
				var once sync.Once
				closed := make(chan error, 1)
				reached := make(chan struct{})
				env, sig, trigger := tc.arrange(t, func(d Diagnostic) {
					if d.Kind != "queue_drop" && d.Message != "EventDispatcher overflow" {
						return
					}
					once.Do(func() {
						go func() { closed <- env.Client.Close() }()
						<-sig.closed
						close(reached)
					})
				})
				trigger()
				<-reached
				if err := <-closed; err != nil {
					t.Fatalf("Close: %v", err)
				}
			})
		})
	}
}

// A notification that meets a full channel below the soft capacity (the
// channel shorter than the capacity) is dropped and reported like one over
// the capacity, after the subscription's lock is released.
func TestCOVDropAtAFullChannelIsReported(t *testing.T) {
	var reports atomic.Int32
	var s *subscription
	s = &subscription{
		c: &Client{diag: diag.Func(func(diag.Event) {
			if !s.mu.TryLock() {
				t.Error("drop reported with the subscription's lock held")
				return
			}
			s.mu.Unlock()
			reports.Add(1)
		})},
		capacity: 4,
		events:   make(chan SubscriptionEvent, 1),
	}
	s.state.Store(uint32(SubscriptionActive))
	s.send(SubscriptionEvent{State: SubscriptionActive})
	s.send(SubscriptionEvent{State: SubscriptionActive})
	if reports.Load() != 1 || stateOf(s.state.Load()) != SubscriptionDegraded {
		t.Fatalf("%d reports, state %v", reports.Load(), stateOf(s.state.Load()))
	}
}
