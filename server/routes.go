// SPDX-License-Identifier: MIT

package server

import (
	"encoding/binary"
	"sync"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/npdu"
)

// maxRoutes is the default of RecipientLimits.Routes: it bounds the router
// table, and the networks a router is being asked for at once.
const maxRoutes = 64

// routeRecheck is the default of RecipientLimits.RouteRecheck: the shortest
// time between two Who-Is-Router-To-Network that the server sends for one
// network because another router than the one that answered it shows up.
const routeRecheck = 5 * time.Minute

// routeTable maps a remote network number to the B/IP address of the
// router that reaches it, for the server's own requests to remote
// stations (event notification recipients). The server is not a router:
// it learns routes only from what it receives. An NPDU with SNET/SADR
// (clause 6.2.2) came from that network through the B/IP node that sent
// it (the Forwarded-NPDU origin, else the sender), which bacnet-stack
// likewise keeps as the MAC of a remote source (h_bbmd.c bvlc_handler);
// I-Am-Router-To-Network names the networks its sender reaches (clause
// 6.4.2).
//
// A route is one of two kinds. An answered route is the I-Am-Router-To-
// Network that followed the server's own Who-Is-Router-To-Network within
// the answer window; anything else is an observed route. A newer
// observation replaces an observed route. It does not replace an answered
// one: the server then asks again (at most once per recheck and network),
// and the answer decides. When the table is full the route used
// or heard from longest ago makes room, observed routes first.
type routeTable struct {
	mu     sync.Mutex
	routes map[uint16]route
	asked  map[uint16]time.Time // Who-Is-Router-To-Network sent, and when
	// limit bounds routes and asked; recheck is RecipientLimits.RouteRecheck.
	limit   int
	recheck time.Duration
}

type route struct {
	router   bip.Endpoint
	seen     time.Time
	answered bool
}

func newRouteTable(l RecipientLimits) *routeTable {
	return &routeTable{routes: make(map[uint16]route), asked: make(map[uint16]time.Time), limit: l.Routes, recheck: l.RouteRecheck}
}

// learnt is what learn did with a route.
type learnt struct {
	// evicted is set with the network whose route made room.
	evicted bool
	network uint16
	// recheck: the route differs from the answered one, which is kept.
	recheck bool
	// decide: the table would record router for a network it does not
	// have it for, and the route was not decided; nothing changed.
	decide bool
}

// learn records that router reaches network, heard at heard. announced says
// that the router said so itself (I-Am-Router-To-Network), which makes it
// the answer to a Who-Is-Router-To-Network sent within window.
func (t *routeTable) learn(network uint16, router bip.Endpoint, heard time.Time, announced bool, window time.Duration) learnt {
	return t.learnIf(network, router, heard, announced, window, true)
}

// learnIf is learn when decided; otherwise it changes nothing and returns
// decide where learn would record router for a network that the table
// does not route through router (a new network, another router), so that
// the caller asks the route decision first and calls it again.
//
// What was heard waits for the link goroutine and for decisions, so it may
// come here after what was heard later: a route heard before the one the
// table has through another router changes nothing, unless it is an answer
// and that one is not.
func (t *routeTable) learnIf(network uint16, router bip.Endpoint, heard time.Time, announced bool, window time.Duration, decided bool) learnt {
	if network == 0 || network == 0xFFFF || !router.IsValid() {
		return learnt{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	at, asked := t.asked[network]
	answer := announced && asked && !heard.Before(at) && heard.Sub(at) < window
	cur, known := t.routes[network]
	same := known && cur.router == router
	switch {
	case known && !same && cur.seen.After(heard) && (cur.answered || !answer):
		return learnt{}
	case !same && !decided && (answer || !known || !cur.answered):
		return learnt{decide: true}
	case answer:
		cur = route{router: router, seen: cur.seen, answered: true}
	case same:
	case cur.answered:
		return learnt{recheck: true}
	default:
		cur = route{router: router, seen: cur.seen}
	}
	var out learnt
	if !known && len(t.routes) >= t.limit {
		out = learnt{evicted: true, network: t.evictLocked()}
	}
	if heard.After(cur.seen) {
		cur.seen = heard
	}
	t.routes[network] = cur
	return out
}

// evictLocked removes the route heard from longest ago, an observed one
// when there is one, and returns its network. The caller holds t.mu; the
// table is not empty.
func (t *routeTable) evictLocked() uint16 {
	var oldest uint16
	var best route
	first := true
	for n, r := range t.routes {
		older := r.seen.Before(best.seen) || (r.seen.Equal(best.seen) && n < oldest)
		if first || (best.answered && !r.answered) || (best.answered == r.answered && older) {
			oldest, best, first = n, r, false
		}
	}
	delete(t.routes, oldest)
	return oldest
}

func (t *routeTable) lookup(network uint16) (bip.Endpoint, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.routes[network]
	return r.router, ok
}

// ask reports whether a Who-Is-Router-To-Network for network is due at
// now, and records it: at most one per network and every, and at most
// t.limit networks are asked for at once.
func (t *routeTable) ask(network uint16, now time.Time, every time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	at, pending := t.asked[network]
	if pending && now.Sub(at) < every {
		return false
	}
	if !pending && len(t.asked) >= t.limit {
		for n, at := range t.asked {
			if now.Sub(at) >= t.recheck {
				delete(t.asked, n)
			}
		}
		if len(t.asked) >= t.limit {
			return false
		}
	}
	t.asked[network] = now
	return true
}

// asking records that the question ask allowed is sent now.
func (t *routeTable) asking(network uint16, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, pending := t.asked[network]; pending || len(t.asked) < t.limit {
		t.asked[network] = now
	}
}

// unasked takes back what ask recorded for a question that is not sent.
func (t *routeTable) unasked(network uint16) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.asked, network)
}

// learnRoutes records the routes an inbound NPDU reveals; p is the peer
// that sent it, and p.origin the router. With WithRouteDecision a route
// that would change the table is decided first, on the link goroutine:
// onLink reports that the caller runs there.
func (s *Server) learnRoutes(n npdu.NPDU, p peer, onLink bool) {
	asked := false
	if n.Source.Scope() == bacnet.AddressRemoteStation {
		asked = s.learnRoute(n.Source.Network(), n.Source, p, false, onLink)
	}
	if n.NetworkMessage && n.NetMsgType == npdu.NetMsgIAmRouterToNetwork {
		nets, err := npdu.DecodeNetworkList(n.NetMsgData)
		if err != nil {
			return
		}
		if s.cfg.routeDecision != nil {
			nets = distinct(nets) // a refused network is not remembered
		}
		s.learnList(nets, p, onLink, asked)
	}
}

// learnList learns the routes to the networks an I-Am-Router-To-Network
// lists. On the link goroutine at most one of them asks the application's
// code in a turn (asked: this turn has): the rest of the list waits behind
// the other sources' work, in the place this work holds.
func (s *Server) learnList(nets []uint16, p peer, onLink, asked bool) {
	for i, net := range nets {
		if asked && onLink {
			rest := nets[i:]
			s.links.again(sourceOf(p.immediate.Addr), func() { s.learnList(rest, p, true, false) })
			return
		}
		asked = s.learnRoute(net, bacnet.Address{}, p, true, onLink)
	}
}

// distinct returns nets with each network once, in the order they came.
func distinct(nets []uint16) []uint16 {
	seen := make(map[uint16]bool, len(nets))
	out := nets[:0]
	for _, n := range nets {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// learnRoute records that p.origin routes to network; source is the
// station the NPDU came from when it was not announced. A route the
// decision has to be asked about is queued for the link goroutine when the
// caller is not on it, and dropped, reported, when that queue is full.
// asked reports that the application's code ran for it on the link
// goroutine: the route decision, or a BBMD's LocalBroadcast.
func (s *Server) learnRoute(network uint16, source bacnet.Address, p peer, announced, onLink bool) (asked bool) {
	router := p.origin
	l := s.routes.learnIf(network, router, p.heard, announced, s.answerWindow(), s.cfg.routeDecision == nil)
	if l.decide {
		if !onLink {
			if queued, overShare := s.toLink(p.immediate, func() { s.learnRoute(network, source, p, announced, true) }); !queued {
				r := Request{Kind: RequestRoute, Network: network, Requester: Requester{Endpoint: p.origin, Via: p.immediate}, Broadcast: p.broadcast}
				s.linkBusy("route decision", r, overShare)
			}
			return false
		}
		asked = true
		if s.decideRoute(network, source, p, announced) != nil {
			return asked
		}
		l = s.routes.learnIf(network, router, p.heard, announced, s.answerWindow(), true)
	}
	if l.evicted {
		s.report(diag.KindRegistryEviction, "route dropped for a newer one: table full", map[string]any{"network": l.network, "limit": s.routes.limit})
	}
	if l.recheck && s.routes.ask(network, s.clock.Now(), s.routes.recheck) {
		s.askRouter(network, p, onLink)
		asked = asked || onLink && s.cfg.bbmd != nil
	}
	return asked
}

// askRouter is whoIsRouter for a route an NPDU from p revealed. With a
// BBMD, whose LocalBroadcast is the application's code, it runs on the link
// goroutine, not on the receive loop: the time for its answer then counts
// from when it is sent, and a question refused at that queue, which is
// reported, was not asked, so the next NPDU that calls for it asks again.
func (s *Server) askRouter(network uint16, p peer, onLink bool) {
	if s.cfg.bbmd == nil || onLink {
		s.whoIsRouter(network)
		return
	}
	if queued, overShare := s.toLink(p.immediate, func() {
		s.routes.asking(network, s.clock.Now())
		s.whoIsRouter(network)
	}); !queued {
		s.routes.unasked(network)
		s.linkBusy("Who-Is-Router-To-Network", Request{Kind: RequestRoute, Network: network, Requester: Requester{Endpoint: p.origin, Via: p.immediate}, Broadcast: p.broadcast}, overShare)
	}
}

// whoIsRouter broadcasts Who-Is-Router-To-Network for a network
// (clause 6.4.1); the I-Am-Router-To-Network answer fills the table. The
// caller asks routeTable.ask first, which bounds how often it is sent.
func (s *Server) whoIsRouter(network uint16) {
	var frame []byte
	raw, err := npdu.Append(nil, npdu.NPDU{
		Version: npdu.Version1, NetworkMessage: true, NetMsgType: npdu.NetMsgWhoIsRouterToNetwork,
		NetMsgData: binary.BigEndian.AppendUint16(nil, network),
	})
	if err == nil {
		frame, err = bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: raw})
	}
	if err != nil {
		s.report(diag.KindEvent, "Who-Is-Router-To-Network not encoded", map[string]any{"error": err.Error()})
		return
	}
	ctx, cancel := clock.ContextWithTimeout(s.ctx, s.clock, s.cfg.apduTimeout)
	defer cancel()
	_ = s.sendPacket(ctx, bip.OutboundPacket{Data: frame, Broadcast: true})
	s.forwardLocal(raw)
}

// WithRouteDecision installs a decision point for the server's router
// table: d is asked, with a Request of kind RequestRoute, before the table
// records a router for a network that it does not reach through that
// router yet, whether the route was learnt from the SNET/SADR of a
// received NPDU or from an I-Am-Router-To-Network. It returns nil to allow
// and an error to refuse; a refused route is not recorded, and the next
// NPDU that reveals it is asked again (nothing is remembered between two).
// A route heard again through the router the table has is not asked: it
// was decided when it was recorded, and only its age is renewed.
//
// With it the event notifications to a device recipient on a remote network
// go through the router the table has for that network, as those to an
// address recipient do, and not through the node that sent the device's
// I-Am. The decision is about routes only: which address a device
// recipient has is learnt from its I-Am, and a node that claims to be the
// device on the local network, or as another station of a network with an
// allowed router, is for the Authorizer to refuse.
//
// Without it the table records every route it learns, as before; the
// Authorizer is not asked about routes. The decision is supplemental: the
// table's own rules (the answered route kept against observations, the
// limit of WithRecipientLimits) apply after an allow. It grants one route,
// which lasts until a newer route replaces it, the table makes room for
// another, Server.ForgetRoute removes it, or Close.
//
// It runs on the server's link goroutine, on a goroutine of its own while
// that one waits, so a blocking decision holds the link-layer work behind
// it, not the receive loop: the datagram that revealed the route is served
// meanwhile, and the route is recorded once the decision allows it. With
// the link goroutine held and its queue full, the route is not learnt
// (a FactLimit with ErrLinkBusy and a queue_drop diagnostic), and the next
// NPDU that reveals it asks again (see Authorizer). An
// I-Am-Router-To-Network that lists several networks is decided network by
// network, each once; when it is served on the link goroutine (with an
// Authorizer or a BBMD) one is decided in a turn, and the work of other
// sources is served between two. The context carries
// the APDU timeout (WithTransactionOptions) and ends at Close; the server
// waits for the decision that long at most, as for the Authorizer. A
// decision that panics or calls runtime.Goexit refuses (ErrDecisionFailed),
// one that allows after its context ended or after Close, or that has not
// returned by its deadline, refuses (ErrLateDecision). Each decision is reported as a FactDecided. A nil
// decision is invalid.
func WithRouteDecision(d Authorizer) Option {
	return func(c *config) {
		if d == nil {
			c.invalid("nil route decision")
		}
		c.routeDecision = d
	}
}

// decideRoute asks the route decision about the route to network that an
// NPDU from p (from source, when not announced) reveals.
func (s *Server) decideRoute(network uint16, source bacnet.Address, p peer, announced bool) error {
	r := Request{ID: s.ids.Add(1), Kind: RequestRoute, Network: network, Requester: Requester{Endpoint: p.origin, Via: p.immediate}, Broadcast: p.broadcast}
	if !announced {
		r.Requester.Source = source
	}
	return s.decide(s.ctx, "route decision", s.cfg.routeDecision, r)
}

// ForgetRoute removes the router table's route to network and reports
// whether there was one: the application ends a route it allowed
// (WithRouteDecision), or one the server learnt without a decision. The
// next NPDU that reveals a route to the network is learnt, or decided,
// again. A Who-Is-Router-To-Network already sent for it is not withdrawn.
func (s *Server) ForgetRoute(network uint16) bool {
	return s.routes.forget(network)
}

func (t *routeTable) forget(network uint16) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.routes[network]
	delete(t.routes, network)
	return ok
}
