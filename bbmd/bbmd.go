// SPDX-License-Identifier: MIT

// Package bbmd is a BACnet/IP Broadcast Management Device (ASHRAE 135
// Annex J.4, J.5) for a server that shares its UDP endpoint with it. It
// keeps the Broadcast Distribution Table and the Foreign Device Table,
// answers the BVLL table and registration messages, and forwards
// broadcasts between the local subnet, its peer BBMDs and the registered
// foreign devices.
//
// Where the annex leaves room the behaviour follows bacnet-stack
// (src/bacnet/basic/bbmd/h_bbmd.c at the interop pin): the BDT is
// configured locally and Write-Broadcast-Distribution-Table is refused
// (J.4.4.2 for Protocol_Revision 17 and later), a registration lives for
// its Time-to-Live plus a 30 second grace period, and a Forwarded-NPDU
// from a peer whose BDT mask is all ones (two-hop distribution) is
// rebroadcast on the local subnet. A Forwarded-NPDU from a node that is
// not a BDT peer is delivered to the local device only, a BDT peer cannot
// register as a foreign device, neither can a broadcast address at which
// the BBMD or a peer receives broadcasts (as far as the masks of the BDT
// tell it), and packets from a node that is not an IPv4 endpoint are
// ignored.
//
// A BBMD is used through server.WithBBMD; it holds no goroutines and
// needs no Close. Its time is the system clock (time.Now): a registration
// ends at a wall-clock instant measured on the monotonic clock.
//
// The facts it reports (Config.Observe) never run on the goroutine that
// handed it a message: under server.WithBBMD they are queued, with the
// server's own facts, for the delivery goroutine of the facts
// (server.ObservationQueue), and one that does not fit is dropped and
// counted there (Fact.LostBefore, Server.FactsDropped). The
// application's code never runs while the BBMD holds its lock.
package bbmd

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/guard"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// GracePeriod is added to a foreign device's Time-to-Live (Annex J.5.2.3).
const GracePeriod = 30 * time.Second

// ErrInvalidConfig reports an unusable configuration.
var ErrInvalidConfig = bacnet.ErrInvalidConfig

// Config configures a BBMD.
type Config struct {
	// Self is the B/IP address of this BBMD (and its server). It must be a
	// unicast IPv4 address, not the wildcard address the socket may be
	// bound to.
	Self bip.Endpoint
	// BDT is the Broadcast Distribution Table, normally including the
	// entry of this BBMD. Peers receive forwarded broadcasts at their
	// address ORed with the inverted mask.
	BDT []bvlc.BDTEntry
	// MaxForeignDevices bounds the FDT; zero means 128.
	MaxForeignDevices int
	// MaxForeignDevicesPerAddress bounds the foreign devices registered from
	// one IP address, on whatever ports: one more is refused with a NAK
	// (FactRegistrationRefused, ErrTooManyPerAddress), and a renewal is not.
	// Zero, the default, sets no limit: one address can then fill the FDT.
	// Nodes behind one NAT address share its places. It bounds only a
	// sender that does not forge its address.
	MaxForeignDevicesPerAddress int
	// RejectRegistrations refuses Register-Foreign-Device.
	RejectRegistrations bool
	// CheckRegistrations asks each node that registers, when the BBMD has a
	// peer in its BDT, for its Broadcast Distribution Table, and reports a
	// registration that may lead back to a BBMD (FactLoopSuspected). It is
	// a suspicion for an operator to check: it ends no registration, and
	// the suppression of repeated broadcasts does not depend on it. It
	// costs a message for each registration and renewal, and more when a
	// peer's answer starts a search. It needs Observe.
	CheckRegistrations bool
	// Observe receives the BBMD's admission facts (Fact): registrations
	// made, refused and ended, and Distribute-Broadcast-To-Network refused.
	// Under server.WithBBMD each fact of a message the server handed over
	// (HandleBVLC, LocalBroadcast) is queued for the server's delivery
	// goroutine of the facts, which runs Observe one fact at a time, in
	// order, together with the server's observer; a fact
	// may arrive after the message was answered, and one that does not fit
	// the queue is dropped and counted (Fact.LostBefore). The facts of a
	// call of FDT or DeleteForeignDevice, and of a context that carries no
	// such queue, are passed to Observe on a goroutine of its own while the
	// caller waits. Its return, a panic or runtime.Goexit in it change
	// nothing the BBMD does. nil reports nothing.
	//
	// The decisions about these messages are the server's
	// (server.WithAuthorizer, RequestBVLC): the BBMD sees only what the
	// server admitted.
	Observe func(Fact)
}

// BBMD implements server.BBMD.
type BBMD struct {
	self bip.Endpoint
	now  func() time.Time
	max  int
	// perAddr bounds the foreign devices of one address; zero: not.
	perAddr int
	check   bool

	observe func(Fact)

	mu     sync.Mutex
	reject bool // no registrations
	bdt    []bvlc.BDTEntry
	fdt    map[bip.Endpoint]foreign
	// paths ends cycles of BBMDs (path.go).
	paths paths
	// trial finds registrations that lead back to a BBMD (check.go).
	trial trial
	// asking is set while an answer is waited for (WantsBVLC).
	asking atomic.Bool
	// gone holds the registrations fdtLocked found expired, until report
	// passes them to Observe outside the lock.
	gone []Fact
}

// FactKind is the class of a Fact.
type FactKind uint8

const (
	// FactRegistered: Register-Foreign-Device was answered with success;
	// Entry is the foreign device (the sender), TTL its Time-to-Live.
	FactRegistered FactKind = iota + 1
	// FactRegistrationRefused: Register-Foreign-Device was answered with
	// a NAK; Err says why (ErrRegistrationsRejected, ErrPeerRegistration,
	// ErrTableFull, ErrTooManyPerAddress, or another error for a multicast or unspecified address
	// or port 0).
	FactRegistrationRefused
	// FactDeleted: a registration ended before its time. From is the node
	// whose Delete-Foreign-Device-Table-Entry removed it, or the zero
	// Endpoint for DeleteForeignDevice and for a registration Configure
	// ended.
	FactDeleted
	// FactExpired: a registration ended at its Time-to-Live plus the
	// grace period. It is reported when the BBMD next reads its FDT (a
	// broadcast to distribute, a registration, a Read-Foreign-Device-Table
	// or FDT).
	FactExpired
	// FactDistributeRefused: Distribute-Broadcast-To-Network was answered
	// with a NAK: the sender is not a registered foreign device
	// (ErrNotRegistered) or the message is a confirmed request
	// (ErrConfirmedBroadcast).
	FactDistributeRefused
	// FactLoopSuspected: what is sent to the foreign device Entry may reach
	// a BBMD that passes this one's broadcasts on, so that they could go
	// round (Config.CheckRegistrations). It is a suspicion, not a verified
	// fact: it rests on BVLC answers, which nobody authenticates, and a
	// legitimate registration can cause it. From is the address the answer
	// claimed to come from: Entry itself, a BDT peer, or this BBMD. The
	// registration stays. Check the site before you end it, and do not end
	// it automatically: whoever can forge answers could then cut off any
	// foreign device. It is reported once until the registration ends, and
	// again when the address registers after that. No report does not mean
	// that there is no loop.
	FactLoopSuspected
)

// Fact is an admission fact of the BBMD (Config.Observe). Every address in
// it is a network address: BACnet/IP authenticates nobody.
type Fact struct {
	Kind FactKind
	// From is the node that sent the message (zero for FactExpired and for
	// DeleteForeignDevice).
	From bip.Endpoint
	// Entry is the FDT entry concerned.
	Entry bip.Endpoint
	// TTL is the Time-to-Live the foreign device asked for (FactRegistered,
	// FactRegistrationRefused, FactExpired).
	TTL uint16
	// Err is the reason of a refusal.
	Err error
	// LostBefore counts the facts, those of the server's observer included,
	// that their queue dropped just before this one
	// (server.ObservationQueue).
	LostBefore uint64
}

// Reasons of a refusal (Fact.Err).
var (
	ErrRegistrationsRejected = errors.New("bbmd: registrations rejected (RejectRegistrations or Configure)")
	// ErrPeerRegistration: the address is that of a BDT peer or of the
	// BBMD itself, or a broadcast address that reaches one of them.
	ErrPeerRegistration   = errors.New("bbmd: a BDT peer, the BBMD itself or a broadcast address that reaches one of them cannot register")
	ErrTableFull          = errors.New("bbmd: foreign device table full")
	ErrTooManyPerAddress  = errors.New("bbmd: too many foreign devices of one address")
	ErrNotRegistered      = errors.New("bbmd: not a registered foreign device")
	ErrConfirmedBroadcast = errors.New("bbmd: a confirmed request is not distributed")
)

type foreign struct {
	ttl     uint16
	expires time.Time
	check   check
}

// New returns a BBMD.
func New(cfg Config) (*BBMD, error) {
	if !cfg.Self.IsValid() || !cfg.Self.Addr.Addr().Is4() || cfg.Self.Addr.Addr().IsUnspecified() {
		return nil, fmt.Errorf("%w: bbmd: Self must be a unicast IPv4 endpoint", ErrInvalidConfig)
	}
	if err := checkBDT(cfg.BDT); err != nil {
		return nil, err
	}
	if cfg.MaxForeignDevices < 0 {
		return nil, fmt.Errorf("%w: bbmd: MaxForeignDevices < 0", ErrInvalidConfig)
	}
	if cfg.MaxForeignDevicesPerAddress < 0 {
		return nil, fmt.Errorf("%w: bbmd: MaxForeignDevicesPerAddress < 0", ErrInvalidConfig)
	}
	if cfg.MaxForeignDevices == 0 {
		cfg.MaxForeignDevices = 128
	}
	return &BBMD{
		self: cfg.Self, now: time.Now, max: cfg.MaxForeignDevices, perAddr: cfg.MaxForeignDevicesPerAddress, reject: cfg.RejectRegistrations, check: cfg.CheckRegistrations && cfg.Observe != nil, observe: cfg.Observe,
		bdt: append([]bvlc.BDTEntry(nil), cfg.BDT...), fdt: make(map[bip.Endpoint]foreign), paths: newPaths(),
	}, nil
}

// BDT returns the Broadcast Distribution Table.
func (b *BBMD) BDT() []bvlc.BDTEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]bvlc.BDTEntry(nil), b.bdt...)
}

// FDT returns the live Foreign Device Table, ordered by address, with the
// remaining time of each entry in seconds.
func (b *BBMD) FDT() []bvlc.FDTEntry { return b.fdtTable(context.Background()) }

func (b *BBMD) fdtTable(ctx context.Context) []bvlc.FDTEntry {
	b.mu.Lock()
	out := b.fdtLocked(b.now())
	b.mu.Unlock()
	b.report(ctx)
	return out
}

// DeleteForeignDevice ends the registration of ep, as a
// Delete-Foreign-Device-Table-Entry would, and reports whether there was
// one: the way the application takes back an admission. The device may
// register again unless the server's Authorizer refuses it.
func (b *BBMD) DeleteForeignDevice(ep bip.Endpoint) bool {
	if !b.delete(ep) {
		return false
	}
	b.emit(context.Background(), Fact{Kind: FactDeleted, Entry: ep})
	return true
}

// emit passes f to Observe: queued on the lane ctx carries (the server's
// delivery goroutine), or else on a goroutine of its own while the caller
// waits. The caller does not hold b.mu.
func (b *BBMD) emit(ctx context.Context, f Fact) {
	if b.observe == nil {
		return
	}
	if l := lane.FromContext(ctx); l != nil {
		observe := b.observe
		l.Submit(func(lost uint64) {
			f.LostBefore = lost
			l.Call(func() { observe(f) })
		})
		return
	}
	_ = guard.Call(func() { b.observe(f) })
}

// report passes the expiries fdtLocked found to Observe. The caller does
// not hold b.mu.
func (b *BBMD) report(ctx context.Context) {
	if b.observe == nil {
		return
	}
	b.mu.Lock()
	gone := b.gone
	b.gone = nil
	b.mu.Unlock()
	for _, f := range gone {
		b.emit(ctx, f)
	}
}

func (b *BBMD) fdtLocked(now time.Time) []bvlc.FDTEntry {
	out := make([]bvlc.FDTEntry, 0, len(b.fdt))
	for ep, f := range b.fdt {
		left := f.expires.Sub(now)
		if left <= 0 {
			delete(b.fdt, ep)
			if b.observe != nil {
				b.gone = append(b.gone, Fact{Kind: FactExpired, Entry: ep, TTL: f.ttl})
			}
			continue
		}
		secs := (left + time.Second - 1) / time.Second
		if secs > 0xFFFF {
			secs = 0xFFFF
		}
		out = append(out, bvlc.FDTEntry{Address: ep, TTL: f.ttl, Remaining: uint16(secs)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Address.Addr.Compare(out[j].Address.Addr) < 0 })
	return out
}

// forwardAddress is a BDT entry's address ORed with its inverted mask
// (Annex J.4.3.2): the directed broadcast of the peer's subnet, or the
// peer itself when the mask is all ones.
func forwardAddress(e bvlc.BDTEntry) bip.Endpoint {
	ip := e.Endpoint.Addr.Addr().As4()
	for i := range ip {
		ip[i] |= ^e.Mask[i]
	}
	return bip.NewEndpoint(netip.AddrPortFrom(netip.AddrFrom4(ip), e.Endpoint.Addr.Port()))
}

// zerosAddress is a BDT entry's address ANDed with its mask, which some
// hosts still take for a broadcast address of the subnet. ok is false for a
// mask of 31 or 32 bits: such a subnet has no address that is not a host's.
func zerosAddress(e bvlc.BDTEntry) (ep bip.Endpoint, ok bool) {
	if e.Mask[3]|0x01 == 0xFF {
		return bip.Endpoint{}, false
	}
	ip := e.Endpoint.Addr.Addr().As4()
	for i := range ip {
		ip[i] &= e.Mask[i]
	}
	return bip.NewEndpoint(netip.AddrPortFrom(netip.AddrFrom4(ip), e.Endpoint.Addr.Port())), true
}

var limitedBroadcast = netip.AddrFrom4([4]byte{255, 255, 255, 255})

func twoHop(e bvlc.BDTEntry) bool { return e.Mask == bvlc.IPv4Mask{0xFF, 0xFF, 0xFF, 0xFF} }

type sendFunc = func(context.Context, bip.OutboundPacket) error

func forwarded(origin bip.Endpoint, npdu []byte) ([]byte, error) {
	if !origin.IsValid() {
		return nil, fmt.Errorf("bbmd: origin %q is not an IPv4 endpoint", origin.String())
	}
	return bvlc.Append(nil, bvlc.Message{
		Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: npdu,
	})
}

// distribute sends a Forwarded-NPDU to the BDT peers (except this BBMD
// and the origin) and to the foreign devices (except the origin, the
// immediate sender and any address that reaches this BBMD or a BDT peer,
// which receive the broadcast through the BDT or already have it).
func (b *BBMD) distribute(ctx context.Context, origin, from bip.Endpoint, npdu []byte, peers bool, send sendFunc) error {
	frame, err := forwarded(origin, npdu)
	if err != nil {
		return err
	}
	b.mu.Lock()
	var dests []bip.Endpoint
	if peers { // it entered here
		b.paths.enter(origin, b.self, npdu, b.now())
		for _, e := range b.bdt {
			to := forwardAddress(e)
			if to.Equal(b.self) || e.Endpoint.Equal(b.self) || to.Equal(origin) {
				continue
			}
			dests = append(dests, to)
		}
	}
	for _, f := range b.fdtLocked(b.now()) {
		if f.Address.Equal(origin) || f.Address.Equal(from) || b.reachesPeerLocked(f.Address) {
			continue
		}
		dests = append(dests, f.Address)
	}
	b.mu.Unlock()
	b.report(ctx)
	var errs []error
	for _, to := range dests {
		if err := send(ctx, bip.OutboundPacket{Data: frame, Destination: to}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func result(ctx context.Context, to bip.Endpoint, code uint16, send sendFunc) {
	frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionResult, ResultCode: code})
	if err == nil {
		_ = send(ctx, bip.OutboundPacket{Data: frame, Destination: to})
	}
}

// reachesPeerLocked reports whether a datagram to ep reaches this BBMD or
// a BDT peer: ep is the address of one of them, a broadcast address of its
// subnet by the mask of its BDT entry (forwardAddress, zerosAddress), or
// the limited broadcast. Not recognised, because the BDT does not tell
// them: the broadcast addresses of an entry with an all-ones mask, and a
// further unicast address of a BBMD. What such a registration sends round
// ends at the second visit (path.go). It says where a datagram goes, not
// who sent one: isPeer decides that. The caller holds b.mu.
func (b *BBMD) reachesPeerLocked(ep bip.Endpoint) bool {
	if ep.Equal(b.self) || ep.Addr.Addr() == limitedBroadcast {
		return true
	}
	for _, e := range b.bdt {
		if ep.Equal(e.Endpoint) || ep.Equal(forwardAddress(e)) {
			return true
		}
		if zeros, ok := zerosAddress(e); ok && ep.Equal(zeros) {
			return true
		}
	}
	return false
}

// isPeer reports whether from is a BDT peer other than this BBMD.
func (b *BBMD) isPeer(from bip.Endpoint) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.bdt {
		if e.Endpoint.Equal(from) && !e.Endpoint.Equal(b.self) {
			return true
		}
	}
	return false
}

// isPeerTwoHop reports whether from is a BDT peer whose entry uses an
// all-ones mask, so that its Forwarded-NPDUs arrive by unicast and must be
// rebroadcast locally (h_bbmd.c bbmd_bdt_member_mask_is_unicast).
func (b *BBMD) isPeerTwoHop(from bip.Endpoint) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.bdt {
		if e.Endpoint.Equal(from) && !e.Endpoint.Equal(b.self) && twoHop(e) {
			return true
		}
	}
	return false
}

func (b *BBMD) registered(ep bip.Endpoint) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.fdt[ep]
	return ok && b.now().Before(f.expires)
}

// confirmedRequest reports whether an NPDU carries a confirmed request,
// which is never distributed as a broadcast (as bacnet-stack, after the
// BTL test that a broadcast confirmed request is discarded).
func confirmedRequest(npdu []byte) bool {
	if len(npdu) < 2 {
		return false
	}
	ctl := npdu[1]
	if ctl&0x80 != 0 {
		return false // network layer message
	}
	off := 2
	if ctl&0x20 != 0 { // DNET, DLEN, DADR
		if len(npdu) < off+3 {
			return false
		}
		off += 3 + int(npdu[off+2])
	}
	if ctl&0x08 != 0 { // SNET, SLEN, SADR
		if len(npdu) < off+3 {
			return false
		}
		off += 3 + int(npdu[off+2])
	}
	if ctl&0x20 != 0 {
		off++ // hop count
	}
	return off < len(npdu) && npdu[off]&0xF0 == 0x00
}

// HandleBVLC implements server.BBMD.
func (b *BBMD) HandleBVLC(ctx context.Context, msg bvlc.Message, from bip.Endpoint, send sendFunc) (bool, bip.Endpoint) {
	b.report(ctx) // what ended since the last message comes before this one
	deliver, origin := b.handleBVLC(ctx, msg, from, send)
	b.proceed(ctx, send) // after the answer to msg, and after msg as an answer
	return deliver, origin
}

func (b *BBMD) handleBVLC(ctx context.Context, msg bvlc.Message, from bip.Endpoint, send sendFunc) (bool, bip.Endpoint) {
	if !from.IsValid() {
		// Only an IPv4 B/IP node can be answered, registered or named as
		// the origin of a Forwarded-NPDU.
		return false, bip.Endpoint{}
	}
	switch msg.Function {
	case bvlc.FunctionResult, bvlc.FunctionReadBroadcastDistributionTableAck:
		b.answer(ctx, msg, from)
		return false, bip.Endpoint{}
	default:
	}
	if from.Equal(b.self) {
		// Our own broadcast looped back, or the question to a registration
		// that leads to this BBMD itself.
		if msg.Function == bvlc.FunctionReadBroadcastDistributionTable {
			b.answer(ctx, msg, from)
		}
		return false, bip.Endpoint{}
	}
	switch msg.Function {
	case bvlc.FunctionOriginalBroadcastNPDU:
		if confirmedRequest(msg.Payload) {
			return false, bip.Endpoint{}
		}
		_ = b.distribute(ctx, from, from, msg.Payload, true, send)
		return true, from
	case bvlc.FunctionForwardedNPDU:
		origin, _ := msg.OriginAddrPort()
		oep := bip.NewEndpoint(origin)
		if !oep.IsValid() || oep.Equal(b.self) || confirmedRequest(msg.Payload) {
			return false, bip.Endpoint{}
		}
		// Annex J.4.5: only a Forwarded-NPDU from a peer BBMD is
		// redistributed (rebroadcast for a two-hop peer, and sent to the
		// foreign devices). From any other node it is delivered to the
		// local device only, so that forwarded traffic never circulates.
		if !b.isPeer(from) {
			return true, oep
		}
		if b.isPeerTwoHop(from) {
			frame, err := forwarded(oep, msg.Payload)
			if err == nil {
				_ = send(ctx, bip.OutboundPacket{Data: frame, Broadcast: true})
			}
		}
		// The foreign devices have a copy that came by another way already
		// (path.go).
		b.mu.Lock()
		first := b.paths.take(oep, from, msg.Payload, b.now())
		b.mu.Unlock()
		if first {
			_ = b.distribute(ctx, oep, from, msg.Payload, false, send)
		}
		return true, oep
	case bvlc.FunctionDistributeBroadcastToNetwork:
		// Annex J.4.5: from a foreign device; an unregistered sender gets a
		// NAK.
		if registered := b.registered(from); !registered || confirmedRequest(msg.Payload) {
			reason := ErrNotRegistered
			if registered {
				reason = ErrConfirmedBroadcast
			}
			b.emit(ctx, Fact{Kind: FactDistributeRefused, From: from, Entry: from, Err: reason})
			result(ctx, from, bvlc.ResultDistributeBroadcastToNetworkNAK, send)
			return false, bip.Endpoint{}
		}
		frame, err := forwarded(from, msg.Payload)
		if err != nil {
			result(ctx, from, bvlc.ResultDistributeBroadcastToNetworkNAK, send)
			return false, bip.Endpoint{}
		}
		_ = send(ctx, bip.OutboundPacket{Data: frame, Broadcast: true})
		_ = b.distribute(ctx, from, from, msg.Payload, true, send)
		return true, from
	case bvlc.FunctionRegisterForeignDevice:
		err := b.admit(from, msg.TTL)
		b.report(ctx)
		code := bvlc.ResultSuccessfulCompletion
		if err != nil {
			code = bvlc.ResultRegisterForeignDeviceNAK
			b.emit(ctx, Fact{Kind: FactRegistrationRefused, From: from, Entry: from, TTL: msg.TTL, Err: err})
		} else {
			b.emit(ctx, Fact{Kind: FactRegistered, From: from, Entry: from, TTL: msg.TTL})
		}
		result(ctx, from, code, send)
		if err == nil {
			b.checkRegistration(ctx, from, send)
		}
	case bvlc.FunctionReadBroadcastDistributionTable:
		body, err := bvlc.EncodeBDTEntries(nil, b.BDT())
		if err != nil {
			result(ctx, from, bvlc.ResultReadBroadcastDistributionTableNAK, send)
			break
		}
		frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionReadBroadcastDistributionTableAck, Payload: body})
		if err != nil {
			result(ctx, from, bvlc.ResultReadBroadcastDistributionTableNAK, send)
			break
		}
		_ = send(ctx, bip.OutboundPacket{Data: frame, Destination: from})
	case bvlc.FunctionWriteBroadcastDistributionTable:
		result(ctx, from, bvlc.ResultWriteBroadcastDistributionTableNAK, send)
	case bvlc.FunctionReadForeignDeviceTable:
		body, err := bvlc.EncodeFDTEntries(nil, b.fdtTable(ctx))
		if err != nil {
			result(ctx, from, bvlc.ResultReadForeignDeviceTableNAK, send)
			break
		}
		frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionReadForeignDeviceTableAck, Payload: body})
		if err != nil {
			result(ctx, from, bvlc.ResultReadForeignDeviceTableNAK, send)
			break
		}
		_ = send(ctx, bip.OutboundPacket{Data: frame, Destination: from})
	case bvlc.FunctionDeleteForeignDeviceTableEntry:
		ep, err := bvlc.DecodeDeleteFDTEntry(msg.Payload)
		code := bvlc.ResultDeleteForeignDeviceTableEntryNAK
		if err == nil && b.delete(ep) {
			code = bvlc.ResultSuccessfulCompletion
			b.emit(ctx, Fact{Kind: FactDeleted, From: from, Entry: ep})
		}
		result(ctx, from, code, send)
	default:
		// Original-Unicast-NPDU and the Read-Foreign-Device-Table-Ack are
		// not BBMD functions; the caller handles them.
	}
	return false, bip.Endpoint{}
}

// errNotANode refuses a registration from an address no single node can be
// reached at. The application gets it in Fact.Err.
var errNotANode = errors.New("bbmd: a multicast or unspecified address, or port 0, cannot register")

// admit registers ep, or says why it does not.
func (b *BBMD) admit(ep bip.Endpoint, ttl uint16) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reject {
		return ErrRegistrationsRejected
	}
	if ip := ep.Addr.Addr(); ip.IsMulticast() || ip.IsUnspecified() || ep.Addr.Port() == 0 {
		return errNotANode
	}
	// A peer BBMD (or this BBMD) receives broadcasts through the BDT; as a
	// foreign device too, under its own address or a broadcast address
	// that reaches it, it would receive them twice and could send them back.
	if b.reachesPeerLocked(ep) {
		return ErrPeerRegistration
	}
	now := b.now()
	b.fdtLocked(now) // drop expired entries first
	if _, known := b.fdt[ep]; !known {
		if b.perAddr > 0 && b.ofAddressLocked(ep.Addr.Addr()) >= b.perAddr {
			return ErrTooManyPerAddress
		}
		if len(b.fdt) >= b.max {
			return ErrTableFull
		}
	}
	b.fdt[ep] = foreign{ttl: ttl, expires: now.Add(time.Duration(ttl)*time.Second + GracePeriod), check: b.fdt[ep].check}
	return nil
}

// ofAddressLocked returns how many foreign devices are registered from addr.
func (b *BBMD) ofAddressLocked(addr netip.Addr) int {
	n := 0
	for ep := range b.fdt {
		if ep.Addr.Addr() == addr {
			n++
		}
	}
	return n
}

func (b *BBMD) delete(ep bip.Endpoint) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.fdt[ep]; !ok {
		return false
	}
	delete(b.fdt, ep)
	return true
}

// LocalBroadcast implements server.BBMD: a broadcast of the local device
// also goes to the peers and the foreign devices (Annex J.4.5).
func (b *BBMD) LocalBroadcast(ctx context.Context, npdu []byte, send sendFunc) {
	_ = b.distribute(ctx, b.self, b.self, npdu, true, send)
}
