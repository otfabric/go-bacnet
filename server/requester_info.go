// SPDX-License-Identifier: MIT

package server

import (
	"context"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
)

// Requester is where a request the server is executing came from. BACnet/IP
// authenticates nobody (SECURITY.md): each field says how it was
// established, and none identifies a peer beyond that.
type Requester struct {
	// Endpoint is the B/IP node that originated the request: the
	// Forwarded-NPDU's originating address for a broadcast a BBMD
	// forwarded, else the node that sent the datagram. For a station on
	// another network that is its router; the station is Source. For a
	// forwarded broadcast it is claimed by the BBMD that forwarded it;
	// otherwise it is Via.
	Endpoint bip.Endpoint
	// Via is the B/IP node the datagram came from: a router or a BBMD for
	// remote and forwarded traffic, else Endpoint. It is a network
	// address: the source of the UDP datagram, which the sender can
	// forge.
	Via bip.Endpoint
	// Source is the NPDU source (SNET/SADR) of a station on another
	// network, reached through the router at Via; the zero Address for a
	// local station. It is claimed by the router, or by whoever sent the
	// datagram.
	Source bacnet.Address
}

type requesterKey struct{}

// requestInfo is what the context of a request carries.
type requestInfo struct {
	Requester
	id uint64
}

func (p peer) requester() Requester {
	return Requester{Endpoint: p.origin, Via: p.immediate, Source: p.source}
}

func withRequester(ctx context.Context, p peer, id uint64) context.Context {
	return context.WithValue(ctx, requesterKey{}, requestInfo{Requester: p.requester(), id: id})
}

// RequesterOf returns the requester of the request whose context ctx is: the
// context Hooks and objects are called with while the server executes a
// confirmed or unconfirmed request, a segmented one once reassembled. ok is
// false for any other context (a Schedule's write from the housekeeping
// goroutine, for example).
func RequesterOf(ctx context.Context) (r Requester, ok bool) {
	info, ok := ctx.Value(requesterKey{}).(requestInfo)
	return info.Requester, ok
}

// RequestIDOf returns the ID (Request.ID) of the request whose context ctx
// is, as RequesterOf does: it joins what Hooks and objects see of a request
// with the Authorizer's decision and the Facts about it. ok is false for
// any other context.
func RequestIDOf(ctx context.Context) (id uint64, ok bool) {
	info, ok := ctx.Value(requesterKey{}).(requestInfo)
	return info.id, ok
}
