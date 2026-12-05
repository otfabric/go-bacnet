// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// TestObserveQueuedOnTheContextLane: with a lane in the context (the
// server's delivery queue), every fact of HandleBVLC and LocalBroadcast is
// queued there and none runs on the caller's goroutine; the expiries a
// Read-Foreign-Device-Table or a broadcast finds go the same way.
func TestObserveQueuedOnTheContextLane(t *testing.T) {
	var log factLog
	b, rec, clk := observed(t, log.observe, false)
	l := lane.New(2, nil)
	ctx := lane.WithContext(context.Background(), l)
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, fd, rec.send)
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionDistributeBroadcastToNetwork, Payload: whoIs}, local, rec.send)
	clk.t = clk.t.Add(time.Minute)
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionReadForeignDeviceTable}, local, rec.send)
	b.LocalBroadcast(ctx, whoIs, rec.send)
	if n := len(log.take()); n != 0 {
		t.Fatalf("%d facts observed on the caller's goroutine", n)
	}
	if l.Len() != 2 || l.Dropped() != 1 {
		t.Fatalf("queued %d, dropped %d", l.Len(), l.Dropped())
	}
	l.Close()
	l.Run()
	got := log.take()
	if len(got) != 2 || got[0].Kind != FactRegistered || got[1].Kind != FactDistributeRefused || got[0].LostBefore != 0 {
		t.Fatalf("facts %+v", got)
	}
	// The expiry was dropped: the lane holds two.
	b2, rec2, clk2 := observed(t, log.observe, false)
	l2 := lane.New(4, nil)
	ctx2 := lane.WithContext(context.Background(), l2)
	b2.HandleBVLC(ctx2, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, fd, rec2.send)
	clk2.t = clk2.t.Add(time.Minute)
	b2.LocalBroadcast(ctx2, whoIs, rec2.send)
	l2.Close()
	l2.Run()
	got = log.take()
	if len(got) != 2 || got[1].Kind != FactExpired || got[1].Entry != fd {
		t.Fatalf("facts %+v", got)
	}
}

// TestLostBeforeFromTheContextLane: the first fact delivered after the
// lane dropped some says how many.
func TestLostBeforeFromTheContextLane(t *testing.T) {
	var log factLog
	b, rec, _ := observed(t, log.observe, true)
	l := lane.New(1, nil)
	ctx := lane.WithContext(context.Background(), l)
	for range 4 {
		b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, fd, rec.send)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Run()
	}()
	for log.count() == 0 {
		time.Sleep(time.Millisecond)
	}
	b.HandleBVLC(ctx, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, fd, rec.send)
	l.Close()
	<-done
	got := log.take()
	if len(got) != 2 || got[0].LostBefore != 0 || got[1].LostBefore != 3 || got[1].Err != ErrRegistrationsRejected {
		t.Fatalf("facts %+v", got)
	}
}

// TestObserveWithoutALaneOnTheCaller: FDT and DeleteForeignDevice, and a
// context without a lane, pass the facts to Observe before they return.
func TestObserveWithoutALaneOnTheCaller(t *testing.T) {
	var log factLog
	b, rec, clk := observed(t, log.observe, false)
	b.HandleBVLC(context.Background(), bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, fd, rec.send)
	if got := log.take(); len(got) != 1 || got[0].Kind != FactRegistered {
		t.Fatalf("facts %+v", got)
	}
	clk.t = clk.t.Add(time.Minute)
	if len(b.FDT()) != 0 {
		t.Fatal("registration did not expire")
	}
	if got := log.take(); len(got) != 1 || got[0].Kind != FactExpired {
		t.Fatalf("facts %+v", got)
	}
}

func (l *factLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.facts)
}
