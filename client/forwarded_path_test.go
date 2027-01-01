// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"net/netip"
	"testing"
	"time"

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
			for _, step := range []struct {
				msg   uint8
				data  []byte
				state RouteState
			}{
				{npdu.NetMsgRouterBusyToNetwork, []byte{0, 9}, RouteBusy},
				{npdu.NetMsgRouterAvailableToNetwork, []byte{0, 9}, RouteAvailable},
				{npdu.NetMsgRejectMessageToNetwork, []byte{1, 0, 9}, RouteRejected},
				{npdu.NetMsgIAmRouterToNetwork, []byte{0, 9}, RouteAvailable},
			} {
				injectForwarded(t, env, bbmd, origin, npdu.NPDU{NetworkMessage: true, NetMsgType: step.msg, NetMsgData: step.data})
				waitUntil(t, func() bool { r := env.Client.Routes(9); return len(r) == 1 && r[0].State == step.state })
			}
			for what, got := range map[string]Target{
				"COV notification": UnsubscribedCOVDelivery{Address: station, Origin: origin, Immediate: bbmd}.Target(),
				"Who-Am-I":         WhoAmIDelivery{Address: station, Origin: origin, Immediate: bbmd}.Target(),
			} {
				if got.Endpoint != hop {
					t.Errorf("%s: Target at %v, want %v", what, got.Endpoint, hop)
				}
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

// What a device said from its own address counts before what a BBMD forwarded
// in its name, and the latest of each kind counts.
func TestCapabilitiesSeenDirectlyFirst(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	device := pathEP("10.2.0.77")
	address := bacnet.LocalStation(bacnet.MustMAC([]byte{10, 2, 0, 77, 0xBA, 0xC0}))
	seen := func(via string, maxAPDU uint16, after time.Duration) *registryEntry {
		return &registryEntry{obs: DeviceObservation{Address: address, Origin: device, ImmediatePeer: pathEP(via), LastSeen: at.Add(after),
			Capabilities: DeviceCapabilities{MaxAPDULengthAccepted: Capability[uint16]{Value: maxAPDU, Known: true}}}}
	}
	target := Target{Address: address, Endpoint: device}
	for range 40 { // the map's order changes
		r := &Registry{byKey: map[observationKey]*registryEntry{{instance: 1}: seen("10.6.6.6", 50, time.Hour), {instance: 2}: seen("10.2.0.77", 1476, 0), {instance: 3}: seen("10.1.0.3", 206, 2*time.Hour)}}
		if caps, ok := r.ResolveCapabilities(target); !ok || caps.MaxAPDULengthAccepted.Value != 1476 {
			t.Fatalf("Max APDU %d, want what the device said itself", caps.MaxAPDULengthAccepted.Value)
		}
		delete(r.byKey, observationKey{instance: 2})
		if caps, ok := r.ResolveCapabilities(target); !ok || caps.MaxAPDULengthAccepted.Value != 206 {
			t.Fatalf("Max APDU %d, want the latest", caps.MaxAPDULengthAccepted.Value)
		}
	}
}

func TestRouterHop(t *testing.T) {
	for _, tc := range []struct{ origin, immediate, want string }{
		{"10.2.0.77", "10.1.0.3", "10.2.0.77"},
		{"10.2.0.77", "100.64.0.3", "10.2.0.77"},
		{"100.64.1.5", "192.0.2.3", "192.0.2.3"},
		{"192.168.1.5", "192.0.2.3", "192.0.2.3"},
		{"192.0.2.77", "10.1.0.3", "192.0.2.77"},
		{"10.2.0.77", "127.0.0.1", "127.0.0.1"},
		{"127.0.0.2", "127.0.0.1", "127.0.0.2"},
		{"127.0.0.1", "10.1.0.3", "10.1.0.3"},
		{"169.254.1.5", "10.1.0.3", "10.1.0.3"},
		{"169.254.1.5", "169.254.1.3", "169.254.1.5"},
		{"255.255.255.255", "10.1.0.3", "10.1.0.3"},
		{"0.0.0.0", "192.0.2.3", "192.0.2.3"},
		{"224.0.0.1", "192.0.2.3", "192.0.2.3"},
	} {
		if got := routerHop(pathEP(tc.origin), pathEP(tc.immediate)); got != pathEP(tc.want) {
			t.Errorf("origin %s from %s: %v, want %s", tc.origin, tc.immediate, got, tc.want)
		}
	}
	if got := routerHop(bip.Endpoint{}, pathEP("10.1.0.3")); got != pathEP("10.1.0.3") {
		t.Errorf("without an origin: %v", got)
	}
}
