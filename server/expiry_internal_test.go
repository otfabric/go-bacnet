// SPDX-License-Identifier: MIT

package server

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/service"
)

// COV subscriptions, DCC durations and stale reassemblies end on the
// server's expiry goroutine, which runs none of the application's code: a
// Poller or an event evaluation that is slow or does not return does not
// keep them, or their places among the limits, past their time. Up to
// v0.22.0 they ended on the housekeeping goroutine, after the objects'
// Poll. The tests run in a synctest bubble: the times pass on the
// bubble's clock.

// holdPoll adds an object whose Poll does not return until release is
// called, and returns once housekeeping is in it.
func holdPoll(t *testing.T, h *harness, instance uint32) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	entered := make(chan struct{})
	first := true
	po := &pollObject{appObject: newAppObject(t, instance, "held"), poll: func() {
		if first {
			first = false
			close(entered)
			<-gate
		}
	}}
	if err := h.dev.Add(po); err != nil {
		t.Fatal(err)
	}
	<-entered
	return func() { close(gate) }
}

func (h *harness) covSubscriptions() int {
	h.s.cov.mu.Lock()
	defer h.s.cov.mu.Unlock()
	return len(h.s.cov.subs)
}

func (h *harness) dccMode() service.EnableDisable {
	h.s.dcc.mu.Lock()
	defer h.s.dcc.mu.Unlock()
	return h.s.dcc.mode
}

func subscribeAV1(t *testing.T, lifetime uint32) []byte {
	return mustEncode(t)(service.EncodeSubscribeCOV(service.SubscribeCOVRequest{ProcessIdentifier: 1, MonitoredObject: av1, Lifetime: lifetime}))
}

func isCOVNotification(s sent) bool {
	return s.pdu.Type == apdu.TypeUnconfirmedRequest && s.pdu.UnconfirmedRequest.ServiceChoice == apdu.ServiceUnconfirmedCOV
}

// TestExpiredSubscriptionFreedWhilePollHeld: with Poll held, a 60 s
// subscription ends at its time: a change no longer notifies it, and its
// place among WithCOVLimits goes to another subscriber.
func TestExpiredSubscriptionFreedWhilePollHeld(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, WithCOVLimits(1, 0))
		h.confirmed(1, apdu.ServiceSubscribeCOV, subscribeAV1(t, 60))
		h.expectType(apdu.TypeSimpleACK)
		release := holdPoll(t, h, 2)
		defer release()
		time.Sleep(61500 * time.Millisecond)
		idle()
		if n := h.covSubscriptions(); n != 0 {
			t.Fatalf("%d subscriptions 1.5 s after their lifetime", n)
		}
		before := len(h.tr.Outbox())
		h.confirmed(2, apdu.ServiceWriteProperty, writeOf(t, av1, 77))
		idle()
		if n := h.sentTo(clientEP, isCOVNotification); n != 1 { // the initial one only
			t.Fatalf("%d notifications to the expired subscriber", n)
		}
		other := bip.NewEndpoint(netip.MustParseAddrPort("10.9.9.9:47808"))
		h.injectFrom(other, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, ExpectingReply: true,
			APDU: apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{MaxAPDU: 5, InvokeID: 3, ServiceChoice: apdu.ServiceSubscribeCOV, Payload: subscribeAV1(t, 60)})})
		idle()
		acked := false
		for _, p := range h.tr.Outbox()[before:] {
			if s := decodeSent(t, p); p.Destination == other && s.pdu.Type == apdu.TypeSimpleACK {
				acked = true
			}
		}
		if !acked {
			t.Fatal("another subscriber refused the place of the expired subscription")
		}
	})
}

// TestStaleReassembliesFreedWhilePollHeld: with Poll held, reassemblies
// whose segment timer ran out end on time, and a third origin's segmented
// request is taken.
func TestStaleReassembliesFreedWhilePollHeld(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, WithMaxAPDU(128), WithSegmentation(8, 4), WithSegmentLimits(SegmentLimits{Reassemblies: 2, ReassembliesPerOrigin: 1}))
		release := holdPoll(t, h, 2)
		defer release()
		for i := range 2 {
			from := bip.NewEndpoint(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 1, 1, byte(i + 1)}), 47808))
			h.firstSegment(from, byte(i+1), 1, []byte{0x0c, 0x00})
		}
		idle()
		if open, _, _ := h.reassembly(); open != 2 {
			t.Fatalf("%d reassemblies open", open)
		}
		time.Sleep(2 * time.Second) // the segment timer (200 ms, twice) and one expiry tick
		idle()
		if open, _, tx := h.reassembly(); open != 0 || tx != 0 {
			t.Fatalf("stale reassemblies kept: open %d, transactions %d", open, tx)
		}
		before := h.aborts(0x09) // out of resources
		h.firstSegment(bip.NewEndpoint(netip.MustParseAddrPort("10.1.1.9:47808")), 9, 1, []byte{0x0c, 0x00})
		idle()
		if h.aborts(0x09) > before {
			t.Fatal("a third origin's segmented request refused")
		}
	})
}

// TestExpiryOnTimeWithSlowObjects: many objects whose Poll is slow, one
// whose Poll does not return, and event evaluations that are slow or do
// not return: a subscription, a DCC duration and a reassembly still end
// within one expiry tick of their time.
func TestExpiryOnTimeWithSlowObjects(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, WithPassword("secret"), WithMaxAPDU(128), WithSegmentation(8, 4),
			WithTransactionOptions(3*time.Second, 1, 2*time.Second))
		gate := make(chan struct{})
		defer close(gate)
		for i := range 40 {
			po := &pollObject{appObject: newAppObject(t, uint32(10+i), fmt.Sprint("slow ", i)), poll: func() { time.Sleep(2 * time.Second) }}
			if err := h.dev.Add(po); err != nil {
				t.Fatal(err)
			}
		}
		for i := range 10 {
			ro := &reportingObject{appObject: newAppObject(t, uint32(100+i), fmt.Sprint("eval ", i)), evaluate: func() { time.Sleep(3 * time.Second) }}
			if err := h.dev.Add(ro); err != nil {
				t.Fatal(err)
			}
		}
		ro := &reportingObject{appObject: newAppObject(t, 200, "held eval"), evaluate: func() { <-gate }}
		if err := h.dev.Add(ro); err != nil {
			t.Fatal(err)
		}
		po := &pollObject{appObject: newAppObject(t, 201, "held poll"), poll: func() { <-gate }}
		if err := h.dev.Add(po); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		idle()
		start := time.Now()
		h.confirmed(1, apdu.ServiceSubscribeCOV, subscribeAV1(t, 10))
		one := uint16(1)
		h.confirmed(2, apdu.ServiceDeviceCommunicationControl, dcc(t, service.EnableDisableDisableInitiation, &one, "secret"))
		h.firstSegment(bip.NewEndpoint(netip.MustParseAddrPort("10.1.1.1:47808")), 1, 3, []byte{0x0c, 0x00})
		idle()
		if h.covSubscriptions() != 1 || h.dccMode() != service.EnableDisableDisableInitiation {
			t.Fatalf("subscriptions %d, DCC %v", h.covSubscriptions(), h.dccMode())
		}
		if open, _, _ := h.reassembly(); open != 1 {
			t.Fatalf("%d reassemblies open", open)
		}
		// The reassembly's deadline is twice the segment timeout (4 s), the
		// subscription's lifetime 10 s and the DCC duration 1 minute; each
		// ends at the first expiry tick after.
		for _, c := range []struct {
			at   time.Duration
			name string
			done func() bool
		}{
			{5 * time.Second, "reassembly", func() bool { open, _, _ := h.reassembly(); return open == 0 }},
			{11 * time.Second, "subscription", func() bool { return h.covSubscriptions() == 0 }},
			{61 * time.Second, "DCC duration", func() bool { return h.dccMode() == service.EnableDisableEnable }},
		} {
			time.Sleep(c.at - time.Since(start))
			idle()
			if !c.done() {
				t.Errorf("%s not ended %v after it began", c.name, c.at)
			}
		}
	})
}
