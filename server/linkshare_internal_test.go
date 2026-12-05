// SPDX-License-Identifier: MIT

package server

import (
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/npdu"
)

// The share of the link goroutine's queue one source holds (linkShare):
// the datagrams of one IPv4 address, whatever their port, or of one IPv6
// /64, take at most an eighth of it.

// sourceEP is the B/IP node at port of source n (10.2.0.n).
func sourceEP(n int, port uint16) bip.Endpoint {
	return bip.NewEndpoint(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 2, 0, byte(n)}), port))
}

// shareHarness is a BBMD server whose Authorizer holds every BVLC function
// until gate closes; the first registration, from endpointN(100), holds
// the link goroutine once the function returns.
func shareHarness(t *testing.T, gate chan struct{}) *harness {
	t.Helper()
	a, entered := held(gate, RequestBVLC)
	h, _, _ := bbmdHarness(t, WithAuthorizer(a))
	h.register(endpointN(100))
	<-entered
	return h
}

func (h *harness) register(from bip.Endpoint) {
	h.t.Helper()
	h.injectBVLC(from, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60})
}

// expectNAK asserts that the next packet sent is a Register-Foreign-Device
// NAK to to.
func (h *harness) expectNAK(to bip.Endpoint) {
	h.t.Helper()
	got := h.next()
	if got.bvlc.Function != bvlc.FunctionResult || got.bvlc.ResultCode != bvlc.ResultRegisterForeignDeviceNAK || got.pkt.Destination != to {
		h.t.Fatalf("sent %+v to %v, want a registration NAK to %v", got.bvlc, got.pkt.Destination, to)
	}
}

// One source that sends while the link goroutine is held takes at most
// linkShare places, also from another port: the next is refused at once,
// with its NAK, and only counted on the receive loop. Housekeeping reports
// the count as one queue_drop diagnostic; neither it nor the refusal is a
// FactLimit.
func TestLinkShareBoundsOneSource(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		var facts decisions
		a, entered := held(gate, RequestBVLC)
		h, _, _ := bbmdHarness(t, WithAuthorizer(a), WithObserver(facts.observe))
		h.register(endpointN(100))
		<-entered
		for i := range linkShare {
			h.register(sourceEP(1, uint16(47808+i)))
		}
		h.silent(0)

		over := sourceEP(1, 40000)
		h.register(over)
		h.expectNAK(over)
		h.register(over)
		h.expectNAK(over)
		if n := len(h.diagnostics("queue_drop")); n != 0 {
			t.Fatalf("%d queue_drop diagnostics on the receive loop", n)
		}
		h.flush()
		if limits := facts.factsOf(FactLimit); len(limits) != 0 {
			t.Fatalf("limit facts %+v", limits)
		}
		if held, refused := h.shareHeld(over), h.shareRefused(); held != linkShare || refused != 2 {
			t.Fatalf("source holds %d places, %d refused", held, refused)
		}

		time.Sleep(time.Second) // housekeeping's tick
		idle()
		drops := h.diagnostics("queue_drop")
		if len(drops) != 1 || drops[0].Fields["dropped"] != uint64(2) || drops[0].Fields["last_source"] != "10.2.0.1/32" {
			t.Fatalf("queue_drop diagnostics %+v", drops)
		}
		time.Sleep(time.Second)
		idle()
		if n := len(h.diagnostics("queue_drop")); n != 1 {
			t.Fatalf("%d queue_drop diagnostics without a new refusal", n)
		}
	})
}

// A source at its share leaves the others served: their work is queued
// and done once the link goroutine goes on, and the source's own places
// are given back as its work runs.
func TestLinkShareLeavesOtherSourcesServed(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		h := shareHarness(t, gate)
		for i := range linkShare + 1 {
			h.register(sourceEP(1, uint16(47808+i)))
		}
		h.expectNAK(sourceEP(1, uint16(47808+linkShare)))

		other := sourceEP(2, 47808)
		h.register(other)
		h.silent(0)
		close(gate)
		idle()
		answered := 0
		for range linkShare + 2 {
			got := h.next()
			if got.bvlc.Function != bvlc.FunctionResult || got.bvlc.ResultCode != bvlc.ResultSuccessfulCompletion {
				t.Fatalf("sent %+v to %v", got.bvlc, got.pkt.Destination)
			}
			if got.pkt.Destination == other {
				answered++
			}
		}
		if answered != 1 {
			t.Fatalf("the other source answered %d times", answered)
		}
		if left := h.shareSources(); left != 0 {
			t.Fatalf("%d sources still hold places", left)
		}
		// Its places given back, the first source is queued again.
		h.register(sourceEP(1, 40000))
		if got := h.next(); got.bvlc.ResultCode != bvlc.ResultSuccessfulCompletion {
			t.Fatalf("sent %+v", got.bvlc)
		}
	})
}

// It takes 8 sources to fill the queue: 7 sources that each send more
// than their share leave room for the eighth's share, and only then is
// the queue full, for a ninth source too. Work over the share of an
// I-Am-Router-To-Network and of a route is refused as well.
func TestLinkShareEightSourcesFillTheQueue(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		var facts decisions
		a, entered := held(gate, RequestBVLC, RequestNetwork)
		d, _ := held(gate, RequestRoute)
		h, _, _ := bbmdHarness(t, WithAuthorizer(a), WithRouteDecision(d), WithObserver(facts.observe))
		h.register(endpointN(100))
		<-entered
		const sources = linkQueue / linkShare
		if sources != 8 {
			t.Fatalf("%d sources fill the queue", sources)
		}
		for n := 1; n < sources; n++ {
			for i := range linkShare + 1 {
				h.register(sourceEP(n, uint16(47808+i)))
			}
			h.expectNAK(sourceEP(n, uint16(47808+linkShare)))
		}
		// The 7 sources over their share: an I-Am-Router-To-Network and a
		// route are refused too, unreported on the receive loop, and the
		// request that revealed the route is answered.
		h.injectFrom(sourceEP(1, 47808), bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, NetworkMessage: true,
			NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 5}})
		h.remoteRead(sourceEP(2, 47808), 9, 3)
		h.expectType(apdu.TypeComplexACK)
		h.silent(0)

		for i := range linkShare {
			h.register(sourceEP(sources, uint16(47808+i)))
		}
		h.silent(0)
		if got := h.s.links.len(); got != linkQueue {
			t.Fatalf("%d queued", got)
		}
		h.flush()
		if limits := facts.factsOf(FactLimit); len(limits) != 0 {
			t.Fatalf("limit facts before the queue is full: %+v", limits)
		}
		ninth := sourceEP(sources+1, 47808)
		h.register(ninth)
		h.expectNAK(ninth)
		h.flush()
		if limits := facts.factsOf(FactLimit); len(limits) != 1 || limits[0].Request.Requester.Endpoint != ninth {
			t.Fatalf("limit facts %+v", limits)
		}
		if _, ok := h.s.routes.lookup(5); ok {
			t.Fatal("a network layer message over the share was acted on")
		}
		if refused := h.shareRefused(); refused != sources-1+2 {
			t.Fatalf("%d refused at the share", refused)
		}
	})
}
