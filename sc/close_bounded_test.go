// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/x509"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// Row C11 of the callback evidence (TESTING.md) for Node and Hub: Close
// while the application's code does not return. Close returns after
// DisconnectWait plus CloseTimeout; Abandoned counts the code it stopped
// waiting for until that code returns; no goroutine of the node or hub is
// left but the one running that code, and none of the application's code
// is called after Close stopped waiting. The tests run in a
// testing/synctest bubble: the bounds pass on the bubble's clock, and
// Close's duration is exact.

const (
	boundedDisconnectWait = time.Second
	boundedCloseTimeout   = 2 * time.Second
	closeBound            = boundedDisconnectWait + boundedCloseTimeout
)

// gated is application code that blocks until it is released, and records
// whether it was called again once Close returned.
type gated struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
	closed  atomic.Bool // set when Close returned
	late    atomic.Int32
}

func newGated() *gated {
	return &gated{entered: make(chan struct{}), release: make(chan struct{})}
}

// hold blocks the first time it is called; any call after Close returned
// is counted as late.
func (g *gated) hold() {
	if g.closed.Load() {
		g.late.Add(1)
	}
	first := false
	g.once.Do(func() { first = true; close(g.entered) })
	if first {
		<-g.release
	}
}

// timedClose calls close and reports how long it took on the bubble's
// clock.
func timedClose(t *testing.T, close func() error) time.Duration {
	t.Helper()
	start := time.Now()
	if err := close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return time.Since(start)
}

// checkAbandoned checks Abandoned and that only the application's code
// held is left running.
func checkAbandoned(t *testing.T, got, want Abandonment) {
	t.Helper()
	if got != want {
		t.Fatalf("Abandoned %+v, want %+v", got, want)
	}
	synctest.Wait()
	if left := libraryGoroutines(); left != "" {
		t.Fatalf("goroutines of package sc after Close:\n%s", left)
	}
}

func boundedNodeConfig(p pki, d Dialer) NodeConfig {
	cfg := nodeConfig(p, d, nil)
	cfg.DisconnectWait = boundedDisconnectWait
	cfg.CloseTimeout = boundedCloseTimeout
	return cfg
}

func boundedHubConfig(p pki, l *pipeListener) HubConfig {
	cfg := hubConfig(p, l, nil)
	cfg.DisconnectWait = boundedDisconnectWait
	cfg.CloseTimeout = boundedCloseTimeout
	return cfg
}

var heartbeatNAK = func() bvlcsc.Message {
	nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionHeartbeatRequest, Code: bvlcsc.ResultNAK, ErrorClass: 7, ErrorCode: 1}.Append(nil)
	return bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: 1, Payload: nak}
}()

// C11: Node.Close while the Observer does not return on the hub
// connection's reader (a NAK) and on the hub connector (the connection
// admitted).
func TestNodeCloseAbandonsTheObserver(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind FactKind
	}{
		{"on the reader", FactNAKReceived},
		{"on the connector", FactAdmitted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				hub, d := newScript(t, p.hubTLS())
				g := newGated()
				cfg := boundedNodeConfig(p, d)
				cfg.Observer = func(f Fact) {
					if f.Kind == tc.kind {
						g.hold()
						return
					}
					if g.closed.Load() {
						g.late.Add(1)
					}
				}
				n := mustNode(t, cfg)
				a := hub.next()
				accept(t, a.conn)
				done := respond(a.conn)
				if tc.kind == FactNAKReceived {
					if err := n.WaitConnected(context.Background()); err != nil {
						t.Fatal(err)
					}
					write(t, a.conn, heartbeatNAK)
				}
				<-g.entered
				if d := timedClose(t, n.Close); d != closeBound {
					t.Fatalf("Close took %v, want %v", d, closeBound)
				}
				g.closed.Store(true)
				// The connection's end, queued behind the observation that
				// does not return, is not delivered.
				want := Abandonment{Running: 1, Total: 1, Discarded: 1}
				checkAbandoned(t, n.Abandoned(), want)
				<-a.conn.Closed()
				close(g.release)
				synctest.Wait()
				want.Running = 0
				if got := n.Abandoned(); got != want || g.late.Load() != 0 {
					t.Fatalf("after the observer returned: Abandoned %+v, want %+v; %d late calls", got, want, g.late.Load())
				}
				<-done
			})
		})
	}
}

// C11: Node.Close while the Dialer does not return. Once it returns, the
// connection it opened is closed unverified and unused.
func TestNodeCloseAbandonsTheDialer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		g := newGated()
		conn := newStuckConn()
		var revoked atomic.Int32
		cfg := boundedNodeConfig(p, dialerFunc(func(context.Context, DialRequest) (Conn, error) {
			g.hold()
			return conn, nil
		}))
		cfg.Verify.Revoked = func(*x509.Certificate, *x509.Certificate) bool { revoked.Add(1); return false }
		cfg.Observer = func(Fact) { g.late.Add(1) }
		n := mustNode(t, cfg)
		<-g.entered
		if d := timedClose(t, n.Close); d != closeBound {
			t.Fatalf("Close took %v, want %v", d, closeBound)
		}
		checkAbandoned(t, n.Abandoned(), Abandonment{Running: 1, Total: 1})
		close(g.release)
		<-conn.done
		synctest.Wait()
		if got := n.Abandoned(); got != (Abandonment{Total: 1}) || revoked.Load() != 0 || g.late.Load() != 0 {
			t.Fatalf("after the Dialer returned: Abandoned %+v, Revoked called %d times, observer %d times", got, revoked.Load(), g.late.Load())
		}
	})
}

// C11: Node.Close while VerifyOptions.Revoked does not return. The
// connector stops waiting for it: the connection is closed and not used,
// and its refusal is not observed (Discarded).
func TestNodeCloseAbandonsRevoked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		g := newGated()
		var calls atomic.Int32
		cfg := boundedNodeConfig(p, d)
		cfg.Verify.Revoked = func(*x509.Certificate, *x509.Certificate) bool {
			if calls.Add(1) == 2 { // the first is in the TLS handshake
				g.hold()
			}
			return false
		}
		cfg.Observer = func(Fact) {
			if g.closed.Load() {
				g.late.Add(1)
			}
		}
		n := mustNode(t, cfg)
		a := hub.next()
		<-g.entered
		if d := timedClose(t, n.Close); d != closeBound {
			t.Fatalf("Close took %v, want %v", d, closeBound)
		}
		g.closed.Store(true)
		checkAbandoned(t, n.Abandoned(), Abandonment{Running: 1, Total: 1, Discarded: 1})
		close(g.release)
		<-a.conn.Closed()
		synctest.Wait()
		if got := n.Abandoned(); got != (Abandonment{Total: 1, Discarded: 1}) || g.late.Load() != 0 {
			t.Fatalf("after Revoked returned: Abandoned %+v, %d late observations", got, g.late.Load())
		}
		if b, err := a.conn.ReadMessage(context.Background()); err == nil {
			t.Fatalf("message % X sent after Close", b)
		}
	})
}

// C11: Hub.Close while Admit does not return. Once it returns, its answer
// is not used, the connection ends without a Connect-Accept, and the
// decision and the refusal are not observed (Discarded).
func TestHubCloseAbandonsAdmit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		g := newGated()
		cfg := boundedHubConfig(p, l)
		cfg.Admit = func(context.Context, ConnInfo) error { g.hold(); return nil }
		cfg.Observer = func(Fact) {
			if g.closed.Load() {
				g.late.Add(1)
			}
		}
		h := mustHub(t, cfg)
		ncfg, _ := testTLS(p.nodeTLS())
		c, err := l.dial(ncfg, SubprotocolHub)
		if err != nil {
			t.Fatal(err)
		}
		write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 0x7001,
			Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(vmacA), DeviceUUID: uuidN(1), MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
		<-g.entered
		if d := timedClose(t, h.Close); d != closeBound {
			t.Fatalf("Close took %v, want %v", d, closeBound)
		}
		g.closed.Store(true)
		// FactDecided and FactRefused of the connection are not delivered.
		checkAbandoned(t, h.Abandoned(), Abandonment{Running: 1, Total: 1, Discarded: 2})
		if b, err := c.ReadMessage(context.Background()); err == nil {
			t.Fatalf("message % X sent after Close", b)
		}
		close(g.release)
		synctest.Wait()
		if got := h.Abandoned(); got != (Abandonment{Total: 1, Discarded: 2}) || g.late.Load() != 0 {
			t.Fatalf("after Admit returned: Abandoned %+v, %d late observations", got, g.late.Load())
		}
	})
}

// C11: Hub.Close while the Observer does not return, on a connection's
// reader (a NAK) and on the accept loop (a connection over
// MaxConnections).
func TestHubCloseAbandonsTheObserver(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind FactKind
	}{
		{"on a reader", FactNAKReceived},
		{"on the accept loop", FactLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				l := newPipeListener()
				g := newGated()
				cfg := boundedHubConfig(p, l)
				cfg.MaxConnections = 1
				cfg.Observer = func(f Fact) {
					if f.Kind == tc.kind {
						g.hold()
						return
					}
					if g.closed.Load() {
						g.late.Add(1)
					}
				}
				h := mustHub(t, cfg)
				a := mustJoin(t, l, p, vmacA, uuidN(1))
				done := a.answerClose()
				var extra Conn
				if tc.kind == FactNAKReceived {
					write(t, a.c, heartbeatNAK)
				} else {
					ncfg, _ := testTLS(p.nodeTLS())
					b, err := l.dial(ncfg, SubprotocolHub)
					if err != nil {
						t.Fatal(err)
					}
					extra = b
				}
				<-g.entered
				if d := timedClose(t, h.Close); d != closeBound {
					t.Fatalf("Close took %v, want %v", d, closeBound)
				}
				g.closed.Store(true)
				// The connection's end, queued behind the observation that
				// does not return, is not delivered.
				checkAbandoned(t, h.Abandoned(), Abandonment{Running: 1, Total: 1, Discarded: 1})
				<-a.c.Closed()
				close(g.release)
				synctest.Wait()
				if got := h.Abandoned(); got != (Abandonment{Total: 1, Discarded: 1}) || g.late.Load() != 0 {
					t.Fatalf("after the observer returned: Abandoned %+v, %d late calls", got, g.late.Load())
				}
				if extra != nil {
					extra.Abort()
				}
				<-done
			})
		})
	}
}

// C11: Hub.Close while VerifyOptions.Revoked does not return. The serve
// goroutine stops waiting for it: the connection is closed unused, and its
// refusal is not observed (Discarded).
func TestHubCloseAbandonsRevoked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		g := newGated()
		var calls atomic.Int32
		cfg := boundedHubConfig(p, l)
		cfg.Verify.Revoked = func(*x509.Certificate, *x509.Certificate) bool {
			if calls.Add(1) == 2 { // the first is in the TLS handshake
				g.hold()
			}
			return false
		}
		cfg.Observer = func(Fact) {
			if g.closed.Load() {
				g.late.Add(1)
			}
		}
		h := mustHub(t, cfg)
		ncfg, _ := testTLS(p.nodeTLS())
		c, err := l.dial(ncfg, SubprotocolHub)
		if err != nil {
			t.Fatal(err)
		}
		<-g.entered
		if d := timedClose(t, h.Close); d != closeBound {
			t.Fatalf("Close took %v, want %v", d, closeBound)
		}
		g.closed.Store(true)
		checkAbandoned(t, h.Abandoned(), Abandonment{Running: 1, Total: 1, Discarded: 1})
		close(g.release)
		<-c.Closed()
		synctest.Wait()
		if got := h.Abandoned(); got != (Abandonment{Total: 1, Discarded: 1}) || g.late.Load() != 0 || len(h.Connections()) != 0 {
			t.Fatalf("after Revoked returned: Abandoned %+v, %d late observations, %d connections", got, g.late.Load(), len(h.Connections()))
		}
	})
}

// Once Close has stopped waiting, the goroutines of a node or hub end
// what they would otherwise do with the application's code at once: no
// Disconnect-Request, no read, no Accept, no Dial, no verification.
func TestNothingDoneAfterAbandonment(t *testing.T) {
	// abandon makes the group of a node or hub stop waiting, as Close
	// does at its bound, and returns the function that ends the goroutine
	// it stopped waiting for.
	abandon := func(t *testing.T, gr interface {
		Go(func()) bool
		Inline(func()) bool
		Stop() bool
		WaitFor(time.Duration) int
	}) func() {
		gate := make(chan struct{})
		gr.Go(func() { gr.Inline(func() { <-gate }) })
		gr.Stop()
		if n := gr.WaitFor(time.Second); n != 1 {
			t.Fatalf("abandoned %d", n)
		}
		return func() { close(gate) }
	}
	t.Run("node", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := &Node{cfg: NodeConfig{Dialer: dialerFunc(func(context.Context, DialRequest) (Conn, error) {
				t.Error("Dial after Close")
				return nil, errors.New("closed")
			})}}
			n.ctx, n.cancel = context.WithCancel(context.Background())
			n.cancel()
			if p := n.connect(primaryURI); p != nil {
				t.Fatal("connected after Close")
			}
			defer abandon(t, &n.gr)()
			// The heartbeat ends, leaving the connection to the others.
			n.cfg.Heartbeat = time.Hour
			hb := newPeer(newStuckConn(), ConnInfo{}, 1, time.Hour, &n.gr)
			n.heartbeat(hb)
			if hb.ctx.Err() != nil {
				t.Fatal("heartbeat ended the connection")
			}
			for name, run := range map[string]func(*peer){"disconnect": n.disconnect, "read": n.read} {
				c := newStuckConn()
				p := newPeer(c, ConnInfo{}, 1, time.Hour, &n.gr)
				run(p)
				select {
				case <-c.done:
				default:
					t.Fatalf("%s: the connection is open", name)
				}
				if c.written != nil {
					t.Fatalf("%s: wrote %d messages", name, len(c.written))
				}
			}
		})
	})
	t.Run("hub", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &Hub{acc: &oneConn{c: newStuckConn()}}
			h.ctx, h.cancel = context.WithCancel(context.Background())
			h.cancel()
			c := newStuckConn()
			h.serve(c, ConnInfo{})
			select {
			case <-c.done:
			default:
				t.Fatal("serve after Close: the connection is open")
			}
			defer abandon(t, &h.gr)()
			h.cfg.IdleTimeout = time.Hour
			idle := newPeer(newStuckConn(), ConnInfo{}, 1, time.Hour, &h.gr)
			h.idle(idle)
			if idle.ctx.Err() != nil {
				t.Fatal("idle timer ended the connection")
			}
			h.accept()
			if h.acc.(*oneConn).c == nil {
				t.Fatal("Accept called after abandonment")
			}
			for name, run := range map[string]func(*peer){"disconnect": h.disconnect, "read": h.read} {
				c := newStuckConn()
				p := newPeer(c, ConnInfo{}, 1, time.Hour, &h.gr)
				run(p)
				select {
				case <-c.done:
				default:
					t.Fatalf("%s: the connection is open", name)
				}
				if c.written != nil {
					t.Fatalf("%s: wrote %d messages", name, len(c.written))
				}
			}
			// Abandoned before Close cancelled the hub's context (Close
			// from the application's code abandons first): the Conn's
			// methods are not called, the call not made is counted
			// (Discarded), and nothing is reported.
			var f facts
			h.obs = observer{fn: f.observe}
			h.ctx, h.cancel = context.WithCancel(context.Background())
			defer h.cancel()
			discarded := h.Abandoned().Discarded
			notCalled := func(what string) {
				t.Helper()
				if got := h.Abandoned().Discarded; got != discarded+1 {
					t.Fatalf("%s: Discarded %d, want %d", what, got, discarded+1)
				}
				discarded++
			}
			// serve: neither RemoteAddr nor the verification; the
			// connection is aborted.
			c = newStuckConn()
			h.serve(c, ConnInfo{})
			select {
			case <-c.done:
			default:
				t.Fatal("serve: the connection is open")
			}
			notCalled("serve")
			// await: nothing is read; the connection ends, not refused.
			ac := newStuckConn()
			p := newPeer(ac, ConnInfo{}, 1, time.Hour, &h.gr)
			if h.await(p) {
				t.Fatal("await: connected")
			}
			if err := p.reason(); err != nil {
				t.Fatalf("await: ended with %v", err)
			}
			<-ac.done
			notCalled("await")
			// The closer, before and after Close cancelled the context:
			// the connections waiting for it are left open, each counted
			// (RefusedUnclosed).
			h.refused = make(chan refusedConn, 3)
			for _, closer := range []struct {
				name string
				run  func()
			}{{"closeRefused", h.closeRefused}, {"drainRefused", h.drainRefused}} {
				unclosed := h.RefusedUnclosed()
				var conns []*stuckConn
				for range cap(h.refused) {
					c := newStuckConn()
					conns = append(conns, c)
					h.refused <- refusedConn{c: c}
				}
				closer.run()
				for i, c := range conns {
					select {
					case <-c.done:
						t.Fatalf("%s: connection %d aborted", closer.name, i)
					default:
					}
				}
				if got := h.RefusedUnclosed(); got != unclosed+uint64(len(conns)) || len(h.refused) != 0 {
					t.Fatalf("%s: RefusedUnclosed %d, want %d; %d still waiting", closer.name, got, unclosed+uint64(len(conns)), len(h.refused))
				}
				notCalled(closer.name)
			}
			if len(f.l) != 0 {
				t.Fatalf("facts %+v", f.l)
			}
		})
	})
}

// A negative CloseTimeout is invalid; zero is DefaultCloseTimeout.
func TestCloseTimeoutConfig(t *testing.T) {
	p := newPKI(t)
	ncfg := nodeConfig(p, failDialer{}, nil)
	ncfg.CloseTimeout = -1
	if _, err := ncfg.normalize(); err == nil {
		t.Fatal("NodeConfig: negative CloseTimeout accepted")
	}
	ncfg.CloseTimeout = 0
	if _, err := ncfg.normalize(); err != nil || ncfg.CloseTimeout != DefaultCloseTimeout {
		t.Fatalf("NodeConfig: %v, CloseTimeout %v", err, ncfg.CloseTimeout)
	}
	hcfg := hubConfig(p, newPipeListener(), nil)
	hcfg.CloseTimeout = -1
	if _, err := hcfg.normalize(); err == nil {
		t.Fatal("HubConfig: negative CloseTimeout accepted")
	}
	hcfg.CloseTimeout = 0
	if _, err := hcfg.normalize(); err != nil || hcfg.CloseTimeout != DefaultCloseTimeout {
		t.Fatalf("HubConfig: %v, CloseTimeout %v", err, hcfg.CloseTimeout)
	}
}

// Close while the application's code of a connection being established
// (the node's Dialer, VerifyOptions.Revoked of the node or the hub) runs,
// and returns within Close's bound: Close waits for it and returns once it
// did. The connection is then closed, unverified or unanswered: nothing is
// sent on it, it is not refused (FactRefused) or admitted, and nothing is
// abandoned.
func TestCloseDuringEstablishment(t *testing.T) {
	// revokedOnce holds the second call of VerifyOptions.Revoked, the
	// verification after the TLS handshake.
	revokedOnce := func(g *gated) func(*x509.Certificate, *x509.Certificate) bool {
		var calls atomic.Int32
		return func(*x509.Certificate, *x509.Certificate) bool {
			if calls.Add(1) == 2 {
				g.hold()
			}
			return false
		}
	}
	for _, tc := range []struct {
		name string
		// start starts a node or hub whose code named blocks on g. It
		// returns its Close and Abandoned, and ended, which checks the end
		// of the connection.
		start func(t *testing.T, p pki, g *gated, f *facts) (close func() error, abandoned func() Abandonment, ended func(t *testing.T))
	}{
		{"node, the Dialer", func(t *testing.T, p pki, g *gated, f *facts) (func() error, func() Abandonment, func(*testing.T)) {
			conn := newStuckConn()
			var revoked atomic.Int32
			cfg := boundedNodeConfig(p, dialerFunc(func(context.Context, DialRequest) (Conn, error) {
				g.hold()
				return conn, nil
			}))
			cfg.Verify.Revoked = func(*x509.Certificate, *x509.Certificate) bool { revoked.Add(1); return false }
			cfg.Observer = f.observe
			n := mustNode(t, cfg)
			return n.Close, n.Abandoned, func(t *testing.T) {
				<-conn.done
				if conn.written != nil || revoked.Load() != 0 || n.LateConnections() != 0 {
					t.Fatalf("%d messages written, Revoked called %d times, %d late connections", len(conn.written), revoked.Load(), n.LateConnections())
				}
			}
		}},
		{"node, VerifyOptions.Revoked", func(t *testing.T, p pki, g *gated, f *facts) (func() error, func() Abandonment, func(*testing.T)) {
			hub, d := newScript(t, p.hubTLS())
			cfg := boundedNodeConfig(p, d)
			cfg.Verify.Revoked = revokedOnce(g)
			cfg.Observer = f.observe
			n := mustNode(t, cfg)
			a := hub.next()
			return n.Close, n.Abandoned, func(t *testing.T) {
				<-a.conn.Closed()
				if b, err := a.conn.ReadMessage(context.Background()); err == nil {
					t.Fatalf("message % X sent", b)
				}
			}
		}},
		{"hub, VerifyOptions.Revoked", func(t *testing.T, p pki, g *gated, f *facts) (func() error, func() Abandonment, func(*testing.T)) {
			l := newPipeListener()
			cfg := boundedHubConfig(p, l)
			cfg.Verify.Revoked = revokedOnce(g)
			cfg.Observer = f.observe
			h := mustHub(t, cfg)
			ncfg, _ := testTLS(p.nodeTLS())
			c, err := l.dial(ncfg, SubprotocolHub)
			if err != nil {
				t.Fatal(err)
			}
			return h.Close, h.Abandoned, func(t *testing.T) {
				<-c.Closed()
				if b, err := c.ReadMessage(context.Background()); err == nil {
					t.Fatalf("message % X sent", b)
				}
				if conns := h.Connections(); len(conns) != 0 {
					t.Fatalf("connections %+v", conns)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newGated()
				var f facts
				closeFn, abandoned, ended := tc.start(t, newPKI(t), g, &f)
				<-g.entered
				type result struct {
					err error
					d   time.Duration
				}
				closed := make(chan result, 1)
				go func() {
					start := time.Now()
					err := closeFn()
					closed <- result{err, time.Since(start)}
				}()
				synctest.Wait()
				select {
				case r := <-closed:
					t.Fatalf("Close returned (%v) while the code ran", r.err)
				default:
				}
				close(g.release)
				if r := <-closed; r.err != nil || r.d != 0 {
					t.Fatalf("Close: %v after %v, want nil once the code returned, at once", r.err, r.d)
				}
				g.closed.Store(true)
				ended(t)
				if got := abandoned(); got != (Abandonment{}) {
					t.Fatalf("Abandoned %+v, want none", got)
				}
				if r, a := f.of(FactRefused), f.of(FactAdmitted); len(r) != 0 || len(a) != 0 {
					t.Fatalf("refused %+v, admitted %+v", r, a)
				}
				synctest.Wait()
				if left := libraryGoroutines(); left != "" || g.late.Load() != 0 {
					t.Fatalf("%d late calls; goroutines of package sc after Close:\n%s", g.late.Load(), left)
				}
			})
		})
	}
}
