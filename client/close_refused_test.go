// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/service"
)

// Close while an application's own call is held by the application's code:
// the observer of a refused request, or a transport whose Send does not
// return. Each test runs in a testing/synctest bubble (close_bound_test.go).

const refusedCloseBound = 2 * time.Second

// refusedCalls are requests an empty allow-list refuses.
var refusedCalls = []struct {
	name string
	call func(ctx context.Context, env *virtualPair) error
}{
	{"SubscribeCOV", func(ctx context.Context, env *virtualPair) error {
		_, err := env.Client.SubscribeCOV(ctx, env.Target, contractObject, COVOptions{})
		return err
	}},
	{"SubscribeCOVProperty", func(ctx context.Context, env *virtualPair) error {
		_, err := env.Client.SubscribeCOVProperty(ctx, env.Target, contractObject, contractProperty, COVOptions{}, nil)
		return err
	}},
	{"SubscribeCOVMultiple", func(ctx context.Context, env *virtualPair) error {
		_, err := env.Client.SubscribeCOVMultiple(ctx, env.Target, []service.COVMultipleSubscription{{
			Object: contractObject, Properties: []service.COVPropertyReference{{Property: contractProperty}},
		}}, COVMultipleOptions{})
		return err
	}},
	{"ReadProperty", func(ctx context.Context, env *virtualPair) error {
		_, err := env.Client.ReadProperty(ctx, env.Target, contractObject, contractProperty)
		return err
	}},
	{"Who-Is", func(ctx context.Context, env *virtualPair) error {
		return env.Client.SendWhoIs(ctx, env.Peer, false, DiscoveryOptions{})
	}},
}

// The observer of a refused request does not return: Close waits for it up
// to the close timeout, then abandons and counts it, and the refused call
// returns. A Close the observer waits for, on a goroutine it started, ends
// in the same way.
func TestCloseAbandonsObserverOfRefusedCall(t *testing.T) {
	for _, tc := range refusedCalls {
		for _, inner := range []bool{false, true} {
			name := tc.name + "/Close beside the observer"
			if inner {
				name = tc.name + "/Close the observer waits for"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					gate, entered := make(chan struct{}), make(chan struct{})
					release := sync.OnceFunc(func() { close(gate) })
					defer release() // the bubble ends also when a check failed
					closed := make(chan time.Duration, 1)
					var env *virtualPair
					closeClient := func() {
						start := time.Now()
						if err := env.Client.Close(); err != nil {
							t.Errorf("Close: %v", err)
						}
						closed <- time.Since(start)
					}
					env = bubblePair(t, WithCloseTimeout(refusedCloseBound),
						WithAllowedConfirmedServices(), WithAllowedUnconfirmedServices(),
						WithObserver(func(Fact) {
							close(entered)
							if inner {
								go closeClient()
							}
							<-gate
						}))
					called := make(chan error, 1)
					go func() { called <- tc.call(context.Background(), env) }()
					<-entered
					if !inner {
						go closeClient()
					}
					time.Sleep(5 * refusedCloseBound)
					synctest.Wait()
					select {
					case d := <-closed:
						if d != refusedCloseBound {
							t.Errorf("Close returned after %v, want the close timeout %v", d, refusedCloseBound)
						}
					default:
						t.Fatal("Close has not returned")
					}
					if a := env.Client.Abandoned(); a.Running != 1 || a.Total != 1 {
						t.Errorf("Abandoned while the observer runs: %+v, want 1 running of 1", a)
					}
					select {
					case err := <-called:
						if !errors.Is(err, ErrServiceNotAllowed) {
							t.Errorf("the refused call: %v", err)
						}
					default:
						t.Error("the refused call has not returned")
					}
					release()
					synctest.Wait()
					if a := env.Client.Abandoned(); a.Running != 0 || a.Total != 1 {
						t.Errorf("Abandoned once the observer returned: %+v, want 0 running of 1", a)
					}
				})
			})
		}
	}
}

// A request refused once Close has begun does not call the observer any
// more: its fact is dropped and counted.
func TestRefusalAfterCloseIsCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		env := bubblePair(t, WithAllowedUnconfirmedServices(), WithObserver(func(Fact) { calls++ }))
		if err := env.Client.Close(); err != nil {
			t.Fatal(err)
		}
		err := env.Client.allowSend(OutboundRequest{Service: apdu.ServiceWhoIs, Destination: env.Peer})
		synctest.Wait()
		if !errors.Is(err, ErrServiceNotAllowed) || calls != 0 || env.Client.FactsDropped() != 1 {
			t.Fatalf("%v, observer called %d times, %d facts dropped", err, calls, env.Client.FactsDropped())
		}
	})
}

// gatedTransport is a transport whose Send, once held, returns when gate is
// closed only, whatever its context and Close do.
type gatedTransport struct {
	Transport
	mu   sync.Mutex
	held bool
	gate chan struct{}
}

func (g *gatedTransport) hold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = true
}

func (g *gatedTransport) Send(ctx context.Context, p OutboundPacket) error {
	g.mu.Lock()
	held := g.held
	g.mu.Unlock()
	if held {
		<-g.gate
	}
	return g.Transport.Send(ctx, p)
}

// A subscription whose request is held by the transport does not hold
// Close: neither one being made nor one being cancelled, both on the
// application's goroutine. Its stream ends.
func TestCloseWithSubscriptionHeldByTransport(t *testing.T) {
	for _, cancelling := range []bool{false, true} {
		name := "subscribing"
		if cancelling {
			name = "cancelling"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var tr *gatedTransport
				env := bubblePair(t, WithCloseTimeout(refusedCloseBound), func(c *config) {
					tr = &gatedTransport{Transport: c.transport, gate: make(chan struct{})}
					c.transport = tr
				})
				release := sync.OnceFunc(func() { close(tr.gate) })
				defer release()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go serveSimpleACK(ctx, env.PeerTr, env.Local)

				var sub Subscription
				if cancelling {
					var err error
					if sub, err = env.Client.SubscribeCOV(ctx, env.Target, contractObject, COVOptions{}); err != nil {
						t.Fatal(err)
					}
				}
				tr.hold()
				called := make(chan error, 1)
				go func() {
					if cancelling {
						called <- sub.Close()
						return
					}
					_, err := env.Client.SubscribeCOV(ctx, env.Target, contractObject, COVOptions{})
					called <- err
				}()
				synctest.Wait()

				closed := make(chan struct{})
				start := time.Now()
				go func() {
					defer close(closed)
					if err := env.Client.Close(); err != nil {
						t.Errorf("Close: %v", err)
					}
					if d := time.Since(start); d > refusedCloseBound {
						t.Errorf("Close returned after %v, want at most %v", d, refusedCloseBound)
					}
				}()
				time.Sleep(5 * refusedCloseBound)
				synctest.Wait()
				select {
				case <-closed:
				default:
					t.Error("Close has not returned")
				}
				release()
				if err := <-called; !errors.Is(err, bacnet.ErrClosed) {
					t.Errorf("the held call: %v, want ErrClosed", err)
				}
				if cancelling {
					for range sub.Events() { // ends: the stream is closed
					}
				}
			})
		})
	}
}

// A renewal held by the transport runs on one of the client's goroutines.
// Close stops waiting for it at the second bound group.WaitFor gives the
// library's own goroutines, and counts it.
func TestCloseWithRenewalHeldByTransport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var tr *gatedTransport
		env := bubblePair(t, WithCloseTimeout(refusedCloseBound), func(c *config) {
			tr = &gatedTransport{Transport: c.transport, gate: make(chan struct{})}
			c.transport = tr
		})
		release := sync.OnceFunc(func() { close(tr.gate) })
		defer release()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go serveSimpleACK(ctx, env.PeerTr, env.Local)
		sub, err := env.Client.SubscribeCOV(ctx, env.Target, contractObject, COVOptions{Lifetime: 60})
		if err != nil {
			t.Fatal(err)
		}
		tr.hold()
		time.Sleep(31 * time.Second) // renewed at half the lifetime
		closed := make(chan time.Duration, 1)
		go func() {
			start := time.Now()
			_ = env.Client.Close()
			closed <- time.Since(start)
		}()
		time.Sleep(5 * refusedCloseBound)
		synctest.Wait()
		select {
		case d := <-closed:
			if d > 2*refusedCloseBound {
				t.Errorf("Close returned after %v, want at most %v", d, 2*refusedCloseBound)
			}
		default:
			t.Fatal("Close has not returned")
		}
		if a := env.Client.Abandoned(); a.Running != 1 {
			t.Errorf("Abandoned while the renewal is held: %+v, want 1 running", a)
		}
		var last SubscriptionEvent
		for ev := range sub.Events() {
			last = ev
		}
		if last.State != SubscriptionClosed || !errors.Is(last.Err, bacnet.ErrClosed) {
			t.Errorf("last event %+v, want Closed", last)
		}
		release()
		synctest.Wait()
		if a := env.Client.Abandoned(); a.Running != 0 {
			t.Errorf("Abandoned once released: %+v", a)
		}
	})
}
