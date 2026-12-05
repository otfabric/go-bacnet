// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// holdConn is a Conn whose method named hold blocks, the first time it is
// called, until released, whatever its context does.
type holdConn struct {
	Conn
	h *holder
}

// holder blocks the first call of the method it names until release is
// closed.
type holder struct {
	name    string
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func newHolder(name string) *holder {
	return &holder{name: name, entered: make(chan struct{}), release: make(chan struct{})}
}

// at blocks when name is the held method, the first time; it reports
// whether it did.
func (h *holder) at(name string) bool {
	if h == nil || name != h.name {
		return false
	}
	first := false
	h.once.Do(func() { first = true; close(h.entered) })
	if first {
		<-h.release
	}
	return first
}

func (c holdConn) ReadMessage(ctx context.Context) ([]byte, error) {
	c.h.at("ReadMessage")
	return c.Conn.ReadMessage(ctx)
}

func (c holdConn) ConnectionState() tls.ConnectionState {
	c.h.at("ConnectionState")
	return c.Conn.ConnectionState()
}

func (c holdConn) RemoteAddr() string {
	c.h.at("RemoteAddr")
	return c.Conn.RemoteAddr()
}

func (c holdConn) Abort() {
	c.h.at("Abort")
	c.Conn.Abort()
}

// holdDialer is a Dialer whose Dial, or one method of the connection it
// opens, blocks once (holder).
type holdDialer struct {
	d Dialer
	h *holder
}

func (d holdDialer) Dial(ctx context.Context, r DialRequest) (Conn, error) {
	if d.h.at("Dial") {
		ctx = context.Background() // a Dialer that ignores its context
	}
	c, err := d.d.Dial(ctx, r)
	if err != nil {
		return nil, err
	}
	return holdConn{Conn: c, h: d.h}, nil
}

// The hub connector never waits for the application's code longer than the
// connect wait timeout: a Dialer, or a method of the connection it opened,
// that does not return refuses the connection at the timeout
// (ErrConnectWait), counted in Abandoned until it returns. Meanwhile the
// node opens no other connection (ErrConnectorBusy), so that one such call
// holds no more than one goroutine. A connection the Dialer returns late
// is aborted on arrival and counted (LateConnections); then the node
// connects again. Before, the connector waited for that code without a
// bound: the node never connected again, and its Close abandoned the
// connector.
func TestConnectorBoundsTheApplicationCode(t *testing.T) {
	for _, tc := range []struct {
		method string
		late   uint64
	}{
		{"Dial", 1},
		{"ConnectionState", 1},
		{"ReadMessage", 0},
	} {
		t.Run(tc.method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				hub, d := newScript(t, p.hubTLS())
				h := newHolder(tc.method)
				var released sync.Once
				release := func() { released.Do(func() { close(h.release) }) }
				defer release()
				var f facts
				cfg := nodeConfig(p, holdDialer{d: d, h: h}, &f)
				cfg.ConnectWait = time.Second
				n := mustNode(t, cfg)
				<-h.entered
				time.Sleep(1500 * time.Millisecond)
				synctest.Wait()
				if !f.has(FactRefused, ErrConnectWait) {
					t.Fatalf("no refusal at the connect wait timeout: %+v", f.of(FactRefused))
				}
				// The reconnect timeout passes: the next attempt opens
				// nothing while the held call runs.
				time.Sleep(2 * time.Second)
				synctest.Wait()
				if !f.has(FactRefused, ErrConnectorBusy) {
					t.Fatalf("no refusal while the call runs: %+v", f.of(FactRefused))
				}
				if a := n.Abandoned(); a.Running != 1 || a.Total != 1 {
					t.Fatalf("Abandoned while the call runs: %+v, want 1 running of 1", a)
				}
				release()
				synctest.Wait()
				if a := n.Abandoned(); a.Running != 0 || a.Total != 1 {
					t.Fatalf("Abandoned once it returned: %+v, want 0 running of 1", a)
				}
				if got := n.LateConnections(); got != tc.late {
					t.Fatalf("LateConnections %d, want %d", got, tc.late)
				}
				// The connections opened so far end; the next attempt
				// connects.
				for drained := false; !drained; {
					select {
					case a := <-hub.conns:
						a.conn.Abort()
					default:
						drained = true
					}
				}
				a := hub.next()
				accept(t, a.conn)
				if err := n.WaitConnected(context.Background()); err != nil {
					t.Fatal(err)
				}
				closeNode(t, n, a.conn)
			})
		})
	}
}

// A connection the node refuses is aborted on a goroutine of its own,
// within the connect wait timeout: an Abort that does not return leaves
// the connector free, counted in Abandoned.
func TestConnectorBoundsAbort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		h := newHolder("Abort")
		defer close(h.release)
		var f facts
		cfg := nodeConfig(p, holdDialer{d: d, h: h}, &f)
		cfg.ConnectWait = time.Second
		// A hub that does not answer the Connect-Request: the connection
		// is refused at the connect wait timeout and aborted, which
		// holds; the connector stops waiting for it at the next.
		n := mustNode(t, cfg)
		first := hub.next()
		<-h.entered
		time.Sleep(2500 * time.Millisecond)
		synctest.Wait()
		if !f.has(FactRefused, ErrConnectWait) {
			t.Fatalf("no refusal: %+v", f.of(FactRefused))
		}
		if a := n.Abandoned(); a.Running != 1 || a.Total != 1 {
			t.Fatalf("Abandoned while Abort runs: %+v, want 1 running of 1", a)
		}
		first.conn.Abort()
		if err := n.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

// fakeConn is a Conn of the hub's tests: it reads nothing until it ends,
// and names itself as its remote address.
type fakeConn struct {
	name string
	h    *holder
	once sync.Once
	done chan struct{}
}

func newFakeConn(name string, h *holder) *fakeConn {
	return &fakeConn{name: name, h: h, done: make(chan struct{})}
}

func (c *fakeConn) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, errors.New("closed")
	}
}
func (c *fakeConn) WriteMessage(context.Context, []byte) error { return nil }
func (c *fakeConn) Close() error                               { c.Abort(); return nil }
func (c *fakeConn) Abort() {
	c.h.at("Abort")
	c.once.Do(func() { close(c.done) })
}
func (c *fakeConn) Subprotocol() string                  { return "" }
func (c *fakeConn) ConnectionState() tls.ConnectionState { return tls.ConnectionState{} }
func (c *fakeConn) RemoteAddr() string {
	c.h.at("RemoteAddr")
	return c.name
}

// chanListener accepts the connections sent on conns.
type chanListener struct {
	conns  chan Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{conns: make(chan Conn), closed: make(chan struct{})}
}

func (l *chanListener) Listen(ListenRequest) (Acceptor, error) { return l, nil }
func (l *chanListener) Accept(ctx context.Context) (Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, errors.New("closed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (l *chanListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (l *chanListener) Addr() string { return "chan" }

// The hub's accept loop calls none of a connection's methods: one whose
// RemoteAddr does not return holds only its own serve goroutine, and the
// connections over MaxConnections are aborted by the hub's closer, which
// reports each with its remote address (FactLimit). One whose Abort does
// not return holds the closer: those refused meanwhile wait for it, up to
// RefusedQueue; the hub leaves the others open, counted (RefusedUnclosed),
// and reports them at once. Before, the accept loop called both methods
// itself: one that did not return stopped every accept.
func TestHubAcceptLoopRunsNoConnMethod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newChanListener()
		var f facts
		cfg := hubConfig(p, nil, &f)
		cfg.Listener = l
		cfg.MaxConnections = 1
		h := mustHub(t, cfg)
		held := newHolder("RemoteAddr")
		l.conns <- newFakeConn("held", held)
		<-held.entered
		send := func(c Conn) {
			select {
			case l.conns <- c:
			case <-time.After(time.Minute):
				t.Fatal("the accept loop does not accept")
			}
		}
		send(newFakeConn("over", nil))
		synctest.Wait()
		limits := f.of(FactLimit)
		if len(limits) != 1 || limits[0].Conn.RemoteAddr != "over" || !errors.Is(limits[0].Err, ErrTooManyConnections) {
			t.Fatalf("FactLimit %+v, want one for \"over\"", limits)
		}
		// An Abort that does not return holds the closer.
		stuck := newHolder("Abort")
		send(newFakeConn("stuck", stuck))
		<-stuck.entered
		for i := range RefusedQueue + 3 {
			send(newFakeConn(fmt.Sprint(i), nil))
		}
		synctest.Wait()
		if n := h.RefusedUnclosed(); n != 3 {
			t.Fatalf("RefusedUnclosed %d, want 3", n)
		}
		if n := len(f.of(FactLimit)); n != 1+3 {
			t.Fatalf("%d FactLimit, want 4: the first and the three left open", n)
		}
		close(stuck.release)
		synctest.Wait()
		if n := len(f.of(FactLimit)); n != 1+3+1+RefusedQueue {
			t.Fatalf("%d FactLimit once the closer went on, want %d", n, 1+3+1+RefusedQueue)
		}
		close(held.release)
		var closed atomic.Bool
		go func() { _ = h.Close(); closed.Store(true) }()
		synctest.Wait()
		if !closed.Load() {
			t.Fatal("Close did not return")
		}
	})
}

// Close while the hub's closer is held by an Abort that does not return:
// Close stops waiting for it at its bound (Abandoned). Once that Abort
// returns, the closer aborts none of the connections still waiting for
// it: they are left open, counted (RefusedUnclosed), and the closer ends.
// Nothing is reported once Close stopped waiting.
func TestHubCloserLeavesTheRefusedOnceAbandoned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newChanListener()
		var f facts
		cfg := hubConfig(p, nil, &f)
		cfg.Listener = l
		cfg.MaxConnections = 1
		cfg.DisconnectWait = boundedDisconnectWait
		cfg.CloseTimeout = boundedCloseTimeout
		h := mustHub(t, cfg)
		// The connection slot is held by a RemoteAddr that does not
		// return; the closer by an Abort that does not.
		held := newHolder("RemoteAddr")
		l.conns <- newFakeConn("held", held)
		<-held.entered
		stuck := newHolder("Abort")
		l.conns <- newFakeConn("stuck", stuck)
		<-stuck.entered
		var waiting []*fakeConn
		for i := range 3 {
			c := newFakeConn(fmt.Sprint(i), nil)
			waiting = append(waiting, c)
			l.conns <- c
		}
		synctest.Wait()
		if d := timedClose(t, h.Close); d != closeBound {
			t.Fatalf("Close took %v, want %v", d, closeBound)
		}
		if got := h.Abandoned(); got != (Abandonment{Running: 2, Total: 2}) {
			t.Fatalf("Abandoned %+v, want the RemoteAddr and the Abort", got)
		}
		close(stuck.release)
		synctest.Wait()
		for _, c := range waiting {
			select {
			case <-c.done:
				t.Fatalf("connection %s aborted after Close stopped waiting", c.name)
			default:
			}
		}
		if n := h.RefusedUnclosed(); n != uint64(len(waiting)) {
			t.Fatalf("RefusedUnclosed %d, want %d", n, len(waiting))
		}
		// Not reported: the FactLimit of the Abort that returned, and the
		// Abort not made of the next connection.
		if got := h.Abandoned(); got != (Abandonment{Running: 1, Total: 2, Discarded: 2}) {
			t.Fatalf("Abandoned %+v once the Abort returned", got)
		}
		close(held.release)
		synctest.Wait()
		if left := libraryGoroutines(); left != "" {
			t.Fatalf("goroutines of package sc:\n%s", left)
		}
		if limits := f.of(FactLimit); len(limits) != 0 {
			t.Fatalf("FactLimit %+v reported after Close stopped waiting", limits)
		}
	})
}
