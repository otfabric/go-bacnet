// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"net/netip"
	"testing"

	"github.com/otfabric/go-bacnet/bip"
)

// shareHeld is how many places the source of ep holds.
func (h *harness) shareHeld(ep bip.Endpoint) int {
	h.s.share.mu.Lock()
	defer h.s.share.mu.Unlock()
	return h.s.share.held[sourceOf(ep.Addr)]
}

// shareSources is how many sources hold places.
func (h *harness) shareSources() int {
	h.s.share.mu.Lock()
	defer h.s.share.mu.Unlock()
	return len(h.s.share.held)
}

// shareRefused is how much work was refused at its source's share.
func (h *harness) shareRefused() uint64 {
	h.s.share.mu.Lock()
	defer h.s.share.mu.Unlock()
	return h.s.share.refused
}

// sourceOf groups by IPv4 address, an IPv4 address mapped into IPv6 as
// that address, and IPv6 addresses by their /64; the port and an IPv6
// zone do not count.
func TestLinkShareSourceOf(t *testing.T) {
	src := func(s string) netip.Prefix { return sourceOf(netip.MustParseAddrPort(s)) }
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"10.0.0.1:47808", "10.0.0.1:47809", true},
		{"10.0.0.1:47808", "10.0.0.2:47808", false},
		{"[::ffff:10.0.0.1]:47808", "10.0.0.1:47808", true},
		{"[2001:db8:0:1::1]:47808", "[2001:db8:0:1:ffff::2]:47809", true},
		{"[2001:db8:0:1::1]:47808", "[2001:db8:0:2::1]:47808", false},
		{"[fe80::1%eth0]:47808", "[fe80::2%eth1]:47808", true},
	} {
		if got := src(tc.a) == src(tc.b); got != tc.same {
			t.Errorf("%s and %s: same source %v, want %v (%v, %v)", tc.a, tc.b, got, tc.same, src(tc.a), src(tc.b))
		}
	}
	if got := src("[::ffff:10.0.0.1]:47808"); got.String() != "10.0.0.1/32" {
		t.Errorf("mapped address: %v", got)
	}
	if got := src("[2001:db8:0:1::1]:1"); got.String() != "2001:db8:0:1::/64" {
		t.Errorf("IPv6 address: %v", got)
	}
	if got := sourceOf(netip.AddrPort{}); got.IsValid() {
		t.Errorf("no address: %v", got)
	}
}

// Work of a node without a valid address has no source: it takes a place
// of the queue only, and gives back none.
func TestLinkShareWithoutSource(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, WithRouteDecision(func(context.Context, Request) error { return nil }))
		ran := make(chan struct{})
		if queued, over := h.s.toLink(bip.Endpoint{}, func() { close(ran) }); !queued || over {
			t.Fatalf("queued %v, over the share %v", queued, over)
		}
		<-ran
		idle()
		h.s.share.mu.Lock()
		defer h.s.share.mu.Unlock()
		if len(h.s.share.held) != 0 || h.s.share.refused != 0 {
			t.Fatalf("held %v, refused %d", h.s.share.held, h.s.share.refused)
		}
	})
}
