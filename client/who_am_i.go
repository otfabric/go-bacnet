// SPDX-License-Identifier: MIT

package client

import (
	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/service"
)

// WhoAmIDelivery is a Who-Am-I a device sent: its vendor, model name and
// serial number, and where it came from. A You-Are for it goes to Target()
// with InvokeUnconfirmed, or as a broadcast with YouAre.
type WhoAmIDelivery struct {
	Request service.WhoAmI
	// Address is the sender's BACnet address: its network and station
	// address behind a router, else its B/IP address on the local network.
	Address bacnet.Address
	// Origin is the B/IP node that sent the request (the Forwarded-NPDU's
	// origin when a BBMD forwarded it); Immediate is the node the datagram
	// came from (a router or a BBMD, else Origin).
	Origin    bip.Endpoint
	Immediate bip.Endpoint
	// LostBefore is the number of Who-Am-I and EventNotification handler
	// calls the client dropped, because their queue was full or the client
	// was closed, just before this one (see Client.ObservationsDropped).
	LostBefore uint64
}

// Target addresses the sender over the path its request came on, as
// DeviceObservation.Target does: through the router for a station on
// another network, at its own B/IP address for one a BBMD forwarded.
func (d WhoAmIDelivery) Target() Target {
	return pathTarget(d.Address, d.Origin, d.Immediate)
}

// WhoAmIHandler receives decoded Who-Am-I requests.
//
// The handler runs on a goroutine of its own, never on the receive loop,
// queued together with the EventNotification handler's calls (see
// EventNotificationHandler for the bound, the order and LostBefore). A
// handler that blocks delays only the calls queued behind it; it may call
// the Client's methods, Close included. Handler panics are recovered and
// reported.
type WhoAmIHandler func(WhoAmIDelivery)

// WithWhoAmIHandler registers a handler for inbound Who-Am-I requests, the
// requests a device without a configured identity sends to be given one with
// You-Are. Nil disables the handler; without one a Who-Am-I is ignored.
func WithWhoAmIHandler(h WhoAmIHandler) Option {
	return func(c *config) { c.whoAmIHandler = h }
}

// SetWhoAmIHandler installs or clears the inbound Who-Am-I handler. It may be
// called concurrently with reception.
func (c *Client) SetWhoAmIHandler(h WhoAmIHandler) {
	c.eventMu.Lock()
	c.whoAmIHandler = h
	c.eventMu.Unlock()
}

func (c *Client) deliverWhoAmI(req service.WhoAmI, src packetSource) {
	c.eventMu.Lock()
	h := c.whoAmIHandler
	c.eventMu.Unlock()
	if h == nil {
		return
	}
	d := WhoAmIDelivery{Request: req, Address: src.bacnetAddress, Origin: src.origin, Immediate: src.immediate}
	c.queueHandler("Who-Am-I handler", func(lostBefore uint64) {
		d.LostBefore = lostBefore
		c.runHandler("Who-Am-I handler panic", func() { h(d) })
	})
}
