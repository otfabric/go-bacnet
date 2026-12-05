// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/npdu"
)

// Rows C1 and C5 of the callback regression evidence (TESTING.md) for the
// link-layer decisions: the Authorizer for BVLC functions and network
// layer messages, and the route decision. Row C12 is
// TestUnsetPathAllocations.

// held is a decision that waits for gate (or its context) for the kinds in
// hold, and allows every other request at once. entered receives one value
// per held call.
func held(gate chan struct{}, hold ...RequestKind) (Authorizer, <-chan struct{}) {
	entered := make(chan struct{}, 256)
	return func(ctx context.Context, r Request) error {
		for _, k := range hold {
			if r.Kind == k {
				entered <- struct{}{}
				select {
				case <-gate:
				case <-ctx.Done():
				}
				return nil
			}
		}
		return nil
	}, entered
}

// remoteRead is a ReadProperty of av1 from station 4 of network, through
// router.
func (h *harness) remoteRead(router bip.Endpoint, network uint16, invokeID uint8) {
	h.t.Helper()
	h.injectFrom(router, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, ExpectingReply: true,
		Source: bacnet.RemoteStation(network, bacnet.MustMAC([]byte{4})),
		APDU:   apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{MaxAPDU: 5, InvokeID: invokeID, ServiceChoice: apdu.ServiceReadProperty, Payload: readPV(h.t)})})
}

// C1: while a link-layer decision is held, the receive loop serves every
// other peer: a ReadProperty from a client is answered. Once the decision
// returns, what it allowed is done.
func TestHeldLinkDecisionLeavesOtherPeersServed(t *testing.T) {
	router := endpointN(1)
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, gate chan struct{}) (*harness, <-chan struct{})
		trigger func(h *harness)
		done    func(t *testing.T, h *harness)
	}{
		{"Authorizer of a BVLC function", func(t *testing.T, gate chan struct{}) (*harness, <-chan struct{}) {
			a, entered := held(gate, RequestBVLC)
			h, _, _ := bbmdHarness(t, WithAuthorizer(a))
			return h, entered
		}, func(h *harness) {
			h.injectBVLC(router, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60})
		}, func(t *testing.T, h *harness) {
			if got := h.next(); got.bvlc.Function != bvlc.FunctionResult || got.bvlc.ResultCode != bvlc.ResultSuccessfulCompletion || got.pkt.Destination != router {
				t.Fatalf("registration answered %+v to %v", got.bvlc, got.pkt.Destination)
			}
		}},
		{"Authorizer of a network layer message", func(t *testing.T, gate chan struct{}) (*harness, <-chan struct{}) {
			a, entered := held(gate, RequestNetwork)
			return newHarness(t, WithAuthorizer(a)), entered
		}, func(h *harness) {
			h.injectFrom(router, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, NetworkMessage: true,
				NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 5}})
		}, func(t *testing.T, h *harness) {
			if r, ok := h.s.routes.lookup(5); !ok || r != router {
				t.Fatalf("route to 5: %v %v", r, ok)
			}
		}},
		{"route decision", func(t *testing.T, gate chan struct{}) (*harness, <-chan struct{}) {
			d, entered := held(gate, RequestRoute)
			return newHarness(t, WithRouteDecision(d)), entered
		}, func(h *harness) {
			h.fromNetwork(router, 7)
		}, func(t *testing.T, h *harness) {
			if r, ok := h.s.routes.lookup(7); !ok || r != router {
				t.Fatalf("route to 7: %v %v", r, ok)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				gate := make(chan struct{})
				h, entered := tc.arrange(t, gate)
				tc.trigger(h)
				<-entered
				h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
				h.expectType(apdu.TypeComplexACK)
				close(gate)
				idle()
				tc.done(t, h)
			})
		})
	}
}

// C5: with the link goroutine held and its queue full, the next link-layer
// work is refused at once: a BVLC function that has a NAK is answered with
// it, a broadcast for the BBMD is dropped, a network layer message is not
// acted on and a route is not learnt; each is a queue_drop diagnostic and
// a FactLimit with ErrLinkBusy. A request that revealed a refused route is
// still answered.
func TestLinkQueueFullRefusesAtOnce(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		a, entered := held(gate, RequestBVLC, RequestNetwork)
		d, _ := held(gate, RequestRoute)
		var facts decisions
		h, _, _ := bbmdHarness(t, WithAuthorizer(a), WithRouteDecision(d), WithObserver(facts.observe))
		register := func(from bip.Endpoint) {
			h.injectBVLC(from, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60})
		}
		register(endpointN(100))
		<-entered // the link goroutine is held
		for i := range linkQueue {
			register(endpointN(101 + i))
		}
		idle()
		h.nothingSent()

		over := endpointN(200)
		register(over)
		got := h.next()
		if got.bvlc.Function != bvlc.FunctionResult || got.bvlc.ResultCode != bvlc.ResultRegisterForeignDeviceNAK || got.pkt.Destination != over {
			t.Fatalf("over the queue: %+v to %v, want a NAK", got.bvlc, got.pkt.Destination)
		}
		raw, err := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceWhoIs})})
		if err != nil {
			t.Fatal(err)
		}
		h.injectBVLC(over, bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: raw})
		h.injectFrom(over, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, NetworkMessage: true,
			NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 5}})
		h.remoteRead(over, 9, 2)
		h.expectType(apdu.TypeComplexACK)
		h.silent(0)

		want := []RequestKind{RequestBVLC, RequestBVLC, RequestNetwork, RequestRoute}
		h.flush()
		limits := facts.factsOf(FactLimit)
		if len(limits) != len(want) {
			t.Fatalf("limit facts %+v", limits)
		}
		for i, f := range limits {
			if f.Request.Kind != want[i] || !errors.Is(f.Err, ErrLinkBusy) || f.Request.Requester.Endpoint != over {
				t.Fatalf("limit fact %d: %+v", i, f)
			}
		}
		if !limits[1].Request.Broadcast || limits[0].Request.Broadcast {
			t.Fatalf("broadcast flags %v %v", limits[0].Request.Broadcast, limits[1].Request.Broadcast)
		}
		if limits[3].Request.Network != 9 {
			t.Fatalf("route fact for network %d", limits[3].Request.Network)
		}
		if n := len(h.diagnostics("queue_drop")); n != len(want) {
			t.Fatalf("%d queue_drop diagnostics", n)
		}
		if _, ok := h.s.routes.lookup(5); ok {
			t.Fatal("a network layer message over the queue was acted on")
		}
	})
}

// Without a BBMD, an Authorizer or a route decision there is no link
// goroutine: nothing is queued.
func TestNoLinkGoroutineWithoutDecisions(t *testing.T) {
	h := newHarness(t)
	if h.s.links != nil {
		t.Fatal("link queue without a decision")
	}
}

// A BBMD's delivery runs on the link goroutine: an I-Am-Router-To-Network
// it delivers is decided there, after the BVLC function, and a broadcast
// it does not deliver goes no further.
func TestLinkWorkFromTheBBMD(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var d decisions
		h, _, _ := bbmdHarness(t, WithAuthorizer(d.authorizer(func(context.Context, Request) error { return nil })))
		router := endpointN(1)
		h.iAmRouter(router, 5)
		idle()
		if r, ok := h.s.routes.lookup(5); !ok || r != router {
			t.Fatalf("route to 5: %v %v", r, ok)
		}
		if asked := d.requests(); len(asked) != 2 || asked[0].Kind != RequestBVLC || asked[1].Kind != RequestNetwork {
			t.Fatalf("asked %+v", asked)
		}
		if got := h.next(); got.bvlc.Function != bvlc.FunctionForwardedNPDU {
			t.Fatalf("the broadcast distributed as %+v", got.bvlc)
		}
		// Distribute-Broadcast-To-Network from a node that is not
		// registered: the BBMD answers with its NAK and delivers nothing.
		raw, err := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceWhoIs})})
		if err != nil {
			t.Fatal(err)
		}
		h.injectBVLC(clientEP, bvlc.Message{Function: bvlc.FunctionDistributeBroadcastToNetwork, Payload: raw})
		if got := h.next(); got.bvlc.Function != bvlc.FunctionResult || got.bvlc.ResultCode != bvlc.ResultDistributeBroadcastToNetworkNAK {
			t.Fatalf("sent %+v", got.bvlc)
		}
		h.silent(0)
	})
}

// After Close no link-layer work is queued, and work found queued is not
// run.
func TestLinkWorkAfterClose(t *testing.T) {
	h := newHarness(t, WithRouteDecision(func(context.Context, Request) error { return nil }))
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	if queued, _ := h.s.toLink(clientEP, func() { t.Error("queued after Close") }); queued {
		t.Fatal("queued after Close")
	}
	for range 20 {
		h.s.links.push(netip.Prefix{}, func() { t.Error("run after Close") })
		h.s.linkLoop() // returns: the server's context ended
	}
	if n := h.s.links.len(); n != 20 {
		t.Fatalf("%d queued, want the 20 not run", n)
	}
}
