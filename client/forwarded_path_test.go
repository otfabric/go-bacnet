// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"net/netip"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/service"
)

func pathEP(s string) bip.Endpoint { return bip.NewEndpoint(netip.MustParseAddrPort(s + ":47808")) }

// injectForwarded injects an NPDU that the BBMD via forwards for origin.
func injectForwarded(t *testing.T, env *virtualPair, via, origin bip.Endpoint, n npdu.NPDU) {
	t.Helper()
	n.Version = npdu.Version1
	raw, err := npdu.Append(nil, n)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: raw})
	if err != nil {
		t.Fatal(err)
	}
	env.ClientTr.Inject(virtual.InboundPacket{Data: frame, ImmediatePeer: via, ReceivedAt: env.Clk.Now()})
}

func invokeIDOf(t *testing.T, frame []byte) uint8 {
	t.Helper()
	m, err := bvlc.Parse(frame, bacnet.DefaultDecodeLimits())
	if err != nil {
		t.Fatal(err)
	}
	n, _, err := npdu.Parse(m.Payload, bacnet.DefaultDecodeLimits())
	if err != nil {
		t.Fatal(err)
	}
	a, err := apdu.Parse(n.APDU, bacnet.DefaultDecodeLimits())
	if err != nil || a.Type != apdu.TypeConfirmedRequest {
		t.Fatalf("%+v %v", a, err)
	}
	return a.ConfirmedRequest.InvokeID
}

// A device behind a router, whose I-Am a BBMD forwarded, is reached through
// that router and not through the BBMD, which passes no unicast on; so is a
// network the router announced. The answer comes from the router. A router
// that is the BBMD itself, behind a NAT router, is reached where its datagrams
// come from.
func TestRouterBehindABBMD(t *testing.T) {
	for name, tc := range map[string]struct{ bbmd, origin, hop string }{
		"router on the BBMD's subnet": {"10.1.0.3", "10.2.0.77", "10.2.0.77"},
		"public addresses":            {"192.0.2.3", "192.0.2.77", "192.0.2.77"},
		"BBMD is the router":          {"10.1.0.3", "10.1.0.3", "10.1.0.3"},
		"and behind NAT":              {"192.0.2.3", "192.168.1.5", "192.0.2.3"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newVirtualPair(t)
			bbmd, origin, hop := pathEP(tc.bbmd), pathEP(tc.origin), pathEP(tc.hop)
			station := bacnet.RemoteStation(9, bacnet.MustMAC([]byte{4}))
			device := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 5}
			iAm, err := service.EncodeIAm(service.IAm{Device: device, MaxAPDULength: 480, Segmentation: segmentationBoth, VendorID: 1})
			if err != nil {
				t.Fatal(err)
			}
			injectForwarded(t, env, bbmd, origin, npdu.NPDU{NetworkMessage: true, NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 9}})
			injectForwarded(t, env, bbmd, origin, npdu.NPDU{Source: station, APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceIAm, Payload: iAm})})
			waitUntil(t, func() bool { return len(env.Client.reg.Observations()) == 1 })

			if r := env.Client.Routes(9); len(r) != 1 || r[0].NextHop != hop {
				t.Errorf("routes %+v, want %v", r, hop)
			}
			target := env.Client.reg.Observations()[0].Target()
			if target.Endpoint != hop || !target.Address.Equal(station) {
				t.Fatalf("Target %+v, want %v", target, hop)
			}
			target.MaxAPDU = 0
			if env.Client.resolveRemoteMaxAPDU(target) != 480 || !env.Client.peerAcceptsSegmentedRequests(target) {
				t.Error("the device's capabilities are not found for its Target")
			}
			done := make(chan error, 1)
			go func() {
				_, err := env.Client.ReadProperty(context.Background(), target, device, bacnet.PropertyReference{Identifier: bacnet.PropertyObjectIdentifier})
				done <- err
			}()
			waitUntil(t, func() bool { return len(env.ClientTr.Outbox()) == 1 })
			out := env.ClientTr.Outbox()[0]
			if out.Destination != hop {
				t.Fatalf("request sent to %v, want %v", out.Destination, hop)
			}
			payload, err := service.EncodeReadPropertyACK(service.ReadPropertyACK{Object: device, Property: bacnet.PropertyReference{Identifier: bacnet.PropertyObjectIdentifier}, Value: bacnet.ObjectIDValue(device)})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, Source: station, APDU: apdu.AppendComplexACK(nil, apdu.ComplexACK{InvokeID: invokeIDOf(t, out.Data), ServiceChoice: apdu.ServiceReadProperty, Payload: payload})})
			if err != nil {
				t.Fatal(err)
			}
			frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: raw})
			if err != nil {
				t.Fatal(err)
			}
			env.ClientTr.Inject(virtual.InboundPacket{Data: frame, ImmediatePeer: hop, ReceivedAt: env.Clk.Now()})
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}

// The capabilities of a device on a BBMD's subnet are found for its Target.
func TestCapabilitiesBehindABBMD(t *testing.T) {
	env := newVirtualPair(t)
	iAm, err := service.EncodeIAm(service.IAm{Device: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 5}, MaxAPDULength: 1024, Segmentation: segmentationBoth, VendorID: 1})
	if err != nil {
		t.Fatal(err)
	}
	injectForwarded(t, env, pathEP("10.1.0.3"), pathEP("10.2.0.77"), npdu.NPDU{APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceIAm, Payload: iAm})})
	waitUntil(t, func() bool { return len(env.Client.reg.Observations()) == 1 })
	target := env.Client.reg.Observations()[0].Target()
	target.MaxAPDU = 0
	if target.Endpoint != pathEP("10.2.0.77") || env.Client.resolveRemoteMaxAPDU(target) != 1024 || !env.Client.peerAcceptsSegmentedRequests(target) {
		t.Errorf("capabilities not found for %+v", target)
	}
}
