// SPDX-License-Identifier: MIT

package server_test

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/client"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// A server on every address and a client on the broadcast address share the port (WithReuseAddr): the client hears a
// device's broadcast restart notification, and the server still gets the unicasts. Linux only: its loopback network
// has a broadcast address, 127.255.255.255, so the test needs no other interface.
func TestReuseAddrClientHearsBroadcastsBesideAServer(t *testing.T) {
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 77, Name: "beside", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(dev, server.WithLocalAddr("0.0.0.0:0"), server.WithReuseAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	port := srv.Local().Addr.Port()

	got := make(chan client.UnsubscribedCOVDelivery, 4)
	listener, err := client.New(client.WithLocalAddr(fmt.Sprintf("127.255.255.255:%d", port)), client.WithReuseAddr(),
		client.WithUnsubscribedCOVHandler(func(d client.UnsubscribedCOVDelivery) { got <- d }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	id := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 5}
	value := func(p bacnet.PropertyIdentifier, v bacnet.ApplicationValue) service.PropertyValue {
		return service.PropertyValue{Property: bacnet.PropertyReference{Identifier: p}, Value: v}
	}
	payload, err := service.EncodeCOVNotification(service.COVNotification{
		InitiatingDevice: id, MonitoredObject: id,
		Values: []service.PropertyValue{
			value(bacnet.PropertySystemStatus, bacnet.EnumValue(0)),
			value(bacnet.PropertyTimeOfDeviceRestart, bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: []bacnet.Element{
				{Context: true, TagNumber: 1, Value: bacnet.ApplicationValue{Kind: bacnet.ValueOctetString, OctetString: []byte{3}}},
			}}),
			value(bacnet.PropertyLastRestartReason, bacnet.EnumValue(1)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	nraw, err := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1,
		APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceUnconfirmedCOV, Payload: payload})})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: nraw})
	if err != nil {
		t.Fatal(err)
	}
	device, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = device.Close() }()
	if _, err := device.WriteTo(frame, &net.UDPAddr{IP: net.IPv4(127, 255, 255, 255), Port: int(port)}); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-got:
		if !d.Restart() || d.Notification.InitiatingDevice != id {
			t.Fatalf("delivery %+v", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the client on the broadcast address did not hear the restart notification")
	}

	// The unicasts are still the server's.
	c, err := client.New(client.WithLocalAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ep := bip.NewEndpoint(netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), port))
	if _, err := c.ReadProperty(ctx, client.Target{Endpoint: ep}, dev.Identifier(), bacnet.PropertyReference{Identifier: bacnet.PropertyObjectName}); err != nil {
		t.Fatalf("the server beside the client: %v", err)
	}
}
