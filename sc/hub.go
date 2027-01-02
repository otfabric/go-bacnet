// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/group"
	"github.com/otfabric/go-bacnet/internal/guard"
)

// Defaults of a HubConfig.
const (
	// DefaultMaxConnections bounds the hub connections of a hub function.
	DefaultMaxConnections = 1024
	// DefaultSendQueueBytes bounds the octets waiting for one hub
	// connection: more than DefaultQueue messages with an NPDU of 1497
	// octets and no header options.
	DefaultSendQueueBytes = 256 << 10
	// DefaultIdleTimeout ends a hub connection on which nothing was
	// received for this long: twice the longest heartbeat timeout a node
	// may use (AB.6.3).
	DefaultIdleTimeout = 600 * time.Second
)

// HubConfig configures a hub function (AB.5.3).
type HubConfig struct {
	// DeviceUUID and VMAC are those of the BACnet/SC node of the device
	// that hosts the hub function, sent in each Connect-Accept (AB.5.3.1).
	// DeviceUUID is required; a zero VMAC is a Random-48 VMAC chosen by
	// NewHub.
	DeviceUUID DeviceUUID
	VMAC       VMAC
	// TLS holds the hub's operational credentials; see TLSConfigWith, which
	// the hub applies to it with Verify. Required.
	TLS *tls.Config
	// Verify configures the verification of a node's operational
	// certificate, as NodeConfig.Verify does: in the TLS handshake of the
	// Listener and in the verification of each connection after it.
	Verify VerifyOptions
	// Listener accepts the WebSocket connections, for example
	// github.com/otfabric/go-bacnet/scws. Required.
	Listener Listener

	// Admit is the admission decision (policy 1.7, SEC-R02): asked for
	// every connection whose TLS state passed and whose Connect-Request
	// arrived, before the duplicate checks of AB.6.2.3. A non-nil error,
	// a panic or runtime.Goexit, or an answer after ctx ended (the connect
	// wait timeout, Close) refuses the connection: it is closed without a
	// Connect-Accept (ErrRefused). Nil admits every such connection. ctx
	// ends at the connect wait timeout (ConnectWait), which also bounds
	// the wait for the answer: an Admit that has not returned by then
	// refuses the connection, and is counted in Abandoned until it
	// returns; its answer changes nothing. A refused connection ends with
	// the WebSocket closing handshake (AB.7.5.5) and holds its place
	// (MaxConnections) until then: with a peer that does not answer, for
	// the close timeout of the transport. Admit runs on a goroutine of
	// its own, gets its own copy of the peer's certificate, and may call
	// Close (Hub.Close).
	Admit func(ctx context.Context, peer ConnInfo) error

	// ConnectWait bounds the wait for the Connect-Request, and the
	// admission decision (AB.6.2.3). Default DefaultConnectWait.
	ConnectWait time.Duration
	// DisconnectWait bounds the wait for a Disconnect-ACK. Default
	// DefaultDisconnectWait.
	DisconnectWait time.Duration
	// IdleTimeout ends a connection on which nothing was received for
	// this long (ErrHeartbeat). Default DefaultIdleTimeout.
	IdleTimeout time.Duration
	// WriteTimeout bounds one write to the transport. Default
	// DefaultWriteTimeout.
	WriteTimeout time.Duration
	// CloseTimeout bounds how long Close waits, after the disconnect wait
	// timeout, for the hub's goroutines that still run the application's
	// code: Admit, the Observer, VerifyOptions.Revoked, the Acceptor and
	// the Conn. Close then stops waiting for them (Hub.Abandoned).
	// Default DefaultCloseTimeout.
	CloseTimeout time.Duration

	// MaxBVLCLength and MaxNPDULength are the limits sent in the
	// Connect-Accept. A message received that is longer than
	// MaxBVLCLength ends the connection; the hub does not compare an NPDU
	// it forwards with MaxNPDULength.
	// Defaults DefaultMaxBVLCLength and DefaultMaxNPDULength, which carry
	// an NPDU of 1497 octets with 4192 octets of header options
	// (AB.5.1).
	MaxBVLCLength, MaxNPDULength int
	// MaxConnections bounds the hub connections, those awaiting their
	// Connect-Request included; one more is closed at once (FactLimit,
	// ErrTooManyConnections). Default DefaultMaxConnections.
	MaxConnections int
	// MaxConnectionsPerCertificate bounds how many nodes may be connected
	// at once with the same operational certificate. Zero, the default,
	// sets no limit: one certificate can then hold every place of
	// MaxConnections. Set it to at least the number of nodes that share a
	// certificate, 1 where none do.
	//
	// As many connections again may be open with the certificate for a
	// while, so that nodes can connect again before the hub knows that
	// their earlier connections are lost: twice the limit in all, those
	// being verified, awaiting their Connect-Request or being closed
	// included. MaxConnections has to be larger than that for the limit to
	// leave places to others. A connection over either number is closed
	// without a Connect-Accept (FactLimit, ErrTooManyPerCertificate); its
	// node can try again. One that replaces the connection of its own
	// Device UUID and certificate is not over the first.
	//
	// Certificates are the same when the content their issuer signed is: a
	// renewed one counts apart from the one before it.
	MaxConnectionsPerCertificate int
	// SendQueue bounds the messages waiting for each connection's
	// transport; a message forwarded to a full queue is dropped
	// (FactLimit, ErrQueueFull). Default DefaultQueue. A message longer
	// than the Max-BVLC-Length the receiving node declared in its
	// Connect-Request is not queued for it either (FactLimit, ErrTooLong).
	SendQueue int
	// SendQueueBytes bounds the octets of the messages waiting for each
	// connection's transport, the one being written included; a message
	// that does not fit is dropped as one over SendQueue is (FactLimit,
	// ErrQueueFull). When no other waits, a message is taken whatever its
	// length: a limit of less than several times MaxBVLCLength lets a long
	// one pass an idle queue only. A broadcast counts in every queue that
	// holds it, and the hub keeps one copy of it. Default DefaultSendQueueBytes.
	SendQueueBytes int

	// Observer receives the hub's security-relevant facts, as
	// NodeConfig.Observer does: on a goroutine of the hub that does
	// nothing else, never on the accept loop or a connection's goroutines;
	// what does not fit its queue, or the part of it the repeated kinds
	// share, is dropped and counted (Hub.ObservationsDropped,
	// Fact.LostBefore).
	Observer func(Fact)

	// Rand is the source of a Random-48 VMAC; crypto/rand.Reader when
	// nil.
	Rand io.Reader

	// LegacyHello is the legacy compatibility mode for nodes that predate
	// the Hello header option (protocol revision 29): the hub's
	// Connect-Accept carries no Hello option, a deviation from
	// ANSI/ASHRAE 135-2024, AB.2.3.1.2 (printed p. 1467). Nothing else
	// differs. By default every Connect-Accept carries the Hello option,
	// whatever the Connect-Request held, announcing the capabilities the
	// hub implements: none, since it relays no identity. A node's Hello is
	// recorded either way (ConnInfo.PeerCapabilities). Set it only for a
	// node that predates revision 29; the hub never falls back to it on its
	// own.
	LegacyHello bool
}

func (c *HubConfig) normalize() (*tls.Config, error) {
	if c.DeviceUUID.IsZero() {
		return nil, errors.New("sc: HubConfig.DeviceUUID is zero")
	}
	if c.Listener == nil {
		return nil, errors.New("sc: HubConfig.Listener is nil")
	}
	c.Verify.Issuers = slices.Clone(c.Verify.Issuers)
	cfg, err := TLSConfigWith(c.TLS, c.Verify)
	if err != nil {
		return nil, err
	}
	for _, d := range []*time.Duration{&c.ConnectWait, &c.DisconnectWait, &c.IdleTimeout, &c.WriteTimeout, &c.CloseTimeout} {
		if *d < 0 {
			return nil, errors.New("sc: HubConfig: negative timeout")
		}
	}
	def(&c.ConnectWait, DefaultConnectWait)
	def(&c.DisconnectWait, DefaultDisconnectWait)
	def(&c.IdleTimeout, DefaultIdleTimeout)
	def(&c.WriteTimeout, DefaultWriteTimeout)
	def(&c.CloseTimeout, DefaultCloseTimeout)
	for _, n := range []*int{&c.MaxBVLCLength, &c.MaxNPDULength, &c.MaxConnections, &c.MaxConnectionsPerCertificate, &c.SendQueue, &c.SendQueueBytes} {
		if *n < 0 {
			return nil, errors.New("sc: HubConfig: negative limit")
		}
	}
	defInt(&c.MaxBVLCLength, DefaultMaxBVLCLength)
	defInt(&c.MaxNPDULength, DefaultMaxNPDULength)
	defInt(&c.MaxConnections, DefaultMaxConnections)
	defInt(&c.SendQueue, DefaultQueue)
	defInt(&c.SendQueueBytes, DefaultSendQueueBytes)
	if c.MaxBVLCLength > 0xFFFF || c.MaxNPDULength > 0xFFFF {
		return nil, errors.New("sc: HubConfig: a length over 65535")
	}
	if c.MaxBVLCLength < c.MaxNPDULength+16 {
		return nil, errors.New("sc: HubConfig: MaxBVLCLength cannot forward an NPDU of MaxNPDULength")
	}
	if c.VMAC == (VMAC{}) {
		v, err := RandomVMAC(c.Rand)
		if err != nil {
			return nil, err
		}
		c.VMAC = v
	} else if !c.VMAC.Valid() {
		return nil, fmt.Errorf("sc: HubConfig.VMAC %s is reserved", c.VMAC)
	}
	return cfg, nil
}

// Hub is a BACnet/SC hub function (AB.5.3): it accepts hub connections
// from nodes and forwards the messages among them, unicast to the node
// with the destination VMAC and broadcast to every other node. It does not
// deliver messages itself: a device with a hub function runs a Node that
// connects to it, as any other node does.
type Hub struct {
	cfg   HubConfig
	roots *x509.CertPool
	now   func() time.Time
	obs   observer
	acc   Acceptor

	ctx    context.Context
	cancel context.CancelFunc
	// gr counts the hub's goroutines: the accept loop, the closer of
	// refused connections, each connection's serve goroutine, reader, idle
	// timer and writer, and those that end a replaced connection. Close
	// waits for them.
	gr    group.Group
	slots chan struct{}
	ids   atomic.Uint64
	msgID atomic.Uint32

	mu     sync.Mutex
	byVMAC map[VMAC]*peer
	byUUID map[DeviceUUID]*peer
	// open counts the connections by their certificate, from before its
	// verification to their end; nil without MaxConnectionsPerCertificate.
	open map[certKey]int

	// refused holds the connections over MaxConnections, which the closer
	// (closeRefused) aborts, so that the accept loop calls none of a
	// Conn's methods; unclosed counts those it could not take.
	refused  chan refusedConn
	unclosed atomic.Uint64
}

// certKey tells certificates apart: the SHA-256 of the TBSCertificate, the
// octets the issuer signed. The whole certificate will not do: its holder can
// encode the signature in other ways that verify as well.
type certKey [sha256.Size]byte

// refusedConn is a connection over MaxConnections, waiting for the closer.
type refusedConn struct {
	c    Conn
	info ConnInfo
}

// RefusedQueue bounds the connections over HubConfig.MaxConnections that
// wait for the hub's closer, which aborts them one at a time.
const RefusedQueue = 64

// NewHub starts a hub function: it validates cfg, starts listening and
// accepts connections until Close.
func NewHub(cfg HubConfig) (*Hub, error) {
	tlsCfg, err := cfg.normalize()
	if err != nil {
		return nil, err
	}
	acc, err := cfg.Listener.Listen(ListenRequest{TLS: tlsCfg, Subprotocol: SubprotocolHub, MaxMessage: cfg.MaxBVLCLength})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &Hub{
		cfg:     cfg,
		roots:   tlsCfg.RootCAs,
		now:     clock(tlsCfg.Time),
		acc:     acc,
		ctx:     ctx,
		cancel:  cancel,
		slots:   make(chan struct{}, cfg.MaxConnections),
		byVMAC:  map[VMAC]*peer{},
		byUUID:  map[DeviceUUID]*peer{},
		refused: make(chan refusedConn, RefusedQueue),
	}
	if cfg.MaxConnectionsPerCertificate > 0 {
		h.open = map[certKey]int{}
	}
	h.obs = newObserver(cfg.Observer, &h.gr)
	h.obs.start()
	h.gr.Go(h.closeRefused)
	h.gr.Go(h.accept)
	return h, nil
}

// Addr returns the address the hub function accepts connections on.
func (h *Hub) Addr() string { return h.acc.Addr() }

// VMAC returns the VMAC the hub sends in its Connect-Accepts.
func (h *Hub) VMAC() VMAC { return h.cfg.VMAC }

// Connections returns the hub connections in the CONNECTED state.
func (h *Hub) Connections() []ConnInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]ConnInfo, 0, len(h.byVMAC))
	for _, p := range h.byVMAC {
		out = append(out, copyInfo(p.info))
	}
	return out
}

// Close stops accepting, disconnects every node (Disconnect-Request, then
// the Disconnect-ACK or the disconnect wait timeout) and returns when
// every goroutine of the hub has ended.
//
// The wait is bounded: by DisconnectWait plus CloseTimeout. The Acceptor's
// Close runs on a goroutine of its own meanwhile and is waited for within
// the same bound: one that has not returned by then is abandoned like the
// code below, and Close returns an error that matches
// context.DeadlineExceeded (an Acceptor whose Close returns a timeout of
// its own matches it too: Abandoned tells them apart). Within the bound, Close also delivers the facts
// queued for the Observer. A goroutine of the hub that still runs the
// application's code then (Admit, the Observer, VerifyOptions.Revoked, an
// Acceptor or Conn that does not end when its context does) is abandoned:
// Close returns without it, Abandoned counts it until that code returns,
// and the hub calls none of the application's code after it, counting the
// observations it does not deliver. Only the goroutine running that code
// is left, and it ends once the code returns. An Admit the hub stopped
// waiting for at the connect wait timeout is such a goroutine too.
//
// Close may be called from the application's code that the hub runs: Admit,
// the Observer, the Acceptor, the Conn or VerifyOptions.Revoked. It then
// does not wait for the application's code in progress, the code that
// called it included: it abandons it at once, as at its bound, counted in
// Abandoned. The hub connections end at once, without a
// Disconnect-Request, and the facts still queued are not delivered. Close
// recognises such code by the library's function that called it on the
// stack, whichever node or hub called it: a Close called there of another
// hub abandons that hub's code at once as well. Called from a goroutine
// that code started, Close waits as from any other goroutine, within its
// bound.
func (h *Hub) Close() error {
	if guard.OnCallback() || h.gr.OnRelease() {
		// The code that called Close is not waited for, nor any other
		// the hub runs.
		h.gr.Abandon()
	}
	h.gr.Stop()
	h.cancel()
	d := h.cfg.DisconnectWait + h.cfg.CloseTimeout
	bound := time.NewTimer(d)
	defer bound.Stop()
	// The Acceptor is the application's: its Close runs apart, while the
	// hub's goroutines end.
	var err error
	closing := h.gr.Release(func() { err = h.acc.Close() })
	h.obs.wait(d)
	if r := closing(bound.C); !r.Returned {
		return group.ReleaseError("sc: acceptor", r)
	}
	return err
}

// RefusedUnclosed returns how many connections over MaxConnections the hub
// left open: its closer had RefusedQueue of them waiting, because a Conn's
// RemoteAddr or Abort did not return, or Close had begun. Each was
// reported as a FactLimit without its remote address.
func (h *Hub) RefusedUnclosed() uint64 { return h.unclosed.Load() }

// ObservationsDropped returns how many facts the hub dropped because the
// Observer's queue was full (see HubConfig.Observer).
func (h *Hub) ObservationsDropped() uint64 { return h.obs.dropped() }

func (h *Hub) nextMsgID() uint16 { return uint16(h.msgID.Add(1)) }

// accept accepts connections until the hub is closed. The Acceptor's
// Accept is the only application code it runs: a connection over
// MaxConnections goes to the closer, and an admitted one to a serve
// goroutine of its own, which reads its remote address.
func (h *Hub) accept() {
	for {
		var c Conn
		var err error
		if !h.gr.Inline(func() { c, err = h.acc.Accept(h.ctx) }) || err != nil {
			return
		}
		info := ConnInfo{ID: h.ids.Add(1), Role: Accepting}
		select {
		case h.slots <- struct{}{}:
		default:
			h.refuse(c, info)
			continue
		}
		if !h.gr.Go(func() {
			defer func() { <-h.slots }()
			h.serve(c, info)
		}) {
			// Close has begun.
			<-h.slots
			h.gr.Final(c.Abort)
			return
		}
	}
}

// refuse hands a connection over MaxConnections to the closer, without
// waiting. One the closer cannot take is left open, counted
// (RefusedUnclosed) and reported at once.
func (h *Hub) refuse(c Conn, info ConnInfo) {
	select {
	case h.refused <- refusedConn{c: c, info: info}:
	default:
		h.unclosed.Add(1)
		h.obs.observe(Fact{Kind: FactLimit, Conn: info, Err: ErrTooManyConnections})
	}
}

// closeRefused is the closer: it aborts the connections over
// MaxConnections one at a time and reports each (FactLimit) with its
// remote address, until Close; then it aborts those still waiting, and
// ends. Once Close abandoned the hub's code, those left are counted in
// RefusedUnclosed.
func (h *Hub) closeRefused() {
	for {
		select {
		case r := <-h.refused:
			if !h.abortRefused(r) {
				h.leaveRefused()
				return
			}
		case <-h.ctx.Done():
			h.drainRefused()
			return
		}
	}
}

// drainRefused is the end of the closer, once Close has begun: it aborts
// the connections still waiting for it, as closeRefused does, and returns
// when none is left.
func (h *Hub) drainRefused() {
	for {
		select {
		case r := <-h.refused:
			if !h.abortRefused(r) {
				h.leaveRefused()
				return
			}
		default:
			return
		}
	}
}

// abortRefused aborts r's connection and reports it; false once Close
// abandoned the hub's code, when it is not aborted.
func (h *Hub) abortRefused(r refusedConn) bool {
	ok := h.gr.Inline(func() {
		r.info.RemoteAddr = r.c.RemoteAddr()
		r.c.Abort()
	})
	if !ok {
		h.unclosed.Add(1)
		return false
	}
	h.obs.observe(Fact{Kind: FactLimit, Conn: r.info, Err: ErrTooManyConnections})
	return true
}

// leaveRefused counts the connections left waiting for the closer once
// Close abandoned the hub's code.
func (h *Hub) leaveRefused() {
	for {
		select {
		case <-h.refused:
			h.unclosed.Add(1)
		default:
			return
		}
	}
}

// serve runs one accepting peer (AB.6.2.3) from the WebSocket connection
// to its end.
func (h *Hub) serve(c Conn, info ConnInfo) {
	if h.ctx.Err() != nil {
		h.gr.Final(c.Abort) // closed: not verified (VerifyOptions.Revoked)
		return
	}
	var subprotocol string
	var state tls.ConnectionState
	if !h.gr.Inline(func() {
		info.RemoteAddr = c.RemoteAddr()
		subprotocol, state = c.Subprotocol(), c.ConnectionState()
	}) {
		h.gr.Final(c.Abort)
		return
	}
	err := ErrSubprotocol
	var cert certKey
	if subprotocol == SubprotocolHub {
		// Counted before the verification, which can take time
		// (VerifyOptions.Revoked). Who does not hold the certificate's key
		// did not complete the TLS handshake with it.
		if h.open != nil && len(state.PeerCertificates) > 0 {
			cert = sha256.Sum256(state.PeerCertificates[0].RawTBSCertificate)
			if !h.enter(cert) {
				h.gr.Final(c.Abort)
				h.obs.observe(Fact{Kind: FactLimit, Conn: info, Err: ErrTooManyPerCertificate})
				return
			}
			defer h.leave(cert)
		}
		// VerifyOptions.Revoked is waited for until the connect wait
		// timeout and callGrace at most: one that has not returned by then
		// refuses the connection, and is counted in Abandoned until it
		// returns.
		bound, cancel := context.WithTimeout(context.Background(), h.cfg.ConnectWait+callGrace)
		err = verifyState(state, h.roots, h.now, h.cfg.Verify, func(f func()) guard.Result { return h.gr.CallWithin(bound.Done(), f) })
		cancel()
	}
	if err != nil {
		h.gr.Final(c.Abort)
		h.obs.observe(Fact{Kind: FactRefused, Conn: info, Err: err})
		return
	}
	if h.ctx.Err() != nil {
		h.gr.Final(c.Abort) // closed during the verification
		return
	}
	info.PeerCertificate = state.PeerCertificates[0]
	p := newPeer(c, info, h.cfg.SendQueue, h.cfg.WriteTimeout, &h.gr)
	p.maxQueued = int64(h.cfg.SendQueueBytes)
	p.cert = cert
	if !h.await(p) {
		return
	}
	if !h.gr.GoFrom(func() { h.idle(p) }) || !h.gr.GoFrom(func() { h.read(p) }) {
		// Close abandoned the hub's code: no Disconnect-Request.
		p.end(nil)
	}
	select {
	case <-p.ctx.Done():
	case <-h.ctx.Done():
		h.disconnect(p)
	}
	err = p.reason()
	h.mu.Lock()
	if h.byVMAC[p.info.PeerVMAC] == p {
		delete(h.byVMAC, p.info.PeerVMAC)
	}
	if h.byUUID[p.info.PeerUUID] == p {
		delete(h.byUUID, p.info.PeerUUID)
	}
	h.mu.Unlock()
	<-p.writerDone
	h.obs.observe(Fact{Kind: FactClosed, Conn: p.info, Err: err})
}

// enter counts a connection with the certificate k; false when twice
// MaxConnectionsPerCertificate are open with it.
func (h *Hub) enter(k certKey) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	// Not n >= 2*max, which overflows.
	if n, limit := h.open[k], h.cfg.MaxConnectionsPerCertificate; n-limit >= limit {
		return false
	}
	h.open[k]++
	return true
}

func (h *Hub) leave(k certKey) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open[k]--; h.open[k] == 0 {
		delete(h.open, k)
	}
}

// certificateFullLocked reports whether MaxConnectionsPerCertificate nodes
// other than old, which p replaces, are connected with p's certificate. The
// caller holds h.mu.
func (h *Hub) certificateFullLocked(p, old *peer) bool {
	if h.open == nil {
		return false
	}
	n := 0
	for _, q := range h.byUUID {
		if q != old && q.cert == p.cert {
			n++
		}
	}
	return n >= h.cfg.MaxConnectionsPerCertificate
}

// await runs the AWAITING_REQUEST state: it reports whether p is
// CONNECTED.
func (h *Hub) await(p *peer) bool {
	ctx, cancel := context.WithTimeout(h.ctx, h.cfg.ConnectWait)
	defer cancel()
	for {
		b, err, ok := p.read(ctx)
		if !ok {
			// Close abandoned the hub's code.
			p.fail(nil)
			return false
		}
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				err = ErrConnectWait
			}
			p.fail(err)
			h.obs.observe(Fact{Kind: FactRefused, Conn: p.info, Err: p.reason()})
			return false
		}
		p.touch()
		m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
		if err != nil {
			h.malformed(p, m, err)
			continue
		}
		if m.Function != bvlcsc.FunctionConnectRequest {
			continue // nothing else is exchanged before CONNECTED
		}
		req, _ := bvlcsc.ParseConnect(m.Payload) // Parse checked it
		p.info.PeerVMAC, p.info.PeerUUID = VMAC(req.VMAC), DeviceUUID(req.DeviceUUID)
		p.peerMaxBVLC, p.peerMaxNPDU = req.MaxBVLCLength, req.MaxNPDULength
		caps, err := capabilities(m)
		p.info.PeerCapabilities = caps
		if err != nil {
			h.obs.observe(Fact{Kind: FactMalformed, Conn: p.info, Err: err})
		}
		if err := h.decide(ctx, p.info); err != nil {
			p.end(err)
			h.obs.observe(Fact{Kind: FactRefused, Conn: p.info, Err: err})
			return false
		}
		return h.admit(p, m)
	}
}

// decide asks the application's admission decision (SEC-R02).
func (h *Hub) decide(ctx context.Context, info ConnInfo) error {
	if h.cfg.Admit == nil {
		return nil
	}
	// The wait for the decision ends callGrace after the connect wait
	// timeout, not at Close: Close waits for it as for the hub's other
	// application code.
	var within <-chan struct{}
	if d, ok := ctx.Deadline(); ok {
		w, cancel := context.WithDeadline(context.WithoutCancel(ctx), d.Add(callGrace))
		defer cancel()
		within = w.Done()
	}
	var aerr, err error
	peer := copyInfo(info)
	res := h.gr.CallWithin(within, func() { aerr = h.cfg.Admit(ctx, peer) })
	switch {
	case res.Abandoned && !h.gr.Abandoning():
		// Still running: counted (Abandoned); its answer changes nothing.
		err = fmt.Errorf("%w: the decision did not return within the connect wait: %w", ErrRefused, context.DeadlineExceeded)
	case !res.Returned:
		err = fmt.Errorf("%w: the decision did not return: %s", ErrRefused, res)
	case aerr != nil:
		err = fmt.Errorf("%w: %w", ErrRefused, aerr)
	case ctx.Err() != nil:
		err = fmt.Errorf("%w: late decision: %w", ErrRefused, ctx.Err())
	}
	h.obs.observe(Fact{Kind: FactDecided, Conn: info, Err: err})
	return err
}

// admit applies the duplicate rules of AB.6.2.1 and AB.6.2.3 to the
// Connect-Request m of p and answers it.
func (h *Hub) admit(p *peer, m bvlcsc.Message) bool {
	v, u := p.info.PeerVMAC, p.info.PeerUUID
	h.mu.Lock()
	old := h.byUUID[u]
	// The hub function itself uses no VMAC (AB.5.3); the node of its
	// device is a connection peer like any other (AB.6.2.1). A VMAC of
	// another device's connection is a collision, also for a device that
	// reconnects: it chooses another VMAC, and the stale connection is
	// replaced when it connects with it.
	prev := h.byVMAC[v]
	if !v.Valid() || (prev != nil && prev != old) {
		h.mu.Unlock()
		code := ErrorCodeNodeDuplicateVMAC
		if !v.Valid() {
			code = ErrorCodeParameterOutOfRange
		}
		b, e, _ := nakFor(m, ErrorClassCommunication, code, 0, "")
		h.obs.observe(Fact{Kind: FactNAKSent, Conn: p.info, Err: e})
		if !p.sendAndClose(b, e) {
			p.end(e)
		}
		<-p.ended
		h.obs.observe(Fact{Kind: FactRefused, Conn: p.info, Err: e})
		return false
	}
	if h.certificateFullLocked(p, old) {
		h.mu.Unlock()
		p.end(ErrTooManyPerCertificate)
		h.obs.observe(Fact{Kind: FactLimit, Conn: p.info, Err: ErrTooManyPerCertificate})
		return false
	}
	if old != nil {
		// The device connected again: its earlier connection is stale
		// (AB.6.2.3, known Device UUID).
		delete(h.byVMAC, old.info.PeerVMAC)
	}
	h.byVMAC[v], h.byUUID[u] = p, p
	h.mu.Unlock()
	if old != nil {
		h.replace(old)
	}
	// Every Connect-Accept carries the hub's Hello option (AB.2.3.1.2),
	// unless in the legacy compatibility mode.
	var opts []bvlcsc.HeaderOption
	if !h.cfg.LegacyHello {
		opts = helloOptions()
	}
	b, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID, DestOptions: opts,
		Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(h.cfg.VMAC), DeviceUUID: h.cfg.DeviceUUID,
			MaxBVLCLength: uint16(h.cfg.MaxBVLCLength), MaxNPDULength: uint16(h.cfg.MaxNPDULength)}.Append(nil)})
	p.send(b) // the first message of an empty queue
	h.obs.observe(Fact{Kind: FactAdmitted, Conn: p.info})
	return true
}

// replace disconnects a connection a new one of the same device replaced.
func (h *Hub) replace(old *peer) {
	if !h.gr.GoFrom(func() { h.disconnectFor(old, ErrReplaced) }) {
		// Close was called on this goroutine: no Disconnect-Request.
		old.end(ErrReplaced)
	}
}

// disconnect is a local disconnection (AB.6.2.3, DISCONNECTING).
func (h *Hub) disconnect(p *peer) { h.disconnectFor(p, nil) }

func (h *Hub) disconnectFor(p *peer, reason error) {
	if h.gr.Abandoning() {
		// Close no longer waits: the connection ends at once.
		p.fail(reason)
		return
	}
	// Close and a replacement can come together: the first one's reason
	// stays and its Disconnect-Request is the only one; the other waits too.
	if p.starting.CompareAndSwap(false, true) {
		p.localReason = reason
		p.disconnecting.Store(true)
		b, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectRequest, MessageID: h.nextMsgID()})
		if !p.send(b) {
			p.end(reason)
			return
		}
	}
	t := time.NewTimer(h.cfg.DisconnectWait)
	defer t.Stop()
	select {
	case <-p.ctx.Done():
	case <-t.C:
	}
	p.end(reason)
}

// idle ends a connection on which nothing was received for the idle
// timeout.
func (h *Hub) idle(p *peer) {
	t := time.NewTimer(h.cfg.IdleTimeout)
	defer t.Stop()
	abandoned := h.gr.Done()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-abandoned:
			return
		case <-t.C:
		}
		if d := p.idle(); d < h.cfg.IdleTimeout {
			t.Reset(h.cfg.IdleTimeout - d)
			continue
		}
		p.fail(ErrHeartbeat)
		return
	}
}

func (h *Hub) read(p *peer) {
	for {
		if h.gr.Abandoning() {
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
		h.handle(p, b)
	}
}

// handle processes one message from a CONNECTED hub connection (AB.3,
// AB.5.3, AB.6.2.3, AB.6.3).
func (h *Hub) handle(p *peer, b []byte) {
	m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
	if err != nil {
		h.malformed(p, m, err)
		return
	}
	if m.HasDest {
		// The origin is the connection peer, whatever the message says
		// (AB.3.1.2).
		m.Origin, m.HasOrigin = bvlcsc.VMAC(p.info.PeerVMAC), true
		h.forward(p, m, len(b))
		return
	}
	// A message for the hub function itself. It understands no
	// destination option.
	for _, o := range m.DestOptions {
		if o.MustUnderstand {
			h.nak(p, m, ErrorCodeHeaderNotUnderstood, o.Marker())
			return
		}
	}
	switch m.Function {
	case bvlcsc.FunctionHeartbeatRequest:
		b, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatACK, MessageID: m.MessageID})
		h.send(p, b)
	case bvlcsc.FunctionDisconnectRequest:
		b, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: m.MessageID})
		if !p.sendAndClose(b, ErrDisconnected) {
			p.end(ErrDisconnected)
		}
	case bvlcsc.FunctionDisconnectACK:
		if p.disconnecting.Load() {
			p.end(p.localReason)
		}
	case bvlcsc.FunctionResult:
		r, _ := bvlcsc.ParseResult(m.Payload)
		if r.Code == bvlcsc.ResultNAK {
			h.obs.observe(Fact{Kind: FactNAKReceived, Conn: p.info, Err: &NAKError{For: uint8(r.ResultFor),
				Class: r.ErrorClass, Code: r.ErrorCode, Marker: r.ErrorHeaderMarker, Details: r.ErrorDetails}})
		}
		if r.ResultFor == bvlcsc.FunctionDisconnectRequest && p.disconnecting.Load() {
			p.end(p.localReason)
		}
	case bvlcsc.FunctionAddressResolution:
		// The hub function has no VMAC of its own to resolve (AB.5.3).
		h.nak(p, m, ErrorCodeOptionalFunctionalityNotSupported, 0)
	case bvlcsc.FunctionProprietaryMessage:
		h.nak(p, m, ErrorCodeBVLCProprietaryFunctionUnknown, 0)
	default:
		// Encapsulated-NPDU, Advertisement-Solicitation, Advertisement,
		// Address-Resolution-ACK, Heartbeat-ACK, Connect-Request,
		// Connect-Accept for the hub function: it is not a node and has
		// no BVLL entity; discarded.
	}
}

// forward sends m, which has a destination VMAC, on (AB.5.3.2, AB.5.3.3).
// A receiver whose declared Max-BVLC-Length the message exceeds as
// forwarded (peer.takes) does not get it: a transport that enforces that
// length would end the receiver's connection for it. That is reported once
// for the message, whatever the number of receivers, as a FactLimit of the
// connection it came from.
//
// What a connection sends after a new one of the same device replaced it
// is not forwarded: it stays open until its disconnection ends (replace),
// but its VMAC is no longer its own (holds).
func (h *Hub) forward(from *peer, m bvlcsc.Message, n int) {
	// The message as forwarded is at most six octets longer than the n
	// received: the originating VMAC added.
	buf := make([]byte, 0, n+6)
	if m.Dest == bvlcsc.BroadcastVMAC {
		b, _ := bvlcsc.Append(buf, m) // parsed by the codec: it encodes again
		h.mu.Lock()
		if !h.holds(from) {
			h.mu.Unlock()
			return
		}
		to := make([]*peer, 0, len(h.byVMAC))
		for _, p := range h.byVMAC {
			if p != from {
				to = append(to, p)
			}
		}
		h.mu.Unlock()
		var first *peer
		skipped := 0
		for _, p := range to {
			if !p.takes(len(b)) {
				if first == nil {
					first = p
				}
				skipped++
				continue
			}
			h.send(p, b) // the slice is only read
		}
		if skipped > 0 {
			h.tooLong(from, m, len(b), first, skipped)
		}
		return
	}
	h.mu.Lock()
	to := h.byVMAC[VMAC(m.Dest)]
	if !h.holds(from) {
		to = nil
	}
	h.mu.Unlock()
	if to == nil || to == from {
		return // no such connection (AB.5.3.2), or from is replaced: discarded
	}
	m.HasDest = false
	b, _ := bvlcsc.Append(buf, m)
	if !to.takes(len(b)) {
		h.tooLong(from, m, len(b), to, 1)
		return
	}
	h.send(to, b)
}

// holds reports whether p is the connection of its VMAC, the one its
// messages are forwarded with; the caller holds h.mu.
func (h *Hub) holds(p *peer) bool { return h.byVMAC[p.info.PeerVMAC] == p }

// tooLong reports that m of from, n octets as forwarded, was not sent to
// skipped nodes, of which first is one.
func (h *Hub) tooLong(from *peer, m bvlcsc.Message, n int, first *peer, skipped int) {
	if h.cfg.Observer == nil {
		return
	}
	h.obs.observe(Fact{Kind: FactLimit, Conn: from.info, Err: fmt.Errorf(
		"%w: %s of %d octets not forwarded to %d node(s), among them %s (Max-BVLC-Length %d)",
		ErrTooLong, m.Function, n, skipped, first.info.PeerVMAC, first.peerMaxBVLC)})
}

func (h *Hub) send(p *peer, b []byte) {
	if !p.send(b) && p.ctx.Err() == nil {
		h.obs.observe(Fact{Kind: FactLimit, Conn: p.info, Err: ErrQueueFull})
	}
}

func (h *Hub) malformed(p *peer, m bvlcsc.Message, err error) {
	h.obs.observe(Fact{Kind: FactMalformed, Conn: p.info, Err: err})
	if class, code, ok := nakOf(err); ok {
		h.nakClass(p, m, class, code, 0)
	}
}

func (h *Hub) nak(p *peer, m bvlcsc.Message, code uint16, marker byte) {
	h.nakClass(p, m, ErrorClassCommunication, code, marker)
}

func (h *Hub) nakClass(p *peer, m bvlcsc.Message, class, code uint16, marker byte) {
	b, e, ok := nakFor(m, class, code, marker, "")
	if !ok {
		return
	}
	h.obs.observe(Fact{Kind: FactNAKSent, Conn: p.info, Err: e})
	h.send(p, b)
}
