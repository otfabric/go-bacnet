// SPDX-License-Identifier: MIT

package scws

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/internal/leak"
	"github.com/otfabric/go-bacnet/internal/sctest"
	"github.com/otfabric/go-bacnet/sc"
)

// Rows C5, C6 and C11 of the callback regression evidence (TESTING.md) for
// the TLS configuration's callbacks, which the listener runs in a
// connection's opening. The callback is a GetCertificate that reports
// each call and returns once the test opens its gate.

// gatedBase returns the hub's base TLS configuration (before
// sc.TLSConfigWith) with its certificate behind a gated GetCertificate:
// entered receives one value per call, and the calls return once gate is
// closed.
func gatedBase(p pki) (base *tls.Config, entered <-chan struct{}, gate chan struct{}) {
	cert := p.hub.TLS()
	base = sctest.Config(cert, p.ca)
	base.Certificates = nil
	in := make(chan struct{}, 16)
	gate = make(chan struct{})
	base.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		in <- struct{}{}
		<-gate
		return &cert, nil
	}
	return base, in, gate
}

// gatedTLS is gatedBase through sc.TLSConfigWith, as a hub builds it.
func gatedTLS(t *testing.T, p pki) (cfg *tls.Config, entered <-chan struct{}, gate chan struct{}) {
	t.Helper()
	base, entered, gate := gatedBase(p)
	cfg, err := sc.TLSConfigWith(base, verify(p.ca))
	if err != nil {
		t.Fatal(err)
	}
	return cfg, entered, gate
}

// capturing is a Listener that keeps the acceptor it returns.
type capturing struct {
	Listener
	a **acceptor
}

func (c capturing) Listen(r sc.ListenRequest) (sc.Acceptor, error) {
	acc, err := c.Listener.Listen(r)
	if err == nil {
		*c.a = acc.(*acceptor)
	}
	return acc, err
}

// listenWith is listen with the TLS configuration cfg.
func listenWith(t *testing.T, cfg *tls.Config, l Listener) *acceptor {
	t.Helper()
	if l.Address == "" {
		l.Address = "127.0.0.1:0"
	}
	a, err := l.Listen(sc.ListenRequest{TLS: cfg, Subprotocol: sc.SubprotocolHub, MaxMessage: 1600})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a.(*acceptor)
}

// startTLS opens a TCP connection to addr and starts a TLS handshake on
// it with cfg; the handshake's result arrives on the returned channel.
func startTLS(t *testing.T, addr string, cfg *tls.Config) <-chan error {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	done := make(chan error, 1)
	go func() { done <- tls.Client(c, cfg).Handshake() }()
	return done
}

// closedAtOnce dials addr and reports whether the listener closed the
// connection without a word: a read ends before its five-second deadline.
func closedAtOnce(t *testing.T, addr string) bool {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return true // refused: the listener is closed
	}
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = c.Read(make([]byte, 1))
	var ne net.Error
	return err != nil && (!errors.As(err, &ne) || !ne.Timeout())
}

// C5: with MaxHandshakes connections in their opening, held in the TLS
// callback, one more is closed at once and counted; the goroutines are
// those of the openings, no more. Once the callback returns, the openings
// end and Close does not wait.
func TestListenerOpeningBound(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	cfg, entered, gate := gatedTLS(t, p)
	var st Stats
	a := listenWith(t, cfg, Listener{MaxHandshakes: 2, MaxHandshakesPerSource: 2, Stats: &st, CloseTimeout: time.Minute})
	client := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // G402: the test client does not verify the hub
	h1 := startTLS(t, a.Addr(), client)
	h2 := startTLS(t, a.Addr(), client)
	<-entered
	<-entered
	if !closedAtOnce(t, a.Addr()) {
		t.Fatal("a connection over the bound was not closed")
	}
	if st.Refused() != 1 || st.Opening() != 2 {
		t.Fatalf("refused %d, opening %d; want 1 and 2", st.Refused(), st.Opening())
	}
	close(gate)
	// The hub refuses the client, which has no certificate (in TLS 1.3
	// after the client's side completed).
	_, _ = <-h1, <-h2
	a.waitOpenings(time.Minute)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if st.Opening() != 0 || st.Abandoned() != 0 || st.AbandonedTotal() != 0 {
		t.Fatalf("opening %d, abandoned %d of %d after Close", st.Opening(), st.Abandoned(), st.AbandonedTotal())
	}
}

// C6: openings that end at the handshake timeout give their place back;
// with a bound of one, each next connection is served, the last one up to
// a BACnet/SC connection.
func TestListenerOpeningsAfterHandshakeTimeouts(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	var st Stats
	a := listen(t, p, Listener{MaxHandshakes: 1, HandshakeTimeout: 50 * time.Millisecond, Stats: &st})
	for range 3 {
		// No TLS at all: closed at the handshake timeout.
		if !closedAtOnce(t, a.Addr()) {
			t.Fatal("a silent connection outlived the handshake timeout")
		}
		a.waitOpenings(time.Minute)
	}
	c, err := dialTo(t, a, p.nodeTLS(t))
	if err != nil {
		t.Fatalf("dial after the timeouts: %v", err)
	}
	defer c.Abort()
	got, err := a.Accept(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got.Abort()
	if st.Refused() != 0 {
		t.Fatalf("%d connections refused", st.Refused())
	}
}

// C11: Hub.Close while connections are held in the TLS callback returns
// after the listener's CloseTimeout, with the openings counted as
// abandoned; no connection is accepted any more. Released, the callbacks'
// handshakes fail on the closed connections, nothing reaches the hub, and
// no goroutine is left.
func TestHubCloseAbandonsOpenings(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	base, entered, gate := gatedBase(p)
	var st Stats
	var a *acceptor
	var admitted atomic.Int32
	hub, err := sc.NewHub(sc.HubConfig{
		DeviceUUID: sc.DeviceUUID{0x0F}, VMAC: sc.VMAC{2, 0, 0, 0, 0, 0x0F},
		TLS: base, Verify: verify(p.ca),
		Listener: capturing{Listener{Address: "127.0.0.1:0", Stats: &st, CloseTimeout: 20 * time.Millisecond}, &a},
		Observer: func(f sc.Fact) {
			if f.Kind == sc.FactAdmitted {
				admitted.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	addr := hub.Addr()
	h1 := startTLS(t, addr, p.nodeTLS(t))
	h2 := startTLS(t, addr, p.nodeTLS(t))
	<-entered
	<-entered
	if err := hub.Close(); err != nil {
		t.Fatal(err)
	}
	if st.Abandoned() != 2 || st.AbandonedTotal() != 2 || st.Opening() != 2 {
		t.Fatalf("after Close: abandoned %d of %d, opening %d; want 2, 2, 2", st.Abandoned(), st.AbandonedTotal(), st.Opening())
	}
	if !closedAtOnce(t, addr) {
		t.Fatal("a connection was accepted after Close")
	}
	close(gate)
	if <-h1 == nil || <-h2 == nil {
		t.Fatal("a handshake on a closed connection succeeded")
	}
	a.waitOpenings(time.Minute)
	if st.Abandoned() != 0 || st.AbandonedTotal() != 2 || st.Opening() != 0 {
		t.Fatalf("after the release: abandoned %d of %d, opening %d; want 0, 2, 0", st.Abandoned(), st.AbandonedTotal(), st.Opening())
	}
	if n := admitted.Load(); n != 0 {
		t.Fatalf("%d connections admitted", n)
	}
}

// A connection the TCP listener accepted after Close began is not counted:
// it is closed at once, and not as refused.
func TestOpenAfterClose(t *testing.T) {
	a := &acceptor{done: true, maxOpen: 1, stats: new(Stats), opening: map[*openingConn]struct{}{}}
	if a.open(nil) != nil || a.stats.Refused() != 0 || a.stats.Opening() != 0 {
		t.Fatal("a connection was counted after Close")
	}
}
