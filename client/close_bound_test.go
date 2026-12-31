// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/service"
)

// Close and the application's callbacks: Close may be called from any of
// them (row L10, C4), and it bounds its wait for one that does not return
// (C11). Each test runs in a testing/synctest bubble: the close timeout
// passes on the bubble's clock, and the bubble ends only when every
// goroutine started in it has ended, which is the leak check here.

func injectWhoAmI(t *testing.T, env *virtualPair) {
	t.Helper()
	p, err := service.EncodeWhoAmI(service.WhoAmI{VendorID: 1, ModelName: "m", SerialNumber: "s"})
	if err != nil {
		t.Fatal(err)
	}
	injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceWhoAmI, Payload: p}))
}

func injectMalformed(_ *testing.T, env *virtualPair) {
	env.ClientTr.Inject(virtual.InboundPacket{Data: []byte{0x81, 0x0a, 0x00}, ImmediatePeer: env.Peer, ReceivedAt: time.Now()})
}

// allowAll is an Authorizer that allows everything.
func allowAll(context.Context, Indication) error { return nil }

// callbackKinds are the application's callbacks the client runs, each with
// the option that installs cb and what makes the client call it.
var callbackKinds = []struct {
	name    string
	opt     func(cb func()) Option
	trigger func(t *testing.T, env *virtualPair)
}{
	{
		name:    "event notification handler",
		opt:     func(cb func()) Option { return WithEventNotificationHandler(func(EventNotificationDelivery) { cb() }) },
		trigger: injectEventNotification,
	},
	{
		name:    "Who-Am-I handler",
		opt:     func(cb func()) Option { return WithWhoAmIHandler(func(WhoAmIDelivery) { cb() }) },
		trigger: injectWhoAmI,
	},
	{
		name: "unsubscribed COV handler",
		opt:  func(cb func()) Option { return WithUnsubscribedCOVHandler(func(UnsubscribedCOVDelivery) { cb() }) },
		trigger: func(t *testing.T, env *virtualPair) {
			injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), restartNotification(t, 1))
		},
	},
	{
		name:    "diagnostic function",
		opt:     func(cb func()) Option { return WithDiagnosticFunc(func(Diagnostic) { cb() }) },
		trigger: injectMalformed,
	},
	{
		name: "Authorizer",
		opt: func(cb func()) Option {
			return WithAuthorizer(func(context.Context, Indication) error { cb(); return nil })
		},
		trigger: injectEventNotification,
	},
	{
		name: "observer",
		opt: func(cb func()) Option {
			return func(c *config) {
				WithAuthorizer(allowAll)(c)
				WithObserver(func(Fact) { cb() })(c)
			}
		},
		trigger: injectEventNotification,
	},
	{
		name: "event dispatcher handler",
		opt: func(cb func()) Option {
			return WithEventDispatcher(EventDispatcherConfig{Workers: 1, BufferSize: 4, Handler: func(EventNotificationDelivery) { cb() }})
		},
		trigger: injectEventNotification,
	},
}

// L10, C4: Close called from a callback returns at once and closes the
// client. It abandons the callback that called it, counted until it
// returns; every goroutine of the client ends.
func TestCloseFromCallback(t *testing.T) {
	for _, tc := range callbackKinds {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var env *virtualPair
				var first atomic.Bool
				type outcome struct {
					err     error
					elapsed time.Duration
				}
				closed := make(chan outcome, 1)
				env = bubblePair(t, tc.opt(func() {
					if !first.CompareAndSwap(false, true) {
						return
					}
					start := time.Now()
					err := env.Client.Close()
					closed <- outcome{err, time.Since(start)}
				}))
				tc.trigger(t, env)
				got := <-closed
				if got.err != nil || got.elapsed != 0 {
					t.Fatalf("Close from the %s: %v after %v, want nil at once", tc.name, got.err, got.elapsed)
				}
				_, err := env.Client.ReadProperty(context.Background(), env.Target, contractObject, contractProperty)
				if !errors.Is(err, bacnet.ErrClosed) {
					t.Fatalf("ReadProperty after Close: %v", err)
				}
				synctest.Wait()
				if a := env.Client.Abandoned(); a.Running != 0 || a.Total != 1 {
					t.Fatalf("Abandoned after Close from a callback: %+v, want 0 running of 1", a)
				}
			})
		})
	}
}

// After a Close from a callback, nothing more of the application's code is
// started: the Authorizer that called Close is abandoned (Abandoned), its
// indication refused, and its fact is not delivered: it is dropped
// (ObservationsDropped) when the observer's queue is closed by then, or
// queued and not delivered (Abandoned.Discarded), counted once; the deliveries the
// dispatcher had queued behind the handler that closed are discarded and
// counted (Abandoned).
func TestNoCallbackAfterCloseOnItsGoroutine(t *testing.T) {
	t.Run("observer after the Authorizer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var env *virtualPair
			var observed atomic.Int32
			env = bubblePair(t, WithAuthorizer(func(context.Context, Indication) error {
				_ = env.Client.Close()
				return nil
			}), WithObserver(func(Fact) { observed.Add(1) }))
			injectEventNotification(t, env)
			synctest.Wait()
			if n := observed.Load(); n != 0 {
				t.Fatalf("observer called %d times after Close", n)
			}
			a := env.Client.Abandoned()
			if a.Running != 0 || a.Total != 1 {
				t.Fatalf("Abandoned %+v, want the Authorizer", a)
			}
			if n := env.Client.ObservationsDropped() + a.Discarded; n != 1 {
				t.Fatalf("fact dropped %d, discarded %d; want it counted once", env.Client.ObservationsDropped(), a.Discarded)
			}
		})
	})
	t.Run("dispatcher queue behind the handler", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var env *virtualPair
			var delivered atomic.Int32
			gate := make(chan struct{})
			env = bubblePair(t, WithEventDispatcher(EventDispatcherConfig{Workers: 1, BufferSize: 4, Handler: func(EventNotificationDelivery) {
				if delivered.Add(1) == 1 {
					<-gate
					_ = env.Client.Close()
				}
			}}))
			for range 3 {
				injectEventNotification(t, env)
			}
			synctest.Wait()
			close(gate)
			synctest.Wait()
			if n := delivered.Load(); n != 1 {
				t.Fatalf("%d deliveries, want only the one that closed", n)
			}
			if a := env.Client.Abandoned(); a.Discarded != 2 || a.Total != 1 || a.Running != 0 {
				t.Fatalf("Abandoned %+v, want the handler and 2 discarded", a)
			}
		})
	})
}

// C11: Close while a callback does not return. Close returns after the
// close timeout, counts the callback as abandoned until it returns, starts
// no callback after it, and every goroutine of the client but the
// callback's own has ended; once released, the callback's ends too (the
// bubble ends).
func TestCloseAbandonsCallbackThatDoesNotReturn(t *testing.T) {
	const bound = 2 * time.Second
	for _, tc := range callbackKinds {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				gate := make(chan struct{})
				entered := make(chan struct{})
				var first atomic.Bool
				// An APDU timeout past the bound: the Authorizer's deadline
				// does not end its wait first.
				env := bubblePair(t, WithCloseTimeout(bound), WithTransactionOptions(10*bound, 0, contractAPDUTimeout), tc.opt(func() {
					if first.CompareAndSwap(false, true) {
						close(entered)
						<-gate
					}
				}))
				tc.trigger(t, env)
				<-entered
				start := time.Now()
				if err := env.Client.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				if d := time.Since(start); d != bound {
					t.Fatalf("Close returned after %v, want the close timeout %v", d, bound)
				}
				if a := env.Client.Abandoned(); a.Running != 1 || a.Total != 1 {
					t.Fatalf("Abandoned while the callback runs: %+v, want 1 running of 1", a)
				}
				close(gate)
				synctest.Wait()
				if a := env.Client.Abandoned(); a.Running != 0 || a.Total != 1 {
					t.Fatalf("Abandoned once the callback returned: %+v, want 0 running of 1", a)
				}
			})
		})
	}
}

// Close lets the event dispatcher deliver what it has queued, up to the
// close timeout: a queue it delivers in time is delivered in full; of a
// longer one, what is still queued at the bound is discarded and counted,
// and the delivery in progress is abandoned.
func TestCloseDrainsTheDispatcherWithinTheBound(t *testing.T) {
	t.Run("drained in time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var delivered atomic.Int32
			env := bubblePair(t, WithEventDispatcher(EventDispatcherConfig{Workers: 1, BufferSize: 64, Handler: func(EventNotificationDelivery) {
				time.Sleep(100 * time.Millisecond)
				delivered.Add(1)
			}}))
			for range 10 {
				injectEventNotification(t, env)
			}
			synctest.Wait()
			start := time.Now()
			_ = env.Client.Close()
			if d, n := time.Since(start), delivered.Load(); n != 10 || d > time.Second {
				t.Fatalf("Close after %v with %d of 10 delivered", d, n)
			}
			if a := env.Client.Abandoned(); a != (Abandonment{}) {
				t.Fatalf("Abandoned %+v", a)
			}
		})
	})
	t.Run("bound passed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var started atomic.Int32
			env := bubblePair(t, WithCloseTimeout(4500*time.Millisecond), WithEventDispatcher(EventDispatcherConfig{Workers: 1, BufferSize: 64, Handler: func(EventNotificationDelivery) {
				started.Add(1)
				time.Sleep(time.Second)
			}}))
			for range 30 {
				injectEventNotification(t, env)
			}
			synctest.Wait()
			start := time.Now()
			_ = env.Client.Close()
			if d := time.Since(start); d != 4500*time.Millisecond {
				t.Fatalf("Close after %v", d)
			}
			synctest.Wait()
			// Deliveries started at 0 s to 4 s; the fifth runs at the bound.
			if n := started.Load(); n != 5 {
				t.Fatalf("%d deliveries started, want 5", n)
			}
			if a := env.Client.Abandoned(); a != (Abandonment{Running: 1, Total: 1, Discarded: 25}) {
				t.Fatalf("Abandoned %+v, want 1 running of 1, 25 discarded", a)
			}
			time.Sleep(time.Second)
			synctest.Wait()
			if a := env.Client.Abandoned(); a.Running != 0 {
				t.Fatalf("Abandoned after the delivery returned: %+v", a)
			}
		})
	})
}

func TestWithCloseTimeoutMustBePositive(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		tr := virtual.New(bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808")), nil, 1)
		if _, err := New(WithTransport(AdaptVirtual(tr)), WithCloseTimeout(d)); !errors.Is(err, bacnet.ErrInvalidConfig) {
			t.Fatalf("WithCloseTimeout(%v): %v", d, err)
		}
	}
}

// Once Close has begun, the client starts no goroutine: a subscription the
// device accepted meanwhile gets no renewal loop, and a segmented answer
// starts no reassembly (the request ends with ErrClosed). The group is
// stopped here as Close stops it, before the client is closed.
func TestNothingStartedOnceCloseBegan(t *testing.T) {
	t.Run("subscription", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env := bubblePair(t)
			go serveSimpleACK(ctx, env.PeerTr, env.Local)
			env.Client.gr.Stop()
			sub, err := env.Client.SubscribeCOV(ctx, env.Target, contractObject, COVOptions{Lifetime: 60})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-sub.(*subscription).done:
			default:
				t.Fatal("renewal loop pending")
			}
			_ = env.Client.Close()
		})
	})
	t.Run("segmented answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env := bubblePair(t)
			go func() {
				pkt, err := env.PeerTr.Recv(ctx)
				if err != nil {
					return
				}
				msg, _ := bvlc.Parse(pkt.Data, bacnet.DefaultDecodeLimits())
				n, _, _ := npdu.Parse(msg.Payload, bacnet.DefaultDecodeLimits())
				req, _ := apdu.Parse(n.APDU, bacnet.DefaultDecodeLimits())
				raw, _ := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, APDU: apdu.AppendComplexACK(nil, apdu.ComplexACK{
					SegmentedMessage: true, MoreFollows: true, InvokeID: req.ConfirmedRequest.InvokeID,
					ProposedWindowSize: 1, ServiceChoice: apdu.ServiceReadProperty, Payload: []byte{0x0c},
				})})
				frame, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: raw})
				_ = env.PeerTr.Send(ctx, virtual.OutboundPacket{Data: frame, Destination: env.Local})
			}()
			env.Client.gr.Stop()
			_, err := env.Client.ReadProperty(ctx, env.Target, contractObject, contractProperty)
			if !errors.Is(err, bacnet.ErrClosed) {
				t.Fatalf("ReadProperty: %v, want ErrClosed", err)
			}
			_ = env.Client.Close()
		})
	})
}

// Once Close has abandoned the client's code, nothing more is sent. A
// Close from the Authorizer abandons first: the decision that waited for
// it goes on before Close has marked the client closed, and its
// indication is not answered. The Authorizer abandons as such a Close does
// and holds that moment open.
func TestNothingSentOnceAbandoned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		var env *virtualPair
		env = bubblePair(t, WithAuthorizer(func(context.Context, Indication) error {
			env.Client.gr.Abandon()
			<-gate
			return nil
		}))
		synctest.Wait()
		sent := len(env.ClientTr.Outbox())
		confirmedEventNotification(t, env, 1)
		synctest.Wait()
		if got := sentAPDUs(t, env.ClientTr, sent); len(got) != 0 {
			t.Fatalf("answers %+v once Close abandoned the client's code", got)
		}
	})
}
