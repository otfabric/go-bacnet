// SPDX-License-Identifier: MIT

package e2e_test

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bbmd"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/client"
	"github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// A BBMD configured as ANSI/ASHRAE 135-2024 has it (J.4.4, 12.56.38): the
// table is written to the Network Port object, Read-Broadcast-Distribution-
// Table still answers with the one in use, and ReinitializeDevice with
// ACTIVATE_CHANGES and the password puts it in use.
func TestNetworkPortConfiguresBBMD(t *testing.T) {
	tr, err := bip.ListenUDP(bip.UDPConfig{LocalAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	self := tr.Local()
	ones := [4]byte{255, 255, 255, 255}
	b, err := bbmd.New(bbmd.Config{Self: self, BDT: []bvlc.BDTEntry{{Endpoint: self, Mask: ones}}})
	if err != nil {
		t.Fatal(err)
	}
	s := startServer(t, server.WithTransport(recordFrames(t, tr)), server.WithBBMD(b), server.WithPassword("secret"))
	np, err := object.NewNetworkPort(object.NetworkPortConfig{Instance: 1, Name: "NP-1", Address: self.Addr, BBMD: b.Port(), WritableBBMD: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Device().Add(np); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(
		client.WithLocalAddr("127.0.0.1:0"),
		client.WithTransactionOptions(300*time.Millisecond, 0, time.Second),
		client.WithNetworkManagementEnabled(client.NetworkManagementConfirm),
		client.WithDeviceManagementEnabled(client.DeviceManagementConfirm),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx, target, port := ctxT(t), serverTarget(s), np.Identifier()

	table, err := c.ReadNetworkPortBDT(ctx, target, port)
	if err != nil || len(table) != 1 || table[0].BBMD.IP != self.Addr.Addr().As4() || table[0].BBMD.Port != self.Addr.Port() || table[0].Mask != ones {
		t.Fatalf("table %+v %v", table, err)
	}
	want := append(table, bacnet.BDTEntry{BBMD: bacnet.HostNPort{IP: [4]byte{127, 0, 0, 9}, Port: 47808}, Mask: ones})
	if err := c.WriteNetworkPortBDT(ctx, target, port, want); err != nil {
		t.Fatal(err)
	}
	pending := func() bool {
		t.Helper()
		v, err := c.ReadProperty(ctx, target, port, bacnet.PropertyReference{Identifier: bacnet.PropertyChangesPending})
		if err != nil {
			t.Fatal(err)
		}
		return v.Boolean
	}
	inUse := func() int {
		t.Helper()
		e, err := c.ReadBroadcastDistributionTable(ctx, s.Local())
		if err != nil {
			t.Fatal(err)
		}
		return len(e)
	}
	if got, err := c.ReadNetworkPortBDT(ctx, target, port); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("written table %+v %v", got, err)
	}
	if !pending() || inUse() != 1 {
		t.Fatalf("pending %v, %d entries in use", pending(), inUse())
	}
	err = c.ReinitializeDevice(ctx, target, service.ReinitializeDeviceRequest{State: service.ReinitializedActivateChanges})
	remoteError(t, err, bacnet.ErrorClassSecurity, bacnet.ErrorCodePasswordFailure)
	if !pending() || inUse() != 1 {
		t.Fatal("activated without the password")
	}
	pw := bacnet.CharacterString{Value: "secret"}
	for _, state := range []service.ReinitializedStateOfDevice{service.ReinitializedColdstart, service.ReinitializedActivateChanges} {
		if err := c.ReinitializeDevice(ctx, target, service.ReinitializeDeviceRequest{State: state, Password: &pw}); err != nil {
			t.Fatal(err)
		}
		if active := state == service.ReinitializedActivateChanges; pending() == active || (inUse() == 2) != active {
			t.Fatalf("state %d: pending %v, %d entries in use", state, pending(), inUse())
		}
	}

	// Without the opt-in nothing is sent.
	if err := newClient(t).WriteNetworkPortBDT(ctx, target, port, want); !errors.Is(err, client.ErrNetworkManagementDisabled) {
		t.Fatalf("without the opt-in: %v", err)
	}
	if err := c.WriteNetworkPortBDT(ctx, target, port, []bacnet.BDTEntry{{BBMD: bacnet.HostNPort{None: true}}}); !errors.Is(err, bacnet.ErrMalformed) {
		t.Fatalf("entry without an address: %v", err)
	}
	if _, err := c.ReadNetworkPortBDT(ctx, target, bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeNetworkPort, Instance: 9}); err == nil {
		t.Fatal("unknown port")
	}
}

// activator is an object whose pending change the server activates.
type activator struct {
	*object.Base
	calls atomic.Int32
	fail  atomic.Bool
}

func (a *activator) ActivateChanges(context.Context) error {
	a.calls.Add(1)
	if a.fail.Load() {
		return object.Err(bacnet.ErrorClassProperty, bacnet.ErrorCodeInvalidConfigurationData)
	}
	return nil
}

// Changes are activated for ACTIVATE_CHANGES and WARMSTART only, after the
// hook accepted the request, and a failure is the answer.
func TestReinitializeDeviceActivates(t *testing.T) {
	var refuse atomic.Bool
	s := startServer(t, server.WithHooks(server.Hooks{Reinitialize: func(context.Context, service.ReinitializedStateOfDevice) error {
		if refuse.Load() {
			return object.Err(bacnet.ErrorClassDevice, bacnet.ErrorCodeConfigurationInProgress)
		}
		return nil
	}}))
	a := &activator{Base: object.NewBase(bacnet.ObjectIdentifier{Type: 200, Instance: 1}, "A")}
	if err := s.Device().Add(a); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.WithLocalAddr("127.0.0.1:0"), client.WithDeviceManagementEnabled(client.DeviceManagementConfirm))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	send := func(st service.ReinitializedStateOfDevice) error {
		return c.ReinitializeDevice(ctxT(t), serverTarget(s), service.ReinitializeDeviceRequest{State: st})
	}
	for _, tc := range []struct {
		state service.ReinitializedStateOfDevice
		want  int32
	}{{service.ReinitializedColdstart, 0}, {service.ReinitializedWarmstart, 1}, {service.ReinitializedActivateChanges, 1}} {
		a.calls.Store(0)
		if err := send(tc.state); err != nil || a.calls.Load() != tc.want {
			t.Errorf("state %d: %v, %d activations", tc.state, err, a.calls.Load())
		}
	}
	a.calls.Store(0)
	refuse.Store(true)
	remoteError(t, send(service.ReinitializedActivateChanges), bacnet.ErrorClassDevice, bacnet.ErrorCodeConfigurationInProgress)
	if a.calls.Load() != 0 {
		t.Error("activated although the hook refused")
	}
	refuse.Store(false)
	a.fail.Store(true)
	remoteError(t, send(service.ReinitializedActivateChanges), bacnet.ErrorClassProperty, bacnet.ErrorCodeInvalidConfigurationData)
}

// A hook that accepts after the request was given up activates nothing.
func TestReinitializeDeviceLateHookActivatesNothing(t *testing.T) {
	s := startServer(t, server.WithTransactionOptions(100*time.Millisecond, 0, time.Second), server.WithHooks(server.Hooks{
		Reinitialize: func(ctx context.Context, _ service.ReinitializedStateOfDevice) error { <-ctx.Done(); return nil },
	}))
	a := &activator{Base: object.NewBase(bacnet.ObjectIdentifier{Type: 200, Instance: 1}, "A")}
	if err := s.Device().Add(a); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.WithLocalAddr("127.0.0.1:0"), client.WithDeviceManagementEnabled(client.DeviceManagementConfirm), client.WithTransactionOptions(300*time.Millisecond, 0, time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.ReinitializeDevice(ctxT(t), serverTarget(s), service.ReinitializeDeviceRequest{State: service.ReinitializedActivateChanges}); err == nil {
		t.Fatal("acknowledged")
	}
	_ = s.Close() // waits for the worker
	if n := a.calls.Load(); n != 0 {
		t.Fatalf("%d activations", n)
	}
}
