// SPDX-License-Identifier: MIT

package scws

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/internal/leak"
	"github.com/otfabric/go-bacnet/sc"
)

// hostPort returns the address of a, on host.
func hostPort(t *testing.T, a *acceptor, host string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(a.Addr())
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort(host, port)
}

// needIPv6Loopback skips a test on a host without an IPv6 loopback
// address: it is the second source of these tests, beside 127.0.0.1.
func needIPv6Loopback(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	_ = ln.Close()
}

// dialFrom dials the listener at addr ("host:port") with a node's TLS.
func dialFrom(t *testing.T, addr string, p pki) (sc.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return Dialer{CloseTimeout: time.Second}.Dial(ctx, sc.DialRequest{URI: "wss://" + addr + "/", Subprotocol: sc.SubprotocolHub, TLS: p.nodeTLS(t), MaxMessage: 1600})
}

// C5: one address that opens as many connections as the listener has
// openings, and says nothing on them, does not keep a node of another
// address from connecting. The listener listens on IPv4 and IPv6: the
// silent connections come from 127.0.0.1, the node from ::1.
func TestListenerOneAddressLeavesOpeningsForOthers(t *testing.T) {
	needIPv6Loopback(t)
	leak.Check(t)
	p := newPKI()
	a := listen(t, p, Listener{Address: "[::]:0", HandshakeTimeout: time.Minute})
	for range DefaultMaxHandshakes {
		c, err := net.Dial("tcp", hostPort(t, a, "127.0.0.1"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
	}
	// The listener accepts in order: it has taken the silent connections
	// when it takes the node's.
	c, err := dialFrom(t, hostPort(t, a, "::1"), p)
	if err != nil {
		if strings.Contains(err.Error(), "EOF") || strings.Contains(err.Error(), "reset") {
			t.Fatalf("the node of ::1 was refused: %v", err)
		}
		t.Fatalf("the node of ::1: %v", err)
	}
	defer c.Abort()
	got, err := a.Accept(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got.Abort()
}

// queueListener is a net.Listener whose Accept returns its connections in
// order, then an error.
type queueListener struct {
	net.Listener
	conns []net.Conn
}

func (l *queueListener) Accept() (net.Conn, error) {
	if len(l.conns) == 0 {
		return nil, net.ErrClosed
	}
	c := l.conns[0]
	l.conns = l.conns[1:]
	return c, nil
}

// peerConn is a connection of no network from a remote address.
type peerConn struct {
	net.Conn
	remote net.Addr
}

func (c peerConn) RemoteAddr() net.Addr { return c.remote }
func (peerConn) Close() error           { return nil }

// openFrom runs connections from the addresses ips (n from each) through
// the counting of the openings of a, as its TCP listener's accepts, and
// returns those counted in their opening per address, and all of them.
func openFrom(a *acceptor, n int, ips ...string) (map[string]int, []*openingConn) {
	q := &queueListener{}
	for _, ip := range ips {
		for range n {
			q.conns = append(q.conns, peerConn{remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 47808}})
		}
	}
	per := map[string]int{}
	var opened []*openingConn
	ol := openingListener{q, a}
	for {
		c, err := ol.Accept()
		if err != nil {
			return per, opened
		}
		oc := c.(*openingConn)
		per[oc.RemoteAddr().(*net.TCPAddr).IP.String()]++
		opened = append(opened, oc)
	}
}

// endAll ends the openings.
func endAll(opened []*openingConn) {
	for _, oc := range opened {
		oc.ended()
	}
}

// C5: one source holds at most its share of the openings, an eighth of
// MaxHandshakes (8 of the default 64): an IPv4 address, or the addresses
// of one IPv6 /64 together. An opening that ends gives its place back.
func TestOneSourceCappedAtItsShare(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	a := listen(t, p, Listener{HandshakeTimeout: time.Minute})
	per, opened := openFrom(a, 9, "192.0.2.1")
	defer func() { endAll(opened) }()
	if per["192.0.2.1"] != 8 {
		t.Fatalf("192.0.2.1 holds %d openings, want 8", per["192.0.2.1"])
	}
	// An IPv4 address mapped into IPv6 is the IPv4 address.
	if per, _ := openFrom(a, 1, "::ffff:192.0.2.1"); len(per) != 0 {
		t.Fatalf("::ffff:192.0.2.1 got an opening: %v", per)
	}
	per6, opened6 := openFrom(a, 3, "2001:db8::1", "2001:db8::2", "2001:db8::ffff:1")
	opened = append(opened, opened6...)
	if n := per6["2001:db8::1"] + per6["2001:db8::2"] + per6["2001:db8::ffff:1"]; n != 8 {
		t.Fatalf("2001:db8::/64 holds %d openings (%v), want 8", n, per6)
	}
	opened[0].ended()
	per, again := openFrom(a, 2, "192.0.2.1")
	opened = append(opened, again...)
	if per["192.0.2.1"] != 1 {
		t.Fatalf("192.0.2.1 got %d openings after one ended, want 1", per["192.0.2.1"])
	}
}

// C5: it takes 8 sources to hold every opening: 8 sources (IPv4
// addresses and IPv6 /64s) that each open more than their share hold the
// 64 openings, and a ninth source gets none.
func TestEightSourcesFillTheOpenings(t *testing.T) {
	leak.Check(t)
	p := newPKI()
	var st Stats
	a := listen(t, p, Listener{HandshakeTimeout: time.Minute, Stats: &st})
	sources := []string{"192.0.2.1", "2001:db8::1", "192.0.2.2", "2001:db8:0:1::1", "192.0.2.3", "2001:db8:0:2::1", "192.0.2.4", "2001:db8:0:3::1"}
	per, opened := openFrom(a, 12, sources...)
	defer func() { endAll(opened) }()
	for _, s := range sources {
		if per[s] != 8 {
			t.Errorf("%s holds %d openings, want 8 (%v)", s, per[s], per)
		}
	}
	if st.Opening() != DefaultMaxHandshakes {
		t.Fatalf("opening %d, want %d", st.Opening(), DefaultMaxHandshakes)
	}
	if per, _ := openFrom(a, 1, "198.51.100.1", "2001:db8:1::1"); len(per) != 0 {
		t.Fatalf("a ninth source got an opening: %v", per)
	}
}
