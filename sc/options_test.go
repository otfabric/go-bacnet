// SPDX-License-Identifier: MIT

package sc

import (
	"bytes"
	"context"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// everySegment is a data option of a type nobody knows with bit 6 of its
// header marker set: 'Every Segment' in a data option (AB.2.3), not 'Must
// Understand'.
var everySegment = bvlcsc.HeaderOption{Type: 30, MustUnderstand: true, HasData: true, Data: []byte{0xCA, 0xFE}}

// The node delivers an NPDU with an unknown data option whose bit 6 is set,
// and does not answer it: AB.3.1.4 refuses unknown destination options only.
func TestNodeDeliversUnknownDataOption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		n := mustNode(t, nodeConfig(p, d, &f))
		a := hub.next()
		accept(t, a.conn)
		_ = n.WaitConnected(context.Background())
		from := VMAC{0x22, 0, 0, 0, 0, 7}
		for _, broadcast := range []bool{false, true} {
			m := bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1, Origin: bvlcsc.VMAC(from), HasOrigin: true,
				DataOptions: []bvlcsc.HeaderOption{everySegment}, Payload: npdu}
			if broadcast {
				m.Dest, m.HasDest = bvlcsc.BroadcastVMAC, true
			}
			write(t, a.conn, m)
			// Durably blocked: what the node does with the message is done.
			synctest.Wait()
			select {
			case pkt := <-n.recv:
				if !bytes.HasSuffix(pkt.Data, npdu) || pkt.ImmediatePeer != from.Endpoint() {
					t.Fatalf("broadcast %v: received % X from %v", broadcast, pkt.Data, pkt.ImmediatePeer)
				}
			default:
				t.Fatalf("broadcast %v: not delivered; NAKs sent %+v", broadcast, f.of(FactNAKSent))
			}
		}
		// Nothing was sent for them: the next message is this answer.
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 2})
		if m := read(t, a.conn); m.Function != bvlcsc.FunctionHeartbeatACK || m.MessageID != 2 {
			t.Fatalf("got %+v", m)
		}
		closeNode(t, n, a.conn)
		if f.has(FactNAKSent, nil) || f.has(FactMalformed, nil) {
			t.Fatalf("facts %+v", f.l)
		}
	})
}

// The hub function forwards data options octet for octet, by unicast and by
// broadcast, and answers none.
func TestHubForwardsUnknownDataOption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		h := mustHub(t, hubConfig(p, l, &f))
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		b := mustJoin(t, l, p, vmacB, uuidN(2))
		// Secure Path, then the unknown option: markers 0xC1 and 0x7E.
		opts := []byte{0xC1, 0x7E, 0x00, 0x02, 0xCA, 0xFE}
		for _, dest := range []VMAC{vmacB, BroadcastVMAC} {
			raw := append([]byte{0x01, 0x05, 0x12, 0x34}, dest[:]...) // destination and data options
			raw = append(append(raw, opts...), npdu...)
			writeRaw(t, a.c, raw)
			got, err := b.c.ReadMessage(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if want := append(bytes.Clone(opts), npdu...); !bytes.HasSuffix(got, want) {
				t.Fatalf("to %s: forwarded % X, want it to end in % X", dest, got, want)
			}
			if m, err := bvlcsc.Parse(got, bacnet.DecodeLimits{}); err != nil || len(m.DestOptions) != 0 || len(m.DataOptions) != 2 || m.MessageID != 0x1234 {
				t.Fatalf("to %s: %+v %v", dest, m, err)
			}
		}
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 5})
		if m := read(t, a.c); m.Function != bvlcsc.FunctionHeartbeatACK {
			t.Fatalf("got %+v", m)
		}
		closeHub(t, h, a, b)
		if f.has(FactNAKSent, nil) {
			t.Fatalf("NAKs %+v", f.of(FactNAKSent))
		}
	})
}
