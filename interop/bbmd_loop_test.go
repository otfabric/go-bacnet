// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bbmd"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

// TestBBMDSuspectedLoop: the go-bacnet BBMD and a peer's BBMD are each
// registered with the other as a foreign device, under a further address.
// The suppression bounds what goes round, bbmd.Config.CheckRegistrations
// reports the peer's registration and no other, and nothing goes round once
// the test deletes it. The broadcast enters as if the peer had forwarded it.
// The further address of the peer is simulated on this side: what is sent to
// it goes to the peer's only address, as the network would bring it there.
// The one of this BBMD is a second socket. The peer's BDT names only itself,
// so the peer forwards to this BBMD only as to a foreign device.
//
// BACpypes3 passes on only what comes from a BBMD in its BDT (bacpypes3
// ipv4/service.py, BIPBBMD), which its adapter cannot be given and which it
// does not let others write. So nothing goes round there, and no loop is shown
// for it. Its registration is suspected all the same: a report is no proof.
func TestBBMDSuspectedLoop(t *testing.T) {
	raw, err := os.ReadFile("bacnet-interop-pin.json")
	if err != nil {
		t.Fatal(err)
	}
	var pin struct{ Images map[string]string }
	if err := json.Unmarshal(raw, &pin); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		adapter string
		env     []string
		sent    int // copies to the further address, of which the peer returns:
		back    int
	}{
		{"bacnet-stack", nil, 8, 8}, {"bacpypes3", []string{"BACNET_BBMD=1"}, 1, 0},
		{"bacnet4j", []string{"BACNET_BBMD=1"}, 8, 8}, {"bacpypes", []string{"BACNET_BBMD=1"}, 8, 8},
	} {
		t.Run(tc.adapter, func(t *testing.T) {
			peer := startPeer(t, pin.Images[tc.adapter], tc.adapter, tc.env...)
			if !peer.assertedByReexec {
				suspectedLoop(t, peer.endpoint, tc.sent, tc.back)
			}
		})
	}
}

func suspectedLoop(t *testing.T, peer bip.Endpoint, sent, back int) {
	probe, err := net.Dial("udp4", peer.Addr.String())
	if err != nil {
		t.Fatal(err)
	}
	local := probe.LocalAddr().(*net.UDPAddr).AddrPort().Addr()
	_ = probe.Close()
	type datagram struct {
		data []byte
		from bip.Endpoint
	}
	in := make(chan datagram, 1024)
	accepted := make(chan struct{}, 1) // the peer's Result to the second socket
	listen := func(further bool) (*net.UDPConn, bip.Endpoint) {
		c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		go func() {
			for {
				buf := make([]byte, 1600)
				n, from, err := c.ReadFromUDPAddrPort(buf)
				if err != nil {
					return
				}
				if m, err := bvlc.Parse(buf[:n], bacnet.DefaultDecodeLimits()); further && err == nil && m.Function == bvlc.FunctionResult {
					if m.ResultCode == bvlc.ResultSuccessfulCompletion {
						select {
						case accepted <- struct{}{}:
						default:
						}
					}
					continue // the answer to the test, not to the BBMD
				}
				in <- datagram{buf[:n], bip.NewEndpoint(from)}
			}
		}()
		return c, bip.NewEndpoint(c.LocalAddr().(*net.UDPAddr).AddrPort())
	}
	main, self := listen(false)
	second, _ := listen(true)
	further := bip.NewEndpoint(netip.MustParseAddrPort("198.51.100.9:47808")) // of the peer
	silent := bip.NewEndpoint(netip.MustParseAddrPort("198.51.100.1:47808"))  // a foreign device

	mask := bvlc.IPv4Mask{0xFF, 0xFF, 0xFF, 0xFF}
	var suspected []bbmd.Fact
	b, err := bbmd.New(bbmd.Config{
		Self: self, BDT: []bvlc.BDTEntry{{Endpoint: self, Mask: mask}, {Endpoint: peer, Mask: mask}}, CheckRegistrations: true,
		Observe: func(f bbmd.Fact) {
			if f.Kind == bbmd.FactLoopSuspected {
				suspected = append(suspected, f)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	round := 0 // Forwarded-NPDUs sent to the peer's further address
	send := func(_ context.Context, p bip.OutboundPacket) error {
		to := p.Destination
		if to.Equal(silent) || p.Broadcast {
			return nil
		}
		if to.Equal(further) {
			to = peer
			if len(p.Data) > 1 && bvlc.Function(p.Data[1]) == bvlc.FunctionForwardedNPDU {
				round++
			}
		}
		_, err := main.WriteToUDPAddrPort(p.Data, to.Addr)
		return err
	}
	returned := 0 // Forwarded-NPDUs that came from the peer
	handle := func(m bvlc.Message, from bip.Endpoint) {
		if m.Function == bvlc.FunctionForwardedNPDU && from.Equal(peer) {
			returned++
		}
		if (m.Function == bvlc.FunctionResult || m.Function == bvlc.FunctionReadBroadcastDistributionTableAck) && !b.WantsBVLC(m.Function) {
			return
		}
		b.HandleBVLC(t.Context(), m, from, send)
	}
	run := func(d time.Duration, until func() bool) {
		end := time.After(d)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for !until() {
			select {
			case p := <-in:
				if m, err := bvlc.Parse(p.data, bacnet.DefaultDecodeLimits()); err == nil {
					handle(m, p.from)
				}
			case <-tick.C: // other traffic of the network
				handle(bvlc.Message{Function: bvlc.FunctionReadForeignDeviceTable}, silent)
			case <-end:
				return
			}
		}
	}
	never := func() bool { return false }

	reg, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 300})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.WriteToUDPAddrPort(reg, peer.Addr); err != nil {
		t.Fatal(err)
	}
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the peer did not accept the registration of this BBMD's further address")
	}
	handle(bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 300}, silent)
	handle(bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 300}, further)

	// A Who-Is for a range without devices, as forwarded by the peer.
	origin := netip.MustParseAddr("192.0.2.77").As4()
	whoIs := func(high byte) bvlc.Message {
		return bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin, OriginPort: 47808,
			Payload: []byte{1, 0, 0x10, 8, 0x0A, 0x27, high, 0x1A, 0x27, high}}
	}
	inject := func(m bvlc.Message) {
		round, returned = 0, -1 // the injected one is not the peer's
		handle(m, peer)
		run(3*time.Second, never)
	}
	inject(whoIs(0x0F))
	t.Logf("before: %d sent to the further address, %d came back from the peer", round, returned)
	if round != sent || returned != back {
		t.Errorf("%d copies sent, %d came back; want %d and %d (8 is the limit of the suppression)", round, returned, sent, back)
	}

	start := time.Now()
	run(90*time.Second, func() bool { return len(suspected) > 0 })
	if len(suspected) != 1 || !suspected[0].Entry.Equal(further) || len(b.FDT()) != 2 {
		t.Fatalf("suspected %+v, %d registrations; want %v and 2", suspected, len(b.FDT()), further)
	}
	t.Logf("suspected after %v, answered by %v", time.Since(start).Round(time.Second), suspected[0].From)
	b.DeleteForeignDevice(further)
	run(time.Second, never)
	inject(whoIs(0x0E))
	t.Logf("after the deletion: %d sent to the further address, %d came back from the peer", round, returned)
	if round != 0 || returned != 0 {
		t.Errorf("goes round after the deletion: %d sent, %d came back", round, returned)
	}
}
