// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/group"
)

// Rows C4 and L1 to L3 of the lifecycle and callback evidence (TESTING.md)
// for Node and Hub. Close may be called from the application's code that
// the node or hub runs on its own goroutines: the observer, Admit, the
// Dialer. It returns, and so does a second Close. Close joins the
// library's goroutines (connector, reader, heartbeat, idle timer, writer,
// serve, accept loop): none is left once it returns. The tests run in a
// testing/synctest bubble: a deadlock fails the test, and timeouts pass on
// the bubble's clock.

// libraryGoroutines returns the stacks of the goroutines that run a
// function of package sc, "" when there is none. Package sc's goroutines
// are the node's and the hub's: the test's own (the scripted hub, the test
// node ends) run functions of the test and of sctest.
func libraryGoroutines() string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "go-bacnet/sc.(*") && !strings.Contains(g, "_test.go") {
			out = append(out, g)
		}
	}
	return strings.Join(out, "\n\n")
}

// closeOnce returns a function that calls close once, the first time it is
// called, and the channel its result arrives on.
func closeOnce(close func() error) (func(), <-chan error) {
	var once sync.Once
	done := make(chan error, 1)
	return func() { once.Do(func() { done <- close() }) }, done
}

// C4: Node.Close from the observer, on the hub connector (a refusal, the
// connection established) and on the connection's reader (a NAK), and from
// the Dialer, returns; the node's goroutines end, and a second Close
// returns.
func TestNodeCloseFromApplicationCode(t *testing.T) {
	for _, tc := range []struct {
		name string
		// run builds a node, hands it to set, and makes it call call on
		// the named goroutine.
		run func(t *testing.T, call func(), set func(*Node))
	}{
		{"observer on the connector, refused", func(t *testing.T, call func(), set func(*Node)) {
			p := newPKI(t)
			hub, d := newScript(t, p.hubTLS())
			hub.fail.Store(primaryURI, errors.New("hub down"))
			cfg := nodeConfig(p, d, nil)
			cfg.Observer = func(f Fact) {
				if f.Kind == FactRefused {
					call()
				}
			}
			set(mustNode(t, cfg))
		}},
		{"observer on the connector, admitted", func(t *testing.T, call func(), set func(*Node)) {
			p := newPKI(t)
			hub, d := newScript(t, p.hubTLS())
			cfg := nodeConfig(p, d, nil)
			cfg.Observer = func(f Fact) {
				if f.Kind == FactAdmitted {
					call()
				}
			}
			set(mustNode(t, cfg))
			a := hub.next()
			accept(t, a.conn)
			done := respond(a.conn)
			t.Cleanup(func() { a.conn.Abort(); <-done })
		}},
		{"observer on the reader", func(t *testing.T, call func(), set func(*Node)) {
			p := newPKI(t)
			hub, d := newScript(t, p.hubTLS())
			cfg := nodeConfig(p, d, nil)
			cfg.Observer = func(f Fact) {
				if f.Kind == FactNAKReceived {
					call()
				}
			}
			n := mustNode(t, cfg)
			set(n)
			a := hub.next()
			accept(t, a.conn)
			if err := n.WaitConnected(context.Background()); err != nil {
				t.Fatal(err)
			}
			nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionHeartbeatRequest, Code: bvlcsc.ResultNAK, ErrorClass: 7, ErrorCode: 1}.Append(nil)
			done := respond(a.conn)
			write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: 1, Payload: nak})
			t.Cleanup(func() { a.conn.Abort(); <-done })
		}},
		{"Dialer on the connector", func(t *testing.T, call func(), set func(*Node)) {
			p := newPKI(t)
			cfg := nodeConfig(p, dialerFunc(func(context.Context, DialRequest) (Conn, error) {
				call()
				return nil, errors.New("closed")
			}), nil)
			set(mustNode(t, cfg))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var node *Node
				ready := make(chan struct{})
				call, closed := closeOnce(func() error { <-ready; return node.Close() })
				tc.run(t, call, func(n *Node) { node = n; close(ready) })
				if err := <-closed; err != nil {
					t.Fatalf("Close: %v", err)
				}
				if err := node.Close(); err != nil {
					t.Fatalf("second Close: %v", err)
				}
				if err := node.WaitConnected(context.Background()); !errors.Is(err, ErrClosed) {
					t.Fatalf("WaitConnected after Close: %v", err)
				}
				synctest.Wait()
				if left := libraryGoroutines(); left != "" {
					t.Fatalf("goroutines of the node after Close:\n%s", left)
				}
			})
		})
	}
}

// dialerFunc is a Dialer of a function.
type dialerFunc func(context.Context, DialRequest) (Conn, error)

func (f dialerFunc) Dial(ctx context.Context, r DialRequest) (Conn, error) { return f(ctx, r) }

// C4: Hub.Close from Admit and from the observer, on the accept loop (a
// connection over MaxConnections) and on a connection's serve goroutine
// (admitted), returns; the hub's goroutines end, and a second Close
// returns.
func TestHubCloseFromApplicationCode(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, call func(), set func(*Hub))
	}{
		{"Admit on the serve goroutine", func(t *testing.T, call func(), set func(*Hub)) {
			p := newPKI(t)
			l := newPipeListener()
			cfg := hubConfig(p, l, nil)
			cfg.Admit = func(context.Context, ConnInfo) error { call(); return nil }
			set(mustHub(t, cfg))
			ncfg, _ := testTLS(p.nodeTLS())
			c, err := l.dial(ncfg, SubprotocolHub)
			if err != nil {
				t.Fatal(err)
			}
			write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 0x7001,
				Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(vmacA), DeviceUUID: uuidN(1), MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
			// Admit allowed after Close began: the connection ends
			// without a Connect-Accept.
			if b, err := c.ReadMessage(context.Background()); err == nil {
				t.Errorf("answer % X after Close from Admit", b)
			}
		}},
		{"observer on the serve goroutine, admitted", func(t *testing.T, call func(), set func(*Hub)) {
			p := newPKI(t)
			l := newPipeListener()
			cfg := hubConfig(p, l, nil)
			cfg.Observer = func(f Fact) {
				if f.Kind == FactAdmitted {
					call()
				}
			}
			set(mustHub(t, cfg))
			ncfg, _ := testTLS(p.nodeTLS())
			c, err := l.dial(ncfg, SubprotocolHub)
			if err != nil {
				t.Fatal(err)
			}
			write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 0x7001,
				Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(vmacA), DeviceUUID: uuidN(1), MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
			// The Connect-Accept is queued before the fact. The observer
			// runs on the hub's delivery goroutine, not on the
			// connection's: Close from it disconnects the node as any
			// Close does.
			for {
				b, err := c.ReadMessage(context.Background())
				if err != nil {
					break
				}
				if m, _ := bvlcsc.Parse(b, bacnet.DecodeLimits{}); m.Function != bvlcsc.FunctionConnectAccept && m.Function != bvlcsc.FunctionDisconnectRequest {
					t.Errorf("message %+v after Close from the observer", m)
				}
			}
		}},
		{"observer on the accept loop, over the limit", func(t *testing.T, call func(), set func(*Hub)) {
			p := newPKI(t)
			l := newPipeListener()
			cfg := hubConfig(p, l, nil)
			cfg.MaxConnections = 1
			cfg.Observer = func(f Fact) {
				if f.Kind == FactLimit && errors.Is(f.Err, ErrTooManyConnections) {
					call()
				}
			}
			set(mustHub(t, cfg))
			a := mustJoin(t, l, p, vmacA, uuidN(1))
			done := a.answerClose()
			ncfg, _ := testTLS(p.nodeTLS())
			b, err := l.dial(ncfg, SubprotocolHub)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { a.c.Abort(); b.Abort(); <-done })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var hub *Hub
				ready := make(chan struct{})
				call, closed := closeOnce(func() error { <-ready; return hub.Close() })
				tc.run(t, call, func(h *Hub) { hub = h; close(ready) })
				if err := <-closed; err != nil {
					t.Fatalf("Close: %v", err)
				}
				if err := hub.Close(); err != nil {
					t.Fatalf("second Close: %v", err)
				}
				synctest.Wait()
				if left := libraryGoroutines(); left != "" {
					t.Fatalf("goroutines of the hub after Close:\n%s", left)
				}
			})
		})
	}
}

// L3: Close joins the hub connection's reader. An observer that waits on
// the reader (a NAK) holds Close past the disconnect wait timeout; once it
// returns, within CloseTimeout, Close returns and no goroutine of the node
// is left. Up to v0.20.0 Close returned while the reader still ran the
// observer. Past CloseTimeout Close stops waiting (close_bounded_test.go).
func TestNodeCloseJoinsTheReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		gate := make(chan struct{})
		entered := make(chan struct{})
		cfg := nodeConfig(p, d, nil)
		cfg.DisconnectWait = time.Second
		cfg.Observer = func(f Fact) {
			if f.Kind == FactNAKReceived {
				close(entered)
				<-gate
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
		<-entered
		closed := make(chan error, 1)
		go func() { closed <- n.Close() }()
		time.Sleep(2 * cfg.DisconnectWait) // virtual: the connector has ended the connection
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatalf("Close returned (%v) while the reader runs the observer:\n%s", err, libraryGoroutines())
		default:
		}
		close(gate)
		if err := <-closed; err != nil {
			t.Fatalf("Close: %v", err)
		}
		synctest.Wait()
		if left := libraryGoroutines(); left != "" {
			t.Fatalf("goroutines of the node after Close:\n%s", left)
		}
		a.conn.Abort()
		<-done
	})
}

// L3: Hub.Close joins each connection's reader, idle timer and writer: an
// observer that waits on a connection's reader (a NAK) holds Close; once it
// returns, within CloseTimeout, Close returns and no goroutine of the hub
// is left. Up to v0.20.0 Close returned while the reader still ran the
// observer. Past CloseTimeout Close stops waiting (close_bounded_test.go).
func TestHubCloseJoinsTheReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		gate := make(chan struct{})
		entered := make(chan struct{})
		cfg := hubConfig(p, l, nil)
		cfg.DisconnectWait = time.Second
		cfg.Observer = func(f Fact) {
			if f.Kind == FactNAKReceived {
				close(entered)
				<-gate
			}
		}
		h := mustHub(t, cfg)
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionHeartbeatRequest, Code: bvlcsc.ResultNAK, ErrorClass: 7, ErrorCode: 1}.Append(nil)
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: 1, Payload: nak})
		<-entered
		done := a.answerClose()
		closed := make(chan error, 1)
		go func() { closed <- h.Close() }()
		time.Sleep(2 * cfg.DisconnectWait) // virtual: the serve goroutine has ended the connection
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatalf("Close returned (%v) while the reader runs the observer:\n%s", err, libraryGoroutines())
		default:
		}
		close(gate)
		if err := <-closed; err != nil {
			t.Fatalf("Close: %v", err)
		}
		synctest.Wait()
		if left := libraryGoroutines(); left != "" {
			t.Fatalf("goroutines of the hub after Close:\n%s", left)
		}
		a.c.Abort()
		<-done
	})
}

// oneConn is an Acceptor that returns c once, then fails.
type oneConn struct{ c Conn }

func (a *oneConn) Accept(context.Context) (Conn, error) {
	if a.c == nil {
		return nil, errors.New("closed")
	}
	c := a.c
	a.c = nil
	return c, nil
}
func (a *oneConn) Close() error { return nil }
func (a *oneConn) Addr() string { return "one" }

// Once Close has begun, no goroutine is started: the writer of a new
// connection, the serve goroutine of an accepted one, the goroutine that
// ends a replaced one or a replaced failover connection. What they would
// have done is done at once, without a Disconnect-Request.
func TestNothingStartedAfterClose(t *testing.T) {
	t.Run("writer", func(t *testing.T) {
		var g group.Group
		g.Stop()
		p := newPeer(newStuckConn(), ConnInfo{}, 1, time.Hour, &g)
		select {
		case <-p.writerDone:
		default:
			t.Fatal("writerDone open without a writer")
		}
		p.end(nil)
	})
	t.Run("serve", func(t *testing.T) {
		c := newStuckConn()
		var f facts
		h := &Hub{acc: &oneConn{c: c}, slots: make(chan struct{}, 1), obs: observer{fn: f.observe}}
		h.ctx, h.cancel = context.WithCancel(context.Background())
		defer h.cancel()
		h.gr.Stop()
		h.accept()
		select {
		case <-c.done:
		default:
			t.Fatal("the accepted connection is open")
		}
		if len(h.slots) != 0 {
			t.Fatal("the connection's slot is held")
		}
	})
	t.Run("replaced connection", func(t *testing.T) {
		h := &Hub{}
		h.gr.Stop()
		old := newPeer(newStuckConn(), ConnInfo{}, 1, time.Hour, nil)
		h.replace(old)
		if err := old.reason(); !errors.Is(err, ErrReplaced) {
			t.Fatalf("replaced connection ended with %v", err)
		}
	})
	t.Run("replaced failover connection", func(t *testing.T) {
		var f facts
		n := &Node{obs: observer{fn: f.observe}}
		n.gr.Stop()
		p := newPeer(newStuckConn(), ConnInfo{}, 1, time.Hour, nil)
		n.retire(p)
		if err := p.reason(); err != nil || !f.has(FactClosed, nil) {
			t.Fatalf("failover connection ended with %v, facts %+v", err, f.of(FactClosed))
		}
	})
}

// L2: Close from two goroutines. Both return, and no goroutine of the node
// or the hub is left.
func TestNodeAndHubCloseFromTwoGoroutines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		h := mustHub(t, hubConfig(p, l, nil))
		cfg := nodeConfig(p, l, nil)
		n := mustNode(t, cfg)
		if err := n.WaitConnected(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, closer := range []func() error{n.Close, h.Close} {
			errs := make(chan error, 2)
			for range 2 {
				go func() { errs <- closer() }()
			}
			for range 2 {
				if err := <-errs; err != nil {
					t.Fatalf("Close: %v", err)
				}
			}
		}
		synctest.Wait()
		if left := libraryGoroutines(); left != "" {
			t.Fatalf("goroutines after Close:\n%s", left)
		}
	})
}
