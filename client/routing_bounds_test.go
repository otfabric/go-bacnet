// SPDX-License-Identifier: MIT

package client

import (
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/bip"
)

func boundsRouter(i int) bip.Endpoint {
	return bip.NewEndpoint(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}), 47808))
}

func networkRange(first, n int) []uint16 {
	out := make([]uint16, n)
	for i := range out {
		out[i] = uint16(first + i)
	}
	return out
}

// A state change for a network the cache has no route to leaves nothing in
// the cache; one for a known network changes its route.
func TestRouterCacheStateChangeOfUnknownNetworks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	hop := boundsRouter(1)
	for _, tc := range []struct {
		name string
		mark func(r *routerCache, networks []uint16)
		want RouteState
	}{
		{"busy", func(r *routerCache, n []uint16) { r.markBusy(n, hop, now) }, RouteBusy},
		{"available", func(r *routerCache, n []uint16) { r.markAvailable(n, hop, now) }, RouteAvailable},
		{"rejected", func(r *routerCache, n []uint16) {
			for _, network := range n {
				r.markRejected(network, hop, 1, now)
			}
		}, RouteRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRouterCache()
			tc.mark(r, networkRange(1, 1000))
			if n := len(r.byNet); n != 0 {
				t.Fatalf("%d networks held without a route", n)
			}
			r.upsertLearned(7, hop, bip.Endpoint{}, now)
			tc.mark(r, networkRange(1, 1000))
			if n := len(r.byNet); n != 1 {
				t.Fatalf("%d networks held for one route", n)
			}
			if rs := r.routes(7); len(rs) != 1 || rs[0].State != tc.want {
				t.Fatalf("route of the known network: %+v", rs)
			}
		})
	}
}

// The routes examined for one announced network do not depend on how many
// networks were announced or named before, and both caps hold.
func TestRouterCacheMaintenanceIndependentOfSize(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	hop := boundsRouter(1)
	r := newRouterCache()
	r.markBusy(networkRange(1, 4000), hop, now)
	for _, network := range networkRange(1, r.maxGlobal) {
		r.upsertLearned(network, hop, bip.Endpoint{}, now)
	}
	const extra = 2000
	r.maintSteps = 0
	for _, network := range networkRange(10000, extra) {
		r.upsertLearned(network, hop, bip.Endpoint{}, now)
	}
	if per := float64(r.maintSteps) / extra; per > 2 {
		t.Errorf("%.1f entries examined per announced network, want <= 2", per)
	}
	if n := len(r.byNet); n > r.maxGlobal {
		t.Errorf("%d networks held, want <= %d", n, r.maxGlobal)
	}
	total := 0
	for network := range r.byNet {
		total += len(r.routes(network))
	}
	if total != r.maxGlobal {
		t.Errorf("%d routes held, want %d", total, r.maxGlobal)
	}
}

// Over the global cap the route seen least recently goes, wherever it is;
// a state change counts as seen. The cap per network drops the route
// learned first, and a dropped route does not count any more.
func TestRouterCacheEvictionOrder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tick := func() time.Time { now = now.Add(time.Second); return now }
	r := newRouterCache()
	r.maxGlobal, r.maxPerNet = 4, 2
	hops := []bip.Endpoint{boundsRouter(1), boundsRouter(2), boundsRouter(3)}
	learn := func(network uint16, hop bip.Endpoint) { r.upsertLearned(network, hop, bip.Endpoint{}, tick()) }
	held := func() map[uint16]int {
		out := map[uint16]int{}
		for network := range r.byNet {
			out[network] = len(r.routes(network))
		}
		return out
	}

	for _, hop := range hops {
		learn(1, hop)
	}
	if rs := r.routes(1); len(rs) != 2 || !rs[0].NextHop.Equal(hops[1]) || !rs[1].NextHop.Equal(hops[2]) {
		t.Fatalf("after the cap per network: %+v", rs)
	}
	learn(2, hops[0])
	learn(3, hops[0]) // four routes: the dropped one is not counted
	if h := held(); len(h) != 3 || h[1] != 2 {
		t.Fatalf("at the global cap: %v", h)
	}
	r.markBusy([]uint16{1}, hops[1], tick())
	learn(4, hops[0]) // evicts hops[2] of network 1
	if rs := r.routes(1); len(rs) != 1 || !rs[0].NextHop.Equal(hops[1]) {
		t.Fatalf("network 1 after an eviction: %+v", rs)
	}
	learn(5, hops[0]) // evicts network 2 and its key
	if h := held(); len(h) != 4 || h[2] != 0 {
		t.Fatalf("after the second eviction: %v", h)
	}
	if n := r.recency.Len(); n != 4 {
		t.Fatalf("%d routes counted, want 4", n)
	}
}
