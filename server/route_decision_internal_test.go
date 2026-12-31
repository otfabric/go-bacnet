// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// TestRouteDecisionRefusesEveryRoute: a route decision that refuses
// everything is asked once per route an NPDU reveals (its SNET/SADR, each
// network of an I-Am-Router-To-Network), with the router and the claimed
// source, and the table stays empty; each decision is a FactDecided with
// the request's ID. A request from the refused network is still answered,
// through the router it came from.
func TestRouteDecisionRefusesEveryRoute(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var d decisions
		h := newHarness(t, WithRouteDecision(d.authorizer(refuseAll)), WithObserver(d.observe))
		router := endpointN(1)
		h.fromNetwork(router, 7)
		h.iAmRouter(router, 8, 9)
		idle()
		h.injectFrom(router, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, ExpectingReply: true,
			Source: bacnet.RemoteStation(10, bacnet.MustMAC([]byte{4})),
			APDU:   apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{MaxAPDU: 5, InvokeID: 3, ServiceChoice: apdu.ServiceReadProperty, Payload: readPV(t)})})
		got := h.expectType(apdu.TypeComplexACK)
		if got.pkt.Destination != router || got.npdu.Destination != bacnet.RemoteStation(10, bacnet.MustMAC([]byte{4})) {
			t.Fatalf("answer to %v, DNET %v", got.pkt.Destination, got.npdu.Destination)
		}
		idle() // the route is decided on the link goroutine, not before the answer
		if len(h.s.routes.routes) != 0 {
			t.Fatalf("routes %v", h.s.routes.routes)
		}
		want := []struct {
			network uint16
			source  bacnet.Address
		}{
			{7, bacnet.RemoteStation(7, bacnet.MustMAC([]byte{1}))},
			{8, bacnet.Address{}},
			{9, bacnet.Address{}},
			{10, bacnet.RemoteStation(10, bacnet.MustMAC([]byte{4}))},
		}
		asked := d.requests()
		h.flush()
		facts := d.factsOf(FactDecided)
		if len(asked) != len(want) || len(facts) != len(want) {
			t.Fatalf("asked %+v, facts %+v", asked, facts)
		}
		for i, w := range want {
			r := asked[i]
			if r.Kind != RequestRoute || r.Network != w.network || r.Requester.Endpoint != router || r.Requester.Via != router ||
				r.Requester.Source != w.source || r.ID == 0 {
				t.Fatalf("request %d: %+v", i, r)
			}
			if f := facts[i]; f.Request.ID != r.ID || f.Request.Kind != RequestRoute || !errors.Is(f.Err, errRefused) {
				t.Fatalf("fact %d: %+v", i, f)
			}
		}
		// Refused, the route is asked again by the next NPDU.
		h.fromNetwork(router, 7)
		idle()
		if n := len(d.requests()); n != len(want)+1 {
			t.Fatalf("%d decisions after the route was heard again", n)
		}
		h.silent(0)
	})
}

// TestRouteDecisionAllows: an allowed route is recorded; heard again
// through the same router it is not asked again; another router for the
// network is asked, and a refusal keeps the route the table has.
func TestRouteDecisionAllows(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var d decisions
		r1, r2 := endpointN(1), endpointN(2)
		h := newHarness(t, WithRouteDecision(d.authorizer(func(_ context.Context, r Request) error {
			if r.Requester.Endpoint == r2 {
				return errRefused
			}
			return nil
		})))
		h.fromNetwork(r1, 5)
		idle()
		h.fromNetwork(r1, 5)
		idle()
		if ep, ok := h.s.routes.lookup(5); !ok || ep != r1 {
			t.Fatalf("network 5 via %v %v", ep, ok)
		}
		if n := len(d.requests()); n != 1 {
			t.Fatalf("%d decisions for one route", n)
		}
		h.fromNetwork(r2, 5)
		idle()
		if ep, _ := h.s.routes.lookup(5); ep != r1 {
			t.Fatalf("network 5 via %v after a refused router", ep)
		}
		if n := len(d.requests()); n != 2 {
			t.Fatalf("%d decisions", n)
		}
		// Forgotten, the route is decided again when it is heard again.
		if !h.s.ForgetRoute(5) || h.s.ForgetRoute(5) {
			t.Fatal("ForgetRoute")
		}
		if _, ok := h.s.routes.lookup(5); ok {
			t.Fatal("route still known")
		}
		h.fromNetwork(r1, 5)
		idle()
		if ep, _ := h.s.routes.lookup(5); ep != r1 || len(d.requests()) != 3 {
			t.Fatalf("network 5 via %v after %d decisions", ep, len(d.requests()))
		}
		h.silent(0)
	})
}

// TestRouteDecisionAnsweredRoute: the answer to the server's own
// Who-Is-Router-To-Network is decided like any route, and an observation
// that differs from an answered route, which only makes the server ask
// again, is not asked.
func TestRouteDecisionAnsweredRoute(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var d decisions
		allow := true
		h := newHarness(t, WithRouteDecision(d.authorizer(func(context.Context, Request) error {
			if allow {
				return nil
			}
			return errRefused
		})))
		r1, r2 := endpointN(1), endpointN(2)
		if !h.s.routes.ask(5, h.s.clock.Now(), h.s.answerWindow()) {
			t.Fatal("not asked")
		}
		h.iAmRouter(r1, 5)
		idle()
		if ep, _ := h.s.routes.lookup(5); ep != r1 || !h.s.routes.routes[5].answered {
			t.Fatalf("network 5 via %v, answered %v", ep, h.s.routes.routes[5].answered)
		}
		time.Sleep(h.s.answerWindow())
		allow = false
		h.fromNetwork(r2, 5)
		idle()
		if n := len(d.requests()); n != 1 {
			t.Fatalf("%d decisions; an observation against an answered route was asked", n)
		}
		h.silent(0)
	})
}

// TestRouteDecisionFailures: a decision that panics, calls
// runtime.Goexit, allows after its deadline or allows after Close
// refuses, and the receive loop goes on.
func TestRouteDecisionFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(context.Context)
		want error
	}{
		{"panic", func(context.Context) { panic("route decision panics") }, ErrDecisionFailed},
		{"Goexit", func(context.Context) { runtime.Goexit() }, ErrDecisionFailed},
		{"late", func(ctx context.Context) { <-ctx.Done() }, ErrLateDecision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				var d decisions
				h := newHarness(t, WithObserver(d.observe), WithRouteDecision(func(ctx context.Context, _ Request) error {
					tc.fail(ctx)
					return nil
				}))
				h.fromNetwork(endpointN(1), 5)
				idle()
				time.Sleep(time.Second) // past the decision's deadline
				idle()
				if _, ok := h.s.routes.lookup(5); ok {
					t.Fatal("route recorded")
				}
				h.flush()
				if f := d.factsOf(FactDecided); len(f) != 1 || !errors.Is(f[0].Err, tc.want) {
					t.Fatalf("facts %+v", f)
				}
				h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
				h.expectType(apdu.TypeComplexACK)
			})
		})
	}
	var d decisions
	release, asked := make(chan struct{}), make(chan struct{}, 1)
	h := newHarness(t, WithObserver(d.observe), WithRouteDecision(func(context.Context, Request) error {
		asked <- struct{}{}
		<-release
		return nil
	}))
	h.fromNetwork(endpointN(1), 5)
	<-asked
	closed := make(chan error, 1)
	go func() { closed <- h.s.Close() }()
	for !h.s.closed.Load() {
		time.Sleep(time.Millisecond)
	}
	close(release)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if _, ok := h.s.routes.lookup(5); ok {
		t.Fatal("route recorded after Close")
	}
	h.flush()
	if f := d.factsOf(FactDecided); len(f) != 1 || !errors.Is(f[0].Err, ErrLateDecision) {
		t.Fatalf("facts %+v", f)
	}
}

// TestRouteDecisionUnset: without WithRouteDecision every route is
// recorded and the Authorizer is never asked about one; a nil decision is
// a configuration error.
func TestRouteDecisionUnset(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var d decisions
		h := newHarness(t, WithAuthorizer(d.authorizer(func(context.Context, Request) error { return nil })))
		h.fromNetwork(endpointN(1), 5)
		h.iAmRouter(endpointN(1), 6)
		idle()
		for _, n := range []uint16{5, 6} {
			if _, ok := h.s.routes.lookup(n); !ok {
				t.Fatalf("network %d not recorded", n)
			}
		}
		for _, r := range d.requests() {
			if r.Kind == RequestRoute {
				t.Fatalf("the Authorizer was asked about a route: %+v", r)
			}
		}
		h.silent(0)
	})
	dev, _ := object.NewDevice(object.DeviceConfig{Instance: 1, Name: "d"})
	tr := virtual.New(serverEP, nil, 4)
	defer func() { _ = tr.Close() }()
	if _, err := New(dev, WithTransport(tr), WithRouteDecision(nil)); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("New: %v, want ErrInvalidConfig", err)
	}
	if RequestRoute.String() != "route" {
		t.Fatal(RequestRoute.String())
	}
}

// TestRouteLearningAllocations: without a route decision, learning the
// route of an NPDU from a remote station allocates nothing (go1.27.4
// darwin/arm64).
func TestRouteLearningAllocations(t *testing.T) {
	h := newHarness(t)
	n := npdu.NPDU{Version: npdu.Version1, Source: bacnet.RemoteStation(5, bacnet.MustMAC([]byte{1}))}
	p := peer{immediate: clientEP, origin: clientEP}
	if a := testing.AllocsPerRun(200, func() { h.s.learnRoutes(n, p, false) }); a != 0 {
		t.Fatalf("%v allocations", a)
	}
}

// iAmFromNetwork sends the I-Am of device instance, the station of network
// with MAC mac, through router.
func (h *harness) iAmFromNetwork(router bip.Endpoint, network uint16, mac byte, instance uint32) {
	h.t.Helper()
	p := mustEncode(h.t)(service.EncodeIAm(service.IAm{Device: deviceID(instance), MaxAPDULength: 1476, VendorID: 1}))
	h.injectFrom(router, bvlc.FunctionOriginalBroadcastNPDU, npdu.NPDU{Version: npdu.Version1,
		Source: bacnet.RemoteStation(network, bacnet.MustMAC([]byte{mac})),
		APDU:   apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceIAm, Payload: p})})
}

// TestRouteDecisionCoversDeviceRecipients: with a route decision, the
// notifications of a device recipient on a remote network go through the
// router the table has for that network, not through whichever node sent
// the device's I-Am: a refused node gets none.
func TestRouteDecisionCoversDeviceRecipients(t *testing.T) {
	r1, r2 := endpointN(1), endpointN(2)
	station := bacnet.RemoteStation(7, bacnet.MustMAC([]byte{4}))
	isNote := func(s sent) bool {
		return s.pdu.Type == apdu.TypeUnconfirmedRequest && s.pdu.UnconfirmedRequest.ServiceChoice == apdu.ServiceUnconfirmedEventNotification
	}
	alarm := func(t *testing.T, ai *object.Point) {
		t.Helper()
		if err := ai.SetPresentValue(bacnet.RealValue(95)); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("refused", func(t *testing.T) {
		inBubble(t, func(t *testing.T) {
			var d decisions
			h := newHarness(t, WithRouteDecision(d.authorizer(refuseAll)))
			deviceRecipients(t, h, 7, 0, 200)
			ai := reportingAI(t, h, 7)
			h.iAmFromNetwork(r2, 7, 4, 200)
			idle()
			if len(d.requests()) != 1 {
				t.Fatalf("decisions %+v", d.requests())
			}
			alarm(t, ai)
			idle()
			// As for an address recipient without a known router: the
			// question, and the notification as a broadcast with its DNET.
			asked, noted := 0, 0
			for _, p := range h.tr.Outbox() {
				s := decodeSent(t, p)
				if s.pkt.Destination == r2 {
					t.Fatalf("sent to the refused router: %+v", s.pdu)
				}
				switch {
				case s.npdu.NetworkMessage && s.npdu.NetMsgType == npdu.NetMsgWhoIsRouterToNetwork:
					asked++
				case isNote(s) && s.pkt.Broadcast && s.npdu.Destination == station:
					noted++
				}
			}
			if asked != 1 || noted != 1 {
				t.Fatalf("%d questions and %d notifications, want one each", asked, noted)
			}
		})
	})
	t.Run("another router allowed", func(t *testing.T) {
		inBubble(t, func(t *testing.T) {
			h := newHarness(t, WithRouteDecision(func(_ context.Context, r Request) error {
				if r.Requester.Endpoint != r1 {
					return errRefused
				}
				return nil
			}))
			deviceRecipients(t, h, 7, 0, 200)
			ai := reportingAI(t, h, 7)
			h.iAmFromNetwork(r1, 7, 4, 200)
			idle()
			h.iAmFromNetwork(r2, 7, 4, 200)
			idle()
			alarm(t, ai)
			if got := h.next(); !isNote(got) || got.pkt.Destination != r1 || got.npdu.Destination != station {
				t.Fatalf("sent %+v to %v, want the notification through the allowed router %v", got.pdu, got.pkt.Destination, r1)
			}
			h.silent(0)
		})
	})
	t.Run("local device", func(t *testing.T) {
		inBubble(t, func(t *testing.T) {
			h := newHarness(t, WithRouteDecision(refuseAll))
			deviceRecipients(t, h, 7, 0, 200)
			ai := reportingAI(t, h, 7)
			h.iAmFrom(r1, 200)
			idle()
			alarm(t, ai)
			if got := h.next(); !isNote(got) || got.pkt.Destination != r1 {
				t.Fatalf("sent %+v to %v, want the notification to the device", got.pdu, got.pkt.Destination)
			}
			h.silent(0)
		})
	})
}

// Without a route decision, a device recipient on a remote network is
// reached through the node its I-Am came from, whatever router the table
// has for the network.
func TestDeviceRecipientWithoutRouteDecision(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		deviceRecipients(t, h, 7, 0, 200)
		ai := reportingAI(t, h, 7)
		h.iAmFromNetwork(endpointN(2), 7, 4, 200)
		idle()
		h.iAmRouter(endpointN(1), 7)
		idle()
		if router, ok := h.s.routes.lookup(7); !ok || router != endpointN(1) {
			t.Fatalf("network 7 is routed through %v", router)
		}
		if err := ai.SetPresentValue(bacnet.RealValue(95)); err != nil {
			t.Fatal(err)
		}
		got := h.next()
		if got.pdu.Type != apdu.TypeUnconfirmedRequest || got.pkt.Destination != endpointN(2) || got.npdu.Destination != bacnet.RemoteStation(7, bacnet.MustMAC([]byte{4})) {
			t.Fatalf("sent %+v to %v, want the notification through the node that sent the I-Am", got.pdu, got.pkt.Destination)
		}
		h.silent(0)
	})
}

// With one, a confirmed notification to a device recipient without an
// allowed router is skipped and reported, not broadcast, and is sent
// through the router once one is allowed.
func TestRouteDecisionConfirmedDeviceRecipient(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		r1, r2 := endpointN(1), endpointN(2)
		h := newHarness(t, WithRouteDecision(func(_ context.Context, r Request) error {
			if r.Requester.Endpoint != r1 {
				return errRefused
			}
			return nil
		}))
		id := deviceID(200)
		nc, err := object.NewNotificationClass(object.NotificationClassConfig{Instance: 7, Name: "NC-7",
			Recipients: []object.Destination{{ValidDays: 0x7F, To: allDay, Device: &id, ProcessID: 1, Confirmed: true, Transitions: 7}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.dev.Add(nc); err != nil {
			t.Fatal(err)
		}
		ai := reportingAI(t, h, 7)
		h.iAmFromNetwork(r2, 7, 4, 200)
		idle()
		if err := ai.SetPresentValue(bacnet.RealValue(95)); err != nil {
			t.Fatal(err)
		}
		if got := h.next(); !got.npdu.NetworkMessage || got.npdu.NetMsgType != npdu.NetMsgWhoIsRouterToNetwork {
			t.Fatalf("sent %+v, want Who-Is-Router-To-Network", got)
		}
		h.silent(0)
		found := false
		for _, d := range h.diagnostics("event") {
			found = found || d.Message == "event recipient network has no known router; Who-Is-Router-To-Network sent"
		}
		if !found {
			t.Fatalf("the skipped notification was not reported: %+v", h.diagnostics("event"))
		}
		h.iAmRouter(r1, 7)
		idle()
		if err := ai.SetPresentValue(bacnet.RealValue(50)); err != nil {
			t.Fatal(err)
		}
		if got := h.expectType(apdu.TypeConfirmedRequest); got.pkt.Destination != r1 || got.npdu.Destination.Network() != 7 {
			t.Fatalf("sent to %v %v, want through the allowed router", got.pkt.Destination, got.npdu.Destination)
		}
	})
}
