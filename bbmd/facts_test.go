// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

type factLog struct {
	mu    sync.Mutex
	facts []Fact
}

func (l *factLog) observe(f Fact) {
	l.mu.Lock()
	l.facts = append(l.facts, f)
	l.mu.Unlock()
}

func (l *factLog) take() []Fact {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.facts
	l.facts = nil
	return out
}

func observed(t *testing.T, observe func(Fact), reject bool) (*BBMD, *recorder, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1000, 0)}
	b, err := New(Config{Self: self, BDT: []bvlc.BDTEntry{{Endpoint: self, Mask: ones}, {Endpoint: peerOne, Mask: ones}}, MaxForeignDevices: 1, Now: clk.now, Observe: observe, RejectRegistrations: reject})
	if err != nil {
		t.Fatal(err)
	}
	return b, &recorder{}, clk
}

// TestAdmissionFacts: every registration made, refused, deleted and
// expired, and every refused Distribute-Broadcast-To-Network, is a typed
// fact with the addresses and the reason.
func TestAdmissionFacts(t *testing.T) {
	var log factLog
	b, rec, clk := observed(t, log.observe, false)
	ctx := context.Background()
	other := ep("192.168.5.6:47808")
	register := func(from bip.Endpoint) {
		b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, from, rec.send)
	}
	register(fd)
	register(other)   // table full
	register(peerOne) // a BDT peer
	confirmed := []byte{0x01, 0x04, 0x00, 0x05, 0x01, 0x0C}
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionDistributeBroadcastToNetwork, Payload: []byte{0x01, 0x00, 0x10, 0x08}}, other, rec.send)
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionDistributeBroadcastToNetwork, Payload: confirmed}, fd, rec.send)
	del, err := bvlc.EncodeDeleteFDTEntry(nil, fd)
	if err != nil {
		t.Fatal(err)
	}
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionDeleteForeignDeviceTableEntry, Payload: del}, other, rec.send)
	register(fd)
	if !b.DeleteForeignDevice(fd) || b.DeleteForeignDevice(fd) {
		t.Fatal("DeleteForeignDevice")
	}
	register(fd)
	clk.t = clk.t.Add(time.Minute)
	if len(b.FDT()) != 0 {
		t.Fatal("registration did not expire")
	}
	want := []struct {
		kind  FactKind
		from  bip.Endpoint
		entry bip.Endpoint
		err   error
	}{
		{FactRegistered, fd, fd, nil},
		{FactRegistrationRefused, other, other, ErrTableFull},
		{FactRegistrationRefused, peerOne, peerOne, ErrPeerRegistration},
		{FactDistributeRefused, other, other, ErrNotRegistered},
		{FactDistributeRefused, fd, fd, ErrConfirmedBroadcast},
		{FactDeleted, other, fd, nil},
		{FactRegistered, fd, fd, nil},
		{FactDeleted, bip.Endpoint{}, fd, nil},
		{FactRegistered, fd, fd, nil},
		{FactExpired, bip.Endpoint{}, fd, nil},
	}
	got := log.take()
	if len(got) != len(want) {
		t.Fatalf("facts %+v", got)
	}
	for i, w := range want {
		g := got[i]
		if g.Kind != w.kind || g.From != w.from || g.Entry != w.entry || !errors.Is(g.Err, w.err) || (w.err == nil) != (g.Err == nil) {
			t.Fatalf("fact %d: %+v, want %+v", i, g, w)
		}
	}
	if got[0].TTL != 10 || got[len(got)-1].TTL != 10 {
		t.Fatalf("TTL %d, %d", got[0].TTL, got[len(got)-1].TTL)
	}

	r, rec, _ := observed(t, log.observe, true)
	r.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, fd, rec.send)
	if f := log.take(); len(f) != 1 || !errors.Is(f[0].Err, ErrRegistrationsRejected) {
		t.Fatalf("facts %+v", f)
	}
}

// TestObserveFailureChangesNothing: an observer that panics or calls
// runtime.Goexit does not change what the BBMD answers or keeps.
func TestObserveFailureChangesNothing(t *testing.T) {
	for _, fail := range []func(){func() { panic("observer panics") }, runtime.Goexit} {
		b, rec, _ := observed(t, func(Fact) { fail() }, false)
		b.HandleBVLC(context.Background(), bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, fd, rec.send)
		if code := resultCode(t, rec.take(), fd); code != bvlc.ResultSuccessfulCompletion || len(b.FDT()) != 1 {
			t.Fatalf("result %#x, FDT %v", code, b.FDT())
		}
	}
}
