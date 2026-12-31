// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
)

// The hub forwards a message only to the nodes whose Connect-Request
// declared a Max-BVLC-Length that holds it as forwarded (AB.2.10.1): the
// sender's VMAC as the origin, and for a unicast without the destination.
// The others get nothing and stay connected, and the hub reports one
// FactLimit for the message, on the sender's connection. Max-NPDU-Length
// is not enforced.
func TestHubForwardRespectsReceiverLimits(t *testing.T) {
	msg := func(dest bvlcsc.VMAC, size int) bvlcsc.Message {
		return bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, HasDest: true, Dest: dest, Payload: make([]byte, size)}
	}
	claimed := func(m bvlcsc.Message) bvlcsc.Message {
		m.HasOrigin, m.Origin = true, bvlcsc.VMAC(vmacC)
		return m
	}
	option := func(m bvlcsc.Message) bvlcsc.Message {
		m.DataOptions = []bvlcsc.HeaderOption{{Type: bvlcsc.OptionSecurePath}}
		return m
	}
	vmacD := VMAC{0x42, 0, 0, 0, 0, 0x0D}
	// Max-BVLC-Length is 1600 for B and 5705 for C and D; D declares a
	// Max-NPDU-Length of 480, B and C 1497. The header is 4 octets, each
	// virtual address 6, the option 1: 1600 as forwarded is 16 + 1584 for
	// a broadcast, 10 + 1590 for a unicast.
	cases := []struct {
		name    string
		m       bvlcsc.Message
		b, c, d bool
		facts   int
	}{
		{"broadcast at the limit", msg(bvlcsc.BroadcastVMAC, 1584), true, true, true, 0},
		{"broadcast over one limit", msg(bvlcsc.BroadcastVMAC, 1585), false, true, true, 1},
		{"broadcast at the limit, claimed origin", claimed(msg(bvlcsc.BroadcastVMAC, 1584)), true, true, true, 0},
		{"broadcast over every limit", msg(bvlcsc.BroadcastVMAC, 5690), false, false, false, 1},
		{"unicast at the limit", msg(bvlcsc.VMAC(vmacB), 1590), true, false, false, 0},
		{"unicast over the limit", msg(bvlcsc.VMAC(vmacB), 1591), false, false, false, 1},
		// 1606 octets as received, 1600 as forwarded.
		{"unicast at the limit, claimed origin", claimed(msg(bvlcsc.VMAC(vmacB), 1590)), true, false, false, 0},
		{"unicast at the limit, option", option(msg(bvlcsc.VMAC(vmacB), 1589)), true, false, false, 0},
		{"unicast over the limit, option", option(msg(bvlcsc.VMAC(vmacB), 1590)), false, false, false, 1},
		{"unicast over Max-NPDU-Length", msg(bvlcsc.VMAC(vmacD), 481), false, false, true, 0},
	}
	// The hub visits the nodes of a broadcast in no fixed order: one that is
	// left out, first or last, changes nothing for the others.
	for range 20 {
		cases = append(cases, cases[1])
	}
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		h := mustHub(t, hubConfig(p, l, &f))
		defer func() { _ = h.Close() }() // after a failure too: the bubble ends
		cfg, _ := testTLS(p.nodeTLS())
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		b := mustJoin(t, l, p, vmacB, uuidN(2))
		c, _ := joinLimits(t, l, cfg, vmacC, uuidN(3), 5705, 1497)
		d, _ := joinLimits(t, l, cfg, vmacD, uuidN(4), 5705, 480)
		id := uint16(0x100)
		for _, tc := range cases {
			before := len(f.of(FactLimit))
			tc.m.MessageID = id
			write(t, a.c, tc.m)
			synctest.Wait()
			limit := f.of(FactLimit)[before:]
			if len(limit) != tc.facts {
				t.Errorf("%s: %d limit facts, want %d", tc.name, len(limit), tc.facts)
			}
			for _, x := range limit {
				if !errors.Is(x.Err, ErrTooLong) || x.Conn.PeerVMAC != vmacA {
					t.Errorf("%s: fact %v of %s", tc.name, x.Err, x.Conn.PeerVMAC)
				}
			}
			// The marker follows whatever was forwarded.
			for _, r := range []struct {
				name string
				e    nodeEnd
				want bool
			}{{"B", b, tc.b}, {"C", c, tc.c}, {"D", d, tc.d}} {
				write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: id + 1,
					HasDest: true, Dest: bvlcsc.VMAC(r.e.vmac), Payload: npdu})
				m := read(t, r.e.c)
				if got := m.MessageID == id; got != r.want {
					t.Errorf("%s: %s received it: %v, want %v", tc.name, r.name, got, r.want)
				}
				if m.MessageID == id {
					read(t, r.e.c)
				}
			}
			id += 2
		}
		if n := len(h.Connections()); n != 4 {
			t.Errorf("%d connections left", n)
		}
		closeHub(t, h, a, b, c, d)
	})
}

// limitDialer dials the hub of l with the read limit the node asks for, as
// a WebSocket transport does.
type limitDialer struct{ l *pipeListener }

func (d limitDialer) Dial(ctx context.Context, r DialRequest) (Conn, error) {
	pair, err := sctest.Pipe(ctx, r.TLS, d.l.req.TLS, r.Subprotocol, r.MaxMessage)
	if err != nil {
		return nil, err
	}
	d.l.conns <- pair.Server
	return pair.Client, nil
}

// A node with the default limits keeps its hub connection when another
// node broadcasts a message of the hub's own limit, which is longer once
// the hub added the originating VMAC.
func TestNodeStaysConnectedAfterLongestBroadcast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var hf, nf facts
		h := mustHub(t, hubConfig(p, l, &hf))
		defer func() { _ = h.Close() }()
		n := mustNode(t, nodeConfig(p, limitDialer{l}, &nf))
		defer func() { _ = n.Close() }()
		if err := n.WaitConnected(context.Background()); err != nil {
			t.Fatal(err)
		}
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		defer a.c.Abort()
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1, HasDest: true, Dest: bvlcsc.BroadcastVMAC,
			Payload: make([]byte, DefaultMaxBVLCLength-10)})
		synctest.Wait()
		if cl := nf.of(FactClosed); len(cl) != 0 {
			t.Fatalf("closed: %v", cl[0].Err)
		}
		if x := hf.of(FactLimit); len(x) != 1 || !errors.Is(x[0].Err, ErrTooLong) || !strings.Contains(x[0].Err.Error(), n.VMAC().String()) {
			t.Errorf("limit facts %+v", x)
		}
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 2, HasDest: true, Dest: bvlcsc.BroadcastVMAC, Payload: npdu})
		if pkt, err := n.Recv(context.Background()); err != nil || len(pkt.Data) != 4+len(npdu) {
			t.Errorf("received %d octets, %v", len(pkt.Data), err)
		}
	})
}

// Two nodes that allow NPDUs over DefaultMaxNPDULength exchange them
// through a hub function with the default limits: a Max-NPDU-Length a peer
// declared is not enforced.
func TestLargeNPDUThroughDefaultHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		h := mustHub(t, hubConfig(p, l, nil))
		defer func() { _ = h.Close() }()
		var nodes [2]*Node
		for i := range nodes {
			cfg := nodeConfig(p, limitDialer{l}, nil)
			cfg.DeviceUUID, cfg.MaxNPDULength = uuidN(byte(i+1)), 3000
			nodes[i] = mustNode(t, cfg)
			defer func() { _ = nodes[i].Close() }()
			if err := nodes[i].WaitConnected(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: make([]byte, 3000)})
		if err != nil {
			t.Fatal(err)
		}
		for _, broadcast := range []bool{false, true} {
			if err := nodes[0].Send(context.Background(), bip.OutboundPacket{Data: frame, Destination: nodes[1].Local(), Broadcast: broadcast}); err != nil {
				t.Fatalf("broadcast %v: %v", broadcast, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			pkt, err := nodes[1].Recv(ctx)
			cancel()
			if err != nil || len(pkt.Data) != len(frame) {
				t.Fatalf("broadcast %v: received %d octets, %v", broadcast, len(pkt.Data), err)
			}
		}
	})
}

// Send refuses an NPDU whose message is longer than the Max-BVLC-Length the
// hub declared in its Connect-Accept, as one longer than the node's own
// MaxNPDULength. The hub's Max-NPDU-Length is not enforced.
func TestNodeSendRespectsHubLimits(t *testing.T) {
	for _, tc := range []struct {
		name             string
		maxBVLC, maxNPDU uint16
		longest          int
	}{
		{"the hub's Max-BVLC-Length", 500, 484, 490}, // the header and the destination are 10 octets
		{"the node's own Max-NPDU-Length", 5705, 480, DefaultMaxNPDULength},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				hub, d := newScript(t, p.hubTLS())
				n := mustNode(t, nodeConfig(p, d, nil))
				defer func() { _ = n.Close() }()
				a := hub.next()
				acceptLimits(t, a.conn, tc.maxBVLC, tc.maxNPDU)
				if err := n.WaitConnected(context.Background()); err != nil {
					t.Fatal(err)
				}
				send := func(size int, broadcast bool) error {
					frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: append([]byte{1, 0}, make([]byte, size-2)...)})
					if err != nil {
						t.Fatal(err)
					}
					return n.Send(context.Background(), bip.OutboundPacket{Data: frame, Destination: vmacA.Endpoint(), Broadcast: broadcast})
				}
				for _, broadcast := range []bool{false, true} {
					if err := send(tc.longest+1, broadcast); !errors.Is(err, ErrTooLong) {
						t.Errorf("%d octets: %v", tc.longest+1, err)
					}
					if err := send(tc.longest, broadcast); err != nil {
						t.Errorf("%d octets: %v", tc.longest, err)
					}
					if m := read(t, a.conn); len(m.Payload) != tc.longest {
						t.Errorf("sent an NPDU of %d octets, want %d", len(m.Payload), tc.longest)
					}
				}
				closeNode(t, n, a.conn)
			})
		})
	}
}
