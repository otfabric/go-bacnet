// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/client"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
	"github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
)

// wrapped is an application's transport around a node.
type wrapped struct{ *Node }

func (w wrapped) Close() error { return w.Node.Close() }

// owner is a client or server that owns a node as its transport.
type owner struct {
	close     func() error
	abandoned func() int
}

// owners make a client and a server over tr; callback, when set, is what
// their observer does, and the second result makes the observer run once.
var owners = map[string]func(t *testing.T, tr bip.Transport, callback func(), hub *sctest.Conn) (owner, func()){
	"client": func(t *testing.T, tr bip.Transport, callback func(), _ *sctest.Conn) (owner, func()) {
		opts := []client.Option{client.WithTransport(tr), client.WithCloseTimeout(20 * time.Second)}
		if callback != nil {
			opts = append(opts, client.WithAllowedUnconfirmedServices(), client.WithObserver(func(client.Fact) { callback() }))
		}
		c, err := client.New(opts...)
		if err != nil {
			t.Fatal(err)
		}
		return owner{c.Close, func() int { return c.Abandoned().Running }}, func() {
			// Not among the allowed services: refused, a fact.
			_ = c.SendWhoIs(context.Background(), vmacA.Endpoint(), true, client.DiscoveryOptions{})
		}
	},
	"server": func(t *testing.T, tr bip.Transport, callback func(), hub *sctest.Conn) (owner, func()) {
		dev, err := object.NewDevice(object.DeviceConfig{Instance: 4100, Name: "sc-server", VendorID: 999, VendorName: "otfabric",
			ModelName: "go-bacnet", FirmwareRevision: "test", ApplicationSoftwareVersion: "test"})
		if err != nil {
			t.Fatal(err)
		}
		opts := []server.Option{server.WithTransport(tr), server.WithCloseTimeout(20 * time.Second)}
		if callback != nil {
			opts = append(opts, server.WithObserver(func(server.Fact) { callback() }))
		}
		s, err := server.New(dev, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return owner{s.Close, func() int { return s.Abandoned().Running }}, func() {
			// An NPDU of another protocol version: malformed, a fact.
			write(t, hub, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1,
				HasOrigin: true, Origin: bvlcsc.VMAC(vmacA), Payload: []byte{9, 0, 0x10, 0x08}})
		}
	},
}

// hubLog plays the hub on c: it records the functions it receives and
// answers a Disconnect-Request after delay; never when delay is negative.
type hubLog struct {
	mu   sync.Mutex
	got  []bvlcsc.Function
	done chan struct{}
}

func logHub(c *sctest.Conn, delay time.Duration) *hubLog {
	l := &hubLog{done: make(chan struct{})}
	go func() {
		defer close(l.done)
		for {
			b, err := c.ReadMessage(context.Background())
			if err != nil {
				return
			}
			f := bvlcsc.Function(b[0])
			l.mu.Lock()
			l.got = append(l.got, f)
			l.mu.Unlock()
			if f != bvlcsc.FunctionDisconnectRequest || delay < 0 {
				continue
			}
			time.Sleep(delay)
			ack, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: uint16(b[2])<<8 | uint16(b[3])})
			_ = c.WriteMessage(context.Background(), ack)
		}
	}()
	return l
}

func (l *hubLog) disconnects() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, f := range l.got {
		if f == bvlcsc.FunctionDisconnectRequest {
			n++
		}
	}
	return n
}

// Close of a client or server over a node, also inside a transport of the
// application, disconnects from the hub as the node's own Close does
// (AB.6.2.2): a Disconnect-Request, and the wait for its answer up to the
// disconnect wait timeout.
func TestCloseOverNodeDisconnects(t *testing.T) {
	for name, newOwner := range owners {
		for _, tc := range []struct {
			name  string
			delay time.Duration
			wrap  bool
			want  time.Duration
		}{
			{"answered", time.Second, false, time.Second},
			{"answered, wrapped transport", time.Second, true, time.Second},
			{"not answered", -1, false, 3 * time.Second},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := newPKI(t)
					hub, d := newScript(t, p.hubTLS())
					var f facts
					cfg := nodeConfig(p, d, &f)
					cfg.DisconnectWait = 3 * time.Second
					n := mustNode(t, cfg)
					a := hub.next()
					accept(t, a.conn)
					_ = n.WaitConnected(context.Background())
					var tr bip.Transport = n
					if tc.wrap {
						tr = wrapped{n}
					}
					o, _ := newOwner(t, tr, nil, a.conn)
					l := logHub(a.conn, tc.delay)
					start := time.Now()
					if err := o.close(); err != nil {
						t.Errorf("Close: %v", err)
					}
					if d := time.Since(start); d != tc.want {
						t.Errorf("Close took %v, want %v", d, tc.want)
					}
					synctest.Wait()
					if got := l.disconnects(); got != 1 {
						t.Errorf("%d Disconnect-Requests, want 1", got)
					}
					if cl := f.of(FactClosed); len(cl) != 1 || cl[0].Err != nil {
						t.Errorf("closed %+v", cl)
					}
					if r := o.abandoned() + n.Abandoned().Running; r != 0 {
						t.Errorf("%d abandoned", r)
					}
					a.conn.Abort()
					<-l.done
				})
			})
		}
	}
}

// Close of a client or server over a node, called from the application's
// code that the client or server runs, does not wait for the hub: the node
// ends the connection at once.
func TestCloseOverNodeFromCallback(t *testing.T) {
	for name, newOwner := range owners {
		for _, wrap := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p := newPKI(t)
					hub, d := newScript(t, p.hubTLS())
					n := mustNode(t, nodeConfig(p, d, nil))
					a := hub.next()
					accept(t, a.conn)
					_ = n.WaitConnected(context.Background())
					var tr bip.Transport = n
					if wrap {
						tr = wrapped{n}
					}
					var o owner
					call, closed := closeOnce(func() error { return o.close() })
					o, trigger := newOwner(t, tr, call, a.conn)
					l := logHub(a.conn, -1)
					start := time.Now()
					trigger()
					if err := <-closed; err != nil {
						t.Errorf("Close: %v", err)
					}
					if d := time.Since(start); d != 0 {
						t.Errorf("Close took %v", d)
					}
					synctest.Wait()
					if got := l.disconnects(); got != 0 {
						t.Errorf("%d Disconnect-Requests, want none", got)
					}
					if r := o.abandoned() + n.Abandoned().Running; r != 0 {
						t.Errorf("%d abandoned after the callback returned", r)
					}
					a.conn.Abort()
					<-l.done
				})
			})
		}
	}
}

// reentrantAcceptor is an Acceptor whose Close closes the hub it serves.
type reentrantAcceptor struct {
	*pipeListener
	hub *Hub
}

func (l *reentrantAcceptor) Listen(r ListenRequest) (Acceptor, error) {
	_, err := l.pipeListener.Listen(r)
	return l, err
}

func (l *reentrantAcceptor) Close() error {
	first := false
	l.once.Do(func() { first = true; close(l.closed) })
	if first {
		return l.hub.Close()
	}
	return nil
}

// Hub.Close called from the Acceptor's Close, which the hub's Close runs,
// does not wait for the nodes: the connections end at once.
func TestHubCloseFromAcceptorClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := &reentrantAcceptor{pipeListener: newPipeListener()}
		cfg := hubConfig(p, l.pipeListener, nil)
		cfg.Listener = l
		l.hub = mustHub(t, cfg)
		a := mustJoin(t, l.pipeListener, p, vmacA, uuidN(1)) // never answers
		start := time.Now()
		if err := l.hub.Close(); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if d := time.Since(start); d != 0 {
			t.Fatalf("Close took %v", d)
		}
		a.c.Abort()
	})
}
