// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/client"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
	"github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
)

// relay is a minimal hub function for the datalink test: it accepts every
// node and forwards Encapsulated-NPDUs as AB.5.3 says (originating VMAC
// added; destination removed for unicast, kept for broadcast).
type relay struct {
	mu    sync.Mutex
	nodes map[VMAC]*sctest.Conn
	wg    sync.WaitGroup
}

func (r *relay) send(c *sctest.Conn, m bvlcsc.Message) {
	b, _ := bvlcsc.Append(nil, m)
	_ = c.WriteMessage(context.Background(), b)
}

func (r *relay) serve(c *sctest.Conn) {
	defer r.wg.Done()
	defer c.Abort()
	ctx := context.Background()
	b, err := c.ReadMessage(ctx)
	if err != nil {
		return
	}
	m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
	if err != nil || m.Function != bvlcsc.FunctionConnectRequest {
		return
	}
	req, _ := bvlcsc.ParseConnect(m.Payload)
	self := VMAC(req.VMAC)
	// In the table before the node knows that it is connected: what it sends
	// from then on, and the answers, find both nodes.
	r.mu.Lock()
	r.nodes[self] = c
	r.send(c, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID,
		Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(hubVMAC), DeviceUUID: hubUUID, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.nodes, self)
		r.mu.Unlock()
	}()
	for {
		b, err := c.ReadMessage(ctx)
		if err != nil {
			return
		}
		m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
		if err != nil {
			continue
		}
		switch m.Function {
		case bvlcsc.FunctionEncapsulatedNPDU:
			m.Origin, m.HasOrigin = bvlcsc.VMAC(self), true
			r.mu.Lock()
			for v, o := range r.nodes {
				switch {
				case m.Dest == bvlcsc.BroadcastVMAC && v != self:
					r.send(o, m)
				case VMAC(m.Dest) == v:
					fwd := m
					fwd.HasDest = false
					r.send(o, fwd)
				}
			}
			r.mu.Unlock()
		case bvlcsc.FunctionHeartbeatRequest:
			r.send(c, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatACK, MessageID: m.MessageID})
		case bvlcsc.FunctionDisconnectRequest:
			r.send(c, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: m.MessageID})
			return
		default:
		}
	}
}

// TestNodeAsDatalink runs the go-bacnet client and server over two nodes
// of one hub: discovery by broadcast and a confirmed read by unicast.
func TestNodeAsDatalink(t *testing.T) {
	p := newPKI(t)
	r := &relay{nodes: map[VMAC]*sctest.Conn{}}
	_, d := newScript(t, p.hubTLS())
	d.d.Accept = func(_ string, c *sctest.Conn) {
		r.wg.Add(1)
		go r.serve(c)
	}
	nodeA := mustNode(t, nodeConfig(p, d, nil))
	cfgB := nodeConfig(p, d, nil)
	cfgB.DeviceUUID[15]++
	nodeB := mustNode(t, cfgB)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, n := range []*Node{nodeA, nodeB} {
		if err := n.WaitConnected(ctx); err != nil {
			t.Fatal(err)
		}
	}

	dev, err := object.NewDevice(object.DeviceConfig{Instance: 4100, Name: "sc-server", VendorID: 999, VendorName: "otfabric",
		ModelName: "go-bacnet", FirmwareRevision: "test", ApplicationSoftwareVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	av, _ := object.NewAnalogValue(object.PointConfig{Instance: 1, Name: "AV-1", Units: 62, Value: 21.5})
	if err := dev.Add(av); err != nil {
		t.Fatal(err)
	}
	s, err := server.New(dev, server.WithTransport(nodeA))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	c, err := client.New(client.WithTransport(nodeB), client.WithTransactionOptions(time.Second, 0, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	if err := c.SendWhoIs(ctx, nodeA.Local(), true, client.DiscoveryOptions{}); err != nil {
		t.Fatal(err)
	}
	var target client.Target
	for found := false; !found; {
		for _, o := range c.Devices() {
			if o.Instance == 4100 && o.ImmediatePeer == nodeA.Local() {
				found, target = true, o.Target()
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("no I-Am through the hub")
		case <-time.After(10 * time.Millisecond):
		}
	}
	av1 := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1}
	v, err := c.ReadProperty(ctx, target, av1,
		bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue})
	if err != nil || v.Real != 21.5 {
		t.Fatalf("read through the hub: %+v %v", v, err)
	}
	_ = c.Close()
	_ = s.Close()
	r.wg.Wait()
}
