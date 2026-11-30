// SPDX-License-Identifier: MIT

package client

import (
	"fmt"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/guard"
)

// ErrServiceNotAllowed is returned, wrapped with the service, for a request
// that WithAllowedConfirmedServices or WithAllowedUnconfirmedServices does
// not list: nothing was sent. It wraps bacnet.ErrUnsupported, as the
// refusals of a disabled operation class do.
var ErrServiceNotAllowed = fmt.Errorf("%w: service not in the client's allow-list", bacnet.ErrUnsupported)

// serviceSet is a set of service choices.
type serviceSet [256]bool

func newServiceSet(choices []uint8) *serviceSet {
	s := new(serviceSet)
	for _, c := range choices {
		s[c] = true
	}
	return s
}

// WithAllowedConfirmedServices restricts the confirmed requests the client
// sends to the listed service choices (apdu.Service…). Every path is
// covered: the typed helpers, InvokeConfirmed and the renewals and
// cancellations of COV subscriptions. A request for any other service
// fails with ErrServiceNotAllowed before an invoke ID is taken or anything
// is sent, and is reported as a FactSendRefused.
//
// Without the option there is no per-service table: the client sends every
// confirmed service its operation classes allow, as before. With it and an
// empty list, it sends no confirmed request at all. The table is
// supplemental: a service it lists still needs its operation class
// (WithDeviceManagementEnabled for DeviceCommunicationControl and
// ReinitializeDevice). A later call replaces the list of an earlier one.
// Answers to the requests of peers (SimpleACK, Error, Reject, Abort,
// SegmentACK) and BVLC and network layer messages are not services and are
// not in the table.
func WithAllowedConfirmedServices(choices ...uint8) Option {
	return func(c *config) { c.allowedConfirmed = newServiceSet(choices) }
}

// WithAllowedUnconfirmedServices restricts the unconfirmed requests the
// client sends to the listed service choices (apdu.Service…): Who-Is
// (SendWhoIs, Discover), Who-Has, the time synchronizations, private
// transfer, text message, WriteGroup, Who-Am-I, You-Are and
// InvokeUnconfirmed. Any other fails with ErrServiceNotAllowed before
// anything is sent, and is reported as a FactSendRefused.
//
// Without the option the client sends every unconfirmed service; with it
// and an empty list, none. A later call replaces the list of an earlier
// one.
func WithAllowedUnconfirmedServices(choices ...uint8) Option {
	return func(c *config) { c.allowedUnconfirmed = newServiceSet(choices) }
}

// OutboundRequest is a request the application asked the client to send.
type OutboundRequest struct {
	// Confirmed is true for a confirmed request.
	Confirmed bool
	// Service is the service choice (apdu.Service…).
	Service uint8
	// Destination is the B/IP node the datagram was for: the device, its
	// router, or the broadcast destination the caller gave.
	Destination bip.Endpoint
	// Address is the BACnet address of the device when the caller gave
	// one (a Target's Address, a Who-Is or Who-Has DNET), else the zero
	// Address.
	Address bacnet.Address
	// Broadcast is true for a request the caller asked to broadcast.
	Broadcast bool
}

// allowSend applies the allow-list of the request's kind. A refusal is
// reported as a FactSendRefused, on the caller's goroutine, and returned.
func (c *Client) allowSend(r OutboundRequest) error {
	set := c.cfg.allowedUnconfirmed
	if r.Confirmed {
		set = c.cfg.allowedConfirmed
	}
	if set == nil || set[r.Service] {
		return nil
	}
	err := fmt.Errorf("%w: service %d", ErrServiceNotAllowed, r.Service)
	if p, ok := ConfirmedServicePolicyFor(r.Service); ok && r.Confirmed {
		err = fmt.Errorf("%w: %s", ErrServiceNotAllowed, p.Name)
	}
	if fn := c.cfg.observer; fn != nil {
		f := Fact{Kind: FactSendRefused, Outbound: r, Err: err}
		if res := guard.Call(func() { fn(f) }); !res.Returned {
			c.callbackFailed("observer", res)
		}
	}
	return err
}
