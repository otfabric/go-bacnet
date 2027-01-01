// SPDX-License-Identifier: MIT

package scws

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/otfabric/go-bacnet/internal/leak"
	"github.com/otfabric/go-bacnet/internal/sctest"
	"github.com/otfabric/go-bacnet/sc"
)

// returns the connection and the answer. Nothing else is read or written.
func request(t *testing.T, a *acceptor, p pki, raw string) (*bufio.Reader, *http.Response) {
	t.Helper()
	c, err := tls.Dial("tcp", a.Addr(), p.nodeTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, raw); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	r, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Body.Close() })
	return br, r
}

// connection.
func TestListenerOptions(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	a := listen(t, p, Listener{})
	br, r := request(t, a, p, "OPTIONS * HTTP/1.1\r\nHost: hub\r\n\r\n")
	if r.StatusCode != http.StatusBadRequest || !r.Close {
		t.Fatalf("status %d, close %v", r.StatusCode, r.Close)
	}
	_, _ = io.Copy(io.Discard, r.Body)
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection stays open: %v", err)
	}
}

// protocol either.
func TestListenerALPNWithGetConfigForClient(t *testing.T) {
	p := newPKI()
	base := sctest.Config(p.hub.TLS(), p.ca)
	base.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		switch h.ServerName {
		case "refused":
			return nil, errors.New("no configuration")
		case "base":
			return nil, nil
		}
		return sctest.Config(p.hub.TLS(), p.ca), nil
	}
	cfg, err := sc.TLSConfigWith(base, verify(p.ca))
	if err != nil {
		t.Fatal(err)
	}
	a := listenWith(t, cfg, Listener{})
	for name, ok := range map[string]bool{"chosen": true, "base": true, "refused": false} {
		client := p.nodeTLS(t)
		client.ServerName = name
		client.NextProtos = []string{"h2;http/1.1"}
		c, err := dialTo(t, a, client)
		if (err == nil) != ok {
			t.Fatalf("%s: %v", name, err)
		}
		if ok {
			if got := c.ConnectionState().NegotiatedProtocol; got != "" {
				t.Errorf("%s: negotiated %q", name, got)
			}
			c.Abort()
		}
	}
}

// connections that were waiting; Close then works as before.
func TestAcceptReturnsListenerError(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	a := listen(t, p, Listener{})
	c, err := dialTo(t, a, p.nodeTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Abort()
	for len(a.conns) == 0 {
		time.Sleep(time.Millisecond)
	}
	_ = a.ln.Close() // as the system would: not through the acceptor's Close
	<-a.served
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := a.Accept(ctx)
	if err != nil {
		t.Fatalf("the connection waiting: %v", err)
	}
	got.Abort()
	if _, err := a.Accept(ctx); !errors.Is(err, net.ErrClosed) || errors.Is(err, ErrListenerClosed) {
		t.Fatalf("Accept: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Accept(ctx); !errors.Is(err, ErrListenerClosed) {
		t.Fatalf("Accept after Close: %v", err)
	}
}

// counted, and Close ends it.
func TestListenerQueueFullIsCounted(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	var st Stats
	a := listen(t, p, Listener{AcceptQueue: 1, CloseTimeout: time.Minute, Stats: &st})
	first, err := dialTo(t, a, p.nodeTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Abort()
	br, r := request(t, a, p, "GET / HTTP/1.1\r\nHost: hub\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Protocol: "+sc.SubprotocolHub+"\r\n\r\n")
	if r.StatusCode != http.StatusSwitchingProtocols {
		t.Fatal(r.StatusCode)
	}
	// The close frame, status 1013; it is not answered.
	frame := make([]byte, 4)
	if _, err := io.ReadFull(br, frame); err != nil || frame[0] != 0x88 || websocket.StatusCode(int(frame[2])<<8|int(frame[3])) != websocket.StatusTryAgainLater {
		t.Fatalf("% X %v", frame, err)
	}
	if n := st.Opening(); n != 1 {
		t.Fatalf("%d connections in their opening, want the refused one", n)
	}
	start := time.Now()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second || st.Opening() != 0 || st.Abandoned() != 0 {
		t.Fatalf("Close took %v; opening %d, abandoned %d", d, st.Opening(), st.Abandoned())
	}
}

// accepted follow, and one over the queue is refused each time.
func TestListenerQueueReuse(t *testing.T) {
	p := newPKI()
	a := listen(t, p, Listener{AcceptQueue: 1, CloseTimeout: time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for range 3 {
		c, err := dialTo(t, a, p.nodeTLS(t))
		if err != nil {
			t.Fatal(err)
		}
		over, err := dialTo(t, a, p.nodeTLS(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := readErr(t, over); websocket.CloseStatus(err) != websocket.StatusTryAgainLater {
			t.Fatal(err)
		}
		over.Abort()
		got, err := a.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got.Abort()
		c.Abort()
	}
}
