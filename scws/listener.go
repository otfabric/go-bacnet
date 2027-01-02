// SPDX-License-Identifier: MIT

package scws

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/otfabric/go-bacnet/sc"
)

// Defaults of a Listener.
const (
	// DefaultHandshakeTimeout bounds the opening of an accepted
	// connection: its TLS handshake and its WebSocket upgrade request.
	DefaultHandshakeTimeout = 10 * time.Second
	// DefaultAcceptQueue bounds the connections waiting for Accept.
	DefaultAcceptQueue = 16
	// DefaultMaxHandshakes bounds the connections in their opening.
	DefaultMaxHandshakes = 64
	// DefaultMaxHeaderBytes bounds the header of an upgrade request.
	DefaultMaxHeaderBytes = 16 << 10
)

// ErrListenerClosed is Accept on a closed acceptor.
var ErrListenerClosed = errors.New("scws: listener closed")

// Listener accepts BACnet/SC connections on a TCP address; it implements
// sc.Listener for sc.NewHub.
type Listener struct {
	// Address is the TCP address to listen on, "host:port"; ":0" chooses
	// a port (Acceptor.Addr returns it).
	Address string
	// HandshakeTimeout bounds the opening of a connection, from the TCP
	// accept: its TLS handshake, the TLS configuration's callbacks
	// included, and its upgrade request together. A connection still in
	// its opening then is closed, whatever its goroutine is doing, and
	// gives its place among MaxHandshakes back unless MaxHandshakes
	// goroutines are overdue already (see MaxHandshakes). Default
	// DefaultHandshakeTimeout.
	HandshakeTimeout time.Duration
	// AcceptQueue bounds the connections whose handshake completed and
	// that wait for Accept; one more is closed with status 1013, and is in
	// its opening (MaxHandshakes) until that is done. Default
	// DefaultAcceptQueue.
	AcceptQueue int
	// CloseTimeout bounds the closing handshake of a connection, and the
	// wait of Close for the connections in their opening. Default
	// DefaultCloseTimeout.
	CloseTimeout time.Duration
	// MaxHandshakes bounds the connections in their opening: from the TCP
	// accept until their TLS handshake and upgrade request end, or
	// HandshakeTimeout has passed. One more is closed at once, before its
	// TLS handshake, and counted (Stats.Refused). A connection closed at
	// HandshakeTimeout whose goroutine is in a callback of the TLS
	// configuration, such as GetCertificate, holds no place: its
	// goroutine is overdue (Stats.Overdue) until the callback returns. At
	// most MaxHandshakes goroutines are overdue; past that, a connection
	// closed at HandshakeTimeout keeps its place until its goroutine
	// ends. So the goroutines of the connections in their opening are at
	// most twice MaxHandshakes, whatever the number of sources and
	// however long a callback blocks. Default DefaultMaxHandshakes.
	MaxHandshakes int
	// MaxHandshakesPerSource bounds the connections of one source in
	// their opening, their overdue goroutines included. A source is an
	// IPv4 address, or the /64 prefix of an IPv6 address, since one IPv6
	// host commonly has a whole /64; an IPv4 address mapped into IPv6 is
	// the IPv4 address. One more connection of the source is closed at
	// once, before its TLS handshake, and counted (Stats.RefusedSource).
	// Default an eighth of MaxHandshakes, at least 1 (8 of the default
	// 64); at most MaxHandshakes. Since v0.6.0.
	MaxHandshakesPerSource int
	// MaxHeaderBytes bounds the request line and header fields of an
	// upgrade request; a longer one is answered with status 431 and ends
	// the connection. net/http, which applies it, reads up to 4096 octets
	// more. Default DefaultMaxHeaderBytes. Since v0.8.0; before, net/http's
	// default of 1 MiB applied.
	MaxHeaderBytes int
	// Stats, when set, counts what the acceptors Listen returns do; they
	// share it.
	Stats *Stats
}

// Stats are the counters of a Listener. The zero value is ready to use;
// its methods may be called at any time.
type Stats struct {
	opening        atomic.Int64
	refused        atomic.Uint64
	refusedSource  atomic.Uint64
	timedOut       atomic.Uint64
	overdue        atomic.Int64
	abandoned      atomic.Int64
	abandonedTotal atomic.Uint64
}

// Opening returns the connections in their opening now: those that hold
// one of MaxHandshakes, including those closed at HandshakeTimeout while
// MaxHandshakes goroutines were overdue. Since v0.6.0 an overdue goroutine
// is not counted here (Overdue).
func (s *Stats) Opening() int { return int(s.opening.Load()) }

// Refused returns the connections closed at once because MaxHandshakes
// were in their opening.
func (s *Stats) Refused() uint64 { return s.refused.Load() }

// RefusedSource returns the connections closed at once because
// MaxHandshakesPerSource of their source were in their opening or
// overdue. Since v0.6.0.
func (s *Stats) RefusedSource() uint64 { return s.refusedSource.Load() }

// TimedOut returns the connections closed because they were still in
// their opening HandshakeTimeout after their TCP accept. Since v0.6.0.
func (s *Stats) TimedOut() uint64 { return s.timedOut.Load() }

// Overdue returns the goroutines of connections closed at
// HandshakeTimeout that have not ended yet and hold no place: each is in a
// callback of the TLS configuration, or about to end. At most
// MaxHandshakes. Since v0.6.0.
func (s *Stats) Overdue() int { return int(s.overdue.Load()) }

// Abandoned returns the openings Close stopped waiting for that have not
// ended yet: their goroutine was still in the TLS configuration's
// callbacks after CloseTimeout. Each ends when its callback returns.
func (s *Stats) Abandoned() int { return int(s.abandoned.Load()) }

// AbandonedTotal returns the openings Close stopped waiting for, ended or
// not.
func (s *Stats) AbandonedTotal() uint64 { return s.abandonedTotal.Load() }

var _ sc.Listener = Listener{}

// Listen starts accepting on l.Address: TLS with r.TLS (without ALPN, so
// that any protocol list a client offers is accepted), then a WebSocket
// upgrade that offers r.Subprotocol, on any path. An upgrade that does not
// offer it is refused with HTTP 400 (AB.7.1); anything but an upgrade
// gets an error status. Each answer but a 101 closes the TCP connection.
func (l Listener) Listen(r sc.ListenRequest) (sc.Acceptor, error) {
	if r.TLS == nil {
		return nil, errors.New("scws: ListenRequest.TLS is nil")
	}
	hs := l.HandshakeTimeout
	if hs <= 0 {
		hs = DefaultHandshakeTimeout
	}
	q := l.AcceptQueue
	if q <= 0 {
		q = DefaultAcceptQueue
	}
	ct := l.CloseTimeout
	if ct <= 0 {
		ct = DefaultCloseTimeout
	}
	maxOpen := l.MaxHandshakes
	if maxOpen <= 0 {
		maxOpen = DefaultMaxHandshakes
	}
	share := l.MaxHandshakesPerSource
	if share <= 0 {
		share = max(1, maxOpen/8)
	}
	share = min(share, maxOpen)
	header := l.MaxHeaderBytes
	if header <= 0 {
		header = DefaultMaxHeaderBytes
	}
	stats := l.Stats
	if stats == nil {
		stats = new(Stats)
	}
	ln, err := net.Listen("tcp", l.Address)
	if err != nil {
		return nil, err
	}
	a := &acceptor{
		ln:      ln,
		conns:   make(chan *conn, q),
		closed:  make(chan struct{}),
		served:  make(chan struct{}),
		req:     r,
		hs:      hs,
		ct:      ct,
		maxOpen: maxOpen,
		share:   share,
		stats:   stats,
		opening: map[*openingConn]struct{}{},
		sources: map[netip.Prefix]int{},
	}
	// No ALPN on the accepting side: a client's protocol list is not
	// negotiated, so that a client offering one this side does not know is
	// accepted rather than refused in the handshake (libwebsockets clients
	// offer the single entry "h2;http/1.1"). Without ALPN there is no
	// HTTP/2 either; ServeTLS would add http/1.1 to the list, Serve over a
	// TLS listener does not.
	cfg := withoutALPN(r.TLS)
	a.srv = &http.Server{
		Handler: http.HandlerFunc(a.upgrade),
		// Without this net/http answers "OPTIONS *" itself, and keeps the
		// connection open.
		DisableGeneralOptionsHandler: true,
		// net/http takes ReadHeaderTimeout as the read and write deadline
		// of the TLS handshake, then of reading the upgrade request. A
		// deadline does not end a callback of the TLS configuration: the
		// timer of each opening (open) bounds the opening as a whole.
		ReadHeaderTimeout: hs,
		MaxHeaderBytes:    header,
		ErrorLog:          log.New(io.Discard, "", 0),
		ConnState:         a.connState,
	}
	go func() {
		defer close(a.served)
		a.serveErr = a.srv.Serve(tls.NewListener(openingListener{ln, a}, cfg))
	}()
	return a, nil
}

// withoutALPN returns a copy of cfg that negotiates no protocol, nor does a
// configuration its GetConfigForClient returns for a connection
// (sc.TLSConfigWith sets "http/1.1" in both).
func withoutALPN(cfg *tls.Config) *tls.Config {
	cfg = cfg.Clone()
	cfg.NextProtos = nil
	if forClient := cfg.GetConfigForClient; forClient != nil {
		cfg.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			chosen, err := forClient(hello)
			if err != nil || chosen == nil {
				return chosen, err
			}
			chosen = chosen.Clone()
			chosen.NextProtos = nil
			return chosen, nil
		}
	}
	return cfg
}

type acceptor struct {
	ln     net.Listener
	srv    *http.Server
	conns  chan *conn
	closed chan struct{}
	served chan struct{} // closed when the goroutine of srv.Serve ended
	// serveErr is why srv.Serve ended: read once served is closed.
	serveErr error
	req      sc.ListenRequest
	hs       time.Duration
	ct       time.Duration
	maxOpen  int
	share    int
	stats    *Stats

	mu   sync.Mutex
	done bool
	// opening holds the connections whose goroutine has not ended its
	// opening: inTime of them hold a place, overdue ones (at most
	// maxOpen) were closed at the handshake timeout and hold none. sources
	// counts them per source. abandoned is
	// how many of them Close stopped waiting for. idle, when set, is
	// closed once opening is empty.
	opening   map[*openingConn]struct{}
	inTime    int
	overdue   int
	sources   map[netip.Prefix]int
	abandoned int
	idle      chan struct{}
	// reserved counts the places of conns taken by reserve and not filled
	// yet. Only queue sends to conns.
	reserved int
}

// openingListener counts each connection it accepts as in its opening,
// and closes one more than the acceptor's bound at once.
type openingListener struct {
	net.Listener
	a *acceptor
}

func (l openingListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if oc := l.a.open(c); oc != nil {
			return oc, nil
		}
		_ = c.Close()
	}
}

// openingConn is a connection in its opening until ended is called, on
// the goroutine that serves it, when that goroutine is done with it.
type openingConn struct {
	net.Conn
	a      *acceptor
	src    netip.Prefix
	hasSrc bool
	timer  *time.Timer // the handshake timeout; expire

	// expired is set, under a.mu, when the timer closed the connection
	// in its opening; overdue too when it gave its place back then.
	expired bool
	overdue bool

	once   sync.Once
	inTime bool // the result of ended
}

// ended ends the opening of c and reports whether it ended before the
// handshake timeout closed the connection.
func (c *openingConn) ended() bool {
	c.once.Do(func() { c.inTime = c.a.end(c) })
	return c.inTime
}

// sourceOf is the source whose share the connections from addr take: its
// IPv4 address, or the /64 prefix of its IPv6 address. An address that is
// no IP address and port has no source: its connections take only places
// of MaxHandshakes.
func sourceOf(addr net.Addr) (netip.Prefix, bool) {
	var ap netip.AddrPort
	switch addr := addr.(type) {
	case nil:
		return netip.Prefix{}, false
	case *net.TCPAddr:
		ap = addr.AddrPort()
	default:
		var err error
		if ap, err = netip.ParseAddrPort(addr.String()); err != nil {
			return netip.Prefix{}, false
		}
	}
	ip := ap.Addr().Unmap().WithZone("")
	if !ip.IsValid() {
		return netip.Prefix{}, false
	}
	bits := 32
	if ip.Is6() {
		bits = 64
	}
	p, _ := ip.Prefix(bits) // cannot fail: bits is within the address
	return p, true
}

// open counts c as in its opening, and starts its handshake timeout; nil
// when a bound is reached or the acceptor is closed.
func (a *acceptor) open(c net.Conn) *openingConn {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return nil
	}
	src, hasSrc := sourceOf(c.RemoteAddr())
	if a.inTime >= a.maxOpen {
		a.stats.refused.Add(1)
		return nil
	}
	if hasSrc && a.sources[src] >= a.share {
		a.stats.refusedSource.Add(1)
		return nil
	}
	oc := &openingConn{Conn: c, a: a, src: src, hasSrc: hasSrc}
	a.opening[oc] = struct{}{}
	a.inTime++
	if hasSrc {
		a.sources[src]++
	}
	a.stats.opening.Add(1)
	oc.timer = time.AfterFunc(a.hs, func() { a.expire(oc) })
	return oc
}

// expire closes c when it is still in its opening at the handshake
// timeout. Unless maxOpen goroutines are overdue already, it gives its
// place back, and its goroutine, if it has not ended yet, is overdue until
// it ends; otherwise c keeps its place until then. Either way it keeps the
// share of its source.
func (a *acceptor) expire(c *openingConn) {
	a.mu.Lock()
	if _, ok := a.opening[c]; !ok || c.expired || a.done {
		// Ended, already expired, or Close closes it.
		a.mu.Unlock()
		return
	}
	c.expired = true
	a.stats.timedOut.Add(1)
	if a.overdue < a.maxOpen {
		c.overdue = true
		a.inTime--
		a.overdue++
		a.stats.opening.Add(-1)
		a.stats.overdue.Add(1)
	}
	a.mu.Unlock()
	_ = c.Close()
}

// end removes c from the openings and reports whether it ended in time,
// before expire closed it.
func (a *acceptor) end(c *openingConn) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	c.timer.Stop()
	delete(a.opening, c)
	if c.overdue {
		a.overdue--
		a.stats.overdue.Add(-1)
	} else {
		a.inTime--
		a.stats.opening.Add(-1)
	}
	if c.hasSrc {
		if a.sources[c.src]--; a.sources[c.src] == 0 {
			delete(a.sources, c.src)
		}
	}
	if a.abandoned > 0 {
		a.abandoned--
		a.stats.abandoned.Add(-1)
	}
	if len(a.opening) == 0 && a.idle != nil {
		close(a.idle)
		a.idle = nil
	}
	return !c.expired
}

// ended ends the opening of the connection c of srv, a TLS connection
// over an openingConn, and reports whether it ended in time.
func ended(c net.Conn) bool {
	if tc, ok := c.(*tls.Conn); ok {
		if oc, ok := tc.NetConn().(*openingConn); ok {
			return oc.ended()
		}
	}
	return false
}

// connState ends the opening of a connection whose goroutine is about to
// end without an upgrade: srv reports StateClosed last, on that goroutine.
// An upgraded connection ends its opening when upgrade returns.
func (a *acceptor) connState(c net.Conn, s http.ConnState) {
	if s == http.StateClosed {
		ended(c)
	}
}

// waitOpenings waits until no connection is in its opening, for bound at
// most; it counts those still in it then as abandoned.
func (a *acceptor) waitOpenings(bound time.Duration) {
	a.mu.Lock()
	if len(a.opening) == 0 {
		a.mu.Unlock()
		return
	}
	idle := make(chan struct{})
	a.idle = idle
	a.mu.Unlock()
	t := time.NewTimer(bound)
	defer t.Stop()
	select {
	case <-idle:
	case <-t.C:
		a.mu.Lock()
		if n := len(a.opening) - a.abandoned; n > 0 {
			a.abandoned += n
			a.stats.abandoned.Add(int64(n))
			a.stats.abandonedTotal.Add(uint64(n))
		}
		a.mu.Unlock()
	}
}

func (a *acceptor) upgrade(w http.ResponseWriter, r *http.Request) {
	var hw *hijackWriter
	defer func() {
		// Hijacked, the connection is no longer srv's: it reports no
		// StateClosed. The goroutine ends once upgrade returns.
		if hw != nil && hw.conn != nil {
			ended(hw.conn)
		}
	}()
	cw := closingWriter{w}
	if !offers(r.Header, a.req.Subprotocol) {
		http.Error(cw, "the BACnet/SC subprotocol "+a.req.Subprotocol+" is required", http.StatusBadRequest)
		return
	}
	h, ok := w.(http.Hijacker)
	if !ok {
		http.Error(cw, "not hijackable", http.StatusInternalServerError)
		return
	}
	hw = &hijackWriter{closingWriter: cw, h: h}
	c, err := websocket.Accept(hw, r, &websocket.AcceptOptions{
		Subprotocols:    []string{a.req.Subprotocol},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		return // coder/websocket answered with an error status
	}
	tc, _ := hw.conn.(*tls.Conn) // ServeTLS: every connection is TLS
	ws := &conn{c: c, raw: tc.NetConn(), tls: tc, closeTimeout: a.ct}
	if !a.reserve() {
		// Still in its opening: counted, and ended by the handshake timeout
		// and by Close, until the closing handshake is done.
		ws.close(websocket.StatusTryAgainLater, "too many connections waiting")
		return
	}
	if !ended(hw.conn) {
		// The handshake timeout closed the connection meanwhile.
		a.unreserve()
		_ = c.CloseNow()
		return
	}
	if a.req.MaxMessage > 0 {
		c.SetReadLimit(int64(a.req.MaxMessage))
	}
	a.queue(ws)
}

// reserve takes a place in the queue of Accept for a connection that is
// still in its opening; false when the queue is full.
func (a *acceptor) reserve() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.conns)+a.reserved >= cap(a.conns) {
		return false
	}
	a.reserved++
	return true
}

func (a *acceptor) unreserve() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reserved--
}

// queue hands ws to Accept in the place reserve took: aborted when the
// acceptor is closed.
func (a *acceptor) queue(ws *conn) {
	a.mu.Lock()
	a.reserved--
	if a.done {
		a.mu.Unlock()
		ws.Abort()
		return
	}
	a.conns <- ws // does not block: the place is reserved
	a.mu.Unlock()
}

// offers reports whether the upgrade request offers subprotocol.
func offers(h http.Header, subprotocol string) bool {
	for _, v := range h.Values("Sec-WebSocket-Protocol") {
		for p := range strings.SplitSeq(v, ",") {
			if strings.TrimSpace(p) == subprotocol {
				return true
			}
		}
	}
	return false
}

// Accept returns the next connection whose upgrade completed. Once the TCP
// listener failed for good (net/http retries a temporary error), it returns
// the connections still waiting, then that error.
func (a *acceptor) Accept(ctx context.Context) (sc.Conn, error) {
	select {
	case c := <-a.conns:
		return c, nil
	case <-a.closed:
		return nil, ErrListenerClosed
	case <-a.served:
		select {
		case <-a.closed: // Close ended it
			return nil, ErrListenerClosed
		case c := <-a.conns:
			return c, nil
		default:
			return nil, fmt.Errorf("scws: listener: %w", a.serveErr)
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close stops accepting, closes the connections in their opening and
// those that wait for Accept; those already returned stay open. It waits
// for the goroutines of the connections in their opening to end, for
// CloseTimeout at most: one still in the TLS configuration's callbacks
// then is abandoned, counted (Stats.Abandoned), and ends when its callback
// returns, without being served.
func (a *acceptor) Close() error {
	a.mu.Lock()
	if a.done {
		a.mu.Unlock()
		return nil
	}
	a.done = true
	close(a.closed)
	a.mu.Unlock()
	err := a.srv.Close()
	<-a.served
	// No connection is accepted any more. Close those in their opening:
	// a handshake that is not in a callback ends at once.
	a.mu.Lock()
	for c := range a.opening {
		c.timer.Stop()
		_ = c.Close()
	}
	a.mu.Unlock()
drain:
	for {
		select {
		case c := <-a.conns:
			c.Abort()
		default:
			break drain
		}
	}
	a.waitOpenings(a.ct)
	return err
}

func (a *acceptor) Addr() string { return a.ln.Addr().String() }

// closingWriter adds Connection: close to every response but a 101, so
// that a refused upgrade ends the TCP connection.
type closingWriter struct{ http.ResponseWriter }

func (w closingWriter) WriteHeader(status int) {
	if status != http.StatusSwitchingProtocols {
		w.Header().Set("Connection", "close")
	}
	w.ResponseWriter.WriteHeader(status)
}

// hijackWriter keeps the connection coder/websocket hijacks, so that a
// closing handshake can be bounded by closing it.
type hijackWriter struct {
	closingWriter
	h    http.Hijacker
	conn net.Conn
}

func (w *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, brw, err := w.h.Hijack()
	if err == nil {
		// No deadline of the handshake remains on the connection.
		_ = c.SetDeadline(time.Time{})
	}
	w.conn = c
	return c, brw, err
}
