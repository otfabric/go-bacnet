// SPDX-License-Identifier: MIT

package scws

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/otfabric/go-bacnet/sc"
)

// Defaults of a Listener.
const (
	// DefaultHandshakeTimeout bounds the TLS handshake and the WebSocket
	// upgrade request of an accepted connection.
	DefaultHandshakeTimeout = 10 * time.Second
	// DefaultAcceptQueue bounds the connections waiting for Accept.
	DefaultAcceptQueue = 16
	// DefaultMaxHandshakes bounds the connections in their opening.
	DefaultMaxHandshakes = 64
)

// ErrListenerClosed is Accept on a closed acceptor.
var ErrListenerClosed = errors.New("scws: listener closed")

// Listener accepts BACnet/SC connections on a TCP address; it implements
// sc.Listener for sc.NewHub.
type Listener struct {
	// Address is the TCP address to listen on, "host:port"; ":0" chooses
	// a port (Acceptor.Addr returns it).
	Address string
	// HandshakeTimeout bounds the TLS handshake and the upgrade request.
	// Default DefaultHandshakeTimeout.
	HandshakeTimeout time.Duration
	// AcceptQueue bounds the connections whose handshake completed and
	// that wait for Accept; one more is closed with status 1013. Default
	// DefaultAcceptQueue.
	AcceptQueue int
	// CloseTimeout bounds the closing handshake of a connection, and the
	// wait of Close for the connections in their opening. Default
	// DefaultCloseTimeout.
	CloseTimeout time.Duration
	// MaxHandshakes bounds the connections in their opening: from the TCP
	// accept until the goroutine that runs their TLS handshake (the TLS
	// configuration's callbacks included) and their upgrade request has
	// ended, which may be after the connection was closed. One more is
	// closed at once, before its TLS handshake, and counted
	// (Stats.Refused). Default DefaultMaxHandshakes.
	MaxHandshakes int
	// Stats, when set, counts what the acceptors Listen returns do; they
	// share it.
	Stats *Stats
}

// Stats are the counters of a Listener. The zero value is ready to use;
// its methods may be called at any time.
type Stats struct {
	opening        atomic.Int64
	refused        atomic.Uint64
	abandoned      atomic.Int64
	abandonedTotal atomic.Uint64
}

// Opening returns the connections in their opening now.
func (s *Stats) Opening() int { return int(s.opening.Load()) }

// Refused returns the connections closed at once because MaxHandshakes
// were in their opening.
func (s *Stats) Refused() uint64 { return s.refused.Load() }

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
		ct:      ct,
		maxOpen: maxOpen,
		stats:   stats,
		opening: map[*openingConn]struct{}{},
	}
	// No ALPN on the accepting side: a client's protocol list is not
	// negotiated, so that a client offering one this side does not know is
	// accepted rather than refused in the handshake (libwebsockets clients
	// offer the single entry "h2;http/1.1"). Without ALPN there is no
	// HTTP/2 either; ServeTLS would add http/1.1 to the list, Serve over a
	// TLS listener does not.
	cfg := r.TLS.Clone()
	cfg.NextProtos = nil
	a.srv = &http.Server{
		Handler:           http.HandlerFunc(a.upgrade),
		ReadHeaderTimeout: hs,
		ErrorLog:          log.New(io.Discard, "", 0),
		ConnState:         a.connState,
	}
	go func() {
		defer close(a.served)
		_ = a.srv.Serve(tls.NewListener(openingListener{ln, a}, cfg))
	}()
	return a, nil
}

type acceptor struct {
	ln      net.Listener
	srv     *http.Server
	conns   chan *conn
	closed  chan struct{}
	served  chan struct{} // closed when the goroutine of srv.Serve ended
	req     sc.ListenRequest
	ct      time.Duration
	maxOpen int
	stats   *Stats

	mu   sync.Mutex
	done bool
	// opening holds the connections in their opening; abandoned is how
	// many of them Close stopped waiting for. idle, when set, is closed
	// once opening is empty.
	opening   map[*openingConn]struct{}
	abandoned int
	idle      chan struct{}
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
	a    *acceptor
	once sync.Once
}

func (c *openingConn) ended() { c.once.Do(func() { c.a.end(c) }) }

// open counts c as in its opening; nil when the bound is reached or the
// acceptor is closed.
func (a *acceptor) open(c net.Conn) *openingConn {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return nil
	}
	if len(a.opening) >= a.maxOpen {
		a.stats.refused.Add(1)
		return nil
	}
	oc := &openingConn{Conn: c, a: a}
	a.opening[oc] = struct{}{}
	a.stats.opening.Add(1)
	return oc
}

func (a *acceptor) end(c *openingConn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.opening, c)
	a.stats.opening.Add(-1)
	if a.abandoned > 0 {
		a.abandoned--
		a.stats.abandoned.Add(-1)
	}
	if len(a.opening) == 0 && a.idle != nil {
		close(a.idle)
		a.idle = nil
	}
}

// ended ends the opening of the connection c of srv, a TLS connection
// over an openingConn.
func ended(c net.Conn) {
	if tc, ok := c.(*tls.Conn); ok {
		if oc, ok := tc.NetConn().(*openingConn); ok {
			oc.ended()
		}
	}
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
	if a.req.MaxMessage > 0 {
		c.SetReadLimit(int64(a.req.MaxMessage))
	}
	a.queue(ws)
}

// queue hands ws to Accept: aborted when the acceptor is closed, closed
// with status 1013 when the queue is full.
func (a *acceptor) queue(ws *conn) {
	a.mu.Lock()
	if a.done {
		a.mu.Unlock()
		ws.Abort()
		return
	}
	select {
	case a.conns <- ws:
		a.mu.Unlock()
	default:
		a.mu.Unlock()
		ws.close(websocket.StatusTryAgainLater, "too many connections waiting")
	}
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

func (a *acceptor) Accept(ctx context.Context) (sc.Conn, error) {
	select {
	case c := <-a.conns:
		return c, nil
	case <-a.closed:
		return nil, ErrListenerClosed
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
