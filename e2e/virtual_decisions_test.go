// SPDX-License-Identifier: MIT

package e2e_test

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/client"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

var (
	vServerEP = bip.NewEndpoint(netip.MustParseAddrPort("10.9.0.1:47808"))
	vClientEP = bip.NewEndpoint(netip.MustParseAddrPort("10.9.0.2:47808"))
	vRouterEP = bip.NewEndpoint(netip.MustParseAddrPort("10.9.0.3:47808"))
)

// virtualNet runs the test server on the in-memory network and returns it
// with a client on the same network.
func virtualNet(t *testing.T, serverOpts []server.Option, clientOpts ...client.Option) (*testServer, *client.Client, *virtual.Transport) {
	t.Helper()
	srvTr, cliTr := virtual.New(vServerEP, nil, 256), virtual.New(vClientEP, nil, 256)
	virtual.Link(srvTr, cliTr)
	s := startServer(t, append([]server.Option{server.WithTransport(srvTr)}, serverOpts...)...)
	c, err := client.New(append([]client.Option{
		client.WithTransport(client.AdaptVirtual(cliTr)),
		client.WithTransactionOptions(time.Second, 0, time.Second),
	}, clientOpts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return s, c, srvTr
}

// TestClientAllowListOverVirtualNetwork: a client that may send
// ReadProperty only reads from the server, and a write it is asked for
// fails at the client with ErrServiceNotAllowed: the server never sees it,
// the value stays, and the client reports the refusal as a fact.
func TestClientAllowListOverVirtualNetwork(t *testing.T) {
	var mu sync.Mutex
	var served []uint8
	var refused []client.Fact
	s, c, _ := virtualNet(t,
		[]server.Option{server.WithAuthorizer(func(_ context.Context, r server.Request) error {
			mu.Lock()
			served = append(served, r.Service)
			mu.Unlock()
			return nil
		})},
		client.WithAllowedConfirmedServices(apdu.ServiceReadProperty),
		client.WithAllowedUnconfirmedServices(),
		client.WithObserver(func(f client.Fact) {
			mu.Lock()
			refused = append(refused, f)
			mu.Unlock()
		}))
	ctx := ctxT(t)
	target := serverTarget(s)
	err := c.WriteProperty(ctx, target, av1, presentValue, bacnet.RealValue(42), nil)
	if !errors.Is(err, client.ErrServiceNotAllowed) {
		t.Fatalf("WriteProperty: %v", err)
	}
	if err := c.SendWhoIs(ctx, s.Local(), false, client.DiscoveryOptions{}); !errors.Is(err, client.ErrServiceNotAllowed) {
		t.Fatalf("Who-Is: %v", err)
	}
	v, err := c.ReadProperty(ctx, target, av1, presentValue)
	if err != nil || v.Real != 21.5 {
		t.Fatalf("ReadProperty: %v %v", v, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(served) != 1 || served[0] != apdu.ServiceReadProperty {
		t.Fatalf("the server was asked for %v", served)
	}
	if len(refused) != 2 || refused[0].Kind != client.FactSendRefused || refused[0].Outbound.Service != apdu.ServiceWriteProperty ||
		refused[1].Outbound.Service != apdu.ServiceWhoIs || refused[1].Outbound.Confirmed {
		t.Fatalf("facts %+v", refused)
	}
}

// TestServerRouteDecisionOverVirtualNetwork: a router on the in-memory
// network forwards a ReadProperty from a station on network 7. The route
// decision is asked with the router and the claimed SNET/SADR; refused,
// the request is still answered through the router, and the decision is a
// fact with the request's ID. The decision runs on the server's link
// goroutine, so the answer may come before it: the test waits for the
// fact.
func TestServerRouteDecisionOverVirtualNetwork(t *testing.T) {
	var mu sync.Mutex
	var asked []server.Request
	var facts []server.Fact
	routeDecided := make(chan struct{}, 1)
	routerTr := virtual.New(vRouterEP, nil, 16)
	s, _, srvTr := virtualNet(t, []server.Option{
		server.WithRouteDecision(func(_ context.Context, r server.Request) error {
			mu.Lock()
			asked = append(asked, r)
			mu.Unlock()
			return errors.New("routes are configured, not learnt")
		}),
		server.WithObserver(func(f server.Fact) {
			mu.Lock()
			facts = append(facts, f)
			mu.Unlock()
			if f.Kind == server.FactDecided && f.Request.Kind == server.RequestRoute {
				select {
				case routeDecided <- struct{}{}:
				default:
				}
			}
		}),
	})
	virtual.Link(srvTr, routerTr)
	station := bacnet.RemoteStation(7, bacnet.MustMAC([]byte{0x21}))
	payload, err := service.EncodeReadProperty(service.ReadPropertyRequest{Object: av1, Property: presentValue})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, ExpectingReply: true, Source: station,
		APDU: apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{MaxAPDU: 5, InvokeID: 9, ServiceChoice: apdu.ServiceReadProperty, Payload: payload})})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: raw})
	if err != nil {
		t.Fatal(err)
	}
	ctx := ctxT(t)
	if err := routerTr.Send(ctx, bip.OutboundPacket{Data: frame, Destination: s.Local()}); err != nil {
		t.Fatal(err)
	}
	pkt, err := routerTr.Recv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := bvlc.Parse(pkt.Data, bacnet.DefaultDecodeLimits())
	if err != nil {
		t.Fatal(err)
	}
	n, _, err := npdu.Parse(msg.Payload, bacnet.DefaultDecodeLimits())
	if err != nil {
		t.Fatal(err)
	}
	if pdu, err := apdu.Parse(n.APDU, bacnet.DefaultDecodeLimits()); err != nil || pdu.Type != apdu.TypeComplexACK || n.Destination != station {
		t.Fatalf("answer %+v to %v: %v", pdu, n.Destination, err)
	}
	select {
	case <-routeDecided:
	case <-ctx.Done():
		t.Fatal("the route was not decided")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 || asked[0].Kind != server.RequestRoute || asked[0].Network != 7 || asked[0].Requester.Endpoint != vRouterEP ||
		asked[0].Requester.Source != station {
		t.Fatalf("asked %+v", asked)
	}
	var decided bool
	for _, f := range facts {
		if f.Kind == server.FactDecided && f.Request.ID == asked[0].ID && f.Request.Kind == server.RequestRoute && f.Err != nil {
			decided = true
		}
	}
	if !decided {
		t.Fatalf("no fact of the route decision in %+v", facts)
	}
}

// passwordLockout is the application recipe of SECURITY.md for a lockout
// after repeated password failures: the observer counts the failures that
// FactPassword reports, and the Authorizer, which the server asks before it
// checks the password, refuses DeviceCommunicationControl and
// ReinitializeDevice while the lockout lasts. This one counts the failures
// of every requester together.
type passwordLockout struct {
	max    int
	period time.Duration
	now    func() time.Time

	mu       sync.Mutex
	checks   int // FactPassword delivered
	failures int
	until    time.Time
}

func (l *passwordLockout) authorize(_ context.Context, r server.Request) error {
	if r.Kind != server.RequestConfirmed || (r.Service != apdu.ServiceDeviceCommunicationControl && r.Service != apdu.ServiceReinitializeDevice) {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.now().Before(l.until) {
		// The answer a wrong password gets: the requester cannot tell a
		// lockout from a failure, so guesses during it confirm nothing.
		return object.Err(bacnet.ErrorClassSecurity, bacnet.ErrorCodePasswordFailure)
	}
	return nil
}

func (l *passwordLockout) observe(f server.Fact) {
	if f.Kind != server.FactPassword {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.checks++
	if f.Err == nil {
		l.failures = 0
		return
	}
	if l.failures++; l.failures >= l.max {
		l.failures, l.until = 0, l.now().Add(l.period)
	}
}

// TestPasswordLockoutRecipe: after three wrong passwords the right one is
// refused with password-failure and the reinitialization does not happen;
// once the period is over it is accepted.
func TestPasswordLockoutRecipe(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := &passwordLockout{max: 3, period: 15 * time.Minute, now: func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}}
	var reinitialized atomic.Int32
	s, c, _ := virtualNet(t, []server.Option{
		server.WithPassword("secret"),
		server.WithAuthorizer(l.authorize),
		server.WithObserver(l.observe),
		server.WithHooks(server.Hooks{Reinitialize: func(context.Context, service.ReinitializedStateOfDevice) error {
			reinitialized.Add(1)
			return nil
		}}),
	}, client.WithDeviceManagementEnabled(client.DeviceManagementConfirm))
	ctx := ctxT(t)
	target := serverTarget(s)
	reinit := func(password string) error {
		p := bacnet.CharacterString{Value: password}
		return c.ReinitializeDevice(ctx, target, service.ReinitializeDeviceRequest{State: service.ReinitializedWarmstart, Password: &p})
	}
	// The observer gets the facts on the server's delivery goroutine: a
	// guess counts once its fact is delivered, so the test waits for it.
	delivered := func(n int) func() bool {
		return func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			return l.checks >= n
		}
	}
	for i := range 3 {
		remoteError(t, reinit("guess"), bacnet.ErrorClassSecurity, bacnet.ErrorCodePasswordFailure)
		waitFor(t, delivered(i+1), "the password fact delivered")
	}
	remoteError(t, reinit("secret"), bacnet.ErrorClassSecurity, bacnet.ErrorCodePasswordFailure)
	if reinitialized.Load() != 0 {
		t.Fatal("reinitialized during the lockout")
	}
	clockMu.Lock()
	now = now.Add(l.period)
	clockMu.Unlock()
	if err := reinit("secret"); err != nil {
		t.Fatal(err)
	}
	if n := reinitialized.Load(); n != 1 {
		t.Fatalf("%d reinitializations", n)
	}
}
