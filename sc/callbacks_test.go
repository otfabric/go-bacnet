// SPDX-License-Identifier: MIT

package sc

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/group"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// connectRequest is the Connect-Request of a node with vmac and uuid.
func connectRequest(vmac VMAC, uuid DeviceUUID) bvlcsc.Message {
	return bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 0x7001,
		Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(vmac), DeviceUUID: uuid, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)}
}

// An observer that does not return holds none of the node's work: the
// connection keeps its heartbeat, and NPDUs are still received.
func TestNodeObserverDoesNotHoldTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		gate := make(chan struct{})
		var once sync.Once
		cfg := nodeConfig(p, d, nil)
		cfg.Observer = func(f Fact) {
			if f.Kind == FactNAKReceived {
				once.Do(func() { <-gate })
			}
		}
		n := mustNode(t, cfg)
		a := hub.next()
		accept(t, a.conn)
		if err := n.WaitConnected(context.Background()); err != nil {
			t.Fatal(err)
		}
		done := respond(a.conn)
		nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionHeartbeatRequest, Code: bvlcsc.ResultNAK, ErrorClass: 7, ErrorCode: 1}.Append(nil)
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: 1, Payload: nak})
		time.Sleep(4 * cfg.Heartbeat)
		synctest.Wait()
		select {
		case <-a.conn.Closed():
			t.Fatal("the connection ended while the observer did not return")
		default:
		}
		if n.Status() != HubPrimary {
			t.Fatalf("status %v", n.Status())
		}
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 2,
			Origin: bvlcsc.VMAC{0x42, 9, 9, 9, 9, 9}, HasOrigin: true, Payload: npdu})
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		_, err := n.Recv(ctx)
		cancel()
		if err != nil {
			t.Fatalf("Recv while the observer did not return: %v", err)
		}
		close(gate)
		_ = n.Close()
		a.conn.Abort()
		<-done
	})
}

// An observer that does not return does not hold the hub's accept loop: a
// node that connects once a connection slot is free is answered.
func TestHubObserverDoesNotHoldAccepting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		gate := make(chan struct{})
		cfg := hubConfig(p, l, nil)
		cfg.MaxConnections = 1
		var once sync.Once
		cfg.Observer = func(f Fact) {
			if f.Kind == FactLimit && errors.Is(f.Err, ErrTooManyConnections) {
				once.Do(func() { <-gate })
			}
		}
		h := mustHub(t, cfg)
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		ncfg, _ := testTLS(p.nodeTLS())
		b, err := l.dial(ncfg, SubprotocolHub)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		a.leave(t)
		synctest.Wait()
		c, err := l.dial(ncfg, SubprotocolHub)
		if err != nil {
			t.Fatal(err)
		}
		write(t, c, connectRequest(vmacA, uuidN(3)))
		ctx, cancel := context.WithTimeout(context.Background(), 3*DefaultConnectWait)
		m, err := c.ReadMessage(ctx)
		cancel()
		if err != nil {
			t.Fatalf("no answer while the observer did not return: %v", err)
		}
		if r, _ := bvlcsc.Parse(m, bacnet.DecodeLimits{}); r.Function != bvlcsc.FunctionConnectAccept {
			t.Fatalf("answer %+v", r)
		}
		close(gate)
		b.Abort()
		done := respond(c)
		_ = h.Close()
		<-done
	})
}

// Admit that has not returned by the connect wait timeout refuses the
// connection as a refusal does, frees its connection slot at once and is
// counted until it returns; its late answer changes nothing.
func TestHubAdmitBoundedByConnectWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		gate, entered := make(chan struct{}), make(chan struct{})
		var f facts
		cfg := hubConfig(p, l, &f)
		cfg.MaxConnections = 1
		var calls atomic.Int32
		cfg.Admit = func(ctx context.Context, _ ConnInfo) error {
			if calls.Add(1) == 1 {
				close(entered)
				<-gate
				return nil // late: changes nothing
			}
			return nil
		}
		h := mustHub(t, cfg)
		ncfg, _ := testTLS(p.nodeTLS())
		c, err := l.dial(ncfg, SubprotocolHub)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		write(t, c, connectRequest(vmacA, uuidN(1)))
		<-entered
		<-c.Closed()
		if d := time.Since(start); d != DefaultConnectWait+callGrace {
			t.Fatalf("refused after %v, want %v", d, DefaultConnectWait+callGrace)
		}
		synctest.Wait()
		if r := f.of(FactRefused); len(r) != 1 || !errors.Is(r[0].Err, ErrRefused) || !errors.Is(r[0].Err, context.DeadlineExceeded) {
			t.Fatalf("refused %+v", r)
		}
		if got := h.Abandoned(); got != (Abandonment{Running: 1, Total: 1}) {
			t.Fatalf("Abandoned %+v", got)
		}
		// The slot is free while Admit still runs.
		b := mustJoin(t, l, p, vmacB, uuidN(2))
		if f.has(FactLimit, ErrTooManyConnections) {
			t.Fatal("connection slot still taken")
		}
		close(gate)
		synctest.Wait()
		if got := h.Abandoned(); got != (Abandonment{Total: 1}) {
			t.Fatalf("after Admit returned: Abandoned %+v", got)
		}
		if conns := h.Connections(); len(conns) != 1 || conns[0].PeerVMAC != vmacB {
			t.Fatalf("connections %+v", conns)
		}
		if len(f.of(FactAdmitted)) != 1 {
			t.Fatalf("admitted %+v", f.of(FactAdmitted))
		}
		done := b.answerClose()
		_ = h.Close()
		<-done
	})
}

// VerifyOptions.Revoked that does not return after the handshake refuses
// the hub's connection at the connect wait timeout, and callGrace: the
// connection is closed, refused (FactRefused, ErrPeerCertificate) and its
// slot freed; the call is counted in Abandoned until it returns, and what
// it reports then changes nothing. Before, the hub waited for it until
// Close.
func TestHubRevokedBoundedByConnectWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		gate, entered := make(chan struct{}), make(chan struct{})
		var f facts
		cfg := hubConfig(p, l, &f)
		cfg.MaxConnections = 1
		var calls atomic.Int32
		cfg.Verify.Revoked = func(*x509.Certificate, *x509.Certificate) bool {
			if calls.Add(1) == 2 { // the first is in the TLS handshake
				close(entered)
				<-gate
			}
			return false
		}
		h := mustHub(t, cfg)
		ncfg, _ := testTLS(p.nodeTLS())
		c, err := l.dial(ncfg, SubprotocolHub)
		if err != nil {
			t.Fatal(err)
		}
		<-entered
		start := time.Now()
		<-c.Closed()
		if d := time.Since(start); d != DefaultConnectWait+callGrace {
			t.Fatalf("refused after %v, want %v", d, DefaultConnectWait+callGrace)
		}
		synctest.Wait()
		if r := f.of(FactRefused); len(r) != 1 || !errors.Is(r[0].Err, ErrPeerCertificate) {
			t.Fatalf("refused %+v", r)
		}
		if got := h.Abandoned(); got != (Abandonment{Running: 1, Total: 1}) {
			t.Fatalf("Abandoned %+v", got)
		}
		// The slot is free while Revoked still runs.
		b := mustJoin(t, l, p, vmacB, uuidN(2))
		close(gate)
		synctest.Wait()
		if got := h.Abandoned(); got != (Abandonment{Total: 1}) {
			t.Fatalf("after Revoked returned: Abandoned %+v", got)
		}
		if conns := h.Connections(); len(conns) != 1 || conns[0].PeerVMAC != vmacB {
			t.Fatalf("connections %+v", conns)
		}
		done := b.answerClose()
		_ = h.Close()
		<-done
	})
}

// endings are the ways the application's code may end without returning.
var endings = []struct {
	name string
	end  func()
}{
	{"panic", func() { panic("revocation check") }},
	{"Goexit", runtime.Goexit},
}

// VerifyOptions.Revoked that does not return refuses the hub's connection:
// it is closed, refused (FactRefused) and its slot freed.
func TestHubRevokedThatDoesNotReturnRefuses(t *testing.T) {
	for _, e := range endings {
		t.Run(e.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				l := newPipeListener()
				var f facts
				cfg := hubConfig(p, l, &f)
				cfg.MaxConnections = 1
				var calls atomic.Int32
				cfg.Verify.Revoked = func(*x509.Certificate, *x509.Certificate) bool {
					if calls.Add(1) == 2 { // the first is in the TLS handshake
						e.end()
					}
					return false
				}
				h := mustHub(t, cfg)
				ncfg, _ := testTLS(p.nodeTLS())
				c, err := l.dial(ncfg, SubprotocolHub)
				if err != nil {
					t.Fatal(err)
				}
				// No Connect-Request: the hub refuses before it reads one, and
				// may have closed the connection already.
				ctx, cancel := context.WithTimeout(context.Background(), 3*DefaultConnectWait)
				_, err = c.ReadMessage(ctx)
				cancel()
				if err == nil || errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("read %v, want the connection closed", err)
				}
				synctest.Wait()
				if r := f.of(FactRefused); len(r) != 1 || !errors.Is(r[0].Err, ErrPeerCertificate) {
					t.Fatalf("refused %+v", r)
				}
				// The slot is free.
				b := mustJoin(t, l, p, vmacB, uuidN(2))
				done := b.answerClose()
				_ = h.Close()
				<-done
			})
		})
	}
}

// VerifyOptions.Revoked that does not return refuses the node's connection,
// and the node goes on connecting.
func TestNodeRevokedThatDoesNotReturnRefuses(t *testing.T) {
	for _, e := range endings {
		t.Run(e.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				hub, d := newScript(t, p.hubTLS())
				var f facts
				cfg := nodeConfig(p, d, &f)
				var calls atomic.Int32
				cfg.Verify.Revoked = func(*x509.Certificate, *x509.Certificate) bool {
					if calls.Add(1) == 2 { // the first is in the TLS handshake
						e.end()
					}
					return false
				}
				n := mustNode(t, cfg)
				a := hub.next()
				<-a.conn.Closed()
				b := hub.next() // the node reconnects
				accept(t, b.conn)
				if err := n.WaitConnected(context.Background()); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if r := f.of(FactRefused); len(r) != 1 || !errors.Is(r[0].Err, ErrPeerCertificate) {
					t.Fatalf("refused %+v", r)
				}
				closeNode(t, n, b.conn)
			})
		})
	}
}

// endingConn is a Conn whose ReadMessage is passed to end before it reads.
type endingConn struct {
	Conn
	end func(method string)
}

func (c endingConn) ReadMessage(ctx context.Context) ([]byte, error) {
	c.end("ReadMessage")
	return c.Conn.ReadMessage(ctx)
}

func (c endingConn) RemoteAddr() string {
	c.end("RemoteAddr")
	return c.Conn.RemoteAddr()
}

func (c endingConn) ConnectionState() tls.ConnectionState {
	c.end("ConnectionState")
	return c.Conn.ConnectionState()
}

// The node's Dialer, a Conn method the verification needs (RemoteAddr,
// ConnectionState), or the Conn's ReadMessage of the Connect-Accept, that
// does not return (a panic, runtime.Goexit) refuses the connection
// (FactRefused, saying which code and how it ended); the connection
// opened is closed, and the node goes on connecting.
func TestNodeConnectorCodeThatDoesNotReturnRefuses(t *testing.T) {
	for _, method := range []string{"Dial", "RemoteAddr", "ConnectionState", "ReadMessage"} {
		for _, e := range endings {
			t.Run(method+"/"+e.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := newPKI(t)
					hub, d := newScript(t, p.hubTLS())
					var once sync.Once
					// end ends the first call of method without returning.
					end := func(name string) {
						first := false
						if name == method {
							once.Do(func() { first = true })
						}
						if first {
							e.end()
						}
					}
					var f facts
					cfg := nodeConfig(p, dialerFunc(func(ctx context.Context, r DialRequest) (Conn, error) {
						end("Dial")
						c, err := d.Dial(ctx, r)
						if err != nil {
							return nil, err
						}
						return endingConn{Conn: c, end: end}, nil
					}), &f)
					n := mustNode(t, cfg)
					if method != "Dial" {
						a := hub.next()
						<-a.conn.Closed() // the connection opened is closed
					}
					b := hub.next() // the node connects again
					accept(t, b.conn)
					if err := n.WaitConnected(context.Background()); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					who := map[string]string{"Dial": "the Dialer", "RemoteAddr": "the Dialer", "ConnectionState": "the Dialer", "ReadMessage": "the Conn's ReadMessage"}[method]
					how := map[string]string{"panic": "revocation check", "Goexit": "runtime.Goexit"}[e.name]
					want := "sc: " + who + " did not return: " + how
					if r := f.of(FactRefused); len(r) != 1 || r[0].Err == nil || r[0].Err.Error() != want {
						t.Fatalf("refused %+v, want one: %q", r, want)
					}
					closeNode(t, n, b.conn)
				})
			})
		}
	}
}

// Admit, VerifyOptions.Revoked, the Observer and the caller of
// Hub.Connections get their own copies of the connection's certificate: a
// change to one, its encoding included, changes nothing the hub holds.
func TestCallbacksGetTheirOwnCertificate(t *testing.T) {
	spoil := func(c *x509.Certificate) {
		if c == nil {
			return
		}
		c.Subject.CommonName = "changed"
		for i := range c.Raw {
			c.Raw[i] = 0
		}
	}
	for _, by := range []string{"Admit", "Revoked", "Observer", "Connections"} {
		t.Run(by, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				l := newPipeListener()
				cfg := hubConfig(p, l, nil)
				switch by {
				case "Admit":
					cfg.Admit = func(_ context.Context, info ConnInfo) error {
						spoil(info.PeerCertificate)
						return nil
					}
				case "Revoked":
					cfg.Verify.Revoked = func(peer, issuer *x509.Certificate) bool {
						spoil(peer)
						spoil(issuer)
						return false
					}
				case "Observer":
					cfg.Observer = func(f Fact) { spoil(f.Conn.PeerCertificate) }
				}
				issuer := bytes.Clone(p.ca.Cert.Raw)
				h := mustHub(t, cfg)
				a := mustJoin(t, l, p, vmacA, uuidN(1))
				synctest.Wait()
				if by == "Connections" {
					spoil(h.Connections()[0].PeerCertificate)
				}
				conns := h.Connections()
				if len(conns) != 1 {
					t.Fatalf("connections %+v", conns)
				}
				c := conns[0].PeerCertificate
				if c.Subject.CommonName != "node" {
					t.Fatalf("certificate subject %q", c.Subject.CommonName)
				}
				if _, err := x509.ParseCertificate(c.Raw); err != nil {
					t.Fatalf("certificate encoding: %v", err)
				}
				if !bytes.Equal(p.ca.Cert.Raw, issuer) {
					t.Fatal("the issuer certificate changed")
				}
				done := a.answerClose()
				_ = h.Close()
				<-done
			})
		})
	}
}

// A copy of a certificate that is not one crypto/x509 parses keeps its
// encoding; nil stays nil.
func TestCopyCertificate(t *testing.T) {
	if copyCertificate(nil) != nil {
		t.Fatal("copy of nil")
	}
	c := &x509.Certificate{Raw: []byte{1, 2, 3}}
	d := copyCertificate(c)
	d.Raw[0] = 9
	if c.Raw[0] != 1 || !bytes.Equal(d.Raw, []byte{9, 2, 3}) {
		t.Fatalf("copy %v of %v", d.Raw, c.Raw)
	}
}

// Facts that do not fit the observer's queue are dropped and counted: the
// next fact delivered says how many were dropped just before it.
func TestObserverDropsAndCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		gate := make(chan struct{})
		var once sync.Once
		var mu sync.Mutex
		var delivered int
		var lost uint64
		cfg := nodeConfig(p, d, nil)
		cfg.Observer = func(f Fact) {
			if f.Kind == FactMalformed {
				once.Do(func() { <-gate })
			}
			mu.Lock()
			defer mu.Unlock()
			if f.Kind == FactMalformed || f.Kind == FactNAKSent {
				delivered++
			}
			lost += f.LostBefore
		}
		n := mustNode(t, cfg)
		a := hub.next()
		accept(t, a.conn)
		if err := n.WaitConnected(context.Background()); err != nil {
			t.Fatal(err)
		}
		// An unknown function: FactMalformed and FactNAKSent each.
		answered := respond(a.conn)
		bad := []byte{0x0D, 0x00, 0x00, 0x0B}
		const sent = lane.DefaultLimit + 50
		for range sent {
			writeRaw(t, a.conn, bad)
		}
		synctest.Wait()
		dropped := n.ObservationsDropped()
		if dropped == 0 {
			t.Fatal("nothing dropped")
		}
		close(gate)
		synctest.Wait()
		writeRaw(t, a.conn, bad) // carries the drops not yet reported
		synctest.Wait()
		mu.Lock()
		got, gotLost := delivered, lost
		mu.Unlock()
		// Every drop is reported, where it happened; the queue was full
		// while the observer did not return.
		if gotLost != dropped || got <= lane.DefaultLimit/2 {
			t.Fatalf("delivered %d, lost %d, dropped %d", got, gotLost, dropped)
		}
		_ = n.Close()
		<-answered
		if n.ObservationsDropped() != dropped {
			t.Fatalf("dropped %d after Close, want %d", n.ObservationsDropped(), dropped)
		}
	})
}

// Close delivers what was observed before it returns, within its bound:
// an observer slower than the node's goroutines sees every fact, the
// connection's end last.
func TestCloseDeliversObservedFacts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		var mu sync.Mutex
		var kinds []FactKind
		obs := func(f Fact) {
			time.Sleep(time.Second)
			mu.Lock()
			kinds = append(kinds, f.Kind)
			mu.Unlock()
		}
		l := newPipeListener()
		hcfg := hubConfig(p, l, nil)
		hcfg.Observer = obs
		h := mustHub(t, hcfg)
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		done := a.answerClose()
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		<-done
		mu.Lock()
		defer mu.Unlock()
		if len(kinds) < 2 || kinds[len(kinds)-1] != FactClosed {
			t.Fatalf("facts delivered by Close: %v", kinds)
		}
		if got := h.Abandoned(); got != (Abandonment{}) || h.ObservationsDropped() != 0 {
			t.Fatalf("Abandoned %+v, dropped %d", got, h.ObservationsDropped())
		}
	})
}

// Without an Observer nothing is queued or dropped; an observer whose
// delivery goroutine cannot start (its group already abandoned) does not
// hold up Close.
func TestObserverWithoutDelivery(t *testing.T) {
	var g group.Group
	if o := newObserver(nil, &g); o.dropped() != 0 {
		t.Fatal("dropped without an observer")
	}
	g.Stop()
	g.Abandon()
	o := newObserver(func(Fact) {}, &g)
	o.start()
	o.wait(time.Second)
	select {
	case <-o.tail.done:
	default:
		t.Fatal("delivery not ended")
	}
}

// TestConnectionWhileTheObserverIsHeld: once WaitConnected returns, the
// hub connection is known through Node.Connection, with its own copy of
// the certificate, even while the Observer has not yet received its
// FactAdmitted.
func TestConnectionWhileTheObserverIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		gate := make(chan struct{})
		var once sync.Once
		cfg := nodeConfig(p, d, nil)
		cfg.Observer = func(Fact) { once.Do(func() { <-gate }) }
		n := mustNode(t, cfg)
		if _, ok := n.Connection(); ok {
			t.Fatal("a connection before the hub accepted")
		}
		a := hub.next()
		accept(t, a.conn)
		if err := n.WaitConnected(context.Background()); err != nil {
			t.Fatal(err)
		}
		c, ok := n.Connection()
		if !ok || c.PeerVMAC == (VMAC{}) || c.PeerCertificate == nil {
			t.Fatalf("Connection %+v, %v", c, ok)
		}
		again, _ := n.Connection()
		if again.PeerCertificate == c.PeerCertificate {
			t.Fatal("two calls share one certificate")
		}
		close(gate)
		done := respond(a.conn)
		if err := n.Close(); err != nil {
			t.Fatal(err)
		}
		if _, ok := n.Connection(); ok {
			t.Fatal("a connection after Close")
		}
		<-done
	})
}
