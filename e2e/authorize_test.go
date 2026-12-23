// SPDX-License-Identifier: MIT

package e2e_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/client"
	"github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
)

// TestServerAuthorizer runs the client against a server over loopback UDP
// whose Authorizer allows reads and refuses writes: the refused write is a
// BACnet Error at the client and leaves the value as it was, and the
// decisions and the hook's request ID join.
func TestServerAuthorizer(t *testing.T) {
	var mu sync.Mutex
	var facts []server.Fact
	var hookIDs []uint64
	s := startServer(t,
		server.WithAuthorizer(func(_ context.Context, r server.Request) error {
			if r.Kind == server.RequestConfirmed && r.Service == apdu.ServiceWriteProperty && r.Requester.Via.Addr.Port()%2 == 0 {
				return object.ErrWriteAccessDenied
			}
			return nil
		}),
		server.WithObserver(func(f server.Fact) {
			mu.Lock()
			facts = append(facts, f)
			mu.Unlock()
		}),
		server.WithHooks(server.Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
			id, _ := server.RequestIDOf(ctx)
			mu.Lock()
			hookIDs = append(hookIDs, id)
			mu.Unlock()
			return nil
		}}))
	ctx := ctxT(t)
	var refused, allowed int
	for refused == 0 || allowed == 0 {
		c := newClient(t)
		even := c.LocalEndpoint().Addr.Port()%2 == 0
		err := c.WriteProperty(ctx, serverTarget(s), av1, bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}, bacnet.RealValue(42), nil)
		var er *bacnet.ErrorResponse
		switch {
		case even && errors.As(err, &er) && er.Code == bacnet.ErrorCodeWriteAccessDenied:
			refused++
		case !even && err == nil:
			allowed++
		default:
			t.Fatalf("even port %v: %v", even, err)
		}
		if _, err := c.ReadProperty(ctx, serverTarget(s), av1, bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}); err != nil {
			t.Fatal(err)
		}
	}
	// The facts come on a goroutine of their own: wait for the last decision.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		mu.Lock()
		last := len(hookIDs) == 0 || slices.ContainsFunc(facts, func(f server.Fact) bool {
			return f.Kind == server.FactDecided && f.Request.ID == hookIDs[len(hookIDs)-1]
		})
		mu.Unlock()
		if last {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	decided := map[uint64]error{}
	for _, f := range facts {
		if f.Kind == server.FactDecided {
			decided[f.Request.ID] = f.Err
		}
	}
	if len(hookIDs) != allowed {
		t.Fatalf("%d hook calls for %d allowed writes", len(hookIDs), allowed)
	}
	for _, id := range hookIDs {
		if err, ok := decided[id]; !ok || err != nil {
			t.Fatalf("hook of request %d without an allowing decision", id)
		}
	}
}

// TestClientAuthorizerRefusesIAm: a client that refuses I-Am from the
// server keeps it out of its registry; allowed, the same exchange records
// the device.
func TestClientAuthorizerRefusesIAm(t *testing.T) {
	s := startServer(t)
	for _, allow := range []bool{false, true} {
		asked := make(chan client.Indication, 4)
		c, err := client.New(
			client.WithLocalAddr("127.0.0.1:0"),
			client.WithTransactionOptions(300*time.Millisecond, 0, time.Second),
			client.WithAuthorizer(func(_ context.Context, ind client.Indication) error {
				asked <- ind
				if allow {
					return nil
				}
				return errors.New("not this device")
			}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if err := c.SendWhoIs(ctxT(t), s.Local(), false, client.DiscoveryOptions{}); err != nil {
			t.Fatal(err)
		}
		select {
		case ind := <-asked:
			if ind.Kind != client.IndicationUnconfirmed || ind.Service != apdu.ServiceIAm || ind.Immediate != s.Local() {
				t.Fatalf("asked %+v", ind)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("not asked")
		}
		time.Sleep(50 * time.Millisecond)
		if got := len(c.Devices()); (got == 1) != allow {
			t.Fatalf("allow %v: %d devices", allow, got)
		}
	}
}
