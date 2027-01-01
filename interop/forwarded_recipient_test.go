// SPDX-License-Identifier: MIT

//go:build interop

package interop

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// TestForwardedEventRecipient: the peer is a device recipient whose I-Am a
// BBMD forwarded. The server asks the peer whether it is the device, which
// the peer has to answer, and sends the event notification to it and none to
// the BBMD. The BBMD is a socket of the test, which also writes the I-Am in
// the peer's name: a peer broadcasts its own on a network the test cannot
// put a BBMD in. What the peer does with the notification is not checked.
func TestForwardedEventRecipient(t *testing.T) {
	peers := []interopPeer{stackPeer(), bacpypes3Peer(), bacnet4jPeer(), bacpypesPeer(), bacnetJSPeer()}
	forPeers(t, peers, func(t *testing.T, dev deviceFixture, peer *peerHandle) {
		forwardedRecipient(t, peer.endpoint, deviceObject(dev))
	})
}

// sentTransport records what the server sends.
type sentTransport struct {
	bip.Transport
	mu   sync.Mutex
	sent []bip.OutboundPacket
}

func (s *sentTransport) Send(ctx context.Context, p bip.OutboundPacket) error {
	s.mu.Lock()
	s.sent = append(s.sent, p)
	s.mu.Unlock()
	return s.Transport.Send(ctx, p)
}

// notified returns where event notifications went.
func (s *sentTransport) notified(t *testing.T) (to []bip.Endpoint) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	limits := bacnet.DefaultDecodeLimits()
	for _, p := range s.sent {
		m, err := bvlc.Parse(p.Data, limits)
		if err != nil {
			t.Fatal(err)
		}
		n, _, err := npdu.Parse(m.Payload, limits)
		if err != nil {
			t.Fatal(err)
		}
		if a, err := apdu.Parse(n.APDU, limits); err == nil && a.Type == apdu.TypeUnconfirmedRequest &&
			a.UnconfirmedRequest.ServiceChoice == apdu.ServiceUnconfirmedEventNotification {
			to = append(to, p.Destination)
		}
	}
	return to
}

func forwardedRecipient(t *testing.T, peer bip.Endpoint, device bacnet.ObjectIdentifier) {
	probe, err := net.Dial("udp4", peer.Addr.String())
	if err != nil {
		t.Fatal(err)
	}
	local := probe.LocalAddr().(*net.UDPAddr).AddrPort().Addr()
	_ = probe.Close()
	udp, err := bip.ListenUDP(bip.UDPConfig{LocalAddr: netip.AddrPortFrom(local, 0).String()})
	if err != nil {
		t.Fatal(err)
	}
	tr := &sentTransport{Transport: udp}
	bbmd, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bbmd.Close() }()

	d, err := object.NewDevice(object.DeviceConfig{Instance: 3999999, Name: "forwarded-recipient", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	nc, err := object.NewNotificationClass(object.NotificationClassConfig{Instance: 1, Name: "NC-1", Recipients: []object.Destination{
		{ValidDays: 0x7F, To: bacnet.Time{Hour: 23, Minute: 59, Second: 59, Hundredths: 99}, Device: &device, ProcessID: 1, Transitions: 7},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ai, err := object.NewAnalogInput(object.PointConfig{Instance: 1, Name: "AI-1", Value: 50, Events: &object.EventConfig{
		NotificationClass: 1, EventEnable: 7, NotifyType: object.NotifyAlarm, HighLimit: 80, LowLimit: 20, Deadband: 2,
		LimitEnable: object.LimitEnableHigh | object.LimitEnableLow,
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []object.Object{nc, ai} {
		if err := d.Add(o); err != nil {
			t.Fatal(err)
		}
	}
	s, err := server.New(d, server.WithTransport(tr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	iAm, err := service.EncodeIAm(service.IAm{Device: device, MaxAPDULength: 1476, VendorID: 1})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceIAm, Payload: iAm})})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: peer.Addr.Addr().As4(), OriginPort: peer.Addr.Port(), Payload: raw})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bbmd.WriteToUDPAddrPort(frame, s.Local().Addr); err != nil {
		t.Fatal(err)
	}
	// The alarm comes and goes until the peer has answered and gets one.
	deadline := time.Now().Add(15 * time.Second)
	for v := float32(95); len(tr.notified(t)) == 0; v = 145 - v {
		if time.Now().After(deadline) {
			t.Fatal("no event notification: the peer did not confirm that it is the device")
		}
		if err := ai.SetPresentValue(bacnet.RealValue(v)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	for _, to := range tr.notified(t) {
		if !to.Equal(peer) {
			t.Errorf("event notification sent to %v, want the peer %v", to, peer)
		}
	}
}
