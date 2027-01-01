// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// stuckConn is a Conn whose writes block until release is closed or fail
// with werr; reads block until the connection ends.
type stuckConn struct {
	release chan struct{}
	werr    error
	once    sync.Once
	done    chan struct{}
	mu      sync.Mutex
	written [][]byte
}

func newStuckConn() *stuckConn {
	return &stuckConn{release: make(chan struct{}), done: make(chan struct{})}
}

func (c *stuckConn) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, io.EOF
	}
}

func (c *stuckConn) WriteMessage(ctx context.Context, p []byte) error {
	if c.werr != nil {
		return c.werr
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return io.EOF
	case <-c.release:
	}
	c.mu.Lock()
	c.written = append(c.written, p)
	c.mu.Unlock()
	return nil
}

func (c *stuckConn) Close() error                         { c.Abort(); return nil }
func (c *stuckConn) Abort()                               { c.once.Do(func() { close(c.done) }) }
func (c *stuckConn) Subprotocol() string                  { return SubprotocolHub }
func (c *stuckConn) ConnectionState() tls.ConnectionState { return tls.ConnectionState{} }
func (c *stuckConn) RemoteAddr() string                   { return "stuck" }

// failDialer never connects.
type failDialer struct{}

func (failDialer) Dial(context.Context, DialRequest) (Conn, error) {
	return nil, errors.New("unreachable")
}

// isolated returns a node that never connects, with p as its current hub
// connection, for the tests of one function.
func isolated(t *testing.T, f *facts, mod func(*NodeConfig)) *Node {
	t.Helper()
	p := newPKI(t)
	cfg := nodeConfig(p, failDialer{}, f)
	cfg.Reconnect = MaxReconnect
	if mod != nil {
		mod(&cfg)
	}
	return mustNode(t, cfg)
}

func encode(t *testing.T, m bvlcsc.Message) []byte {
	t.Helper()
	b, err := bvlcsc.Append(nil, m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNodeQueues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var f facts
		n := isolated(t, &f, func(c *NodeConfig) { c.SendQueue, c.ReceiveQueue = 1, 1 })
		defer func() { _ = n.Close() }()
		c := newStuckConn()
		p := newPeer(c, ConnInfo{ID: 1}, 1, time.Hour, nil)
		p.peerMaxBVLC, p.peerMaxNPDU = 1600, 1497 // of its Connect-Accept
		n.setCurrent(p, HubPrimary)
		frame, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: npdu})
		ctx := context.Background()
		// One message in the writer, one in the queue, then full.
		for range 2 {
			if err := n.Send(ctx, bip.OutboundPacket{Data: frame}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		err := n.Send(ctx, bip.OutboundPacket{Data: frame})
		synctest.Wait()
		if !errors.Is(err, ErrQueueFull) || !f.has(FactLimit, ErrQueueFull) {
			t.Fatalf("full queue: %v", err)
		}
		// The NAK, the Disconnect-ACK and the Disconnect-Request do not fit
		// either.
		n.handle(p, encode(t, bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, MessageID: 3}))
		synctest.Wait()
		if len(f.of(FactLimit)) != 2 || len(f.of(FactNAKSent)) != 1 {
			t.Fatalf("NAK with a full queue: %+v", f.l)
		}
		n.handle(p, encode(t, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectRequest, MessageID: 4}))
		if !errors.Is(p.reason(), ErrDisconnected) {
			t.Fatalf("ended with %v", p.reason())
		}
		// An ended connection takes nothing.
		if p.send([]byte{1}) {
			t.Fatal("queued on an ended connection")
		}
		if err := n.Send(ctx, bip.OutboundPacket{Data: frame}); !errors.Is(err, ErrNotConnected) {
			t.Fatalf("ended connection: %v", err)
		}
		n.disconnect(p) // returns at once

		// Receiving: one packet waits, the next is dropped.
		q := newPeer(newStuckConn(), ConnInfo{ID: 2, PeerVMAC: hubVMAC}, 1, time.Hour, nil)
		defer q.fail(nil)
		in := encode(t, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 5, Payload: npdu})
		n.handle(q, in)
		n.handle(q, in)
		synctest.Wait()
		if l := f.of(FactLimit); len(l) != 3 || !errors.Is(l[2].Err, ErrQueueFull) {
			t.Fatalf("receive queue: %+v", l)
		}
		// An NPDU no Annex J frame carries, from a Conn that ignores
		// MaxMessage.
		<-n.recv
		huge := make([]byte, 0x10000)
		n.handle(q, encode(t, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 6, Payload: huge[:0xFFFC]}))
		synctest.Wait()
		if l := f.of(FactLimit); len(l) != 4 || !errors.Is(l[3].Err, ErrTooLong) {
			t.Fatalf("oversize: %+v", l)
		}
	})
}

func TestNodeSendRejects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := isolated(t, nil, nil)
		frame, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: npdu})
		dest := VMAC{0x12, 0, 0, 0, 0, 1}.Endpoint()
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		fwd, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionForwardedNPDU, Payload: npdu})
		long, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: make([]byte, DefaultMaxNPDULength+1)})
		cases := []struct {
			name string
			ctx  context.Context
			pkt  bip.OutboundPacket
			want error
		}{
			{"cancelled", cancelled, bip.OutboundPacket{Data: frame, Destination: dest}, context.Canceled},
			{"malformed", context.Background(), bip.OutboundPacket{Data: []byte{0x81}, Destination: dest}, bacnet.ErrMalformed},
			{"function", context.Background(), bip.OutboundPacket{Data: fwd, Destination: dest}, ErrUnsupportedFunction},
			{"too long", context.Background(), bip.OutboundPacket{Data: long, Destination: dest}, ErrTooLong},
			{"not connected", context.Background(), bip.OutboundPacket{Data: frame, Destination: dest}, ErrNotConnected},
		}
		for _, c := range cases {
			if err := n.Send(c.ctx, c.pkt); !errors.Is(err, c.want) {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		for _, ep := range []bip.Endpoint{VMAC{}.Endpoint(), {}} {
			if err := n.Send(context.Background(), bip.OutboundPacket{Data: frame, Destination: ep}); err == nil || !strings.Contains(err.Error(), "not a VMAC") {
				t.Errorf("destination %v: %v", ep, err)
			}
		}
		if _, err := n.Recv(cancelled); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := n.WaitConnected(cancelled); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		_ = n.Close()
	})
}

func TestNodeBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var at []time.Duration
		start := time.Now()
		d := dialFunc(func(context.Context, DialRequest) (Conn, error) {
			mu.Lock()
			at = append(at, time.Since(start))
			mu.Unlock()
			return nil, errors.New("unreachable")
		})
		p := newPKI(t)
		cfg := nodeConfig(p, d, nil)
		cfg.Reconnect = 200 * time.Second
		n := mustNode(t, cfg)
		time.Sleep(2000 * time.Second)
		_ = n.Close()
		want := []time.Duration{0, 200 * time.Second, 600 * time.Second, 1200 * time.Second, 1800 * time.Second}
		if fmt.Sprint(at) != fmt.Sprint(want) {
			t.Fatalf("dialed at %v, want %v", at, want)
		}
	})
}

type dialFunc func(context.Context, DialRequest) (Conn, error)

func (f dialFunc) Dial(ctx context.Context, r DialRequest) (Conn, error) { return f(ctx, r) }

func TestPeerWriteFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newStuckConn()
		c.werr = errors.New("broken pipe")
		p := newPeer(c, ConnInfo{}, 1, time.Hour, nil)
		p.send([]byte{1})
		if err := p.reason(); err != c.werr {
			t.Fatal(err)
		}
		<-p.writerDone
	})
}

func TestNAKFor(t *testing.T) {
	m := bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, MessageID: 7}
	if _, _, ok := nakFor(bvlcsc.Message{Function: bvlcsc.FunctionResult}, 7, 1, 0, ""); ok {
		t.Fatal("NAK for a result")
	}
	if _, _, ok := nakFor(bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, HasDest: true, Dest: bvlcsc.BroadcastVMAC}, 7, 1, 0, ""); ok {
		t.Fatal("NAK for a broadcast")
	}
	if _, _, ok := nakFor(bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, HasOrigin: true}, 7, 1, 0, ""); ok {
		t.Fatal("NAK to an invalid VMAC")
	}
	if b, _, ok := nakFor(m, 7, 1, 0, "details"); !ok || !strings.HasSuffix(string(b), "details") {
		t.Fatal("NAK with details")
	}
	b, e, ok := nakFor(bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, MessageID: 7, HasOrigin: true, Origin: bvlcsc.VMAC{2, 0, 0, 0, 0, 9}}, 7, 45, 0, "")
	r, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
	if !ok || err != nil || !r.HasDest || r.Dest != (bvlcsc.VMAC{2, 0, 0, 0, 0, 9}) || r.MessageID != 7 || e.Code != 45 {
		t.Fatalf("%+v %v %+v", r, err, e)
	}
	if _, _, ok := nakOf(errors.New("other")); ok {
		t.Fatal("NAK for an error not of the codec")
	}
	if _, _, ok := nakOf(fmt.Errorf("wrapped: %w", io.ErrUnexpectedEOF)); ok {
		t.Fatal("NAK for EOF")
	}
}

func TestNewVMACWithoutRandomness(t *testing.T) {
	var f facts
	n := &Node{cfg: NodeConfig{Rand: iotest.ErrReader(errors.New("empty"))}, obs: observer{fn: f.observe}, vmac: VMAC{2, 0, 0, 0, 0, 1}}
	n.newVMAC(ConnInfo{})
	if n.vmac != (VMAC{2, 0, 0, 0, 0, 1}) || len(f.of(FactVMAC)) != 0 {
		t.Fatal("VMAC changed")
	}
}

func TestObserverRobust(t *testing.T) {
	cert := newPKI(t).hub.Cert
	var got Fact
	calls := 0
	obs := observer{fn: func(f Fact) {
		calls++
		got = f
		f.Conn.PeerCertificate.Subject.CommonName = "changed"
		if calls == 1 {
			panic("observer bug")
		}
		runtime.Goexit()
	}}
	obs.observe(Fact{Kind: FactAdmitted, Conn: ConnInfo{PeerCertificate: cert}})
	obs.observe(Fact{Kind: FactAdmitted, Conn: ConnInfo{PeerCertificate: cert}})
	if calls != 2 || got.Conn.PeerCertificate == cert || cert.Subject.CommonName != "hub" {
		t.Fatalf("calls %d, certificate %s", calls, cert.Subject.CommonName)
	}
	observer{}.observe(Fact{})
}
