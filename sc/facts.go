// SPDX-License-Identifier: MIT

package sc

import (
	"bytes"
	"crypto/x509"
	"errors"
	"fmt"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/group"
	"github.com/otfabric/go-bacnet/internal/guard"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// Errors a node or hub returns or reports in a Fact.
var (
	// ErrClosed is returned once the node is closed. It wraps
	// bacnet.ErrClosed.
	ErrClosed = fmt.Errorf("sc: closed: %w", bacnet.ErrClosed)
	// ErrNotConnected is a send while the node has no hub connection.
	ErrNotConnected = errors.New("sc: no hub connection")
	// ErrQueueFull is a message refused because a bounded queue was full.
	ErrQueueFull = errors.New("sc: queue full")
	// ErrSubprotocol is a connection whose negotiated WebSocket
	// subprotocol is not the one its purpose requires (AB.7.1).
	ErrSubprotocol = errors.New("sc: WebSocket subprotocol not negotiated")
	// ErrConnectWait is a connection that was not established within the
	// connect wait timeout (AB.6.2).
	ErrConnectWait = errors.New("sc: connect wait timeout expired")
	// ErrHeartbeat is a connection on which nothing was received for two
	// heartbeat timeouts, the second after a Heartbeat-Request.
	ErrHeartbeat = errors.New("sc: no answer to Heartbeat-Request")
	// ErrDisconnected is a connection the peer ended with a
	// Disconnect-Request.
	ErrDisconnected = errors.New("sc: disconnected by peer")
	// ErrRefused is a connection the hub's admission decision refused, or
	// one whose decision failed (HubConfig.Admit).
	ErrRefused = errors.New("sc: connection refused")
	// ErrTooManyConnections is a connection over HubConfig.MaxConnections.
	ErrTooManyConnections = errors.New("sc: too many connections")
	// ErrTooManyPerCertificate is a connection over
	// HubConfig.MaxConnectionsPerCertificate.
	ErrTooManyPerCertificate = errors.New("sc: too many connections with this certificate")
	// ErrReplaced is a hub connection ended because the same device
	// connected again (AB.6.2.3).
	ErrReplaced = errors.New("sc: replaced by a new connection of the device")
	// ErrTooLong is an NPDU longer than the node's own Max-NPDU-Length (or
	// than an Annex J frame carries), or a message longer than the
	// Max-BVLC-Length the receiving peer declared.
	ErrTooLong = errors.New("sc: longer than Max-NPDU-Length or Max-BVLC-Length")
	// ErrUnsupportedFunction is an Annex J frame a node cannot send as a
	// BACnet/SC message.
	ErrUnsupportedFunction = errors.New("sc: BVLC function not supported over BACnet/SC")
	// ErrConnectorBusy is a connection the node did not open because
	// application code of an earlier one (the Dialer, a Conn method,
	// VerifyOptions.Revoked) had not returned within the connect wait
	// timeout and still runs (Node.Abandoned).
	ErrConnectorBusy = errors.New("sc: the application's code of an earlier connection has not returned")
)

// NAKError is a BVLC-Result NAK (AB.2.4): received from the peer, or sent
// to it, with the 'Error Class' and 'Error Code' it carried.
type NAKError struct {
	// For is the BVLC function the NAK answers.
	For uint8
	// Class and Code are the BACnet 'Error Class' and 'Error Code'.
	Class, Code uint16
	// Marker is the 'Error Header Marker', X'00' when the NAK concerns no
	// header option.
	Marker byte
	// Details is the 'Error Details' text, possibly empty.
	Details string
}

func (e *NAKError) Error() string {
	s := fmt.Sprintf("sc: BVLC-Result NAK for function 0x%02X: class %d code %d", e.For, e.Class, e.Code)
	if e.Details != "" {
		s += ": " + e.Details
	}
	return s
}

// Error codes that BACnet/SC uses (clause 18; 143 to 151 added by Addendum
// 135-2016bj).
const (
	ErrorClassCommunication uint16 = 7

	ErrorCodeInconsistentParameters            uint16 = 7
	ErrorCodeOptionalFunctionalityNotSupported uint16 = 45
	ErrorCodeParameterOutOfRange               uint16 = 80
	ErrorCodeBVLCFunctionUnknown               uint16 = 143
	ErrorCodeBVLCProprietaryFunctionUnknown    uint16 = 144
	ErrorCodeHeaderEncodingError               uint16 = 145
	ErrorCodeHeaderNotUnderstood               uint16 = 146
	ErrorCodeMessageIncomplete                 uint16 = 147
	ErrorCodeNodeDuplicateVMAC                 uint16 = 151
)

// Role is the side of a BACnet/SC connection (AB.6).
type Role uint8

const (
	// Initiating is the peer that opened the WebSocket connection.
	Initiating Role = iota + 1
	// Accepting is the peer that accepted it.
	Accepting
)

func (r Role) String() string {
	switch r {
	case Initiating:
		return "initiating"
	case Accepting:
		return "accepting"
	default:
		return "unknown"
	}
}

// ConnInfo describes one connection. Each field says how it was
// established.
type ConnInfo struct {
	// ID identifies the connection among those of one node or hub, from
	// the WebSocket connection to its close. It keys every fact about the
	// connection. IDs are not reused while the node or hub exists.
	ID uint64
	// Role is the local side of the connection.
	Role Role
	// URI is the hub URI a node dialed; empty for an accepted connection.
	URI string
	// RemoteAddr is the peer's network address: not authenticated.
	RemoteAddr string
	// PeerCertificate is the peer's operational certificate, verified as
	// the node's or the hub's VerifyOptions say (BACnetSCValidation, AB.7.4,
	// or StrictX509Validation): a cryptographically verified identity.
	// Nil before the verification passed. No chain is recorded: the
	// tls.ConnectionState's VerifiedChains is empty under this
	// verification.
	PeerCertificate *x509.Certificate
	// PeerVMAC and PeerUUID are the VMAC and Device UUID in the peer's
	// Connect-Request or Connect-Accept: claimed by the peer, not
	// authenticated. Zero before that message.
	PeerVMAC VMAC
	PeerUUID DeviceUUID
	// PeerCapabilities are the capabilities in the Hello header option of
	// the peer's Connect-Request or Connect-Accept (AB.2.3.1.2): claimed by
	// the peer, not authenticated. Zero before that message, and when it
	// carried no Hello option or a malformed one (FactMalformed). They are
	// kept for the lifetime of the connection.
	PeerCapabilities Capabilities
}

// Capabilities are a connection peer's capabilities as its Hello header
// option announced them (AB.2.3.1.2, Addendum 135-2020cp). AB.2.3.1.2 has
// a peer whose capabilities change drop the connection, so they hold for
// the connection's lifetime.
type Capabilities struct {
	// Hello reports that the peer sent a well-formed Hello option. A peer
	// written before Addendum 135-2020cp sends none: its capabilities are
	// then unknown, which is not the same as none.
	Hello bool
	// IdentityRelay is the Hello option's 'identity relay' bit: the peer's
	// claim that it can relay the identity of other devices (clause
	// 17.3.3). It is a claim of capability, not an authorization: clause
	// 17.3.3 takes the permission to relay from the peer's certificate,
	// which this package does not check, and this package neither relays
	// nor accepts relayed identity (it implements no Identity option).
	IdentityRelay bool
}

// FactKind is the class of a Fact.
type FactKind uint8

const (
	// FactAdmitted is a connection that became a BACnet/SC connection
	// (CONNECTED): Connect-Accept received by the initiating peer, or
	// queued for the transport by the accepting peer.
	FactAdmitted FactKind = iota + 1
	// FactRefused is a connection that ended before it was admitted. Err
	// says why: the transport failed, the TLS state failed VerifyState
	// (ErrPeerCertificate, ErrTLSVersion), the subprotocol was wrong
	// (ErrSubprotocol), a BVLC-Result NAK (*NAKError, sent or received),
	// the connect wait timeout (ErrConnectWait), or the hub's admission
	// decision (ErrRefused).
	FactRefused
	// FactClosed is an admitted connection that ended. Err says why: nil
	// for a local disconnection, ErrDisconnected, ErrHeartbeat (for a hub,
	// nothing received for HubConfig.IdleTimeout), ErrReplaced, or the
	// transport's error.
	FactClosed
	// FactVMAC is a change of the node's VMAC after a BVLC-Result NAK
	// NODE_DUPLICATE_VMAC (AB.6.2.2): Conn is the refused connection,
	// VMAC the new VMAC.
	FactVMAC
	// FactNAKReceived is a BVLC-Result NAK received on an admitted
	// connection; Err is the *NAKError.
	FactNAKReceived
	// FactNAKSent is a BVLC-Result NAK the node or hub decided to send
	// for a message it discarded (AB.3.1.4, AB.3.1.5); Err is the
	// *NAKError. It is reported before the NAK is queued for the
	// transport, not when it is written.
	FactNAKSent
	// FactMalformed is a message that broke the BVLC-SC format or its
	// rules and was discarded. Err is the decoding error. A NAK sent for
	// it is a separate FactNAKSent. A Connect-Request or Connect-Accept
	// whose Hello header option is malformed is not discarded: the
	// connection proceeds with the peer's capabilities unknown, after a
	// FactMalformed with the option's error and no NAK. A
	// Connect-Accept that does not have the message ID of the
	// Connect-Request (AB.3.1.3), or whose VMAC is X'000000000000' or the
	// broadcast VMAC, is reported and not discarded either. With such a
	// VMAC, each NPDU without an originating VMAC is discarded.
	FactMalformed
	// FactLimit is a message or connection a limit refused: Err is
	// ErrQueueFull (a send or receive queue was full), ErrTooLong, or
	// ErrTooManyConnections or ErrTooManyPerCertificate (a hub's connection
	// limits). For a message a hub did not forward to one or more nodes
	// because it exceeds the Max-BVLC-Length they declared (ErrTooLong),
	// there is one fact: Conn is the connection the message came from,
	// which is no evidence of misbehaviour, since a node may declare any
	// limit; the error's text names one of the nodes that did not get it.
	FactLimit
	// FactDecided is the result of the hub's admission decision
	// (HubConfig.Admit): Err is nil when it admitted the connection, else
	// ErrRefused (with the decision's error, a panic or a late answer).
	// Reported before the Connect-Accept or the close.
	FactDecided
)

// String returns the kind's name.
func (k FactKind) String() string {
	switch k {
	case FactAdmitted:
		return "admitted"
	case FactRefused:
		return "refused"
	case FactClosed:
		return "closed"
	case FactDecided:
		return "decided"
	case FactVMAC:
		return "vmac"
	case FactNAKReceived:
		return "nak-received"
	case FactNAKSent:
		return "nak-sent"
	case FactMalformed:
		return "malformed"
	case FactLimit:
		return "limit"
	default:
		return "unknown"
	}
}

// Fact is a security-relevant fact a node or hub detected.
type Fact struct {
	Kind FactKind
	// Conn is the connection the fact is about, as far as it is known
	// when the fact is reported.
	Conn ConnInfo
	// VMAC is the node's new VMAC (FactVMAC).
	VMAC VMAC
	// Err is the fact's outcome (see the kinds).
	Err error
	// LostBefore is the number of facts dropped just before this one
	// because the observer's queue was full, or because the facts of
	// their kinds had taken their part of it (see NodeConfig.Observer).
	LostBefore uint64
}

// observer delivers facts to the application's function fn. A node or hub
// queues them, without waiting, on a bounded lane that one goroutine of
// its own delivers in order (start): none of its other goroutines runs fn.
// A fact that does not fit is dropped and counted (ObservationsDropped),
// and the next one delivered says how many were dropped just before it
// (Fact.LostBefore). fn runs through gr's Call, so that a panic or
// runtime.Goexit in it changes nothing and Close may stop waiting for it;
// once Close has, a fact is not delivered but counted (Abandoned). An
// observer that was not started (tests) delivers synchronously.
//
// Each fact carries its own copy of the connection's certificate, as do
// Admit, VerifyOptions.Revoked and Hub.Connections: a change the
// application makes to one changes nothing the node or hub holds.
type observer struct {
	fn   func(Fact)
	gr   *group.Group
	lane *lane.Lane
	tail *observerTail
}

// observerTail is the goroutine that delivers the lane.
type observerTail struct {
	done chan struct{}
}

// newObserver returns the observer of a node or hub whose goroutines are
// in gr; start starts its delivery.
func newObserver(fn func(Fact), gr *group.Group) observer {
	o := observer{fn: fn, gr: gr}
	if fn != nil {
		o.lane = lane.New(0, func(f func()) { gr.Call(f) })
		o.tail = &observerTail{done: make(chan struct{})}
	}
	return o
}

// start starts the delivery goroutine. It is not one of gr's: Close waits
// for it apart, after the other goroutines (wait). The observer runs on a
// goroutine of its own (gr's Call), never on the delivery goroutine, so
// that a Close called from it can still end the delivery.
func (o observer) start() {
	if o.lane == nil {
		return
	}
	if o.gr.Abandoning() {
		close(o.tail.done)
		return
	}
	go func() {
		o.lane.Run()
		close(o.tail.done)
	}()
}

// wait is the wait of Close: the node's or hub's goroutines, then the
// delivery of what they queued, within d.
func (o observer) wait(d time.Duration) {
	if o.lane == nil {
		o.gr.WaitFor(d)
		return
	}
	o.gr.WaitForTail(d, o.lane.Close, o.tail.done)
}

// dropped returns how many facts the lane dropped.
func (o observer) dropped() uint64 {
	if o.lane == nil {
		return 0
	}
	return o.lane.Dropped()
}

func (o observer) observe(f Fact) {
	if o.fn == nil {
		return
	}
	o.deliver(f)
}

// deliver is apart from observe so that a Fact escapes to the heap only
// when there is an observer.
func (o observer) deliver(f Fact) {
	if o.gr != nil && o.gr.Skip() {
		return // Close stopped waiting: counted, not delivered
	}
	if o.lane == nil {
		f.Conn = copyInfo(f.Conn)
		guard.Call(func() { o.fn(f) })
		return
	}
	// The copy is made on the delivery goroutine: the certificate the
	// fact refers to is never changed, and the application gets only
	// copies of it.
	entry := func(lost uint64) {
		f.LostBefore = lost
		f.Conn = copyInfo(f.Conn)
		o.lane.Call(func() { o.fn(f) })
	}
	if repeats(f.Kind) {
		o.lane.SubmitWithin(repeatedFacts, entry)
		return
	}
	o.lane.Submit(entry)
}

// repeatedFacts is how many of the queue's lane.DefaultLimit places the
// facts about single messages and about limits take together. There is one
// for every message or connection refused, so the others stay free for the
// facts that say who is connected: admitted, refused, decided, closed, and
// a new VMAC.
const repeatedFacts = lane.DefaultLimit * 3 / 4

// repeats reports whether facts of kind k are held to repeatedFacts.
func repeats(k FactKind) bool {
	switch k {
	case FactLimit, FactMalformed, FactNAKSent, FactNAKReceived:
		return true
	default:
		return false
	}
}

// copyCertificate returns a certificate that shares no memory with c, so
// that a change the application makes to it changes nothing of c.
func copyCertificate(c *x509.Certificate) *x509.Certificate {
	if c == nil {
		return nil
	}
	d, err := x509.ParseCertificate(bytes.Clone(c.Raw))
	if err != nil {
		// Not a certificate crypto/tls parsed: its encoding only.
		return &x509.Certificate{Raw: bytes.Clone(c.Raw)}
	}
	return d
}

// copyInfo returns info with its own copy of the certificate.
func copyInfo(info ConnInfo) ConnInfo {
	info.PeerCertificate = copyCertificate(info.PeerCertificate)
	return info
}
