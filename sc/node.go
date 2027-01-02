// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/group"
	"github.com/otfabric/go-bacnet/internal/guard"
)

// Defaults of NodeConfig.
// callGrace is how long past the deadline of its context the node or the
// hub waits for the application's code (a Dialer, a Conn's ReadMessage, an
// Admit decision): code that watches its context returns within it, and is
// not counted as abandoned.
const callGrace = 100 * time.Millisecond

const (
	// DefaultConnectWait is the recommended connect wait timeout (AB.6.2).
	DefaultConnectWait = 10 * time.Second
	// DefaultDisconnectWait is the disconnect wait timeout, a local matter
	// (AB.6.2).
	DefaultDisconnectWait = 10 * time.Second
	// DefaultHeartbeat is the heartbeat timeout (AB.6.3).
	DefaultHeartbeat = 60 * time.Second
	// DefaultReconnect is the minimum reconnect timeout (AB.6.1).
	DefaultReconnect = 10 * time.Second
	// MaxReconnect is the bound of the increasing reconnect timeout
	// (AB.6.1).
	MaxReconnect = 600 * time.Second
	// DefaultMaxNPDULength is the NPDU size every hub function forwards
	// (AB.5.1).
	DefaultMaxNPDULength = 1497
	// DefaultMaxBVLCLength is a message with a DefaultMaxNPDULength NPDU,
	// both virtual addresses and the 4192 octets of header options a hub
	// function forwards (AB.5.1): 4 + 6 + 6 + 4192 + 1497.
	DefaultMaxBVLCLength = 5705
	// DefaultQueue is the length of the send and receive queues.
	DefaultQueue = 128
	// DefaultWriteTimeout bounds one write to the transport.
	DefaultWriteTimeout = 10 * time.Second
	// DefaultCloseTimeout is how long Close waits for the application's
	// code still running once the disconnection is done (CloseTimeout).
	DefaultCloseTimeout = 5 * time.Second
)

// NodeConfig configures a Node.
type NodeConfig struct {
	// DeviceUUID is the device's Device UUID (AB.1.5.3), generated before
	// the first deployment and stored by the application. Required.
	DeviceUUID DeviceUUID
	// PrimaryHubURI is the "wss" URI of the primary hub function
	// (AB.5.4). Required.
	PrimaryHubURI string
	// FailoverHubURI is the "wss" URI of the failover hub function, empty
	// when there is none (AB.5.4).
	FailoverHubURI string
	// TLS holds the operational credentials; see TLSConfigWith, which the
	// node applies to it with Verify. Required.
	TLS *tls.Config
	// Verify configures the verification of the hub's operational
	// certificate (AB.7.4), in the TLS handshake and in the verification
	// of the connection after it alike. Verify.Issuers, the issuer
	// certificates, are required, unless Verify.Mode is
	// StrictX509Validation and TLS has RootCAs (VerifyOptions,
	// TLSConfigWith).
	Verify VerifyOptions
	// Dialer opens the WebSocket connections, for example
	// github.com/otfabric/go-bacnet/scws. Required.
	Dialer Dialer

	// ConnectWait is the connect wait timeout (AB.6.2), also the bound of
	// opening the WebSocket connection. Default DefaultConnectWait.
	ConnectWait time.Duration
	// DisconnectWait is the disconnect wait timeout (AB.6.2). Default
	// DefaultDisconnectWait.
	DisconnectWait time.Duration
	// Heartbeat is the heartbeat timeout (AB.6.3): a Heartbeat-Request is
	// sent when nothing was received for this long, and the connection is
	// closed as failed when nothing arrives for this long after it.
	// Default DefaultHeartbeat.
	Heartbeat time.Duration
	// Reconnect is the minimum reconnect timeout (AB.6.1); it doubles
	// after each unsuccessful attempt up to MaxReconnect. Default
	// DefaultReconnect.
	Reconnect time.Duration
	// WriteTimeout bounds one write to the transport; a write that takes
	// longer ends the connection. Default DefaultWriteTimeout.
	WriteTimeout time.Duration
	// CloseTimeout bounds how long Close waits, after the disconnect wait
	// timeout, for the node's goroutines that still run the application's
	// code: the Observer, the Dialer, VerifyOptions.Revoked, the Conn.
	// Close then stops waiting for them (Node.Abandoned). Default
	// DefaultCloseTimeout.
	CloseTimeout time.Duration

	// MaxBVLCLength and MaxNPDULength are the node's limits, sent in its
	// Connect-Request and Advertisements (AB.2.8.1, AB.2.10.1). A longer
	// message received ends the connection (the transport's read limit);
	// a longer NPDU is not sent (ErrTooLong), nor is one whose message
	// is longer than the Max-BVLC-Length the hub declared. Defaults
	// DefaultMaxBVLCLength and DefaultMaxNPDULength.
	MaxBVLCLength, MaxNPDULength int

	// SendQueue and ReceiveQueue bound the messages waiting for the
	// transport and for Recv. A full queue refuses a message (FactLimit).
	// Default DefaultQueue.
	SendQueue, ReceiveQueue int

	// Observer receives the node's security-relevant facts (Fact), in
	// the order they were detected, on a goroutine of the node that does
	// nothing else: the hub connector, the connection's reader, the
	// heartbeat and the caller of Send queue each fact without waiting
	// for it. The queue holds 256 facts; a fact that does not fit is
	// dropped and counted (Node.ObservationsDropped), and the next fact
	// delivered says how many were dropped just before it
	// (Fact.LostBefore). The facts a peer can cause again and again on
	// one connection, and the limits it reaches (FactLimit, FactMalformed,
	// FactNAKSent, FactNAKReceived), take 192 of the 256 places at most;
	// the rest is left to the facts about who is connected. Its delay, a
	// panic or runtime.Goexit in it, and a change to its argument (the
	// certificate included) change nothing the node does. Close delivers what was queued before it, within its
	// bound (CloseTimeout); what is left then is not delivered, counted
	// in Abandoned. It may call Close (Node.Close).
	Observer func(Fact)

	// Rand is the source of Random-48 VMACs; crypto/rand.Reader when nil.
	Rand io.Reader

	// SendHello asked for the Hello header option in v0.19.0, when the
	// node sent none by default.
	//
	// Deprecated: Since v0.20.0 the node sends the Hello option unless
	// LegacyHello is set; SendHello has no effect.
	SendHello bool

	// LegacyHello is the legacy compatibility mode for hub functions that
	// predate the Hello header option (protocol revision 29): the node's
	// Connect-Request carries no Hello option, a deviation from
	// ANSI/ASHRAE 135-2024, AB.2.3.1.2 (printed p. 1467). Nothing else
	// differs. By default every Connect-Request carries the Hello option,
	// announcing the capabilities the node implements: none, since it
	// relays no identity. A hub function's Hello is recorded either way
	// (ConnInfo.PeerCapabilities). Set it only for a hub function that
	// predates revision 29; the node never falls back to it on its own,
	// whatever answer or failure a connection attempt meets.
	LegacyHello bool
}

func (c *NodeConfig) normalize() (*tls.Config, error) {
	if c.DeviceUUID.IsZero() {
		return nil, errors.New("sc: NodeConfig.DeviceUUID is zero")
	}
	if err := checkHubURI(c.PrimaryHubURI); err != nil {
		return nil, fmt.Errorf("sc: NodeConfig.PrimaryHubURI: %w", err)
	}
	if c.FailoverHubURI != "" {
		if err := checkHubURI(c.FailoverHubURI); err != nil {
			return nil, fmt.Errorf("sc: NodeConfig.FailoverHubURI: %w", err)
		}
	}
	if c.Dialer == nil {
		return nil, errors.New("sc: NodeConfig.Dialer is nil")
	}
	c.Verify.Issuers = slices.Clone(c.Verify.Issuers)
	cfg, err := TLSConfigWith(c.TLS, c.Verify)
	if err != nil {
		return nil, err
	}
	for _, d := range []*time.Duration{&c.ConnectWait, &c.DisconnectWait, &c.Heartbeat, &c.Reconnect, &c.WriteTimeout, &c.CloseTimeout} {
		if *d < 0 {
			return nil, errors.New("sc: NodeConfig: negative timeout")
		}
	}
	def(&c.ConnectWait, DefaultConnectWait)
	def(&c.DisconnectWait, DefaultDisconnectWait)
	def(&c.Heartbeat, DefaultHeartbeat)
	def(&c.Reconnect, DefaultReconnect)
	def(&c.WriteTimeout, DefaultWriteTimeout)
	def(&c.CloseTimeout, DefaultCloseTimeout)
	if c.Reconnect > MaxReconnect {
		c.Reconnect = MaxReconnect
	}
	for _, n := range []*int{&c.MaxBVLCLength, &c.MaxNPDULength, &c.SendQueue, &c.ReceiveQueue} {
		if *n < 0 {
			return nil, errors.New("sc: NodeConfig: negative limit")
		}
	}
	defInt(&c.MaxBVLCLength, DefaultMaxBVLCLength)
	defInt(&c.MaxNPDULength, DefaultMaxNPDULength)
	defInt(&c.SendQueue, DefaultQueue)
	defInt(&c.ReceiveQueue, DefaultQueue)
	if c.MaxBVLCLength > 0xFFFF || c.MaxNPDULength > 0xFFFF {
		return nil, errors.New("sc: NodeConfig: Max-BVLC-Length and Max-NPDU-Length are at most 65535")
	}
	if c.MaxBVLCLength < c.MaxNPDULength+4 {
		return nil, errors.New("sc: NodeConfig: MaxBVLCLength cannot carry an NPDU of MaxNPDULength")
	}
	return cfg, nil
}

func def(d *time.Duration, v time.Duration) {
	if *d == 0 {
		*d = v
	}
}

func defInt(n *int, v int) {
	if *n == 0 {
		*n = v
	}
}

// checkHubURI accepts a "wss" URI with a host (AB.5.4, AB.7.2).
func checkHubURI(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "wss" {
		return fmt.Errorf("scheme %q is not \"wss\" (WEBSOCKET_SCHEME_NOT_SUPPORTED)", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("no host")
	}
	return nil
}

// HubStatus is the state of a node's hub connection (AB.2.8.1).
type HubStatus uint8

// Hub connection states (AB.2.8.1).
const (
	HubNotConnected HubStatus = iota
	HubPrimary
	HubFailover
)

func (s HubStatus) String() string {
	switch s {
	case HubNotConnected:
		return "not-connected"
	case HubPrimary:
		return "primary"
	case HubFailover:
		return "failover"
	default:
		return "unknown"
	}
}

// Node is a BACnet/SC node (AB.1.1): the BVLL entity and its hub
// connector, which keeps one hub connection to the primary hub function,
// or to the failover hub function while the primary is unreachable
// (AB.5.2). It does not accept or initiate direct connections (AB.4):
// Address-Resolution is answered with a NAK
// OPTIONAL_FUNCTIONALITY_NOT_SUPPORTED.
//
// A Node is the data link of a client or server: it implements
// bip.Transport (client.WithTransport, server.WithTransport). Each node
// is presented as the endpoint VMAC.Endpoint of its VMAC; frames are
// Annex J Original-Unicast-NPDU and Original-Broadcast-NPDU, translated
// to and from Encapsulated-NPDU messages. Data options are neither passed
// up nor sent.
type Node struct {
	cfg   NodeConfig
	tls   *tls.Config
	roots *x509.CertPool
	now   func() time.Time
	obs   observer

	ctx    context.Context
	cancel context.CancelFunc
	// gr counts the node's goroutines: the hub connector, each hub
	// connection's reader, heartbeat and writer, and those that end a
	// replaced failover connection. Close waits for them.
	gr group.Group

	// stuck counts the calls of the application's code (the Dialer, a
	// Conn, VerifyOptions.Revoked) that the node stopped waiting for at
	// their bound (within) and that have not returned: while there is
	// one, the connector opens no connection (ErrConnectorBusy).
	stuck atomic.Int32
	// late counts the connections the Dialer returned after the connector
	// stopped waiting for it (LateConnections).
	late atomic.Uint64

	ids   atomic.Uint64
	msgID atomic.Uint32

	mu sync.Mutex
	// peers are the hub connections the connector opened that may not
	// have ended yet.
	peers   []*peer
	vmac    VMAC
	cur     *peer
	status  HubStatus
	changed chan struct{} // closed and replaced when cur or status changes
	closed  bool

	recv chan bip.InboundPacket
}

// NewNode validates cfg and starts the node's hub connector, which
// connects to the primary hub function at once.
func NewNode(cfg NodeConfig) (*Node, error) {
	tlsCfg, err := cfg.normalize()
	if err != nil {
		return nil, err
	}
	v, err := RandomVMAC(cfg.Rand)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &Node{
		cfg:     cfg,
		tls:     tlsCfg,
		roots:   tlsCfg.RootCAs,
		now:     clock(tlsCfg.Time),
		ctx:     ctx,
		cancel:  cancel,
		vmac:    v,
		changed: make(chan struct{}),
		recv:    make(chan bip.InboundPacket, cfg.ReceiveQueue),
	}
	n.obs = newObserver(cfg.Observer, &n.gr)
	n.obs.start()
	n.gr.Go(n.connector)
	return n, nil
}

// VMAC returns the node's current VMAC. It changes after a VMAC collision
// (FactVMAC).
func (n *Node) VMAC() VMAC {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.vmac
}

// Status returns the state of the hub connection.
func (n *Node) Status() HubStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status
}

// Connection returns the hub connection the node has, with its own copy of
// the peer's certificate, and whether it has one. It is the connection of
// the FactAdmitted that the Observer receives on its own goroutine, possibly
// after WaitConnected returned: an application that needs the connection
// once WaitConnected returns reads it here.
func (n *Node) Connection() (ConnInfo, bool) {
	n.mu.Lock()
	cur, st := n.cur, n.status
	n.mu.Unlock()
	if cur == nil || st == HubNotConnected {
		return ConnInfo{}, false
	}
	return copyInfo(cur.info), true
}

// WaitConnected waits until the node has a hub connection, ctx ends or the
// node is closed. The Observer may receive the FactAdmitted of that
// connection after WaitConnected returned; Connection returns it at once.
func (n *Node) WaitConnected(ctx context.Context) error {
	for {
		n.mu.Lock()
		st, ch, closed := n.status, n.changed, n.closed
		n.mu.Unlock()
		switch {
		case closed:
			return ErrClosed
		case st != HubNotConnected:
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Close disconnects the hub connection (Disconnect-Request, then waits up
// to the disconnect wait timeout for its answer), stops the node and waits
// for its goroutines. It is idempotent; every call returns once the node is
// closed.
//
// The wait is bounded: by DisconnectWait plus CloseTimeout. Within it,
// Close also delivers the facts queued for the Observer. A goroutine of
// the node that still runs the application's code then (the Observer, the
// Dialer, VerifyOptions.Revoked, a Conn that does not end when its
// context does) is abandoned: Close returns without it, Abandoned counts
// it until that code returns, and the node calls none of the application's
// code after it, counting the observations it does not deliver. Only the
// goroutine running that code is left, and it ends once the code returns.
//
// Close may be called from the application's code that the node runs: the
// Observer, the Dialer, the Conn or VerifyOptions.Revoked. It then does not
// wait for the application's code in progress, the code that called it
// included: it abandons it at once, as at its bound, counted in Abandoned.
// The hub connection ends at once, without a Disconnect-Request, and the
// facts still queued are not delivered. Close recognises such code by the
// library's function that called it on the stack, whichever node or hub
// called it: a Close called there of another node abandons that node's
// code at once as well. Called from a goroutine that code started, Close
// waits as from any other goroutine, within its bound.
func (n *Node) Close() error {
	if guard.OnCallback() {
		// The code that called Close is not waited for, nor any other
		// the node runs.
		n.gr.Abandon()
	}
	n.mu.Lock()
	if !n.closed {
		n.closed = true
		close(n.changed)
		n.changed = make(chan struct{})
	}
	n.mu.Unlock()
	n.gr.Stop()
	n.cancel()
	n.obs.wait(n.cfg.DisconnectWait + n.cfg.CloseTimeout)
	return nil
}

// LateConnections returns how many connections the Dialer returned after
// the node had stopped waiting for it at the connect wait timeout
// (NodeConfig.ConnectWait): each was aborted on arrival, on the goroutine
// that ran the Dialer.
func (n *Node) LateConnections() uint64 { return n.late.Load() }

// ObservationsDropped returns how many facts the node dropped because the
// Observer's queue was full (see NodeConfig.Observer).
func (n *Node) ObservationsDropped() uint64 { return n.obs.dropped() }

func (n *Node) setCurrent(p *peer, st HubStatus) {
	n.mu.Lock()
	n.cur, n.status = p, st
	close(n.changed)
	n.changed = make(chan struct{})
	n.mu.Unlock()
}

func (n *Node) nextMsgID() uint16 { return uint16(n.msgID.Add(1)) }

// connector is the hub connector (AB.5.2): it keeps one hub connection,
// to the primary hub function when it can, to the failover hub function
// while it cannot, retrying the primary meanwhile.
func (n *Node) connector() {
	delay := n.cfg.Reconnect
	for n.ctx.Err() == nil {
		if p := n.connect(n.cfg.PrimaryHubURI); p != nil {
			delay = n.cfg.Reconnect
			n.serve(p, HubPrimary)
			// A lost primary hub connection is re-established first,
			// after the reconnect timeout (AB.5.2, AB.6.1).
			n.wait(delay)
			continue
		}
		if n.cfg.FailoverHubURI != "" && n.ctx.Err() == nil {
			if p := n.connect(n.cfg.FailoverHubURI); p != nil {
				delay = n.cfg.Reconnect
				if primary := n.serveFailover(p); primary != nil {
					n.serve(primary, HubPrimary)
				}
				// Either connection was lost: the reconnect timeout
				// too (AB.6.1).
				n.wait(delay)
				continue
			}
		}
		n.wait(delay)
		if delay *= 2; delay > MaxReconnect {
			delay = MaxReconnect
		}
	}
}

// wait sleeps for d or until the node is closed.
func (n *Node) wait(d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-n.ctx.Done():
	}
}

// serve runs an established hub connection until it ends.
func (n *Node) serve(p *peer, st HubStatus) {
	n.setCurrent(p, st)
	n.run(p)
	select {
	case <-p.ctx.Done():
	case <-n.ctx.Done():
		n.disconnect(p)
	}
	n.closedHub(p)
}

// serveFailover runs the failover hub connection and retries the primary
// hub every reconnect timeout (AB.5.2). It returns the primary hub
// connection once it is established, and terminates the failover one
// meanwhile; nil when the failover connection ended first.
func (n *Node) serveFailover(p *peer) *peer {
	n.setCurrent(p, HubFailover)
	n.run(p)
	var primary *peer
	delay := n.cfg.Reconnect
	t := time.NewTimer(delay)
	defer t.Stop()
	for primary == nil {
		select {
		case <-p.ctx.Done():
			n.closedHub(p)
			return nil
		case <-n.ctx.Done():
			n.disconnect(p)
			n.closedHub(p)
			return nil
		case <-t.C:
			if primary = n.connect(n.cfg.PrimaryHubURI); primary == nil {
				if delay *= 2; delay > MaxReconnect {
					delay = MaxReconnect
				}
				t.Reset(delay)
			}
		}
	}
	// The primary hub connection is restored: the failover one is
	// terminated (AB.5.2), while the primary one is served.
	n.setCurrent(primary, HubPrimary)
	n.retire(p)
	return primary
}

// retire ends the failover connection p, which the primary one replaced,
// on a goroutine of its own. Once Close was called on the goroutine that
// calls retire, it ends p at once, without a Disconnect-Request.
func (n *Node) retire(p *peer) {
	if !n.gr.GoFrom(func() {
		n.disconnect(p)
		n.obs.observe(Fact{Kind: FactClosed, Conn: p.info, Err: p.reason()})
	}) {
		p.end(nil)
		n.obs.observe(Fact{Kind: FactClosed, Conn: p.info, Err: p.reason()})
	}
}

// run starts the heartbeat and the reader of the hub connection p. A
// Close that has begun waits for them too; once Close was called on the
// goroutine that calls run they are not started, and p ends at once.
func (n *Node) run(p *peer) {
	if !n.gr.GoFrom(func() { n.heartbeat(p) }) || !n.gr.GoFrom(func() { n.read(p) }) {
		p.end(nil)
	}
}

// closedHub records the end of the current hub connection p.
func (n *Node) closedHub(p *peer) {
	err := p.reason()
	n.setCurrent(nil, HubNotConnected)
	n.obs.observe(Fact{Kind: FactClosed, Conn: p.info, Err: err})
}

// disconnect is a local disconnection (AB.6.2.2): Disconnect-Request, then
// the connection ends on Disconnect-ACK, a NAK (both seen by read) or the
// disconnect wait timeout.
func (n *Node) disconnect(p *peer) {
	if n.gr.Abandoning() {
		// Close no longer waits: the connection ends at once.
		p.fail(nil)
		return
	}
	p.disconnecting.Store(true)
	b, err := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectRequest, MessageID: n.nextMsgID()})
	if err != nil || !p.send(b) {
		p.end(nil)
		return
	}
	t := time.NewTimer(n.cfg.DisconnectWait)
	defer t.Stop()
	select {
	case <-p.ctx.Done():
	case <-t.C:
		p.end(nil)
	}
}

// connect opens a hub connection to uri and runs the initiating peer's
// state machine to CONNECTED (AB.6.2.2). It returns nil when the
// connection was not established; the reason is a FactRefused.
//
// The application's code it calls (the Dialer, the Conn's methods,
// VerifyOptions.Revoked) runs on goroutines of their own, never on the
// connector: the opening of the connection and its verification within
// one connect wait timeout, each read of the Connect-Accept within
// another. One that has not returned by then refuses the connection and
// is counted in Abandoned until it returns; while one runs, connect opens
// nothing (ErrConnectorBusy).
func (n *Node) connect(uri string) *peer {
	if n.ctx.Err() != nil {
		return nil // closed: no Dial
	}
	info := ConnInfo{ID: n.ids.Add(1), Role: Initiating, URI: uri}
	if n.stuck.Load() > 0 {
		n.refused(info, ErrConnectorBusy)
		return nil
	}
	ctx, cancel := context.WithTimeout(n.ctx, n.cfg.ConnectWait)
	defer cancel()
	// The bound of the application's code: the connect wait timeout and
	// callGrace, whatever the node's context does.
	bound, boundCancel := context.WithTimeout(context.Background(), n.cfg.ConnectWait+callGrace)
	defer boundCancel()
	o, err := n.open(ctx, bound.Done(), DialRequest{URI: uri, Subprotocol: SubprotocolHub, TLS: n.tls, MaxMessage: n.cfg.MaxBVLCLength})
	switch {
	case err != nil && n.ctx.Err() != nil:
		return nil // closed while the Dialer ran
	case err != nil:
		n.refused(info, err)
		return nil
	}
	conn := o.conn
	if n.ctx.Err() != nil {
		// Closed while the Dialer ran: the connection is not verified
		// (VerifyOptions.Revoked) or used.
		n.closeConn(conn.Abort)
		return nil
	}
	info.RemoteAddr = o.remote
	if o.subprotocol != SubprotocolHub {
		n.closeConn(conn.Abort)
		n.refused(info, ErrSubprotocol)
		return nil
	}
	err = verifyState(o.state, n.roots, n.now, n.cfg.Verify, func(f func()) guard.Result { return n.callBy(bound.Done(), f) })
	if err != nil {
		n.closeConn(conn.Abort)
		n.refused(info, err)
		return nil
	}
	if n.ctx.Err() != nil {
		n.closeConn(conn.Abort) // closed during the verification
		return nil
	}
	info.PeerCertificate = o.state.PeerCertificates[0]
	p := newPeer(conn, info, n.cfg.SendQueue, n.cfg.WriteTimeout, &n.gr)
	p.closeConn = n.closeConn
	n.track(p)
	vmac := n.VMAC()
	id := n.nextMsgID()
	var opts []bvlcsc.HeaderOption
	if !n.cfg.LegacyHello {
		opts = helloOptions()
	}
	req, _ := bvlcsc.Append(nil, bvlcsc.Message{ // a fixed-size message
		Function: bvlcsc.FunctionConnectRequest, MessageID: id, DestOptions: opts,
		Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(vmac), DeviceUUID: n.cfg.DeviceUUID,
			MaxBVLCLength: uint16(n.cfg.MaxBVLCLength), MaxNPDULength: uint16(n.cfg.MaxNPDULength)}.Append(nil),
	})
	p.send(req) // the first message of an empty queue
	// AWAITING_ACCEPT: the connect wait timer (AB.6.2.2). Closing the node
	// ends it too.
	wctx, wcancel := context.WithTimeout(n.ctx, n.cfg.ConnectWait)
	defer wcancel()
	wbound, wboundCancel := context.WithTimeout(context.Background(), n.cfg.ConnectWait+callGrace)
	defer wboundCancel()
	for {
		// read is written by the call, and read here only once it
		// returned.
		read := new(struct {
			b   []byte
			err error
		})
		r := n.callBy(wbound.Done(), func() { read.b, read.err = conn.ReadMessage(wctx) })
		var b []byte
		switch {
		case r.Abandoned:
			err = ErrConnectWait
		case !r.Returned:
			err = fmt.Errorf("sc: the Conn's ReadMessage did not return: %s", r)
		default:
			b, err = read.b, read.err
		}
		if err != nil {
			if errors.Is(wctx.Err(), context.DeadlineExceeded) {
				err = ErrConnectWait
			}
			p.fail(err)
			n.refused(p.info, p.reason())
			return nil
		}
		p.touch()
		m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
		if err != nil {
			n.malformed(p, m, err)
			continue
		}
		switch m.Function {
		case bvlcsc.FunctionConnectAccept:
			c, _ := bvlcsc.ParseConnect(m.Payload) // Parse checked it
			p.info.PeerVMAC, p.info.PeerUUID = VMAC(c.VMAC), DeviceUUID(c.DeviceUUID)
			p.peerMaxBVLC, p.peerMaxNPDU = c.MaxBVLCLength, c.MaxNPDULength
			if m.MessageID != id {
				// A response has the message ID of its request (AB.3.1.3).
				// Only one Connect-Request was sent on this connection, and
				// AB.6.2.2 enters CONNECTED on a Connect-Accept: reported.
				n.obs.observe(Fact{Kind: FactMalformed, Conn: p.info, Err: fmt.Errorf(
					"%w: Connect-Accept with message ID %d, not %d of the Connect-Request", bacnet.ErrMalformed, m.MessageID, id)})
			}
			if !p.info.PeerVMAC.Valid() {
				// No node has it; deliver drops what comes from it.
				n.obs.observe(Fact{Kind: FactMalformed, Conn: p.info, Err: fmt.Errorf(
					"%w: VMAC %s in the Connect-Accept", bacnet.ErrMalformed, p.info.PeerVMAC)})
			}
			caps, err := capabilities(m)
			p.info.PeerCapabilities = caps
			if err != nil {
				n.obs.observe(Fact{Kind: FactMalformed, Conn: p.info, Err: err})
			}
			n.obs.observe(Fact{Kind: FactAdmitted, Conn: p.info})
			return p
		case bvlcsc.FunctionResult:
			r, _ := bvlcsc.ParseResult(m.Payload)
			if r.Code != bvlcsc.ResultNAK || r.ResultFor != bvlcsc.FunctionConnectRequest || m.MessageID != id {
				continue
			}
			nak := &NAKError{For: uint8(r.ResultFor), Class: r.ErrorClass, Code: r.ErrorCode,
				Marker: r.ErrorHeaderMarker, Details: r.ErrorDetails}
			p.end(nak)
			n.refused(p.info, nak)
			if r.ErrorCode == ErrorCodeNodeDuplicateVMAC {
				n.newVMAC(p.info)
			}
			return nil
		default:
			// Nothing else is exchanged before CONNECTED; discarded.
		}
	}
}

// opened is a connection the Dialer opened, with what its methods
// returned on the goroutine that ran the Dialer.
type opened struct {
	conn        Conn
	remote      string
	subprotocol string
	state       tls.ConnectionState
}

// open runs the Dialer, and the Conn's methods the verification needs, on
// a goroutine of their own, and waits for them until bound is closed. A
// connection the Dialer returns after that is aborted there, on arrival,
// and counted (LateConnections).
func (n *Node) open(ctx context.Context, bound <-chan struct{}, req DialRequest) (opened, error) {
	var (
		mu       sync.Mutex
		gaveUp   bool
		o        opened
		dialErr  error
		returned bool
	)
	r := n.callBy(bound, func() {
		c, err := n.cfg.Dialer.Dial(ctx, req)
		if err != nil {
			mu.Lock()
			dialErr, returned = err, true
			mu.Unlock()
			return
		}
		used := false
		defer func() {
			if !used {
				c.Abort() // a Conn method did not return: the connection is not used
			}
		}()
		got := opened{conn: c, remote: c.RemoteAddr(), subprotocol: c.Subprotocol(), state: c.ConnectionState()}
		used = true
		mu.Lock()
		late := gaveUp
		if !late {
			o, returned = got, true
		}
		mu.Unlock()
		if late {
			n.late.Add(1)
			c.Abort()
		}
	})
	mu.Lock()
	defer mu.Unlock()
	switch {
	case returned && dialErr != nil:
		return opened{}, dialErr
	case returned:
		// Opened, even when the wait ended just as it returned.
		return o, nil
	case r.Abandoned:
		gaveUp = true
		return opened{}, fmt.Errorf("%w: the Dialer did not return", ErrConnectWait)
	default:
		// A panic or runtime.Goexit, in the Dialer or a Conn method.
		gaveUp = true
		return opened{}, fmt.Errorf("sc: the Dialer did not return: %s", r)
	}
}

// callWithin runs fn, the application's code, on a goroutine of its own
// and waits for it at most the connect wait timeout (call). It also
// reports whether fn ran or will run: false when the wait ended before fn
// started, which it then never does.
func (n *Node) callWithin(fn func()) (guard.Result, bool) {
	bound, cancel := context.WithTimeout(context.Background(), n.cfg.ConnectWait)
	defer cancel()
	return n.call(bound.Done(), fn)
}

// callBy runs fn, the application's code, through the node's group and
// stops waiting for it when bound is closed, or when Close abandons it.
// One it stopped waiting for is counted in Abandoned, and in stuck until
// it returns.
func (n *Node) callBy(bound <-chan struct{}, fn func()) guard.Result {
	r, _ := n.call(bound, fn)
	return r
}

// call is callBy that also reports whether fn ran or will run.
func (n *Node) call(bound <-chan struct{}, fn func()) (guard.Result, bool) {
	// A fn whose wait ended before it started is not run (group.Pending);
	// one that still runs is counted in stuck until it returns.
	var call group.Pending
	r := n.gr.CallWithin(bound, func() { call.Run(fn) })
	if !r.Abandoned {
		return r, true
	}
	return r, call.End(func() { n.stuck.Add(1) }, func() { n.stuck.Add(-1) })
}

// closeConn runs a Conn's Close or Abort (peer.closeConn): within the
// connect wait timeout, on a goroutine of its own, so that the connector
// never waits longer for it; once Close abandoned the node's code, on the
// calling goroutine (group.Group.Final).
func (n *Node) closeConn(fn func()) {
	ran := false
	if !n.gr.Abandoning() {
		_, ran = n.callWithin(fn)
	}
	if !ran {
		// Close abandoned the node's code, before or meanwhile.
		n.gr.Final(fn)
	}
}

// track records p among the node's hub connections, and forgets those
// that ended.
func (n *Node) track(p *peer) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.peers = slices.DeleteFunc(n.peers, func(q *peer) bool { return q.ctx.Err() != nil })
	n.peers = append(n.peers, p)
}

// newVMAC chooses a new Random-48 VMAC after a collision (AB.6.2.2, H.7.X).
func (n *Node) newVMAC(info ConnInfo) {
	v, err := RandomVMAC(n.cfg.Rand)
	if err != nil {
		return
	}
	n.mu.Lock()
	n.vmac = v
	n.mu.Unlock()
	n.obs.observe(Fact{Kind: FactVMAC, Conn: info, VMAC: v})
}

func (n *Node) refused(info ConnInfo, err error) {
	n.obs.observe(Fact{Kind: FactRefused, Conn: info, Err: err})
}

// heartbeat keeps the connection alive (AB.6.3): a Heartbeat-Request when
// nothing was received within the heartbeat timeout; the connection fails
// when nothing was received for another heartbeat timeout after it.
func (n *Node) heartbeat(p *peer) {
	hb := n.cfg.Heartbeat
	t := time.NewTimer(hb)
	defer t.Stop()
	var sent int64 // lastRecv when the request was sent; 0 when none is pending
	abandoned := n.gr.Done()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-abandoned:
			return
		case <-t.C:
		}
		last := p.lastRecv.Load()
		if sent != 0 && last == sent {
			p.fail(ErrHeartbeat)
			return
		}
		if idle := p.idle(); idle < hb {
			sent = 0
			t.Reset(hb - idle)
			continue
		}
		b, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: n.nextMsgID()})
		p.send(b)
		sent = last
		t.Reset(hb)
	}
}

// read receives the messages of an established hub connection.
func (n *Node) read(p *peer) {
	for {
		if n.gr.Abandoning() {
			// Close no longer waits: the connection ends at once.
			p.fail(nil)
			return
		}
		b, err, ok := p.read(p.ctx)
		if !ok || err != nil {
			// Not ok: Close no longer waits, nothing was read (err is
			// nil), and the connection ends at once.
			p.fail(err)
			return
		}
		p.touch()
		n.handle(p, b)
	}
}

// handle processes one message received on the hub connection (AB.3,
// AB.5.4, AB.6.2.2, AB.6.3).
func (n *Node) handle(p *peer, b []byte) {
	m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
	if err != nil {
		n.malformed(p, m, err)
		return
	}
	// A message from the hub for one destination that is not the
	// broadcast VMAC is dropped (AB.5.4).
	broadcast := m.HasDest
	if m.HasDest && m.Dest != bvlcsc.BroadcastVMAC {
		return
	}
	if m.HasOrigin && !VMAC(m.Origin).Valid() {
		n.obs.observe(Fact{Kind: FactMalformed, Conn: p.info, Err: fmt.Errorf("%w: originating VMAC %s", bacnet.ErrMalformed, VMAC(m.Origin))})
		return
	}
	// No destination option is understood here: one that must be is
	// answered with HEADER_NOT_UNDERSTOOD, or ignores a broadcast
	// (AB.3.1.4).
	for _, o := range m.DestOptions {
		if o.MustUnderstand {
			n.nak(p, m, ErrorCodeHeaderNotUnderstood, o.Marker(), "")
			return
		}
	}
	switch m.Function {
	case bvlcsc.FunctionResult:
		r, _ := bvlcsc.ParseResult(m.Payload)
		if r.Code == bvlcsc.ResultNAK {
			n.obs.observe(Fact{Kind: FactNAKReceived, Conn: p.info, Err: &NAKError{For: uint8(r.ResultFor),
				Class: r.ErrorClass, Code: r.ErrorCode, Marker: r.ErrorHeaderMarker, Details: r.ErrorDetails}})
		}
		if r.ResultFor == bvlcsc.FunctionDisconnectRequest && !m.HasOrigin && p.disconnecting.Load() {
			// The answer to a local disconnection (AB.6.2.2).
			p.end(nil)
		}
	case bvlcsc.FunctionEncapsulatedNPDU:
		n.deliver(p, m, broadcast)
	case bvlcsc.FunctionAddressResolution:
		n.nak(p, m, ErrorCodeOptionalFunctionalityNotSupported, 0, "")
	case bvlcsc.FunctionAdvertisementSolicitation:
		n.advertise(p, m)
	case bvlcsc.FunctionDisconnectRequest:
		b, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: m.MessageID})
		if !p.sendAndClose(b, ErrDisconnected) {
			p.end(ErrDisconnected)
		}
	case bvlcsc.FunctionDisconnectACK:
		if p.disconnecting.Load() {
			p.end(nil)
		}
	case bvlcsc.FunctionHeartbeatRequest:
		b, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatACK, MessageID: m.MessageID})
		p.send(b)
	case bvlcsc.FunctionProprietaryMessage:
		// No proprietary function is known (AB.2.16).
		n.nak(p, m, ErrorCodeBVLCProprietaryFunctionUnknown, 0, "")
	default:
		// Address-Resolution-ACK, Advertisement, Connect-Request,
		// Connect-Accept, Heartbeat-ACK: nothing to do once connected.
	}
}

// malformed reports a message the codec refused and answers it with the
// NAK AB.3.1.5 asks for, when it can be answered.
func (n *Node) malformed(p *peer, m bvlcsc.Message, err error) {
	n.obs.observe(Fact{Kind: FactMalformed, Conn: p.info, Err: err})
	if class, code, ok := nakOf(err); ok {
		n.nakClass(p, m, class, code, 0, "")
	}
}

func (n *Node) nak(p *peer, m bvlcsc.Message, code uint16, marker byte, details string) {
	n.nakClass(p, m, ErrorClassCommunication, code, marker, details)
}

func (n *Node) nakClass(p *peer, m bvlcsc.Message, class, code uint16, marker byte, details string) {
	b, e, ok := nakFor(m, class, code, marker, details)
	if !ok {
		return
	}
	n.obs.observe(Fact{Kind: FactNAKSent, Conn: p.info, Err: e})
	if !p.send(b) {
		n.obs.observe(Fact{Kind: FactLimit, Conn: p.info, Err: ErrQueueFull})
	}
}

// advertise answers an Advertisement-Solicitation (AB.3.2) so that the
// soliciting node receives it (AB.3.1.2); it has a message ID of its own.
func (n *Node) advertise(p *peer, m bvlcsc.Message) {
	status := bvlcsc.HubConnectedPrimary
	if n.Status() == HubFailover {
		status = bvlcsc.HubConnectedFailover
	}
	payload, _ := bvlcsc.Advertisement{HubStatus: status, MaxBVLCLength: uint16(n.cfg.MaxBVLCLength),
		MaxNPDULength: uint16(n.cfg.MaxNPDULength)}.Append(nil)
	resp := bvlcsc.Message{Function: bvlcsc.FunctionAdvertisement, MessageID: n.nextMsgID(), Payload: payload}
	if m.HasOrigin {
		resp.Dest, resp.HasDest = m.Origin, true
	}
	b, _ := bvlcsc.Append(nil, resp)
	p.send(b)
}

// deliver queues an Encapsulated-NPDU for Recv as an Annex J frame.
func (n *Node) deliver(p *peer, m bvlcsc.Message, broadcast bool) {
	from := p.info.PeerVMAC
	if m.HasOrigin {
		from = VMAC(m.Origin)
	}
	if !from.Valid() {
		// The VMAC of the Connect-Accept (handle checked m.Origin): an
		// answer to the broadcast VMAC would go to every node.
		n.obs.observe(Fact{Kind: FactMalformed, Conn: p.info, Err: fmt.Errorf("%w: NPDU from VMAC %s", bacnet.ErrMalformed, from)})
		return
	}
	fn := bvlc.FunctionOriginalUnicastNPDU
	if broadcast {
		fn = bvlc.FunctionOriginalBroadcastNPDU
	}
	frame, err := bvlc.Append(make([]byte, 0, 4+len(m.Payload)), bvlc.Message{Function: fn, Payload: m.Payload})
	if err != nil {
		// An NPDU an Annex J frame cannot carry (over 65531 octets), from a
		// Conn that does not enforce MaxMessage.
		n.obs.observe(Fact{Kind: FactLimit, Conn: p.info, Err: ErrTooLong})
		return
	}
	select {
	case n.recv <- bip.InboundPacket{Data: frame, ImmediatePeer: from.Endpoint(), ReceivedAt: time.Now()}:
	default:
		n.obs.observe(Fact{Kind: FactLimit, Conn: p.info, Err: ErrQueueFull})
	}
}

// Local returns the node's VMAC as an endpoint (VMAC.Endpoint). It
// implements bip.Transport.
func (n *Node) Local() bip.Endpoint { return n.VMAC().Endpoint() }

// Send sends an Annex J frame as an Encapsulated-NPDU (AB.3.4): an
// Original-Unicast-NPDU to the VMAC its destination carries (or to all
// nodes when the destination is the broadcast VMAC or pkt.Broadcast is
// set), an Original-Broadcast-NPDU to all nodes, through the hub. Other
// functions are ErrUnsupportedFunction. It queues the message and does not
// wait for the transport; ErrNotConnected while there is no hub connection,
// ErrQueueFull when the send queue is full, ErrTooLong for an NPDU over
// NodeConfig.MaxNPDULength, or one whose message is longer than the
// Max-BVLC-Length the hub declared in its Connect-Accept. It implements
// bip.Transport.
func (n *Node) Send(ctx context.Context, pkt bip.OutboundPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m, err := bvlc.Parse(pkt.Data, bacnet.DecodeLimits{})
	if err != nil {
		return err
	}
	dest := BroadcastVMAC
	switch m.Function {
	case bvlc.FunctionOriginalUnicastNPDU:
		if !pkt.Broadcast {
			v, ok := VMACOf(pkt.Destination)
			if !ok || (v != BroadcastVMAC && !v.Valid()) {
				return fmt.Errorf("sc: destination %s is not a VMAC", pkt.Destination)
			}
			dest = v
		}
	case bvlc.FunctionOriginalBroadcastNPDU:
	default:
		return fmt.Errorf("%w: 0x%02X", ErrUnsupportedFunction, uint8(m.Function))
	}
	if len(m.Payload) > n.cfg.MaxNPDULength {
		return ErrTooLong
	}
	n.mu.Lock()
	p, closed := n.cur, n.closed
	n.mu.Unlock()
	switch {
	case closed:
		return ErrClosed
	case p == nil:
		return ErrNotConnected
	}
	b, _ := bvlcsc.Append(make([]byte, 0, 10+len(m.Payload)), bvlcsc.Message{ // an NPDU is present
		Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: n.nextMsgID(),
		Dest: bvlcsc.VMAC(dest), HasDest: true, Payload: m.Payload,
	})
	if !p.takes(len(b)) {
		return ErrTooLong // a hub that enforces its limit would end the connection
	}
	if !p.send(b) {
		if p.ctx.Err() != nil {
			return ErrNotConnected
		}
		n.obs.observe(Fact{Kind: FactLimit, Conn: p.info, Err: ErrQueueFull})
		return ErrQueueFull
	}
	return nil
}

// Recv returns the next NPDU received, as an Annex J frame from the
// endpoint of the originating VMAC. It waits across reconnections and
// returns ErrClosed once the node is closed. It implements bip.Transport.
func (n *Node) Recv(ctx context.Context) (bip.InboundPacket, error) {
	select {
	case pkt := <-n.recv:
		return pkt, nil
	case <-ctx.Done():
		return bip.InboundPacket{}, ctx.Err()
	case <-n.ctx.Done():
		return bip.InboundPacket{}, ErrClosed
	}
}

var _ bip.Transport = (*Node)(nil)
