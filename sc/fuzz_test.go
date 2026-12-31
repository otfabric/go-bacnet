// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// sinkConn is a Conn that takes every write and never delivers a read.
type sinkConn struct{ stuckConn }

func (c *sinkConn) WriteMessage(context.Context, []byte) error { return nil }

// FuzzNodeHandle feeds arbitrary messages from the hub to a connected
// node: no panic, every answer is a well-formed BVLC-SC message, and what
// reaches Recv is an Annex J frame.
func FuzzNodeHandle(f *testing.F) {
	seeds := []bvlcsc.Message{
		{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1, Payload: npdu},
		{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 2, HasOrigin: true, Origin: bvlcsc.VMAC{2, 0, 0, 0, 0, 9},
			HasDest: true, Dest: bvlcsc.BroadcastVMAC, Payload: npdu},
		{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 3},
		{Function: bvlcsc.FunctionAdvertisementSolicitation, MessageID: 4},
		{Function: bvlcsc.FunctionAddressResolution, MessageID: 5, HasOrigin: true, Origin: bvlcsc.VMAC{2, 0, 0, 0, 0, 9}},
		{Function: bvlcsc.FunctionProprietaryMessage, MessageID: 6, Payload: []byte{0, 7, 1}},
		{Function: bvlcsc.FunctionDisconnectACK, MessageID: 7},
		{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 8, Payload: npdu,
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
	cfg := nodeConfig(p, failDialer{}, nil)
	cfg.Reconnect = MaxReconnect
	cfg.ReceiveQueue = 1
	n := mustNode(f, cfg)
	f.Cleanup(func() { _ = n.Close() })
	f.Fuzz(func(t *testing.T, b []byte) {
		c := &sinkConn{stuckConn: *newStuckConn()}
		q := newPeer(c, ConnInfo{PeerVMAC: hubVMAC}, 4, time.Hour, nil)
		defer q.fail(nil)
		n.handle(q, b)
		for {
			select {
			case m := <-q.out:
				if _, err := bvlcsc.Parse(m.data, bacnet.DecodeLimits{}); err != nil {
					t.Fatalf("answer % X: %v", m.data, err)
				}
				continue
			case pkt := <-n.recv:
				if _, err := bvlc.Parse(pkt.Data, bacnet.DecodeLimits{}); err != nil {
					t.Fatalf("delivered % X: %v", pkt.Data, err)
				}
				if _, ok := VMACOf(pkt.ImmediatePeer); !ok {
					t.Fatalf("from %v", pkt.ImmediatePeer)
				}
				continue
			default:
			}
			break
		}
	})
}

// The per-message cost of the datalink: Send encodes into one buffer,
// deliver builds one Annex J frame; nothing else escapes without an
// observer. The peer has no writer here, so that only the node's own work
// counts.
func TestAllocations(t *testing.T) {
	p := newPKI(t)
	cfg := nodeConfig(p, failDialer{}, nil)
	cfg.Reconnect = MaxReconnect
	n := mustNode(t, cfg)
	defer func() { _ = n.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q := &peer{conn: newStuckConn(), info: ConnInfo{PeerVMAC: hubVMAC}, ctx: ctx, cancel: cancel,
		out: make(chan outbound, 1), ended: make(chan struct{}), peerMaxBVLC: 1600, peerMaxNPDU: 1497}
	n.setCurrent(q, HubPrimary)
	frame, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: npdu})
	pkt := bip.OutboundPacket{Data: frame, Destination: VMAC{0x12, 0, 0, 0, 0, 1}.Endpoint()}
	if a := testing.AllocsPerRun(200, func() {
		if err := n.Send(ctx, pkt); err != nil {
			t.Fatal(err)
		}
		<-q.out
	}); a > 1 {
		t.Errorf("Send: %.1f allocations", a)
	}
	in, _ := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1,
		HasOrigin: true, Origin: bvlcsc.VMAC{2, 0, 0, 0, 0, 9}, Payload: npdu})
	if a := testing.AllocsPerRun(200, func() {
		n.handle(q, in)
		<-n.recv
	}); a > 1 {
		t.Errorf("receive: %.1f allocations", a)
	}
}
