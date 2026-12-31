// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// writerless returns a CONNECTED peer without a writer, so that what the
// hub queues for it stays in out.
func writerless(v VMAC, queue int) *peer {
	ctx, cancel := context.WithCancel(context.Background())
	return &peer{conn: newStuckConn(), info: ConnInfo{PeerVMAC: v}, ctx: ctx, cancel: cancel,
		out: make(chan outbound, queue), ended: make(chan struct{}), peerMaxBVLC: 1600, peerMaxNPDU: 1497}
}

// register makes the peers connections of h.
func register(h *Hub, ps ...*peer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range ps {
		h.byVMAC[p.info.PeerVMAC] = p
	}
}

// FuzzHubHandle feeds arbitrary messages from a node to the hub function:
// no panic; every message queued for the sender or another node is a
// well-formed BVLC-SC message; what reaches another node carries the
// sender's VMAC as its origin, a destination only when it is a broadcast,
// and is within the Max-BVLC-Length that node declared.
func FuzzHubHandle(f *testing.F) {
	seeds := []bvlcsc.Message{
		{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1, HasDest: true, Dest: bvlcsc.VMAC(vmacB), Payload: npdu},
		{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 2, HasOrigin: true, Origin: bvlcsc.VMAC{2, 0, 0, 0, 0, 9},
			HasDest: true, Dest: bvlcsc.BroadcastVMAC, Payload: npdu},
		{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 3, Payload: npdu},
		{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 4},
		{Function: bvlcsc.FunctionAddressResolution, MessageID: 5, HasDest: true, Dest: bvlcsc.VMAC(vmacB)},
		{Function: bvlcsc.FunctionAddressResolution, MessageID: 6},
		{Function: bvlcsc.FunctionProprietaryMessage, MessageID: 7, Payload: []byte{0, 7, 1}},
		{Function: bvlcsc.FunctionDisconnectRequest, MessageID: 8},
		{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 9, Payload: npdu,
			DestOptions: []bvlcsc.HeaderOption{{Type: 30, MustUnderstand: true, Data: nil}}},
	}
	for _, m := range seeds {
		b, err := bvlcsc.Append(nil, m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte{0x01, 0x04, 0x00, 0x0D, 0x01, 0x02})
	f.Add([]byte{0x00, 0x00, 0x00, 0x01, 0x07, 0x01})

	p := newPKI(f)
	h := mustHub(f, hubConfig(p, newPipeListener(), nil))
	f.Cleanup(func() { _ = h.Close() })
	f.Fuzz(func(t *testing.T, b []byte) {
		from, other := writerless(vmacA, 4), writerless(vmacB, 4)
		defer from.cancel()
		defer other.cancel()
		register(h, from, other)
		h.handle(from, b)
		for len(from.out) > 0 {
			m := <-from.out
			if _, err := bvlcsc.Parse(m.data, bacnet.DecodeLimits{}); err != nil {
				t.Fatalf("answer % X: %v", m.data, err)
			}
		}
		for len(other.out) > 0 {
			o := <-other.out
			m, err := bvlcsc.Parse(o.data, bacnet.DecodeLimits{})
			if err != nil {
				t.Fatalf("forwarded % X: %v", o.data, err)
			}
			if !m.HasOrigin || VMAC(m.Origin) != vmacA || (m.HasDest && m.Dest != bvlcsc.BroadcastVMAC) {
				t.Fatalf("forwarded %+v", m)
			}
			if len(o.data) > 1600 {
				t.Fatalf("forwarded %d octets", len(o.data))
			}
		}
	})
}

// The per-message cost of forwarding: one encoding of the message, and
// for a broadcast the list of receivers; nothing else escapes without an
// observer.
func TestHubAllocations(t *testing.T) {
	p := newPKI(t)
	h := mustHub(t, hubConfig(p, newPipeListener(), nil))
	defer func() { _ = h.Close() }()
	from, other := writerless(vmacA, 1), writerless(vmacB, 1)
	defer from.cancel()
	defer other.cancel()
	register(h, from, other)
	for _, c := range []struct {
		name string
		dest bvlcsc.VMAC
		max  float64
	}{{"unicast", bvlcsc.VMAC(vmacB), 1}, {"broadcast", bvlcsc.BroadcastVMAC, 2}} {
		in, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1,
			HasDest: true, Dest: c.dest, Payload: npdu})
		if a := testing.AllocsPerRun(200, func() {
			h.handle(from, in)
			<-other.out
		}); a > c.max {
			t.Errorf("%s: %.1f allocations", c.name, a)
		}
	}
}
