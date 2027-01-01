// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

// Every BVLC function from a non-IPv4 or zero immediate peer is ignored:
// nothing is sent, nothing registered and nothing delivered.
func TestHandleBVLCNonIPv4PeerIgnored(t *testing.T) {
	b, r, _ := newTest(t)
	ctx := context.Background()
	del, _ := bvlc.EncodeDeleteFDTEntry(nil, fd)
	origin := ep("10.1.0.30:47808")
	msgs := []bvlc.Message{
		{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60},
		{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: whoIs},
		{Function: bvlc.FunctionDistributeBroadcastToNetwork, Payload: whoIs},
		{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: whoIs},
		{Function: bvlc.FunctionReadBroadcastDistributionTable},
		{Function: bvlc.FunctionWriteBroadcastDistributionTable},
		{Function: bvlc.FunctionReadForeignDeviceTable},
		{Function: bvlc.FunctionDeleteForeignDeviceTableEntry, Payload: del},
		{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: whoIs},
	}
	for _, from := range []bip.Endpoint{
		ep("[2001:db8::1]:47808"),
		ep("[::ffff:10.0.0.9]:47808"),
		{},
	} {
		for _, m := range msgs {
			if deliver, _ := b.HandleBVLC(ctx, m, from, r.send); deliver {
				t.Errorf("%v from %q delivered", m.Function, from.String())
			}
		}
	}
	if pk := r.take(); len(pk) != 0 {
		t.Fatalf("sent %d packets: %+v", len(pk), pk)
	}
	if len(b.FDT()) != 0 {
		t.Fatalf("FDT: %+v", b.FDT())
	}
	if _, err := forwarded(ep("[2001:db8::1]:47808"), whoIs); err == nil {
		t.Fatal("forwarded accepted a non-IPv4 origin")
	}
}

// A Forwarded-NPDU from a node that is not a BDT peer is delivered locally
// only: not rebroadcast, not sent to the foreign devices.
func TestForwardedFromNonPeerDeliveredLocallyOnly(t *testing.T) {
	b, r, _ := newTest(t)
	ctx := context.Background()
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, fd, r.send)
	r.take()
	origin := ep("192.0.2.7:47808")
	fw := bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: whoIs}
	for _, from := range []bip.Endpoint{ep("198.51.100.9:47808"), fd, local} {
		deliver, o := b.HandleBVLC(ctx, fw, from, r.send)
		if !deliver || !o.Equal(origin) {
			t.Fatalf("from %s: deliver=%v origin=%s", from, deliver, o)
		}
		if pk := r.take(); len(pk) != 0 {
			t.Fatalf("from %s: redistributed %+v", from, dests(pk))
		}
	}
	// A confirmed request is never accepted as a broadcast.
	confirmed := []byte{0x01, 0x04, 0x00, 0x05, 0x01, 0x0C}
	fw.Payload = confirmed
	if deliver, _ := b.HandleBVLC(ctx, fw, peerOne, r.send); deliver || len(r.take()) != 0 {
		t.Fatal("confirmed Forwarded-NPDU accepted")
	}
}

// A BDT peer cannot register as a foreign device, and a foreign device
// entry that names a BDT peer or the immediate sender receives nothing.
func TestPeerNotForeignDevice(t *testing.T) {
	b, r, clk := newTest(t)
	ctx := context.Background()
	for _, from := range []bip.Endpoint{peerOne, peerTwo} {
		b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, from, r.send)
		if code := resultCode(t, r.take(), from); code != bvlc.ResultRegisterForeignDeviceNAK {
			t.Fatalf("register %s: %#x", from, code)
		}
	}
	if err := b.admit(self, 60); !errors.Is(err, ErrPeerRegistration) {
		t.Fatalf("register self: %v", err)
	}
	if len(b.FDT()) != 0 {
		t.Fatalf("FDT: %+v", b.FDT())
	}
	// Entries placed directly, past admit, to test distribute alone.
	b.mu.Lock()
	b.fdt[peerOne] = foreign{ttl: 60, expires: clk.t.Add(time.Hour)}
	b.fdt[fd] = foreign{ttl: 60, expires: clk.t.Add(time.Hour)}
	b.mu.Unlock()
	remote := ep("10.1.0.30:47808")
	fw := bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: remote.Addr.Addr().As4(), OriginPort: remote.Addr.Port(), Payload: whoIs}
	b.HandleBVLC(ctx, fw, peerOne, r.send)
	d := dests(r.take())
	if _, ok := d[peerOne.String()]; ok || len(d) != 2 {
		t.Fatalf("two-hop forward: %v", d)
	}
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionDistributeBroadcastToNetwork, Payload: whoIs}, fd, r.send)
	d = dests(r.take())
	if _, ok := d[fd.String()]; ok {
		t.Fatalf("DBTN back to the sender: %v", d)
	}
}

// relay delivers the packets one BBMD sends to the other BBMD and counts
// the hops of one forwarded broadcast.
func relay(t *testing.T, nodes map[bip.Endpoint]*BBMD, recs map[bip.Endpoint]*recorder, start bip.Endpoint, limit int) int {
	t.Helper()
	ctx := context.Background()
	lim := bacnet.DefaultDecodeLimits()
	hops := 0
	queue := []bip.Endpoint{start}
	for len(queue) > 0 && hops < limit {
		from := queue[0]
		queue = queue[1:]
		for _, p := range recs[from].take() {
			to, ok := nodes[p.Destination]
			if !ok {
				continue
			}
			m, err := bvlc.Parse(p.Data, lim)
			if err != nil {
				t.Fatal(err)
			}
			if m.Function != bvlc.FunctionForwardedNPDU {
				continue
			}
			hops++
			to.HandleBVLC(ctx, m, from, recs[p.Destination].send)
			queue = append(queue, p.Destination)
		}
	}
	return hops
}

// Two BBMDs registered as each other's foreign device: a broadcast is
// forwarded once and stops there.
func TestTwoBBMDsAsForeignDevicesStopAfterOneHop(t *testing.T) {
	aEP, bEP := ep("10.0.0.1:47808"), ep("10.9.0.1:47808")
	clk := &fakeClock{t: time.Unix(1000, 0)}
	a, _ := clocked(Config{Self: aEP}, clk)
	bb, _ := clocked(Config{Self: bEP}, clk)
	ra, rb := &recorder{}, &recorder{}
	ctx := context.Background()
	reg := bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 0xFFFF}
	a.HandleBVLC(ctx, reg, bEP, ra.send)
	bb.HandleBVLC(ctx, reg, aEP, rb.send)
	ra.take()
	rb.take()
	nodes := map[bip.Endpoint]*BBMD{aEP: a, bEP: bb}
	recs := map[bip.Endpoint]*recorder{aEP: ra, bEP: rb}

	// A Forwarded-NPDU from an unrelated node: delivered at A only.
	origin := ep("192.0.2.7:47808")
	fw := bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: whoIs}
	if deliver, _ := a.HandleBVLC(ctx, fw, ep("198.51.100.9:47808"), ra.send); !deliver {
		t.Fatal("not delivered")
	}
	if hops := relay(t, nodes, recs, aEP, 100); hops != 0 {
		t.Fatalf("forwarded %d hops", hops)
	}
	// A local broadcast at A reaches B (its foreign device) once.
	a.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: whoIs}, ep("10.0.0.20:47808"), ra.send)
	if hops := relay(t, nodes, recs, aEP, 100); hops != 1 {
		t.Fatalf("forwarded %d hops, want 1", hops)
	}
}

// Two BBMDs in each other's BDT, with a stale foreign device entry naming
// the other: a broadcast does not circulate.
func TestTwoPeerBBMDsDoNotLoop(t *testing.T) {
	aEP, bEP := ep("10.0.0.1:47808"), ep("10.9.0.1:47808")
	clk := &fakeClock{t: time.Unix(1000, 0)}
	bdt := []bvlc.BDTEntry{{Endpoint: aEP, Mask: ones}, {Endpoint: bEP, Mask: ones}}
	a, _ := clocked(Config{Self: aEP, BDT: bdt}, clk)
	bb, _ := clocked(Config{Self: bEP, BDT: bdt}, clk)
	ra, rb := &recorder{}, &recorder{}
	ctx := context.Background()
	reg := bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 0xFFFF}
	a.HandleBVLC(ctx, reg, bEP, ra.send)
	if code := resultCode(t, ra.take(), bEP); code != bvlc.ResultRegisterForeignDeviceNAK {
		t.Fatalf("peer registered: %#x", code)
	}
	for _, x := range []struct {
		b     *BBMD
		other bip.Endpoint
	}{{a, bEP}, {bb, aEP}} {
		x.b.mu.Lock()
		x.b.fdt[x.other] = foreign{ttl: 0xFFFF, expires: clk.t.Add(time.Hour)}
		x.b.mu.Unlock()
	}
	nodes := map[bip.Endpoint]*BBMD{aEP: a, bEP: bb}
	recs := map[bip.Endpoint]*recorder{aEP: ra, bEP: rb}
	a.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: whoIs}, ep("10.0.0.20:47808"), ra.send)
	if hops := relay(t, nodes, recs, aEP, 100); hops != 1 {
		t.Fatalf("forwarded %d hops, want 1", hops)
	}
	origin := netip.MustParseAddrPort("192.0.2.7:47808")
	fw := bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr().As4(), OriginPort: origin.Port(), Payload: whoIs}
	a.HandleBVLC(ctx, fw, bEP, ra.send)
	if hops := relay(t, nodes, recs, aEP, 100); hops != 0 {
		t.Fatalf("forwarded %d hops, want 0", hops)
	}
}

// oneHopPair is two BBMDs in each other's BDT with a /24 mask, so that each
// reaches the other at the broadcast address of its subnet.
func oneHopPair(t *testing.T, aEP, bEP bip.Endpoint) (a, bb *BBMD, clk *fakeClock) {
	t.Helper()
	clk = &fakeClock{t: time.Unix(1000, 0)}
	bdt := []bvlc.BDTEntry{{Endpoint: aEP, Mask: c24}, {Endpoint: bEP, Mask: c24}}
	a, err := clocked(Config{Self: aEP, BDT: bdt}, clk)
	if err != nil {
		t.Fatal(err)
	}
	bb, err = clocked(Config{Self: bEP, BDT: bdt}, clk)
	if err != nil {
		t.Fatal(err)
	}
	return a, bb, clk
}

// The addresses at which a one-hop peer or the BBMD itself receives
// broadcasts cannot register as a foreign device; other addresses of the
// same subnets, and the same address with another port, can.
func TestBroadcastAddressNotForeignDevice(t *testing.T) {
	a, _, _ := oneHopPair(t, ep("10.0.1.1:47808"), ep("10.0.2.1:47808"))
	r := &recorder{}
	ctx := context.Background()
	reg := bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}
	for _, from := range []string{"10.0.2.255:47808", "10.0.1.255:47808", "10.0.2.0:47808", "10.0.1.0:47808", "255.255.255.255:47808", "10.0.2.1:47808", "10.0.1.1:47808"} {
		if err := a.admit(ep(from), 60); !errors.Is(err, ErrPeerRegistration) {
			t.Errorf("admit %s: %v, want ErrPeerRegistration", from, err)
		}
	}
	a.HandleBVLC(ctx, reg, ep("10.0.2.255:47808"), r.send)
	if code := resultCode(t, r.take(), ep("10.0.2.255:47808")); code != bvlc.ResultRegisterForeignDeviceNAK {
		t.Errorf("register the peer's broadcast address: %#x", code)
	}
	if fdt := a.FDT(); len(fdt) != 0 {
		t.Errorf("FDT: %+v", fdt)
	}
	for _, from := range []string{"10.0.2.20:47808", "10.0.2.254:47808", "10.0.1.20:47808", "10.0.2.255:47809"} {
		a.HandleBVLC(ctx, reg, ep(from), r.send)
		if code := resultCode(t, r.take(), ep(from)); code != bvlc.ResultSuccessfulCompletion {
			t.Errorf("register %s: %#x", from, code)
		}
	}
}

// One-hop peers whose FDTs hold an address at which the other receives
// broadcasts: a broadcast is forwarded once and stops there.
func TestOneHopPeerBBMDsDoNotLoop(t *testing.T) {
	for _, tc := range []struct {
		name     string
		a, b     string
		atA, atB string // foreign device entries
	}{
		{"directed broadcast", "10.0.1.1:47808", "10.0.2.1:47808", "10.0.2.255:47808", "10.0.1.255:47808"},
		{"all-zeros broadcast", "10.0.1.1:47808", "10.0.2.1:47808", "10.0.2.0:47808", "10.0.1.0:47808"},
		{"limited broadcast on one link", "10.0.1.1:47808", "10.0.1.2:47808", "255.255.255.255:47808", "255.255.255.255:47808"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			aEP, bEP := ep(tc.a), ep(tc.b)
			a, bb, clk := oneHopPair(t, aEP, bEP)
			// Entries placed directly, past admit, to test distribute alone.
			a.fdt[ep(tc.atA)] = foreign{ttl: 0xFFFF, expires: clk.t.Add(time.Hour)}
			bb.fdt[ep(tc.atB)] = foreign{ttl: 0xFFFF, expires: clk.t.Add(time.Hour)}
			ra, rb := &recorder{}, &recorder{}
			ctx := context.Background()
			whois := bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: whoIs}
			a.HandleBVLC(ctx, whois, ep("10.0.1.20:47808"), ra.send)
			// The first hop goes to B through the BDT only.
			first := ra.take()
			if len(first) != 1 || !first[0].Destination.Equal(forwardAddress(bvlc.BDTEntry{Endpoint: bEP, Mask: c24})) {
				t.Fatalf("A sent %+v", first)
			}
			// What each BBMD sends on is relayed to the other.
			m, err := bvlc.Parse(first[0].Data, bacnet.DefaultDecodeLimits())
			if err != nil {
				t.Fatal(err)
			}
			bb.HandleBVLC(ctx, m, aEP, rb.send)
			if pk := rb.take(); len(pk) != 0 {
				t.Fatalf("B sent the peer's broadcast on to %v", pk[0].Destination)
			}
			// The other direction, from B as the peer.
			a.HandleBVLC(ctx, m, bEP, ra.send)
			if pk := ra.take(); len(pk) != 0 {
				t.Fatalf("A sent the peer's broadcast on to %v", pk[0].Destination)
			}
		})
	}
}

// The all-zeros address of a subnet is a broadcast address only where the
// mask leaves a subnet with one: an all-ones mask names a host, and both
// addresses of a /31 are hosts.
func TestAllZerosAddressOfHostMasksCanRegister(t *testing.T) {
	for _, tc := range []struct {
		mask bvlc.IPv4Mask
		peer string
		from string
		want error
	}{
		{ones, "10.0.2.1:47808", "10.0.2.0:47808", nil},
		{bvlc.IPv4Mask{255, 255, 255, 254}, "10.0.2.1:47808", "10.0.2.0:47808", nil},
		{bvlc.IPv4Mask{255, 255, 255, 252}, "10.0.2.1:47808", "10.0.2.0:47808", ErrPeerRegistration},
		{bvlc.IPv4Mask{255, 255, 254, 0}, "10.0.3.1:47808", "10.0.2.0:47808", ErrPeerRegistration},
		{bvlc.IPv4Mask{255, 255, 254, 0}, "10.0.3.1:47808", "10.0.3.0:47808", nil},
	} {
		b, err := New(Config{Self: self, BDT: []bvlc.BDTEntry{{Endpoint: ep(tc.peer), Mask: tc.mask}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.admit(ep(tc.from), 60); !errors.Is(err, tc.want) {
			t.Errorf("mask %v, peer %s: admit %s: %v, want %v", tc.mask, tc.peer, tc.from, err, tc.want)
		}
	}
}

// A broadcast address of a peer's subnet is refused as a foreign device,
// but it is not the peer: a Forwarded-NPDU from it is delivered to the
// local device only.
func TestForwardedFromPeerBroadcastAddressDeliveredLocallyOnly(t *testing.T) {
	b, r, _ := newTest(t)
	ctx := context.Background()
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, fd, r.send)
	r.take()
	origin := ep("10.2.0.30:47808")
	fw := bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: whoIs}
	for _, from := range []bip.Endpoint{ep("10.2.0.255:47808"), ep("10.2.0.0:47808"), ep("255.255.255.255:47808")} {
		deliver, o := b.HandleBVLC(ctx, fw, from, r.send)
		if !deliver || !o.Equal(origin) {
			t.Errorf("from %s: deliver=%v origin=%s", from, deliver, o)
		}
		if pk := r.take(); len(pk) != 0 {
			t.Errorf("from %s: redistributed to %v", from, dests(pk))
		}
	}
	// From the peer itself it goes to the foreign device.
	b.HandleBVLC(ctx, fw, peerTwo, r.send)
	if d := dests(r.take()); len(d) != 1 || d[fd.String()].Function != bvlc.FunctionForwardedNPDU {
		t.Errorf("from the peer: %v", d)
	}
}

// A registration from an address that is not one node's, or from port 0,
// which no datagram can be sent to, is refused and takes no place in the
// FDT.
func TestUnusableAddressNotForeignDevice(t *testing.T) {
	var log factLog
	b, rec, _ := observed(t, log.observe, false)
	for _, from := range []bip.Endpoint{ep("192.168.5.5:0"), ep("224.0.0.1:47808"), ep("239.255.255.250:47808"), ep("0.0.0.0:47808")} {
		b.HandleBVLC(context.Background(), bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, from, rec.send)
		if code := resultCode(t, rec.take(), from); code != bvlc.ResultRegisterForeignDeviceNAK {
			t.Errorf("%v: result %#x, want the NAK", from, code)
		}
		if f := log.take(); len(f) != 1 || f[0].Kind != FactRegistrationRefused || f[0].Err == nil || errors.Is(f[0].Err, ErrTableFull) || errors.Is(f[0].Err, ErrPeerRegistration) {
			t.Errorf("%v: facts %+v, want a refusal for the address", from, f)
		}
		if n := len(b.FDT()); n != 0 {
			t.Errorf("%v: %d entries", from, n)
			b.DeleteForeignDevice(from)
			log.take()
		}
	}
}
