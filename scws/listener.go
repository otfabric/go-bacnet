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
	// CloseTimeout bounds the closing handshake of a connection. Default
	// DefaultCloseTimeout.
	CloseTimeout time.Duration
}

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
	ln, err := net.Listen("tcp", l.Address)
	if err != nil {
		return nil, err
	}
	a := &acceptor{
		ln:     ln,
		conns:  make(chan *conn, q),
		closed: make(chan struct{}),
		req:    r,
		ct:     ct,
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
	}
	go func() { _ = a.srv.Serve(tls.NewListener(ln, cfg)) }()
	return a, nil
}

type acceptor struct {
	ln     net.Listener
	srv    *http.Server
	conns  chan *conn
	closed chan struct{}
	mu     sync.Mutex
	done   bool
	req    sc.ListenRequest
	ct     time.Duration
}

func (a *acceptor) upgrade(w http.ResponseWriter, r *http.Request) {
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
	hw := &hijackWriter{closingWriter: cw, h: h}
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

// Close stops accepting and closes the connections that wait for Accept;
// those already returned stay open.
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
	for {
		select {
		case c := <-a.conns:
			c.Abort()
		default:
			return err
		}
	}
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
