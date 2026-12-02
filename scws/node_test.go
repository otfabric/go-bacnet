// SPDX-License-Identifier: MIT

package scws

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
	"github.com/otfabric/go-bacnet/sc"
)

// TestNodeOverWebSocket runs an sc.Node over this transport against a
// scripted hub function: Connect-Request/Accept, an NPDU each way, and the
// Disconnect-Request/ACK of Close.
func TestNodeOverWebSocket(t *testing.T) {
	p := newPKI()
	npdu := []byte{0x01, 0x00, 0x10, 0x08}
	got := make(chan bvlcsc.Message, 4)
	s := newServer(t, p, []string{sc.SubprotocolHub}, func(c *websocket.Conn) {
		ctx := context.Background()
		send := func(m bvlcsc.Message) {
			b, _ := bvlcsc.Append(nil, m)
			_ = c.Write(ctx, websocket.MessageBinary, b)
		}
		for {
			_, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
			if err != nil {
				return
			}
			got <- m
			switch m.Function {
			case bvlcsc.FunctionConnectRequest:
				send(bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID,
					Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC{2, 0, 0, 0, 0, 1}, DeviceUUID: [16]byte{1}, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
				send(bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1, HasOrigin: true,
					Origin: bvlcsc.VMAC{2, 0, 0, 0, 0, 7}, Payload: npdu})
			case bvlcsc.FunctionDisconnectRequest:
				send(bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: m.MessageID})
				return
			default:
			}
		}
	})
	n, err := sc.NewNode(sc.NodeConfig{DeviceUUID: sc.DeviceUUID{0x42}, PrimaryHubURI: s.uri,
		TLS: sctest.Config(p.node.TLS(), p.ca), Verify: verify(p.ca), Dialer: Dialer{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := n.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	pkt, err := n.Recv(ctx)
	if err != nil || !bytes.HasSuffix(pkt.Data, npdu) || pkt.ImmediatePeer != (sc.VMAC{2, 0, 0, 0, 0, 7}).Endpoint() {
		t.Fatalf("%+v %v", pkt, err)
	}
	frame, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: npdu})
	if err := n.Send(ctx, bip.OutboundPacket{Data: frame, Destination: pkt.ImmediatePeer}); err != nil {
		t.Fatal(err)
	}
	if m := <-got; m.Function != bvlcsc.FunctionConnectRequest {
		t.Fatalf("first %v", m.Function)
	}
	if m := <-got; m.Function != bvlcsc.FunctionEncapsulatedNPDU || m.Dest != (bvlcsc.VMAC{2, 0, 0, 0, 0, 7}) || !bytes.Equal(m.Payload, npdu) {
		t.Fatalf("sent %+v", m)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	if m := <-got; m.Function != bvlcsc.FunctionDisconnectRequest {
		t.Fatalf("then %v", m.Function)
	}
	if st := <-s.closed; st != websocket.StatusNormalClosure {
		t.Fatalf("closed with %v", st)
	}
}
