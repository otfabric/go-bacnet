// SPDX-License-Identifier: MIT

package server

import (
	"net/netip"
	"sync"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/service"
)

// maxBindingChecks bounds the devices asked at once. They take invoke IDs
// from the pool of the event notifications, which has at least
// eventInvokeIDs: the checks leave those half of it. They take none of the
// places of RecipientLimits.PendingPerDestination: many devices may have to
// be asked at one BBMD, whose own notifications need those.
const maxBindingChecks = eventInvokeIDs / 2

// bindingChecks finds the address of event recipients whose I-Am came in a
// Forwarded-NPDU. Its datagram came from a BBMD, which distributes
// broadcasts and passes no unicast on, so the device is reached at the
// B/IP address that the message names as its original source (Annex J.2):
// its own, or that of the router in front of it. bacnet-stack (h_bbmd.c),
// BACpypes3 (ipv4/service.py) and BACnet4J (IpNetwork) use that address as
// it is. It is part of the
// message, though, and anyone can write it, so here it is a hint: the server asks there
// for the Object_Identifier of the Device object, and records the address
// only when the answer comes from it and names the device. This shows that
// the device is reached there, not who it is: BACnet/IP authenticates
// nothing.
//
// A BBMD that is the device itself, behind a NAT router and not configured
// for it, names an address that cannot be reached. When the origin does not
// answer, the node that sent the datagram is therefore asked too.
//
// A device is asked at one address at a time and, unless the answer confirms
// it, at most one address per APDU timeout. Of the I-Ams that arrive
// meanwhile the last one waits. At most maxBindingChecks devices are asked
// at once, and RecipientLimits.Addresses wait or are asked.
type bindingChecks struct {
	s  *Server
	mu sync.Mutex
	// claims holds the devices that are asked or wait for it, with the
	// claim to check next; nil while the last one is being checked.
	claims  map[uint32]*peer
	queue   []uint32
	running int
}

func newBindingChecks(s *Server) *bindingChecks {
	return &bindingChecks{s: s, claims: make(map[uint32]*peer)}
}

// add queues the check of the address that an I-Am of the device, forwarded
// to the server, claims.
func (c *bindingChecks) add(instance uint32, p peer) {
	if !c.s.dcc.mayInitiate(c.s.clock.Now()) {
		return
	}
	limit := c.s.cfg.recipLimits.Addresses
	c.mu.Lock()
	waiting, known := c.claims[instance]
	if waiting != nil && waiting.heard.After(p.heard) {
		c.mu.Unlock() // the workers took the two in the other order
		return
	}
	if !known && len(c.claims) >= limit {
		c.mu.Unlock()
		c.s.report(diag.KindEvent, "forwarded I-Am of an event recipient not checked: too many wait", map[string]any{"device": instance, "limit": limit})
		return
	}
	c.claims[instance] = &p
	if !known {
		c.queue = append(c.queue, instance)
	}
	start := !known && c.running < maxBindingChecks
	if start {
		c.running++
	}
	c.mu.Unlock()
	if start && !c.s.spawn(c.run) {
		c.mu.Lock() // closed: nothing is checked any more
		c.running--
		c.mu.Unlock()
	}
}

// run checks the queued devices until none is left.
func (c *bindingChecks) run() {
	for {
		c.mu.Lock()
		if len(c.queue) == 0 || c.s.ctx.Err() != nil {
			c.running--
			c.mu.Unlock()
			return
		}
		instance := c.queue[0]
		c.queue = c.queue[1:]
		p := *c.claims[instance]
		c.claims[instance] = nil
		c.mu.Unlock()

		c.check(instance, p)

		c.mu.Lock()
		if c.claims[instance] == nil {
			delete(c.claims, instance)
		} else {
			c.queue = append(c.queue, instance)
		}
		c.mu.Unlock()
	}
}

// check asks the device at the origin of p, then at the node that sent the
// datagram, and records the first address that answers as the device. It
// sends nothing once the device may not initiate (clause 16.1).
func (c *bindingChecks) check(instance uint32, p peer) {
	s := c.s
	if s.events.renew(instance, p) {
		return // confirmed while this claim waited
	}
	for _, to := range []bip.Endpoint{p.origin, p.immediate} {
		if !unicastNode(to) {
			continue
		}
		if !s.dcc.mayInitiate(s.clock.Now()) {
			return
		}
		pace, cancel := clock.ContextWithTimeout(s.ctx, s.clock, s.cfg.apduTimeout)
		if c.ask(instance, to, p.source) {
			cancel()
			s.events.bind(instance, binding{to: to, addr: p.source, seen: p.heard, said: p.heard})
			return
		}
		<-pace.Done() // a refusal is no reason to send faster than silence
		cancel()
		if s.ctx.Err() != nil {
			return
		}
	}
	s.report(diag.KindEvent, "forwarded I-Am of an event recipient not confirmed: the device does not answer there", map[string]any{"device": instance, "origin": p.origin.String(), "from": p.immediate.String()})
}

// ask reads the Object_Identifier of the Device object at to, or of the
// remote station source behind it, and reports whether it is the device. A
// lost datagram is repeated once.
func (c *bindingChecks) ask(instance uint32, to bip.Endpoint, source bacnet.Address) bool {
	s := c.s
	want := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: instance}
	payload, err := service.EncodeReadProperty(service.ReadPropertyRequest{Object: want, Property: bacnet.PropertyReference{Identifier: bacnet.PropertyObjectIdentifier}})
	if err != nil {
		return false
	}
	pdu, err := s.req.request(s.ctx, to, source, apdu.ServiceReadProperty, payload, min(s.cfg.retries, 1))
	if err != nil || pdu.Type != apdu.TypeComplexACK || pdu.ComplexACK.SegmentedMessage {
		return false
	}
	ack, err := service.DecodeReadPropertyACK(pdu.ComplexACK.Payload, s.limits)
	if err != nil || ack.Object != want || ack.Property.Identifier != bacnet.PropertyObjectIdentifier {
		return false
	}
	id, err := bacnet.AsObjectID(ack.Value)
	return err == nil && id == want
}

// unicastNode reports whether ep can be one node. The broadcast address of
// a subnet is not recognised, because the server does not know the masks; no
// answer comes from it, so it is never recorded.
func unicastNode(ep bip.Endpoint) bool {
	if !ep.IsValid() {
		return false
	}
	a := ep.Addr.Addr()
	return !a.IsUnspecified() && !a.IsMulticast() && a != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}
