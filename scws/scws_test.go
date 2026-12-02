// SPDX-License-Identifier: MIT

package scws

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/otfabric/go-bacnet/internal/sctest"
	"github.com/otfabric/go-bacnet/sc"
)

type pki struct{ ca, node, hub sctest.Cert }

func newPKI() pki {
	ca := sctest.MustIssue(sctest.Template{Name: "site CA", CA: true}, nil)
	return pki{ca: ca, node: sctest.MustIssue(sctest.Template{Name: "node"}, &ca), hub: sctest.MustIssue(sctest.Template{Name: "hub"}, &ca)}
}

// verify trusts the issuer certificates of cas (AB.7.4).
func verify(cas ...sctest.Cert) sc.VerifyOptions {
	opts := sc.VerifyOptions{}
	for _, c := range cas {
		opts.Issuers = append(opts.Issuers, c.Cert)
	}
	return opts
}

func (p pki) nodeTLS(t *testing.T) *tls.Config {
	t.Helper()
	c, err := sc.TLSConfigWith(sctest.Config(p.node.TLS(), p.ca), verify(p.ca))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// server is a TLS WebSocket server on loopback whose handler gets each
// accepted connection; closed reports the close status the client sent.
type server struct {
	*httptest.Server
	uri    string
	closed chan websocket.StatusCode
}

func newServer(t *testing.T, p pki, subprotocols []string, handle func(*websocket.Conn)) *server {
	t.Helper()
	cfg, err := sc.TLSConfigWith(sctest.Config(p.hub.TLS(), p.ca), verify(p.ca))
	if err != nil {
		t.Fatal(err)
	}
	s := &server{closed: make(chan websocket.StatusCode, 4)}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: subprotocols})
		if err != nil {
			return
		}
		handle(c)
		_, _, err = c.Read(context.Background())
		s.closed <- websocket.CloseStatus(err)
		_ = c.CloseNow()
	}))
	s.TLS = cfg
	s.StartTLS()
	t.Cleanup(s.Close)
	s.uri = "wss://" + s.Listener.Addr().String() + "/hub"
	return s
}

func dial(t *testing.T, s *server, cfg *tls.Config, max int) (sc.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return Dialer{CloseTimeout: time.Second}.Dial(ctx, sc.DialRequest{URI: s.uri, Subprotocol: sc.SubprotocolHub, TLS: cfg, MaxMessage: max})
}

func TestDialExchange(t *testing.T) {
	p := newPKI()
	s := newServer(t, p, []string{sc.SubprotocolHub}, func(c *websocket.Conn) {
		typ, b, err := c.Read(context.Background())
		if err == nil && typ == websocket.MessageBinary {
			_ = c.Write(context.Background(), websocket.MessageBinary, append(b, 0xFF))
		}
	})
	c, err := dial(t, s, p.nodeTLS(t), 1600)
	if err != nil {
		t.Fatal(err)
	}
	cs := c.ConnectionState()
	if c.Subprotocol() != sc.SubprotocolHub || cs.Version != tls.VersionTLS13 || cs.PeerCertificates[0].Subject.CommonName != "hub" ||
		cs.NegotiatedProtocol != "http/1.1" || c.RemoteAddr() != s.Listener.Addr().String() {
		t.Fatalf("%s %x %v %q %s", c.Subprotocol(), cs.Version, cs.PeerCertificates[0].Subject, cs.NegotiatedProtocol, c.RemoteAddr())
	}
	if _, err := sc.VerifyStateWith(cs, nil, time.Now(), verify(p.ca)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.WriteMessage(ctx, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	b, err := c.ReadMessage(ctx)
	if err != nil || !bytes.Equal(b, []byte{1, 2, 3, 0xFF}) {
		t.Fatalf("% X %v", b, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if st := <-s.closed; st != websocket.StatusNormalClosure {
		t.Fatalf("closed with %v", st)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c.Abort()
	if err := c.WriteMessage(ctx, []byte{1}); err == nil {
		t.Fatal("write after Close")
	}
}

func TestTextAndLongMessages(t *testing.T) {
	p := newPKI()
	for _, tc := range []struct {
		name string
		typ  websocket.MessageType
		size int
		want websocket.StatusCode
	}{
		{"text", websocket.MessageText, 4, websocket.StatusUnsupportedData},
		{"too long", websocket.MessageBinary, 1601, websocket.StatusMessageTooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t, p, []string{sc.SubprotocolHub}, func(c *websocket.Conn) {
				_ = c.Write(context.Background(), tc.typ, make([]byte, tc.size))
			})
			c, err := dial(t, s, p.nodeTLS(t), 1600)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Abort()
			if _, err := c.ReadMessage(context.Background()); err == nil {
				t.Fatal("accepted")
			} else if tc.typ == websocket.MessageText && !errors.Is(err, ErrTextMessage) {
				t.Fatal(err)
			}
			if st := <-s.closed; st != tc.want {
				t.Fatalf("closed with %v", st)
			}
		})
	}
}

func TestDialRefusals(t *testing.T) {
	p := newPKI()
	none := newServer(t, p, nil, func(*websocket.Conn) {})
	if _, err := dial(t, none, p.nodeTLS(t), 0); !errors.Is(err, sc.ErrSubprotocol) {
		t.Fatalf("no subprotocol: %v", err)
	}
	if st := <-none.closed; st != websocket.StatusProtocolError {
		t.Fatalf("closed with %v", st)
	}
	direct := newServer(t, p, []string{sc.SubprotocolDirect}, func(*websocket.Conn) {})
	if _, err := dial(t, direct, p.nodeTLS(t), 0); err == nil {
		t.Fatal("other subprotocol accepted")
	}
	// The hub's certificate is not signed by the node's CA.
	other := sctest.MustIssue(sctest.Template{Name: "other CA", CA: true}, nil)
	rogue, _ := sc.TLSConfigWith(sctest.Config(p.node.TLS(), other), verify(other))
	if _, err := dial(t, direct, rogue, 0); !errors.Is(err, sc.ErrPeerCertificate) {
		t.Fatalf("rogue hub: %v", err)
	}
	// TLS 1.2 at most: the handshake fails.
	old := p.nodeTLS(t)
	old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	if _, err := dial(t, direct, old, 0); err == nil {
		t.Fatal("TLS 1.2 accepted")
	}
	redirect := httptest.NewUnstartedServer(http.RedirectHandler("https://example.invalid/", http.StatusFound))
	redirect.TLS, _ = sc.TLSConfigWith(sctest.Config(p.hub.TLS(), p.ca), verify(p.ca))
	redirect.StartTLS()
	defer redirect.Close()
	if _, err := dial(t, &server{uri: "wss://" + redirect.Listener.Addr().String() + "/"}, p.nodeTLS(t), 0); err == nil {
		t.Fatal("redirect followed")
	}
	for name, r := range map[string]sc.DialRequest{
		"ws":     {URI: "ws://hub.example/", TLS: p.nodeTLS(t)},
		"no TLS": {URI: "wss://hub.example/"},
		"URI":    {URI: "wss://[::1", TLS: p.nodeTLS(t)},
		"closed": {URI: "wss://127.0.0.1:1/", TLS: p.nodeTLS(t)},
	} {
		if _, err := (Dialer{}).Dial(context.Background(), r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A server that accepts TCP and never answers: Dial ends with its context.
func TestDialBoundedByContext(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
		}
	}()
	p := newPKI()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = (Dialer{NetDialer: &net.Dialer{}}).Dial(ctx, sc.DialRequest{URI: "wss://" + l.Addr().String() + "/", Subprotocol: sc.SubprotocolHub, TLS: p.nodeTLS(t)})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

// A peer that never answers the closing handshake: Close ends after the
// close timeout.
func TestCloseBounded(t *testing.T) {
	p := newPKI()
	release := make(chan struct{})
	defer close(release)
	s := newServer(t, p, []string{sc.SubprotocolHub}, func(*websocket.Conn) { <-release })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dialer{CloseTimeout: 200 * time.Millisecond}.Dial(ctx, sc.DialRequest{URI: s.uri, Subprotocol: sc.SubprotocolHub, TLS: p.nodeTLS(t)})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_ = c.Close()
	if d := time.Since(start); d < 150*time.Millisecond || d > 3*time.Second {
		t.Fatalf("Close took %v", d)
	}
	// A read whose context ends closes the connection.
	c2, err := dial(t, s, p.nodeTLS(t), 0)
	if err != nil {
		t.Fatal(err)
	}
	rctx, rcancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer rcancel()
	if _, err := c2.ReadMessage(rctx); err == nil || !strings.Contains(err.Error(), "scws") {
		t.Fatal(err)
	}
	if err := c2.WriteMessage(context.Background(), []byte{1}); err == nil {
		t.Fatal("write after a cancelled read")
	}
	c2.Abort()
}

type closer struct{ closed bool }

func (c *closer) CloseNow() error { c.closed = true; return nil }

func TestDialErr(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	c := &closer{}
	if err := dialErr(ended, c, nil, false); !errors.Is(err, context.Canceled) || !c.closed {
		t.Fatalf("ended as it completed: %v %v", err, c.closed)
	}
	broken := errors.New("use of closed network connection")
	if err := dialErr(ended, nil, broken, false); !errors.Is(err, context.Canceled) || !errors.Is(err, broken) {
		t.Fatalf("failed as it ended: %v", err)
	}
	if err := dialErr(context.Background(), nil, broken, true); err != broken {
		t.Fatal(err)
	}
	if err := dialErr(context.Background(), nil, nil, true); err != nil {
		t.Fatal(err)
	}
}
