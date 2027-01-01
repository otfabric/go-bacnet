// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/link"
	"github.com/otfabric/go-bacnet/npdu"
)

// BBMD is a BACnet/IP broadcast management device that shares the server's
// endpoint (package bbmd implements it).
type BBMD interface {
	// HandleBVLC processes one inbound BVLC message that is not a plain
	// Original-Unicast-NPDU. It returns deliver true when the NPDU it carries
	// must also be processed by the local device, with the address of the
	// node that originated it. ctx ends at the call's deadline and when it
	// returned; see WithBBMD for a call that takes longer.
	HandleBVLC(ctx context.Context, msg bvlc.Message, from bip.Endpoint, send func(context.Context, bip.OutboundPacket) error) (deliver bool, origin bip.Endpoint)
	// LocalBroadcast is called when the local device has sent a local
	// broadcast, so that the BBMD forwards it to its peers and foreign
	// devices (Annex J.4.5).
	LocalBroadcast(ctx context.Context, npdu []byte, send func(context.Context, bip.OutboundPacket) error)
}

// bvlcAnswers is implemented by a BBMD that sends BVLC requests (bbmd.BBMD):
// HandleBVLC gets a BVLC-Result or table Ack while WantsBVLC reports true
// for its function. WantsBVLC runs on the receive loop and does not wait.
type bvlcAnswers interface {
	WantsBVLC(bvlc.Function) bool
}

// WithBBMD makes the server also act as a BBMD. Its HandleBVLC runs on the
// server's link goroutine, the sources in turn (see Authorizer), and not on
// the receive loop; a broadcast it delivers is served from there.
//
// Each call of the BBMD runs on a goroutine of its own, which the link
// goroutine, or whoever sends a broadcast of the local device, waits for:
// the call's context ends at the APDU timeout (WithTransactionOptions) and
// at Close, and when the call returned, and the server waits 100 ms longer
// at most. What a call that took longer returns is not used, and once the
// server has gone on its send sends nothing more. The message is dropped,
// and a function that has a NAK is answered with it unless the BBMD
// already answered the sender; so is one whose call panicked or called
// runtime.Goexit. A call that has not returned by then is counted in
// Server.Abandoned until it does and reported as a callback diagnostic.
// Until it returns, HandleBVLC is not called for messages of the same
// source, which are refused in the same way, and at most 64 such calls are
// left running; after a LocalBroadcast it is LocalBroadcast that is not
// called, and the device's broadcasts reach the local network only. A BBMD
// that needs longer goes on with a goroutine and a context of its own: the
// send of a call that returned in time keeps working. Calls may overlap: a
// HandleBVLC with one left running, and with LocalBroadcast. A BBMD must be
// safe for that, and one that keeps a lock while it waits holds up its
// later calls as well.
//
// With the
// link goroutine held and its queue full, or the sender's address holding
// its share of it, a BVLC function that has a NAK is answered with it and
// a broadcast is dropped (see Authorizer). The contexts the server hands
// to HandleBVLC and LocalBroadcast carry its delivery queue: a BBMD of
// package bbmd queues the facts for its Observe there, for the delivery
// goroutine (ObservationQueue), and never calls Observe itself.
func WithBBMD(b BBMD) Option { return func(c *config) { c.bbmd = b } }

// peer identifies where a request came from and where the reply goes.
type peer struct {
	// immediate is the B/IP node that sent the datagram (a router or BBMD
	// for remote and forwarded traffic).
	immediate bip.Endpoint
	// origin is the B/IP node that originated it (the Forwarded-NPDU
	// origin, else immediate).
	origin bip.Endpoint
	// source is the NPDU source when it carried SNET/SADR (a remote
	// station); zero for a local station.
	source bacnet.Address
	// broadcast reports that the request arrived as a broadcast.
	broadcast bool
	// heard is when the datagram arrived.
	heard time.Time
}

// key is the transaction key of a confirmed request (clause 5.4: the
// invoke ID is unique per requesting device).
func (p peer) key(invokeID uint8) string {
	return fmt.Sprintf("%s|%s|%d", p.origin, p.source, invokeID)
}

func (s *Server) handlePacket(pkt bip.InboundPacket) {
	msg, err := bvlc.Parse(pkt.Data, s.limits)
	if err != nil {
		s.report(diag.KindMalformed, err.Error(), map[string]any{"from": pkt.ImmediatePeer.String()})
		s.malformed(Request{Requester: Requester{Endpoint: pkt.ImmediatePeer, Via: pkt.ImmediatePeer}}, err)
		return
	}
	if !pkt.ImmediatePeer.IsValid() {
		// B/IP is IPv4: a datagram from any other kind of address cannot be
		// answered, forwarded or registered.
		s.report(diag.KindBVLC, "discarded packet from a non-IPv4 node", map[string]any{"from": pkt.ImmediatePeer.Addr.String(), "function": int(msg.Function)})
		return
	}
	p := peer{immediate: pkt.ImmediatePeer, origin: pkt.ImmediatePeer, heard: s.clock.Now()}
	switch msg.Function {
	case bvlc.FunctionOriginalUnicastNPDU:
	case bvlc.FunctionOriginalBroadcastNPDU, bvlc.FunctionForwardedNPDU, bvlc.FunctionDistributeBroadcastToNetwork:
		p.broadcast = true
		if s.cfg.bbmd != nil {
			q := p // p stays on the stack
			s.bbmdOnLink(msg, pkt.ImmediatePeer, func(msg bvlc.Message) {
				if !s.admitBVLC(msg, q.immediate) {
					return
				}
				deliver, origin := s.handleBVLC(msg, q.immediate)
				if !deliver {
					return
				}
				q.origin = origin
				s.handleNPDU(msg.Payload, q, true)
			})
			return
		}
		switch msg.Function {
		case bvlc.FunctionForwardedNPDU:
			p.origin = link.Origin(msg, pkt.ImmediatePeer)
		case bvlc.FunctionDistributeBroadcastToNetwork:
			s.bvlcResult(pkt.ImmediatePeer, bvlc.ResultDistributeBroadcastToNetworkNAK)
			return
		default:
		}
	case bvlc.FunctionRegisterForeignDevice, bvlc.FunctionReadBroadcastDistributionTable,
		bvlc.FunctionWriteBroadcastDistributionTable, bvlc.FunctionReadForeignDeviceTable,
		bvlc.FunctionDeleteForeignDeviceTableEntry:
		if s.cfg.bbmd != nil {
			from := pkt.ImmediatePeer
			s.bbmdOnLink(msg, from, func(msg bvlc.Message) {
				if s.admitBVLC(msg, from) {
					s.handleBVLC(msg, from)
				}
			})
			return
		}
		s.bvlcResult(pkt.ImmediatePeer, nakFor(msg.Function))
		return
	default:
		// BVLC-Result and table ACKs are answers to requests that only a
		// BBMD sends. They ask for nothing: the Authorizer is not asked.
		if w, ok := s.cfg.bbmd.(bvlcAnswers); ok && w.WantsBVLC(msg.Function) {
			from := pkt.ImmediatePeer
			s.bbmdOnLink(msg, from, func(msg bvlc.Message) { s.handleBVLC(msg, from) })
		}
		return
	}
	s.handleNPDU(msg.Payload, p, false)
}

// handleNPDU handles the NPDU of a datagram from p. onLink reports that it
// runs on the link goroutine (a BBMD's delivery); on the receive loop, the
// work that asks the application's code is queued there.
func (s *Server) handleNPDU(payload []byte, p peer, onLink bool) {
	if !p.origin.IsValid() || len(payload) == 0 {
		return
	}
	n, _, err := npdu.Parse(payload, s.limits)
	if err != nil {
		s.report(diag.KindMalformed, err.Error(), map[string]any{"from": p.origin.String()})
		s.malformed(Request{Requester: p.requester(), Broadcast: p.broadcast}, err)
		return
	}
	if n.NetworkMessage && n.NetMsgType == npdu.NetMsgIAmRouterToNetwork && s.cfg.authorizer != nil {
		data, q := n.NetMsgData, p // p stays on the stack
		decide := func() {
			r := Request{ID: s.ids.Add(1), Kind: RequestNetwork, Message: npdu.NetMsgIAmRouterToNetwork, Requester: q.requester(), Broadcast: q.broadcast, Payload: data}
			if s.authorize(s.ctx, r) != nil {
				return
			}
			s.learnRoutes(npdu.NPDU{NetworkMessage: true, NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: data}, q, true)
		}
		if onLink {
			decide()
		} else {
			data = bytes.Clone(data)
			if queued, overShare := s.toLink(p.immediate, decide); !queued {
				s.linkBusy("network layer message", Request{Kind: RequestNetwork, Message: npdu.NetMsgIAmRouterToNetwork, Requester: p.requester(), Broadcast: p.broadcast}, overShare)
			}
		}
		return // not a router: nothing more is done with it
	}
	s.learnRoutes(n, p, onLink)
	if n.NetworkMessage {
		// Not a router: network-layer messages are not served; an
		// I-Am-Router-To-Network only fills the router table.
		return
	}
	// A DNET other than the global broadcast is traffic for another network.
	if sc := n.Destination.Scope(); sc == bacnet.AddressRemoteStation || sc == bacnet.AddressRemoteBroadcast {
		return
	}
	if n.Destination.Scope() == bacnet.AddressGlobalBroadcast {
		p.broadcast = true
	}
	if sc := n.Source.Scope(); sc == bacnet.AddressRemoteStation {
		p.source = n.Source
	}
	if len(n.APDU) == 0 {
		return
	}
	pdu, err := apdu.Parse(n.APDU, s.limits)
	if err != nil {
		s.report(diag.KindMalformed, err.Error(), map[string]any{"from": p.origin.String()})
		r := Request{Requester: p.requester(), Broadcast: p.broadcast}
		if len(n.APDU) >= 4 && n.APDU[0]&0xF0 == byte(apdu.TypeConfirmedRequest) && n.APDU[0]&0x08 == 0 {
			r.Kind, r.InvokeID, r.Service = RequestConfirmed, n.APDU[2], n.APDU[3]
		}
		s.malformed(r, err)
		// A confirmed request whose header parsed is answered with a Reject
		// so the requester does not retry into silence; one that arrived as
		// a broadcast is not, like a well-formed one (responder.confirmed).
		if !p.broadcast && len(n.APDU) >= 4 && n.APDU[0]&0xF0 == byte(apdu.TypeConfirmedRequest) && n.APDU[0]&0x08 == 0 {
			s.sendReject(p, n.APDU[2], bacnet.RejectReasonInvalidTag)
		}
		return
	}
	s.dispatch(pdu, p)
}

// bbmdOnLink runs handle, the BBMD's part of msg from the B/IP node from,
// on the link goroutine. When its queue is full, or from's source holds its
// share of it, a function that has a NAK is answered with it and a
// broadcast is dropped, both reported (linkBusy).
func (s *Server) bbmdOnLink(msg bvlc.Message, from bip.Endpoint, handle func(bvlc.Message)) {
	msg.Payload = bytes.Clone(msg.Payload) // the transport's buffer is not kept
	queued, overShare := s.toLink(from, func() { handle(msg) })
	if queued {
		return
	}
	r := Request{Kind: RequestBVLC, Function: msg.Function, Requester: Requester{Endpoint: from, Via: from}}
	switch msg.Function {
	case bvlc.FunctionForwardedNPDU, bvlc.FunctionOriginalBroadcastNPDU, bvlc.FunctionDistributeBroadcastToNetwork:
		r.Broadcast = true
	default:
	}
	s.linkBusy("BVLC message", r, overShare)
	s.nak(msg.Function, from)
}

// nak answers the BVLC function fn of the B/IP node from with its NAK; the
// two broadcasts that have none, and answers, get no answer.
func (s *Server) nak(fn bvlc.Function, from bip.Endpoint) {
	switch fn {
	case bvlc.FunctionForwardedNPDU, bvlc.FunctionOriginalBroadcastNPDU,
		bvlc.FunctionResult, bvlc.FunctionReadBroadcastDistributionTableAck:
	default:
		s.bvlcResult(from, nakFor(fn))
	}
}

// admitBVLC asks the Authorizer, when there is one, whether the BBMD may
// act on msg (RequestBVLC). A refused function that has a NAK is answered
// with it; a refused broadcast is dropped.
func (s *Server) admitBVLC(msg bvlc.Message, from bip.Endpoint) bool {
	if s.cfg.authorizer == nil {
		return true
	}
	r := Request{ID: s.ids.Add(1), Kind: RequestBVLC, Function: msg.Function, Requester: Requester{Endpoint: from, Via: from}, Payload: msg.Payload}
	switch msg.Function {
	case bvlc.FunctionForwardedNPDU:
		r.Requester.Endpoint, r.Broadcast = link.Origin(msg, from), true
	case bvlc.FunctionOriginalBroadcastNPDU, bvlc.FunctionDistributeBroadcastToNetwork:
		r.Broadcast = true
	default:
	}
	if s.authorize(s.ctx, r) == nil {
		return true
	}
	s.nak(msg.Function, from)
	return false
}

// malformed reports a FactMalformed.
func (s *Server) malformed(r Request, err error) {
	if s.cfg.observer != nil {
		s.observe(Fact{Kind: FactMalformed, Request: r, Err: err})
	}
}

func nakFor(fn bvlc.Function) uint16 {
	switch fn {
	case bvlc.FunctionWriteBroadcastDistributionTable:
		return bvlc.ResultWriteBroadcastDistributionTableNAK
	case bvlc.FunctionReadBroadcastDistributionTable:
		return bvlc.ResultReadBroadcastDistributionTableNAK
	case bvlc.FunctionRegisterForeignDevice:
		return bvlc.ResultRegisterForeignDeviceNAK
	case bvlc.FunctionReadForeignDeviceTable:
		return bvlc.ResultReadForeignDeviceTableNAK
	case bvlc.FunctionDeleteForeignDeviceTableEntry:
		return bvlc.ResultDeleteForeignDeviceTableEntryNAK
	default:
		return bvlc.ResultDistributeBroadcastToNetworkNAK
	}
}

func (s *Server) bvlcResult(to bip.Endpoint, code uint16) {
	frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionResult, ResultCode: code})
	if err != nil {
		return
	}
	ctx, cancel := clock.ContextWithTimeout(s.ctx, s.clock, s.cfg.apduTimeout)
	defer cancel()
	_ = s.sendPacket(ctx, bip.OutboundPacket{Data: frame, Destination: to})
}

// sendPacket hands one datagram to the transport. Once Close abandoned the
// server's code it sends nothing (errClosed). Once the server is closed
// the transport's own failure says nothing a caller can act on: it is
// reported as errClosed, which matches bacnet.ErrClosed.
func (s *Server) sendPacket(ctx context.Context, pkt bip.OutboundPacket) error {
	if s.gr.Abandoning() {
		// Close abandoned the server's code, from that code before it
		// closed the transport: what is still in progress is completed
		// without an answer on the network.
		return errClosed
	}
	err := s.tr.Send(ctx, pkt)
	if err == nil {
		return nil
	}
	if s.closed.Load() {
		return errClosed
	}
	s.report(diag.KindTransport, "send failed", map[string]any{"error": err.Error(), "to": pkt.Destination.String()})
	return err
}

// reply sends an APDU back to the requester of p.
func (s *Server) reply(p peer, apduBytes []byte) error {
	ctx, cancel := clock.ContextWithTimeout(s.ctx, s.clock, s.cfg.apduTimeout)
	defer cancel()
	return s.sendAPDU(ctx, p.immediate, false, p.source, false, apduBytes)
}

// sendAPDU sends an APDU to a B/IP node, or to a remote station through it
// when dest is a remote address.
// A broadcast is sent on one of the server's goroutines, within guard
// (forwardLocal).
func (s *Server) sendAPDU(ctx context.Context, to bip.Endpoint, broadcast bool, dest bacnet.Address, expectingReply bool, apduBytes []byte) error {
	fn := bvlc.FunctionOriginalUnicastNPDU
	if broadcast {
		fn = bvlc.FunctionOriginalBroadcastNPDU
	}
	raw, frame, err := link.Frame(fn, link.APDU(dest, expectingReply, 255, apduBytes))
	if err != nil {
		return err
	}
	err = s.sendPacket(ctx, bip.OutboundPacket{Data: frame, Destination: to, Broadcast: broadcast})
	if broadcast {
		s.forwardLocal(raw) // after it, so that a slow BBMD does not delay it
	}
	return err
}

// broadcastAPDU sends an unconfirmed APDU as a local broadcast, or as a
// broadcast on the remote network of p when the request came from one:
// through the router that sent it or, when a BBMD forwarded it, as a local
// broadcast with the DNET, which the BBMDs distribute and the router takes. A
// BBMD passes no unicast on, and the router's address in a Forwarded-NPDU is
// only a claim.
func (s *Server) broadcastAPDU(p *peer, apduBytes []byte) error {
	ctx, cancel := clock.ContextWithTimeout(s.ctx, s.clock, s.cfg.apduTimeout)
	defer cancel()
	if p != nil && p.source.Scope() == bacnet.AddressRemoteStation {
		dest := bacnet.RemoteBroadcast(p.source.Network())
		if !p.origin.Equal(p.immediate) {
			return s.sendAPDU(ctx, bip.Endpoint{}, true, dest, false, apduBytes)
		}
		return s.sendAPDU(ctx, p.immediate, false, dest, false, apduBytes)
	}
	return s.sendAPDU(ctx, bip.Endpoint{}, true, bacnet.Address{}, false, apduBytes)
}

func (s *Server) sendReject(p peer, invokeID, reason uint8) {
	_ = s.reply(p, apdu.AppendReject(nil, apdu.RejectPDU{InvokeID: invokeID, Reason: reason}))
}

func (s *Server) sendAbort(p peer, invokeID, reason uint8) {
	_ = s.reply(p, apdu.AppendAbort(nil, apdu.AbortPDU{Server: true, InvokeID: invokeID, Reason: reason}))
}

// endpointFromMAC turns a B/IP MAC (6 octets) back into an endpoint.
func endpointFromMAC(mac []byte) (bip.Endpoint, bool) { return link.Endpoint(mac) }
