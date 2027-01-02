// SPDX-License-Identifier: MIT

package scws

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/client"
	"github.com/otfabric/go-bacnet/internal/sctest"
	"github.com/otfabric/go-bacnet/sc"
	bacserver "github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
)

func (p pki) hubTLS(t *testing.T) *tls.Config {
	t.Helper()
	c, err := sc.TLSConfigWith(sctest.Config(p.hub.TLS(), p.ca), verify(p.ca))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func listen(t *testing.T, p pki, l Listener) *acceptor {
	t.Helper()
	if l.Address == "" {
		l.Address = "127.0.0.1:0"
	}
	a, err := l.Listen(sc.ListenRequest{TLS: p.hubTLS(t), Subprotocol: sc.SubprotocolHub, MaxMessage: 1600})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a.(*acceptor)
}

func dialTo(t *testing.T, a *acceptor, cfg *tls.Config) (sc.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return Dialer{CloseTimeout: time.Second}.Dial(ctx, sc.DialRequest{URI: "wss://" + a.Addr() + "/", Subprotocol: sc.SubprotocolHub, TLS: cfg, MaxMessage: 1600})
}

// readErr reads from c until it fails, within five seconds.
func readErr(t *testing.T, c sc.Conn) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.ReadMessage(ctx)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("read %v", err)
	}
	return err
}

// TestHubOverWebSocket runs an sc.Hub on a Listener with two sc.Nodes on
// Dialers, and the go-bacnet client and server over the nodes: discovery
// by broadcast and a confirmed read by unicast through the hub.
func TestHubOverWebSocket(t *testing.T) {
	p := newPKI()
	var mu sync.Mutex
	admitted, left := 0, 0
	h, err := sc.NewHub(sc.HubConfig{DeviceUUID: sc.DeviceUUID{0x10}, TLS: sctest.Config(p.hub.TLS(), p.ca), Verify: verify(p.ca),
		Listener: Listener{Address: "127.0.0.1:0"},
		Observer: func(f sc.Fact) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case f.Kind == sc.FactAdmitted:
				admitted++
			case f.Kind == sc.FactClosed && errors.Is(f.Err, sc.ErrDisconnected):
				left++
			default:
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	node := func(id byte) *sc.Node {
		n, err := sc.NewNode(sc.NodeConfig{DeviceUUID: sc.DeviceUUID{0x42, id}, PrimaryHubURI: "wss://" + h.Addr() + "/",
			TLS: sctest.Config(p.node.TLS(), p.ca), Verify: verify(p.ca), Dialer: Dialer{}})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	nodeA, nodeB := node(1), node(2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, n := range []*sc.Node{nodeA, nodeB} {
		if err := n.WaitConnected(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.Connections()) != 2 {
		t.Fatalf("connections %d", len(h.Connections()))
	}

	dev, err := object.NewDevice(object.DeviceConfig{Instance: 4100, Name: "sc-server", VendorID: 999, VendorName: "otfabric",
		ModelName: "go-bacnet", FirmwareRevision: "test", ApplicationSoftwareVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	av, _ := object.NewAnalogValue(object.PointConfig{Instance: 1, Name: "AV-1", Units: 62, Value: 21.5})
	if err := dev.Add(av); err != nil {
		t.Fatal(err)
	}
	s, err := bacserver.New(dev, bacserver.WithTransport(nodeA))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	c, err := client.New(client.WithTransport(nodeB), client.WithTransactionOptions(time.Second, 0, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.SendWhoIs(ctx, nodeA.Local(), true, client.DiscoveryOptions{}); err != nil {
		t.Fatal(err)
	}
	var target client.Target
	for found := false; !found; {
		for _, o := range c.Devices() {
			if o.Instance == 4100 && o.ImmediatePeer == nodeA.Local() {
				found, target = true, o.Target()
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("no I-Am through the hub")
		case <-time.After(10 * time.Millisecond):
		}
	}
	v, err := c.ReadProperty(ctx, target, bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1},
		bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue})
	if err != nil || v.Real != 21.5 {
		t.Fatalf("read through the hub: %+v %v", v, err)
	}
	// The nodes leave: each sends a Disconnect-Request, which the hub
	// answers and then ends the connection.
	_ = c.Close()
	_ = s.Close()
	_ = nodeA.Close()
	_ = nodeB.Close()
	for len(h.Connections()) != 0 {
		select {
		case <-ctx.Done():
			t.Fatal("nodes still connected")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if admitted != 2 || left != 2 {
		t.Fatalf("admitted %d, left %d", admitted, left)
	}
}

func TestListenerRefusals(t *testing.T) {
	p := newPKI()
	if _, err := (Listener{}).Listen(sc.ListenRequest{}); err == nil {
		t.Fatal("no TLS accepted")
	}
	if _, err := (Listener{Address: "127.0.0.1:-1"}).Listen(sc.ListenRequest{TLS: p.hubTLS(t)}); err == nil {
		t.Fatal("bad address accepted")
	}
	a := listen(t, p, Listener{})
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: p.nodeTLS(t)}}
	defer hc.CloseIdleConnections()
	get := func(header http.Header) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, "https://"+a.Addr()+"/", nil)
		req.Header = header
		r, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		return r
	}
	// An upgrade that does not offer the subprotocol: 400, and the TCP
	// connection ends.
	r := get(http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}, "Sec-Websocket-Version": {"13"},
		"Sec-Websocket-Key": {"dGhlIHNhbXBsZSBub25jZQ=="}, "Sec-Websocket-Protocol": {"other, dc.bsc.bacnet.org"}})
	if r.StatusCode != http.StatusBadRequest || !r.Close {
		t.Fatalf("%d close %v", r.StatusCode, r.Close)
	}
	// Not an upgrade at all: an error status from coder/websocket.
	if r := get(http.Header{"Sec-Websocket-Protocol": {sc.SubprotocolHub}}); r.StatusCode < 400 || !r.Close {
		t.Fatalf("%d close %v", r.StatusCode, r.Close)
	}
	// A connection the server cannot hijack.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Sec-WebSocket-Protocol", sc.SubprotocolHub)
	a.upgrade(w, req)
	if w.Code != http.StatusInternalServerError {
		t.Fatal(w.Code)
	}

	// ALPN is not negotiated: a client offering protocols the listener
	// does not know (as libwebsockets does, "h2;http/1.1") is accepted.
	for _, protos := range [][]string{{"h2;http/1.1"}, {"h2"}, nil} {
		cfg := p.nodeTLS(t)
		cfg.NextProtos = protos
		c, err := dialTo(t, a, cfg)
		if err != nil {
			t.Fatalf("ALPN %q: %v", protos, err)
		}
		got, err := a.Accept(context.Background())
		if err != nil || got.ConnectionState().NegotiatedProtocol != "" {
			t.Fatalf("ALPN %q: %v %q", protos, err, got.ConnectionState().NegotiatedProtocol)
		}
		got.Abort()
		c.Abort()
	}

	// Accept waits for its context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Accept(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestListenerQueue(t *testing.T) {
	p := newPKI()
	a := listen(t, p, Listener{AcceptQueue: 1, CloseTimeout: time.Second})
	// One connection waits for Accept; the next is closed with 1013.
	first, err := dialTo(t, a, p.nodeTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	second, err := dialTo(t, a, p.nodeTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := readErr(t, second); websocket.CloseStatus(err) != websocket.StatusTryAgainLater {
		t.Fatal(err)
	}
	second.Abort()
	// Accepted: a connection of this transport.
	got, err := a.Accept(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Subprotocol() != sc.SubprotocolHub || got.ConnectionState().Version != tls.VersionTLS13 ||
		len(got.ConnectionState().PeerCertificates) == 0 || got.RemoteAddr() == "" {
		t.Fatalf("%q %+v %q", got.Subprotocol(), got.ConnectionState(), got.RemoteAddr())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := first.WriteMessage(ctx, []byte{1, 2}); err != nil {
		t.Fatal(err)
	}
	if b, err := got.ReadMessage(ctx); err != nil || len(b) != 2 {
		t.Fatal(b, err)
	}
	// A connection waiting when the acceptor closes is aborted, and so is
	// one whose upgrade completes after it closed.
	third, err := dialTo(t, a, p.nodeTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	for len(a.conns) == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	_ = readErr(t, third)
	a.reserve()
	a.queue(got.(*conn))
	_ = readErr(t, first)
	if _, err := a.Accept(context.Background()); !errors.Is(err, ErrListenerClosed) {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	first.Abort()
	third.Abort()
}

// TestListenerHandshakeTimeout: a TCP connection that does not start TLS
// is closed after the handshake timeout.
func TestListenerHandshakeTimeout(t *testing.T) {
	p := newPKI()
	a := listen(t, p, Listener{HandshakeTimeout: 100 * time.Millisecond})
	c, err := net.Dial("tcp", a.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	_, err = c.Read(make([]byte, 1))
	var ne net.Error
	if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("read %v", err)
	}
	if d := time.Since(start); d < 50*time.Millisecond {
		t.Fatalf("closed after %v", d)
	}
}
