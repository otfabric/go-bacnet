// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/service"
)

var dev0 = bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 1}

// unconfirmedSends calls every helper of the client that sends an
// unconfirmed request, keyed by its service choice.
func unconfirmedSends(vp *virtualPair) map[uint8]func(context.Context) error {
	c, dest := vp.Client, vp.Peer
	dev := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 7}
	return map[uint8]func(context.Context) error{
		apdu.ServiceWhoIs: func(ctx context.Context) error { return c.SendWhoIs(ctx, dest, false, DiscoveryOptions{}) },
		apdu.ServiceWhoHas: func(ctx context.Context) error {
			return c.SendWhoHas(ctx, dest, false, WhoHasOptions{Object: &dev0})
		},
		apdu.ServiceUnconfirmedPrivateTransfer: func(ctx context.Context) error {
			return c.UnconfirmedPrivateTransfer(ctx, dest, false, service.PrivateTransfer{VendorID: 1, ServiceNumber: 2})
		},
		apdu.ServiceUnconfirmedTextMessage: func(ctx context.Context) error {
			return c.UnconfirmedTextMessage(ctx, dest, false, service.TextMessage{TextMessageSourceDevice: dev, Message: "hi"})
		},
		apdu.ServiceTimeSynchronization: func(ctx context.Context) error {
			return c.TimeSynchronization(ctx, dest, false, service.TimeSynchronization{})
		},
		apdu.ServiceUTCTimeSynchronization: func(ctx context.Context) error {
			return c.UTCTimeSynchronization(ctx, dest, false, service.TimeSynchronization{})
		},
		apdu.ServiceWriteGroup: func(ctx context.Context) error {
			return c.WriteGroup(ctx, dest, false, service.WriteGroup{GroupNumber: 1, WritePriority: 8, ChangeList: []bacnet.Element{{Value: bacnet.UnsignedValue(1)}}})
		},
		apdu.ServiceWhoAmI: func(ctx context.Context) error {
			return c.WhoAmI(ctx, dest, false, service.WhoAmI{VendorID: 1, ModelName: "m", SerialNumber: "s"})
		},
		apdu.ServiceYouAre: func(ctx context.Context) error {
			return c.YouAre(ctx, dest, false, service.YouAre{VendorID: 1, ModelName: "m", SerialNumber: "s", Device: dev})
		},
		apdu.ServiceIAm: func(ctx context.Context) error {
			return c.InvokeUnconfirmed(ctx, vp.Target, apdu.ServiceIAm, nil)
		},
	}
}

// TestAllowedUnconfirmedServices: with an empty list every helper that
// sends an unconfirmed request fails with ErrServiceNotAllowed, sends
// nothing and is reported as a FactSendRefused; with its own service
// listed, each sends exactly its request.
func TestAllowedUnconfirmedServices(t *testing.T) {
	var log askLog
	vp := newVirtualPair(t, WithAllowedUnconfirmedServices(), WithObserver(log.observe))
	ctx := context.Background()
	sends := unconfirmedSends(vp)
	for choice, send := range sends {
		err := send(ctx)
		if !errors.Is(err, ErrServiceNotAllowed) || !errors.Is(err, bacnet.ErrUnsupported) {
			t.Fatalf("service %d: %v", choice, err)
		}
	}
	if n := len(vp.ClientTr.Outbox()); n != 0 {
		t.Fatalf("%d datagrams sent", n)
	}
	_, facts := log.snapshot()
	if len(facts) != len(sends) {
		t.Fatalf("%d facts for %d refusals", len(facts), len(sends))
	}
	for _, f := range facts {
		o := f.Outbound
		if f.Kind != FactSendRefused || o.Confirmed || sends[o.Service] == nil || o.Destination != vp.Peer || !errors.Is(f.Err, ErrServiceNotAllowed) {
			t.Fatalf("fact %+v", f)
		}
	}

	for choice := range sends {
		vp := newVirtualPair(t, WithAllowedUnconfirmedServices(choice))
		if err := unconfirmedSends(vp)[choice](ctx); err != nil {
			t.Fatalf("service %d listed: %v", choice, err)
		}
		got := sentAPDUs(t, vp.ClientTr, 0)
		if len(got) != 1 || got[0].Type != apdu.TypeUnconfirmedRequest || got[0].UnconfirmedRequest.ServiceChoice != choice {
			t.Fatalf("service %d listed: sent %+v", choice, got)
		}
	}
}

// TestAllowedConfirmedServicesSweep sends every confirmed service choice
// through InvokeConfirmed to a client that allows ReadProperty only: each
// other one fails before an invoke ID is taken, nothing is sent and each
// refusal is one fact; the typed helpers and the class gate keep working
// beside the table.
func TestAllowedConfirmedServicesSweep(t *testing.T) {
	var log askLog
	vp := newVirtualPair(t,
		WithAllowedConfirmedServices(apdu.ServiceReadProperty, apdu.ServiceDeviceCommunicationControl),
		WithObserver(log.observe))
	ctx := context.Background()
	for choice := range 256 {
		if choice == apdu.ServiceReadProperty || choice == apdu.ServiceDeviceCommunicationControl {
			continue
		}
		_, err := vp.Client.InvokeConfirmed(ctx, vp.Target, uint8(choice), nil, ConfirmedInvokeOptions{})
		if !errors.Is(err, ErrServiceNotAllowed) {
			t.Fatalf("service %d: %v", choice, err)
		}
	}
	err := vp.Client.WriteProperty(ctx, vp.Target, bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1},
		bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}, bacnet.RealValue(1), nil)
	if !errors.Is(err, ErrServiceNotAllowed) || err.Error() != ErrServiceNotAllowed.Error()+": WriteProperty" {
		t.Fatalf("WriteProperty: %v", err)
	}
	// Listed, DeviceCommunicationControl still needs its operation class.
	if err := vp.Client.DeviceCommunicationControl(ctx, vp.Target, service.DeviceCommunicationControlRequest{}); !errors.Is(err, bacnet.ErrDeviceManagementDisabled) {
		t.Fatalf("DeviceCommunicationControl: %v", err)
	}
	if n := len(vp.ClientTr.Outbox()); n != 0 {
		t.Fatalf("%d datagrams sent", n)
	}
	vp.Client.tx.mu.Lock()
	held := len(vp.Client.tx.inUse) + len(vp.Client.tx.reserved)
	vp.Client.tx.mu.Unlock()
	if held != 0 {
		t.Fatalf("%d invoke IDs taken", held)
	}
	_, facts := log.snapshot()
	if len(facts) != 254+1 { // InvokeConfirmed, and WriteProperty
		t.Fatalf("%d facts", len(facts))
	}
	for _, f := range facts {
		if f.Kind != FactSendRefused || !f.Outbound.Confirmed || f.Outbound.Destination != vp.Peer || f.Outbound.Address != vp.Target.Address {
			t.Fatalf("fact %+v", f)
		}
	}

	// The listed service goes out.
	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go serveComplexACK(serveCtx, vp.PeerTr, vp.Local, func(uint8) ([]byte, error) {
		return service.EncodeReadPropertyACK(service.ReadPropertyACK{
			Object:   bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1},
			Property: bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}, Value: bacnet.RealValue(2),
		})
	})
	if _, err := vp.Client.ReadProperty(ctx, vp.Target, bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1},
		bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}); err != nil {
		t.Fatalf("ReadProperty listed: %v", err)
	}
}

// TestAllowedServicesUnsetAndReplaced: without the options nothing is
// refused; a later option replaces the list of an earlier one; an observer
// that panics or ends its goroutine changes nothing the call returns.
func TestAllowedServicesUnsetAndReplaced(t *testing.T) {
	ctx := context.Background()
	vp := newVirtualPair(t)
	if err := vp.Client.SendWhoIs(ctx, vp.Peer, false, DiscoveryOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, observer := range []func(Fact){func(Fact) { panic("observer") }, func(Fact) { runtime.Goexit() }} {
		vp := newVirtualPair(t,
			WithAllowedUnconfirmedServices(apdu.ServiceWhoIs),
			WithAllowedUnconfirmedServices(apdu.ServiceWhoHas),
			WithObserver(observer))
		if err := vp.Client.SendWhoHas(ctx, vp.Peer, false, WhoHasOptions{Object: &dev0}); err != nil {
			t.Fatal(err)
		}
		if err := vp.Client.SendWhoIs(ctx, vp.Peer, false, DiscoveryOptions{}); !errors.Is(err, ErrServiceNotAllowed) {
			t.Fatalf("Who-Is after the list was replaced: %v", err)
		}
	}
	names := map[string]bool{FactDecided.String(): true, FactSendRefused.String(): true, FactKind(9).String(): true}
	if len(names) != 3 {
		t.Fatalf("names %v", names)
	}
}

// TestAllowedServicesAllocations: the allow-list check of a request it
// lets through, and the check without a list, allocate nothing (go1.27.4
// darwin/arm64).
func TestAllowedServicesAllocations(t *testing.T) {
	for _, opts := range [][]Option{nil, {WithAllowedConfirmedServices(apdu.ServiceReadProperty)}} {
		c := &Client{cfg: defaultConfig()}
		for _, o := range opts {
			o(&c.cfg)
		}
		r := OutboundRequest{Confirmed: true, Service: apdu.ServiceReadProperty}
		if a := testing.AllocsPerRun(200, func() { _ = c.allowSend(r) }); a != 0 {
			t.Fatalf("%v allocations", a)
		}
	}
}
