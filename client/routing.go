// SPDX-License-Identifier: MIT

package client

import (
	"container/list"
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/npdu"
)

// RouteSource identifies how a route was learned.
type RouteSource uint8

const (
	RouteSourceLearned RouteSource = iota
	RouteSourceManual
)

// RouteState is the usability of a learned next hop.
type RouteState uint8

const (
	RouteAvailable RouteState = iota
	RouteBusy
	RouteRejected
	RouteExpired
)

// Route is one next-hop toward a remote BACnet network.
type Route struct {
	Network      uint16
	NextHop      bip.Endpoint
	LearnedAt    time.Time
	LastSeen     time.Time
	BusyUntil    time.Time
	State        RouteState
	RejectReason uint8
	RejectedAt   time.Time
	Source       RouteSource
}

// routeEntry is one cached route and its position in the recency list.
type routeEntry struct {
	Route
	elem *list.Element // Value is the *routeEntry
}

// routerCache holds the learned next hops, at most maxPerNet for a network
// and maxGlobal in total. A network is in byNet only while it has a route.
//
// The routes are kept on a recency list ordered by LastSeen (least recently
// seen first), whose length is their number, so the work for one announced
// network does not grow with the cache.
type routerCache struct {
	mu           sync.RWMutex
	byNet        map[uint16][]*routeEntry
	recency      *list.List
	ttl          time.Duration
	maxPerNet    int
	maxGlobal    int
	busyDuration time.Duration

	// maintSteps counts entries examined by eviction (tests).
	maintSteps uint64
}

func newRouterCache() *routerCache {
	return &routerCache{
		byNet:        make(map[uint16][]*routeEntry),
		recency:      list.New(),
		ttl:          10 * time.Minute,
		maxPerNet:    8,
		maxGlobal:    256,
		busyDuration: 30 * time.Second,
	}
}

func (r *routerCache) upsertLearned(network uint16, nextHop, _ bip.Endpoint, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.byNet[network] {
		if e.NextHop.Equal(nextHop) {
			e.State = RouteAvailable
			e.BusyUntil = time.Time{}
			e.RejectReason = 0
			r.seenLocked(e, now)
			return
		}
	}
	e := &routeEntry{Route: Route{
		Network:   network,
		NextHop:   nextHop,
		LearnedAt: now,
		LastSeen:  now,
		State:     RouteAvailable,
		Source:    RouteSourceLearned,
	}}
	e.elem = r.recency.PushBack(e)
	r.byNet[network] = append(r.byNet[network], e)
	if routes := r.byNet[network]; len(routes) > r.maxPerNet {
		r.removeLocked(routes[0])
	}
	r.enforceGlobalLocked()
}

// seenLocked records that a peer named the route at now.
func (r *routerCache) seenLocked(e *routeEntry, now time.Time) {
	e.LastSeen = now
	r.recency.MoveToBack(e.elem)
}

// removeLocked drops a route, and its network with the last one.
func (r *routerCache) removeLocked(e *routeEntry) {
	r.recency.Remove(e.elem)
	routes := slices.DeleteFunc(r.byNet[e.Network], func(o *routeEntry) bool { return o == e })
	if len(routes) == 0 {
		delete(r.byNet, e.Network)
		return
	}
	r.byNet[e.Network] = routes
}

// enforceGlobalLocked drops the least recently seen learned routes over the
// global cap.
func (r *routerCache) enforceGlobalLocked() {
	for el := r.recency.Front(); el != nil && r.recency.Len() > r.maxGlobal; {
		r.maintSteps++
		e := el.Value.(*routeEntry)
		el = el.Next()
		if e.Source != RouteSourceManual {
			r.removeLocked(e)
		}
	}
}

func (r *routerCache) markBusy(networks []uint16, nextHop bip.Endpoint, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	until := now.Add(r.busyDuration)
	for _, network := range networks {
		for _, e := range r.byNet[network] {
			if e.NextHop.Equal(nextHop) || !nextHop.IsValid() {
				e.State = RouteBusy
				e.BusyUntil = until
				r.seenLocked(e, now)
			}
		}
	}
}

func (r *routerCache) markAvailable(networks []uint16, nextHop bip.Endpoint, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, network := range networks {
		for _, e := range r.byNet[network] {
			if e.NextHop.Equal(nextHop) || !nextHop.IsValid() {
				e.State = RouteAvailable
				e.BusyUntil = time.Time{}
				r.seenLocked(e, now)
			}
		}
	}
}

func (r *routerCache) markRejected(network uint16, nextHop bip.Endpoint, reason uint8, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.byNet[network] {
		if !nextHop.IsValid() || e.NextHop.Equal(nextHop) {
			e.State = RouteRejected
			e.RejectReason = reason
			e.RejectedAt = now
			r.seenLocked(e, now)
		}
	}
}

// selectNextHop returns a usable next hop fixed for the start of a transaction.
func (r *routerCache) selectNextHop(network uint16, now time.Time) (bip.Endpoint, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rs := r.byNet[network]
	for _, e := range rs {
		if r.ttl > 0 && now.Sub(e.LastSeen) > r.ttl {
			e.State = RouteExpired
			continue
		}
		if e.State == RouteBusy && !e.BusyUntil.IsZero() && !now.Before(e.BusyUntil) {
			e.State = RouteAvailable
			e.BusyUntil = time.Time{}
		}
	}
	for _, rt := range rs {
		if rt.State == RouteAvailable && rt.NextHop.IsValid() {
			return rt.NextHop, true
		}
	}
	return bip.Endpoint{}, false
}

func (r *routerCache) routes(network uint16) []Route {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rs := r.byNet[network]
	out := make([]Route, len(rs))
	for i, e := range rs {
		out[i] = e.Route
	}
	return out
}

func (c *Client) handleNetworkMessage(n npdu.NPDU, src packetSource) {
	now := c.clock.Now()
	switch n.NetMsgType {
	case npdu.NetMsgIAmRouterToNetwork:
		nets, err := npdu.DecodeNetworkList(n.NetMsgData)
		if err != nil {
			c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
			return
		}
		for _, netn := range nets {
			c.routers.upsertLearned(netn, src.immediate, src.origin, now)
		}
		c.diag.Report(diag.Event{
			Kind:    diag.KindRouter,
			Message: "I-Am-Router-To-Network",
			Fields:  map[string]any{"networks": nets, "next_hop": src.immediate.String()},
		})
	case npdu.NetMsgWhoIsRouterToNetwork:
		// Client does not answer as router.
	case npdu.NetMsgRouterBusyToNetwork:
		nets, err := npdu.DecodeNetworkList(n.NetMsgData)
		if err != nil {
			c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
			return
		}
		c.routers.markBusy(nets, src.immediate, now)
		c.diag.Report(diag.Event{Kind: diag.KindRouter, Message: "Router-Busy-To-Network", Fields: map[string]any{"networks": nets}})
	case npdu.NetMsgRouterAvailableToNetwork:
		nets, err := npdu.DecodeNetworkList(n.NetMsgData)
		if err != nil {
			c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
			return
		}
		c.routers.markAvailable(nets, src.immediate, now)
		c.diag.Report(diag.Event{Kind: diag.KindRouter, Message: "Router-Available-To-Network", Fields: map[string]any{"networks": nets}})
	case npdu.NetMsgRejectMessageToNetwork:
		reason, network, err := npdu.DecodeRejectMessageToNetwork(n.NetMsgData)
		if err != nil {
			c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
			return
		}
		c.routers.markRejected(network, src.immediate, reason, now)
		c.diag.Report(diag.Event{
			Kind:    diag.KindRouter,
			Message: "Reject-Message-To-Network",
			Fields:  map[string]any{"network": network, "reason": reason, "from": src.immediate.String()},
		})
	case npdu.NetMsgICouldBeRouterToNetwork:
		network, _, err := npdu.DecodeICouldBeRouterToNetwork(n.NetMsgData)
		if err != nil {
			c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
			return
		}
		c.diag.Report(diag.Event{
			Kind:    diag.KindRouter,
			Message: "I-Could-Be-Router-To-Network",
			Fields:  map[string]any{"network": network, "from": src.immediate.String()},
		})
	default:
		c.diag.Report(diag.Event{Kind: diag.KindRouter, Message: "unhandled network message", Fields: map[string]any{"type": n.NetMsgType}})
	}
}

// WhoIsRouterToNetwork sends a network-layer Who-Is-Router-To-Network as a
// local broadcast. network nil means query all.
func (c *Client) WhoIsRouterToNetwork(ctx context.Context, network *uint16) error {
	return c.WhoIsRouterToNetworkAt(ctx, bip.Endpoint{}, true, network)
}

// WhoIsRouterToNetworkAt sends Who-Is-Router-To-Network to dest.
func (c *Client) WhoIsRouterToNetworkAt(ctx context.Context, dest bip.Endpoint, broadcast bool, network *uint16) error {
	if c.isClosed() {
		return bacnet.ErrClosed
	}
	var data []byte
	if network != nil {
		data = binary.BigEndian.AppendUint16(nil, *network)
	}
	n := npdu.NPDU{
		Version:        npdu.Version1,
		NetworkMessage: true,
		NetMsgType:     npdu.NetMsgWhoIsRouterToNetwork,
		NetMsgData:     data,
		HopCount:       c.cfg.hopCount,
	}
	return c.sendNPDU(ctx, dest, broadcast, n)
}

// ErrNoRoute is returned by ResolveTarget when no usable router to the
// destination network is known. It wraps bacnet.ErrUnsupported, which earlier
// releases returned bare.
var ErrNoRoute = fmt.Errorf("%w: no route to network", bacnet.ErrUnsupported)

// ResolveTarget fills Endpoint from the router cache when Address is remote.
// Selection is fixed at call time for the subsequent transaction; route updates
// do not change an in-flight transaction's immediate peer.
func (c *Client) ResolveTarget(addr bacnet.Address, direct bip.Endpoint) (Target, error) {
	t := Target{Address: addr, Endpoint: direct}
	if addr.Scope() == bacnet.AddressRemoteStation || addr.Scope() == bacnet.AddressRemoteBroadcast {
		if hop, ok := c.routers.selectNextHop(addr.Network(), c.clock.Now()); ok {
			t.Endpoint = hop
		} else if !direct.IsValid() {
			return Target{}, fmt.Errorf("%w: no known router to network %d (send WhoIsRouterToNetwork first, or pass the router endpoint)",
				ErrNoRoute, addr.Network())
		}
	}
	return t, nil
}

// AllRoutes returns a copy of every cached route, ordered by network number.
func (c *Client) AllRoutes() []Route {
	if c == nil || c.routers == nil {
		return nil
	}
	c.routers.mu.RLock()
	defer c.routers.mu.RUnlock()
	nets := make([]uint16, 0, len(c.routers.byNet))
	for n := range c.routers.byNet {
		nets = append(nets, n)
	}
	slices.Sort(nets)
	var out []Route
	for _, n := range nets {
		for _, e := range c.routers.byNet[n] {
			out = append(out, e.Route)
		}
	}
	return out
}

// Routes returns a copy of cached routes for network.
func (c *Client) Routes(network uint16) []Route {
	if c == nil || c.routers == nil {
		return nil
	}
	return c.routers.routes(network)
}
