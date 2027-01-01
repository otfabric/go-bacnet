// SPDX-License-Identifier: MIT

package scws

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
	"github.com/otfabric/go-bacnet/sc"
)

// With the default limits everywhere, a node keeps its hub connection when
// another node broadcasts a message of the hub's read limit, which is six
// octets longer once the hub added the originating VMAC.
func TestNodeStaysConnectedAfterLongestBroadcast(t *testing.T) {
	p := newPKI()
	limit, closed := make(chan error, 8), make(chan error, 8)
	h, err := sc.NewHub(sc.HubConfig{DeviceUUID: sc.DeviceUUID{0x10}, TLS: sctest.Config(p.hub.TLS(), p.ca), Verify: verify(p.ca),
		Listener: Listener{Address: "127.0.0.1:0"},
		Observer: func(f sc.Fact) {
			if f.Kind == sc.FactLimit {
				limit <- f.Err
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	n, err := sc.NewNode(sc.NodeConfig{DeviceUUID: sc.DeviceUUID{0x42, 1}, PrimaryHubURI: "wss://" + h.Addr() + "/",
		TLS: sctest.Config(p.node.TLS(), p.ca), Verify: verify(p.ca), Dialer: Dialer{},
		Observer: func(f sc.Fact) {
			if f.Kind == sc.FactClosed {
				closed <- f.Err
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = n.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := n.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := Dialer{CloseTimeout: time.Second}.Dial(ctx, sc.DialRequest{URI: "wss://" + h.Addr() + "/",
		Subprotocol: sc.SubprotocolHub, TLS: p.nodeTLS(t), MaxMessage: sc.DefaultMaxBVLCLength})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Abort()
	send := func(m bvlcsc.Message) {
		t.Helper()
		b, err := bvlcsc.Append(nil, m)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.WriteMessage(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	send(bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 1, Payload: bvlcsc.Connect{
		VMAC: bvlcsc.VMAC{0x12, 0, 0, 0, 0, 0x0A}, DeviceUUID: [16]byte{0x42, 2},
		MaxBVLCLength: sc.DefaultMaxBVLCLength, MaxNPDULength: sc.DefaultMaxNPDULength}.Append(nil)})
	if _, err := c.ReadMessage(ctx); err != nil {
		t.Fatal(err)
	}
	// Header 4, destination 6: DefaultMaxBVLCLength in all.
	send(bvlcsc.Message{Function: bvlcsc.FunctionProprietaryMessage, MessageID: 2, HasDest: true, Dest: bvlcsc.BroadcastVMAC,
		Payload: make([]byte, sc.DefaultMaxBVLCLength-10)})
	send(bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 3, HasDest: true, Dest: bvlcsc.BroadcastVMAC,
		Payload: []byte{1, 0, 0x10, 0x08}})
	if _, err := n.Recv(ctx); err != nil {
		select {
		case cerr := <-closed:
			t.Fatalf("the node lost its hub connection: %v", cerr)
		default:
			t.Fatal(err)
		}
	}
	select {
	case err := <-limit:
		if !errors.Is(err, sc.ErrTooLong) {
			t.Fatalf("limit fact %v", err)
		}
	case <-ctx.Done():
		t.Fatal("no limit fact")
	}
}
