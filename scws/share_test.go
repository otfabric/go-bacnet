// SPDX-License-Identifier: MIT

package scws

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/internal/leak"
	"github.com/otfabric/go-bacnet/sc"
)

// otherAddr is a net.Addr that is not a *net.TCPAddr.
type otherAddr string

func (otherAddr) Network() string  { return "other" }
func (a otherAddr) String() string { return string(a) }

// IPv4 addresses are sources of their own; IPv6 addresses share the source
// of their /64; an IPv4 address mapped into IPv6 is the IPv4 address.
func TestSourceOf(t *testing.T) {
	for _, tc := range []struct {
		addr net.Addr
		want string // "" when the address has no source
	}{
		{&net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 1}, "192.0.2.1/32"},
		{&net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.1"), Port: 1}, "192.0.2.1/32"},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 1}, "2001:db8::/64"},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8::ffff:ffff:ffff:ffff"), Port: 1}, "2001:db8::/64"},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8:0:1::1"), Port: 1}, "2001:db8:0:1::/64"},
		{&net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 1, Zone: "en0"}, "fe80::/64"},
		{otherAddr("[2001:db8::7%eth0]:4443"), "2001:db8::/64"},
		{otherAddr("198.51.100.7:4443"), "198.51.100.7/32"},
		{otherAddr("pipe"), ""},
		{&net.TCPAddr{}, ""},
		{nil, ""},
	} {
		p, ok := sourceOf(tc.addr)
		got := ""
		if ok {
			got = p.String()
		}
		if got != tc.want {
			t.Errorf("sourceOf(%v) = %q, want %q", tc.addr, got, tc.want)
		}
	}
}

// fromConn is a connection of no network with a remote address.
type fromConn struct {
	net.Conn
	remote net.Addr
}

func (c fromConn) RemoteAddr() net.Addr { return c.remote }
func (fromConn) Close() error           { return nil }

// addrConn is a connection with another remote address.
type addrConn struct {
	net.Conn
	remote net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// from returns a connection from ip.
func from(ip string) net.Conn {
	return fromConn{remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 47808}}
}

// newAcceptor returns an acceptor that counts openings, without a network.
func newAcceptor(maxOpen, share int) *acceptor {
	return &acceptor{hs: time.Minute, maxOpen: maxOpen, share: share, stats: new(Stats),
		opening: map[*openingConn]struct{}{}, sources: map[netip.Prefix]int{}}
}

// C5, C6: an opening that reaches its handshake timeout is closed and
// gives its place back at once; its goroutine is overdue until it ends,
// and keeps the share of its source. At most MaxHandshakes goroutines are
// overdue: past that, an opening closed at its timeout keeps its place
// until its goroutine ends, so that at most twice MaxHandshakes goroutines
// are in their opening.
func TestOpeningOverdue(t *testing.T) {
	a := newAcceptor(2, 1)
	oc := a.open(from("192.0.2.1"))
	if a.open(from("192.0.2.1")) != nil {
		t.Fatal("an opening over the share was counted")
	}
	a.expire(oc)
	if a.stats.Opening() != 0 || a.stats.Overdue() != 1 || a.stats.TimedOut() != 1 {
		t.Fatalf("opening %d, overdue %d, timed out %d; want 0, 1, 1", a.stats.Opening(), a.stats.Overdue(), a.stats.TimedOut())
	}
	if a.open(from("192.0.2.1")) != nil {
		t.Fatal("the source of an overdue goroutine got a second opening")
	}
	other := a.open(from("192.0.2.2"))
	if other == nil {
		t.Fatal("no opening for another source while one goroutine is overdue")
	}
	a.expire(other)
	// MaxHandshakes goroutines are overdue: the next two openings keep
	// their places at their timeout, and then none is left.
	var kept []*openingConn
	for _, ip := range []string{"192.0.2.3", "192.0.2.4"} {
		k := a.open(from(ip))
		if k == nil {
			t.Fatalf("no opening for %s with its places free", ip)
		}
		a.expire(k)
		kept = append(kept, k)
	}
	if a.stats.Overdue() != 2 || a.stats.Opening() != 2 || a.stats.TimedOut() != 4 {
		t.Fatalf("overdue %d, opening %d, timed out %d; want 2, 2, 4", a.stats.Overdue(), a.stats.Opening(), a.stats.TimedOut())
	}
	if a.open(from("192.0.2.5")) != nil {
		t.Fatal("an opening was counted with every place kept")
	}
	if a.stats.Refused() != 1 || a.stats.RefusedSource() != 2 {
		t.Fatalf("refused %d at the bound, %d at the share; want 1, 2", a.stats.Refused(), a.stats.RefusedSource())
	}
	a.expire(oc) // again: nothing changes
	a.expire(kept[0])
	if a.stats.Overdue() != 2 || a.stats.Opening() != 2 || a.stats.TimedOut() != 4 {
		t.Fatalf("overdue %d, opening %d, timed out %d after a second expire; want 2, 2, 4", a.stats.Overdue(), a.stats.Opening(), a.stats.TimedOut())
	}
	if oc.ended() || other.ended() || kept[0].ended() || kept[1].ended() {
		t.Fatal("an opening closed at its timeout ended in time")
	}
	a.expire(oc) // after its end: nothing changes
	if a.stats.Overdue() != 0 || a.stats.Opening() != 0 || a.stats.TimedOut() != 4 || len(a.sources) != 0 {
		t.Fatalf("overdue %d, opening %d, timed out %d, sources %v after the end", a.stats.Overdue(), a.stats.Opening(), a.stats.TimedOut(), a.sources)
	}
	next := a.open(from("192.0.2.5"))
	if next == nil {
		t.Fatal("no opening after the goroutines ended")
	}
	next.ended()
	if ended(fromConn{}) {
		t.Fatal("a connection that is no opening ended in time")
	}
}

// heldTLS returns the hub's TLS configuration (after sc.TLSConfigWith)
// whose GetCertificate holds a handshake that asks for the server name
// "held" until gate is closed: entered receives one value per such call.
// Other handshakes get the certificate at once.
func heldTLS(t *testing.T, p pki) (cfg *tls.Config, entered <-chan struct{}, gate chan struct{}) {
	t.Helper()
	base, _, _ := gatedBase(p)
	cert := p.hub.TLS()
	in := make(chan struct{}, 16)
	gate = make(chan struct{})
	base.GetCertificate = func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if h.ServerName == "held" {
			in <- struct{}{}
			<-gate
		}
		return &cert, nil
	}
	cfg, err := sc.TLSConfigWith(base, verify(p.ca))
	if err != nil {
		t.Fatal(err)
	}
	return cfg, in, gate
}

// waitFor polls cond until it holds, for five seconds at most.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("no %s within 5s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// C5, C6: connections whose GetCertificate does not return hold their
// places for HandshakeTimeout only: then they are closed and their places
// are free, while their goroutines wait in the callback, overdue. Their
// source keeps its share of them; a node of another source connects. Once
// the callback returns, the goroutines end, and a node of the first source
// connects too.
func TestListenerOpeningBoundedWithACallbackThatBlocks(t *testing.T) {
	needIPv6Loopback(t)
	leak.Check(t)
	p := newPKI()
	cfg, entered, gate := heldTLS(t, p)
	released := false
	defer func() {
		if !released {
			close(gate)
		}
	}()
	var st Stats
	a := listenWith(t, cfg, Listener{Address: "[::]:0", MaxHandshakes: 4, MaxHandshakesPerSource: 2,
		HandshakeTimeout: 2 * time.Second, CloseTimeout: time.Minute, Stats: &st})
	held := &tls.Config{InsecureSkipVerify: true, ServerName: "held"} //nolint:gosec // G402: the test client does not verify the hub
	h1 := startTLS(t, hostPort(t, a, "127.0.0.1"), held)
	h2 := startTLS(t, hostPort(t, a, "127.0.0.1"), held)
	for range 2 {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatalf("a handshake did not reach GetCertificate; %d timed out before it", st.TimedOut())
		}
	}
	waitFor(t, "handshake timeouts", func() bool { return st.TimedOut() == 2 })
	if st.Opening() != 0 || st.Overdue() != 2 {
		t.Fatalf("opening %d, overdue %d; want 0, 2", st.Opening(), st.Overdue())
	}
	if !closedAtOnce(t, hostPort(t, a, "127.0.0.1")) || st.RefusedSource() != 1 {
		t.Fatalf("the share of 127.0.0.1 was not kept (refused %d)", st.RefusedSource())
	}
	c, err := dialFrom(t, hostPort(t, a, "::1"), p)
	if err != nil {
		t.Fatalf("the node of ::1: %v", err)
	}
	got, err := a.Accept(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got.Abort()
	c.Abort()

	close(gate)
	released = true
	if <-h1 == nil || <-h2 == nil {
		t.Fatal("a handshake closed at its timeout succeeded")
	}
	waitFor(t, "end of the overdue goroutines", func() bool { return st.Overdue() == 0 })
	c, err = dialFrom(t, hostPort(t, a, "127.0.0.1"), p)
	if err != nil {
		t.Fatalf("the node of 127.0.0.1: %v", err)
	}
	got, err = a.Accept(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got.Abort()
	c.Abort()
	if st.Refused() != 0 || st.TimedOut() != 2 {
		t.Fatalf("refused %d, timed out %d; want 0, 2", st.Refused(), st.TimedOut())
	}
}

// hijacker is a ResponseWriter whose Hijack returns conn.
type hijacker struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (h hijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return h.conn, bufio.NewReadWriter(bufio.NewReader(h.conn), bufio.NewWriter(io.Discard)), nil
}

// An upgrade whose connection the handshake timeout closed after the
// request was read, before the upgrade completed, is not queued for
// Accept: the WebSocket connection is closed.
func TestUpgradeAfterTheHandshakeTimeout(t *testing.T) {
	a := newAcceptor(1, 1)
	a.conns = make(chan *conn, 1)
	a.req = sc.ListenRequest{Subprotocol: sc.SubprotocolHub}
	server, client := net.Pipe()
	defer func() { _ = client.Close() }()
	oc := a.open(addrConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 47808}})
	a.expire(oc)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	r.Header.Set("Sec-WebSocket-Protocol", sc.SubprotocolHub)
	a.upgrade(hijacker{httptest.NewRecorder(), tls.Server(oc, &tls.Config{})}, r)
	if len(a.conns) != 0 {
		t.Fatal("a connection closed at its handshake timeout was queued")
	}
	if a.stats.Overdue() != 0 || len(a.opening) != 0 {
		t.Fatalf("overdue %d, openings %d after the upgrade", a.stats.Overdue(), len(a.opening))
	}
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("the connection is open")
	}
}
