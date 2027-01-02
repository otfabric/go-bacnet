// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// octetPeer is a connection that writes nothing, bounded to limit octets.
func octetPeer(queue int, limit int64) *peer {
	p := newPeer(newStuckConn(), ConnInfo{}, queue, time.Hour, nil)
	p.maxQueued = limit
	return p
}

// A queue takes messages up to its limit of octets, the one being written
// included, and up to its limit of messages.
func TestSendQueueOctets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := octetPeer(8, 100)
		defer p.fail(nil)
		want := func(n int, ok bool) {
			t.Helper()
			if got := p.send(make([]byte, n)); got != ok {
				t.Fatalf("%d octets beside %d: queued %v", n, p.queued.Load(), got)
			}
			synctest.Wait()
		}
		want(60, true) // being written
		want(41, false)
		want(40, true)
		want(1, false)
		if q := p.queued.Load(); q != 100 {
			t.Fatalf("%d octets counted", q)
		}

		// The limit of messages holds too, and counts nothing it refuses.
		q := octetPeer(2, 100)
		defer q.fail(nil)
		for range 3 {
			if !q.send([]byte{1}) {
				t.Fatal("refused")
			}
			synctest.Wait()
		}
		if q.send([]byte{1}) || q.queued.Load() != 3 {
			t.Fatalf("over the limit of messages: %d octets", q.queued.Load())
		}

		// A message over the limit is taken when no other waits.
		r := octetPeer(8, 100)
		defer r.fail(nil)
		if !r.send(make([]byte, 101)) || r.send([]byte{1}) {
			t.Fatal("a long message in an empty queue")
		}
	})
}

// steppedConn writes a message for each value sent on step.
type steppedConn struct {
	*stuckConn
	step chan struct{}
}

func (c *steppedConn) WriteMessage(ctx context.Context, _ []byte) error {
	select {
	case <-c.step:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// What is written leaves the queue.
func TestSendQueueOctetsReleased(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &steppedConn{stuckConn: newStuckConn(), step: make(chan struct{})}
		p := newPeer(c, ConnInfo{}, 8, time.Hour, nil)
		p.maxQueued = 100
		defer p.fail(nil)
		for range 50 {
			if !p.send(make([]byte, 70)) {
				t.Fatal("refused")
			}
			synctest.Wait()
			if p.send(make([]byte, 31)) {
				t.Fatal("over the limit")
			}
			c.step <- struct{}{}
			synctest.Wait()
			if q := p.queued.Load(); q != 0 {
				t.Fatalf("%d octets left", q)
			}
		}
	})
}

// Many senders never exceed the limit, and use it in full.
func TestSendQueueOctetsConcurrent(t *testing.T) {
	p := octetPeer(1000, 64)
	defer p.fail(nil)
	var wg sync.WaitGroup
	var sent atomic.Int64
	for range 16 {
		wg.Go(func() {
			for range 50 {
				if p.send([]byte{1}) {
					sent.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if sent.Load() != 64 || p.queued.Load() != 64 {
		t.Fatalf("%d messages, %d octets", sent.Load(), p.queued.Load())
	}
}

// The default holds DefaultQueue messages with an NPDU of 1497 octets, and
// several of the longest a hub takes by default.
func TestSendQueueBytesDefault(t *testing.T) {
	p := newPKI(t)
	cfg := hubConfig(p, newPipeListener(), nil)
	if _, err := cfg.normalize(); err != nil || cfg.SendQueueBytes != DefaultSendQueueBytes {
		t.Fatalf("%d %v", cfg.SendQueueBytes, err)
	}
	const header = 4 + 6 + 6
	if need := DefaultQueue * (DefaultMaxNPDULength + header); cfg.SendQueueBytes < need {
		t.Fatalf("%d octets for a full queue, the default is %d", need, cfg.SendQueueBytes)
	}
	if cfg.SendQueueBytes < 2*DefaultMaxBVLCLength {
		t.Fatal("the longest messages do not fit")
	}
	cfg = hubConfig(p, newPipeListener(), nil)
	cfg.SendQueueBytes = -1
	if _, err := cfg.normalize(); err == nil {
		t.Fatal("a negative limit was accepted")
	}
}

// TestHubQueueMemory measures what the full queues of nodes that stopped
// reading hold, each with messages of its own of the longest length, and
// compares it with the bound: the limit for each connection.
func TestHubQueueMemory(t *testing.T) {
	const nodes = 64
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	peers := make([]*peer, nodes)
	for i := range peers {
		peers[i] = octetPeer(DefaultQueue, DefaultSendQueueBytes)
		defer peers[i].fail(nil)
	}
	before := heap()
	for _, p := range peers {
		for p.send(make([]byte, DefaultMaxBVLCLength)) {
		}
	}
	used := int64(heap()) - int64(before)
	// The allocator rounds a message of 5705 octets up to 6144.
	const bound = nodes * DefaultSendQueueBytes * 6144 / DefaultMaxBVLCLength
	t.Logf("%d full queues hold %d KiB each; 1024: %d MiB", nodes, used/nodes>>10, used/nodes*1024>>20)
	if used > bound*11/10 || used < nodes*DefaultSendQueueBytes/2 {
		t.Fatalf("%d octets, bound %d", used, int64(bound))
	}
	runtime.KeepAlive(peers)
}

// pausedListener is a pipeListener whose second connection writes nothing
// while paused.
type pausedListener struct {
	*pipeListener
	accepted int
	paused   atomic.Bool
	resume   chan struct{}
}

func (l *pausedListener) Listen(r ListenRequest) (Acceptor, error) {
	_, err := l.pipeListener.Listen(r)
	return l, err
}

func (l *pausedListener) Accept(ctx context.Context) (Conn, error) {
	c, err := l.pipeListener.Accept(ctx)
	if l.accepted++; err != nil || l.accepted != 2 {
		return c, err
	}
	return pausedConn{c, l}, nil
}

type pausedConn struct {
	Conn
	l *pausedListener
}

func (c pausedConn) WriteMessage(ctx context.Context, b []byte) error {
	if c.l.paused.Load() {
		select {
		case <-c.l.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Conn.WriteMessage(ctx, b)
}

// A node that stops reading gets what its queue holds in octets. What does
// not fit is dropped with a FactLimit on its connection, which stays, and
// another node gets everything.
func TestHubDropsOverSendQueueBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		cfg := hubConfig(p, l, &f)
		slow := &pausedListener{pipeListener: l, resume: make(chan struct{})}
		cfg.Listener = slow
		cfg.SendQueueBytes = 3 * DefaultMaxBVLCLength
		h := mustHub(t, cfg)
		defer func() { _ = h.Close() }()
		tc, _ := testTLS(p.nodeTLS())
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		b, _ := joinLimits(t, l, tc, vmacB, uuidN(2), DefaultMaxBVLCLength, 1497)
		c, _ := joinLimits(t, l, tc, vmacC, uuidN(3), DefaultMaxBVLCLength, 1497)
		h.mu.Lock()
		stuck := h.byVMAC[vmacB]
		h.mu.Unlock()
		slow.paused.Store(true)
		// The longest message the hub forwards to one node, as forwarded.
		payload := make([]byte, DefaultMaxBVLCLength-4-6-6)
		const sent = 40
		for i := range uint16(sent) {
			for _, to := range []nodeEnd{b, c} {
				write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: i, HasDest: true, Dest: bvlcsc.VMAC(to.vmac), Payload: payload})
			}
			if m := read(t, c.c); m.MessageID != i || len(m.Payload) != len(payload) {
				t.Fatalf("C got %d, want %d", m.MessageID, i)
			}
			synctest.Wait()
			if q := stuck.queued.Load(); q > int64(cfg.SendQueueBytes) {
				t.Fatalf("%d octets queued", q)
			}
		}
		dropped := f.of(FactLimit)
		for _, d := range dropped {
			if !errors.Is(d.Err, ErrQueueFull) || d.Conn.PeerVMAC != vmacB {
				t.Fatalf("fact %+v", d)
			}
		}
		if len(dropped) != sent-3 || len(h.Connections()) != 3 {
			t.Fatalf("%d dropped, %d connections", len(dropped), len(h.Connections()))
		}
		// B reads again: what was queued arrives in order, and new messages
		// do too.
		slow.paused.Store(false)
		close(slow.resume)
		for i := range sent - len(dropped) {
			if m := read(t, b.c); int(m.MessageID) != i {
				t.Fatalf("B got %d, want %d", m.MessageID, i)
			}
		}
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 999, HasDest: true, Dest: bvlcsc.VMAC(vmacB), Payload: payload})
		if m := read(t, b.c); m.MessageID != 999 {
			t.Fatalf("B got %d after reading again", m.MessageID)
		}
		closeHub(t, h, a, b, c)
	})
}
