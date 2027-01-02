// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/client"
)

// TestNetworkPortBDT reads the table of a BBMD from its Network Port object,
// where it is the one Read-Broadcast-Distribution-Table gives, writes one with
// a second entry and reads that back. No activation is sent, so by clause
// 12.56.38 Changes_Pending is set and the table in use stays as it was.
// bacnet-stack sets Changes_Pending and uses the new table at once; BACpypes3
// keeps the old one in use and does not set it.
func TestNetworkPortBDT(t *testing.T) {
	for _, p := range []struct {
		interopPeer
		pending, atOnce bool
	}{{stackPeer(), true, true}, {bacpypes3Peer(), false, false}} {
		t.Run(p.name, func(t *testing.T) {
			peer := startPeer(t, p.image, p.name, "BACNET_BBMD=1")
			if peer.assertedByReexec {
				return
			}
			c := newClientOpts(t, client.WithNetworkManagementEnabled(client.NetworkManagementConfirm))
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			target := client.Target{Endpoint: peer.endpoint, MaxAPDU: 1476}
			port := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeNetworkPort, Instance: 1}
			inUse := func() []bacnet.BDTEntry {
				t.Helper()
				entries, err := c.ReadBroadcastDistributionTable(ctx, peer.endpoint)
				if err != nil {
					t.Fatal(err)
				}
				var out []bacnet.BDTEntry
				for _, e := range entries {
					out = append(out, bacnet.BDTEntry{BBMD: bacnet.HostNPort{IP: e.Endpoint.Addr.Addr().As4(), Port: e.Endpoint.Addr.Port()}, Mask: e.Mask})
				}
				return out
			}
			before, err := c.ReadNetworkPortBDT(ctx, target, port)
			if err != nil || len(before) == 0 || !reflect.DeepEqual(before, inUse()) {
				t.Fatalf("table %+v %v, in use %+v", before, err, inUse())
			}
			want := append(before[:len(before):len(before)], bacnet.BDTEntry{BBMD: bacnet.HostNPort{IP: [4]byte{192, 0, 2, 1}, Port: 47808}, Mask: [4]byte{255, 255, 255, 255}})
			if err := c.WriteNetworkPortBDT(ctx, target, port, want); err != nil {
				t.Fatal(err)
			}
			if got, err := c.ReadNetworkPortBDT(ctx, target, port); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("written table %+v %v", got, err)
			}
			v, err := c.ReadProperty(ctx, target, port, bacnet.PropertyReference{Identifier: bacnet.PropertyChangesPending})
			if err != nil || v.Boolean != p.pending {
				t.Fatalf("Changes_Pending %v %v", v.Boolean, err)
			}
			used := before
			if p.atOnce {
				used = want
			}
			if got := inUse(); !reflect.DeepEqual(got, used) {
				t.Fatalf("in use without an activation: %+v", got)
			}
		})
	}
}
