// SPDX-License-Identifier: MIT

// Package scws is the secure WebSocket transport of BACnet/SC (ANSI/ASHRAE
// 135-2024 AB.7) for package github.com/otfabric/go-bacnet/sc, over
// github.com/coder/websocket. It is a module of its own so that the
// go-bacnet module keeps no dependency outside the standard library
// (docs/adr/0001).
//
// A connection carries binary messages only: a text message received ends
// it with status 1003 (AB.7.3). There is no compression. A message longer
// than the limit of the request ends it with status 1009. The TLS
// configuration is the one sc.TLSConfigWith built: TLS 1.3, mutual
// authentication, ALPN "http/1.1"; the node verifies the TLS state again
// whatever this transport did.
package scws

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/otfabric/go-bacnet/sc"
)

// DefaultCloseTimeout bounds a closing handshake when Dialer.CloseTimeout
// is zero.
const DefaultCloseTimeout = 5 * time.Second

// ErrTextMessage is a text message received; BACnet/SC uses binary
// messages only (AB.7.3).
var ErrTextMessage = errors.New("scws: text message received")

// Dialer opens BACnet/SC connections; it implements sc.Dialer. The zero
// value is ready to use.
type Dialer struct {
	// NetDialer opens the TCP connections; a zero net.Dialer when nil.
	NetDialer *net.Dialer
	// CloseTimeout bounds the closing handshake of a connection, after
	// which the TCP connection is closed. Default DefaultCloseTimeout.
	CloseTimeout time.Duration
}

var _ sc.Dialer = Dialer{}

// Dial opens the secure WebSocket connection r describes (AB.7.5.1): TLS
// with r.TLS, then the WebSocket handshake offering r.Subprotocol only. A
// connection on which the server did not select it is closed and refused
// (sc.ErrSubprotocol). Dial does not outlast ctx.
func (d Dialer) Dial(ctx context.Context, r sc.DialRequest) (sc.Conn, error) {
	u, err := url.Parse(r.URI)
	if err != nil {
		return nil, fmt.Errorf("scws: URI: %w", err)
	}
	if u.Scheme != "wss" || u.Host == "" {
		return nil, fmt.Errorf("scws: URI %q is not a wss URI", r.URI)
	}
	if r.TLS == nil {
		return nil, errors.New("scws: DialRequest.TLS is nil")
	}
	cfg := r.TLS.Clone()
	if cfg.ServerName == "" {
		// For server name indication only: AB.7.4 asks for no host name
		// check, and sc.TLSConfigWith makes none.
		cfg.ServerName = u.Hostname()
	}
	nd := d.NetDialer
	if nd == nil {
		nd = &net.Dialer{}
	}
	h := &held{}
	// A transport of its own, without proxy and HTTP/2, so that the
	// connection is the one dialed here.
	tr := &http.Transport{
		DialTLSContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			raw, err := nd.DialContext(dctx, network, addr)
			if err != nil {
				return nil, err
			}
			// Until Dial returns, the end of ctx closes the connection,
			// wherever the handshakes are.
			h.set(raw, context.AfterFunc(ctx, func() { _ = raw.Close() }))
			tc := tls.Client(raw, cfg)
			if err := tc.HandshakeContext(dctx); err != nil {
				_ = raw.Close()
				return nil, err
			}
			h.setTLS(tc)
			return tc, nil
		},
	}
	c, _, err := websocket.Dial(ctx, r.URI, &websocket.DialOptions{
		HTTPClient:      &http.Client{Transport: tr, CheckRedirect: noRedirect},
		Subprotocols:    []string{r.Subprotocol},
		CompressionMode: websocket.CompressionDisabled,
	})
	if err = dialErr(ctx, c, err, h.release()); err != nil {
		h.close()
		return nil, fmt.Errorf("scws: dial %s: %w", r.URI, err)
	}
	raw, tc := h.get()
	ws := &conn{c: c, raw: raw, tls: tc, closeTimeout: d.CloseTimeout}
	if ws.closeTimeout <= 0 {
		ws.closeTimeout = DefaultCloseTimeout
	}
	if c.Subprotocol() != r.Subprotocol {
		// The closing handshake ends with ctx too, not only at its timeout.
		stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
		ws.close(websocket.StatusProtocolError, "subprotocol not negotiated")
		stop()
		return nil, fmt.Errorf("scws: dial %s: %w", r.URI, sc.ErrSubprotocol)
	}
	if r.MaxMessage > 0 {
		c.SetReadLimit(int64(r.MaxMessage))
	}
	return ws, nil
}

// dialErr returns the error of a Dial whose WebSocket handshake returned c
// and err. When ctx ended as the handshake completed (released is false:
// the connection was closed under it), it closes c and returns ctx's
// error; a failed handshake whose ctx ended carries ctx's error too, which
// the closed connection may have hidden.
func dialErr(ctx context.Context, c interface{ CloseNow() error }, err error, released bool) error {
	if err == nil && !released {
		_ = c.CloseNow()
		return ctx.Err()
	}
	if cerr := ctx.Err(); err != nil && cerr != nil && !errors.Is(err, cerr) {
		return fmt.Errorf("%w: %w", err, cerr)
	}
	return err
}

// noRedirect refuses redirects: the connection is to the URI configured.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// held is the TCP connection of one Dial.
type held struct {
	mu   sync.Mutex
	raw  net.Conn
	stop func() bool
	tls  *tls.Conn
}

func (h *held) set(raw net.Conn, stop func() bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.raw, h.stop = raw, stop
}

func (h *held) setTLS(tc *tls.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tls = tc
}

func (h *held) get() (net.Conn, *tls.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.raw, h.tls
}

// release stops closing the connection at the end of Dial's context and
// reports whether it was not closed so.
func (h *held) release() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stop == nil {
		return true
	}
	return h.stop()
}

func (h *held) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.raw != nil {
		_ = h.raw.Close()
	}
}

// conn is one BACnet/SC WebSocket connection.
type conn struct {
	c            *websocket.Conn
	raw          net.Conn
	tls          *tls.Conn
	closeTimeout time.Duration
}

// close runs a closing handshake, closing the TCP connection when it has
// not ended within the bound.
func (w *conn) close(code websocket.StatusCode, reason string) {
	t := time.AfterFunc(w.closeTimeout, func() { _ = w.raw.Close() })
	defer t.Stop()
	_ = w.c.Close(code, reason)
}

func (w *conn) ReadMessage(ctx context.Context) ([]byte, error) {
	typ, p, err := w.c.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("scws: %w", err)
	}
	if typ != websocket.MessageBinary {
		w.close(websocket.StatusUnsupportedData, "BACnet/SC uses binary messages")
		return nil, ErrTextMessage
	}
	return p, nil
}

func (w *conn) WriteMessage(ctx context.Context, p []byte) error {
	if err := w.c.Write(ctx, websocket.MessageBinary, p); err != nil {
		return fmt.Errorf("scws: %w", err)
	}
	return nil
}

// Close runs the closing handshake with status 1000 (AB.7.5.5), bounded
// by the close timeout. Closing a closed connection is not an error.
func (w *conn) Close() error {
	w.close(websocket.StatusNormalClosure, "")
	return nil
}

// Abort closes the TCP connection first: coder/websocket's CloseNow of a
// connection that is already closing waits for that close.
func (w *conn) Abort() {
	_ = w.raw.Close()
	_ = w.c.CloseNow()
}

func (w *conn) Subprotocol() string { return w.c.Subprotocol() }

func (w *conn) ConnectionState() tls.ConnectionState { return w.tls.ConnectionState() }

func (w *conn) RemoteAddr() string { return w.raw.RemoteAddr().String() }
