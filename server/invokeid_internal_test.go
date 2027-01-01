// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/npdu"
)

// invokeEvent sends a ConfirmedEventNotification to the station dest at ep
// and returns its invoke ID and where its end is reported.
func (h *harness) invokeEvent(ctx context.Context, ep bip.Endpoint, dest bacnet.Address) (uint8, <-chan error) {
	h.t.Helper()
	ctx, end := context.WithCancel(ctx)
	h.t.Cleanup(end) // a failed test leaves nothing waiting
	done := make(chan error, 1)
	go func() {
		done <- h.s.req.invoke(ctx, ep, dest, apdu.ServiceConfirmedEventNotification, []byte{0x09, 0x01}, false)
	}()
	got := h.expectType(apdu.TypeConfirmedRequest)
	if got.pkt.Destination != ep || got.npdu.Destination != dest {
		h.t.Fatalf("sent to %v %v, want %v %v", got.pkt.Destination, got.npdu.Destination, ep, dest)
	}
	return got.pdu.ConfirmedRequest.InvokeID, done
}

func (h *harness) answerEvent(ep bip.Endpoint, source bacnet.Address, raw []byte) {
	h.injectFrom(ep, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, Source: source, APDU: raw})
	idle()
}

// acknowledged sends n events to ep one after the other, each answered at
// once, so that the invoke IDs go on by n.
func (h *harness) acknowledged(ep bip.Endpoint, n int) {
	h.t.Helper()
	ack := eventAnswers(h.t)["SimpleACK"]
	for range n {
		id, done := h.invokeEvent(context.Background(), ep, bacnet.Address{})
		h.answerEvent(ep, bacnet.Address{}, ack(id))
		if err := <-done; err != nil {
			h.t.Fatal(err)
		}
	}
}

// A late answer to a request that ended does not complete a later one: the
// invoke ID of a request that timed out, was cancelled or was sent more
// than once is not used again for the same station within one APDU timeout,
// while it is for others.
func TestRequesterLateAnswerAfterReuse(t *testing.T) {
	const timeout = 200 * time.Millisecond // the harness's, with one retry
	none := bacnet.Address{}
	for _, first := range []struct {
		name string
		end  func(t *testing.T, h *harness) (id uint8)
	}{
		{"timed out", func(t *testing.T, h *harness) uint8 {
			id, done := h.invokeEvent(context.Background(), clientEP, none)
			h.expectType(apdu.TypeConfirmedRequest)
			if err := <-done; !errors.Is(err, bacnet.ErrTimeout) {
				t.Fatal(err)
			}
			return id
		}},
		{"cancelled", func(t *testing.T, h *harness) uint8 {
			ctx, cancel := context.WithCancel(context.Background())
			id, done := h.invokeEvent(ctx, clientEP, none)
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			return id
		}},
		{"answered after a retransmission", func(t *testing.T, h *harness) uint8 {
			id, done := h.invokeEvent(context.Background(), clientEP, none)
			h.expectType(apdu.TypeConfirmedRequest)
			h.answerEvent(clientEP, none, eventAnswers(t)["SimpleACK"](id))
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			return id
		}},
	} {
		for _, late := range []string{"SimpleACK", "Abort"} {
			t.Run(first.name+"/"+late, func(t *testing.T) {
				inBubble(t, func(t *testing.T) {
					h := newHarness(t)
					old := first.end(t, h)
					start := time.Now()
					// Another node uses the IDs in between, and they come
					// round to the first one again.
					h.acknowledged(operatorEP, 255)
					if d := time.Since(start); d >= timeout {
						t.Fatalf("%v passed", d)
					}
					id, done := h.invokeEvent(context.Background(), clientEP, none)
					h.answerEvent(clientEP, none, eventAnswers(t)[late](old))
					select {
					case err := <-done:
						t.Fatalf("the late answer for invoke ID %d completed the request with ID %d: %v", old, id, err)
					default:
					}
					if id == old {
						t.Fatalf("invoke ID %d used again %v after its request ended", id, time.Since(start))
					}
					h.expectType(apdu.TypeConfirmedRequest) // the retransmission
					if err := <-done; !errors.Is(err, bacnet.ErrTimeout) {
						t.Fatalf("the unanswered request ended with %v", err)
					}
				})
			})
		}
	}
	// Once the APDU timeout has passed the ID is used again.
	t.Run("after the APDU timeout", func(t *testing.T) {
		inBubble(t, func(t *testing.T) {
			h := newHarness(t)
			ctx, cancel := context.WithCancel(context.Background())
			old, done := h.invokeEvent(ctx, clientEP, none)
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			h.acknowledged(operatorEP, 255)
			time.Sleep(timeout)
			id, again := h.invokeEvent(context.Background(), clientEP, none)
			h.answerEvent(clientEP, none, eventAnswers(t)["SimpleACK"](id))
			if err := <-again; err != nil || id != old {
				t.Fatalf("invoke ID %d after the APDU timeout, want %d; %v", id, old, err)
			}
		})
	})
}

// A recipient that answers at once is not limited by the invoke IDs: more
// than 256 notifications reach it within one APDU timeout.
func TestPromptRecipientIsNotLimited(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, WithTransactionOptions(3*time.Second, 3, 2*time.Second))
		start := time.Now()
		h.acknowledged(clientEP, 400)
		if d := time.Since(start); d != 0 {
			t.Fatalf("%v passed", d)
		}
	})
}

// A station all of whose invoke IDs are quarantined takes them from nobody
// else: another node, and another station behind the same router, get one
// at once. The station itself still gets its notification, with the ID that
// was released longest ago, rather than none.
func TestQuarantineOfOneStation(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		station := func(mac byte) bacnet.Address { return bacnet.RemoteStation(5, bacnet.MustMAC([]byte{mac})) }
		var used []uint8
		for range 256 {
			ctx, cancel := context.WithCancel(context.Background())
			id, done := h.invokeEvent(ctx, clientEP, station(1))
			used = append(used, id)
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Microsecond) // each is released at its own time
		}
		ack := eventAnswers(t)["SimpleACK"]
		for _, to := range []struct {
			ep   bip.Endpoint
			dest bacnet.Address
		}{{operatorEP, bacnet.Address{}}, {clientEP, station(2)}, {clientEP, bacnet.Address{}}} {
			id, done := h.invokeEvent(context.Background(), to.ep, to.dest)
			h.answerEvent(to.ep, to.dest, ack(id))
			if err := <-done; err != nil {
				t.Fatalf("%v %v: %v", to.ep, to.dest, err)
			}
		}
		id, done := h.invokeEvent(context.Background(), clientEP, station(1))
		if id != used[0] {
			t.Fatalf("invoke ID %d, want %d, released longest ago", id, used[0])
		}
		h.answerEvent(clientEP, station(1), ack(id))
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

// The invoke IDs kept for event notifications are there while IDs are in
// quarantine: silent subscribers that renew, which ends their pending
// notifications, hold no more than before, and an event notification to
// another recipient is sent at once.
func TestEventNotificationWhileInvokeIDsAreQuarantined(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t, WithTransactionOptions(3*time.Second, 3, 2*time.Second))
		ai := operatorAlarm(t, h)
		for range 3 {
			h.subscribeSilently(twoAddresses)
		}
		if n := h.pendingInvokeIDs(); n != 224 {
			t.Fatalf("the subscribers hold %d invoke IDs, want 224", n)
		}
		if err := ai.SetPresentValue(bacnet.RealValue(95)); err != nil {
			t.Fatal(err)
		}
		idle()
		if n := h.sentTo(operatorEP, isConfirmed(apdu.ServiceConfirmedEventNotification)); n != 1 {
			t.Fatalf("%d event notifications sent, want 1; diagnostics %+v", n, h.diagnostics("event"))
		}
	})
}

// What the server keeps of ended requests is bounded, however many
// stations do not answer, and expired records are dropped when their ID is
// looked at again.
func TestEndedRequestsKeptAreBounded(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		r := h.s.req
		r.mu.Lock()
		defer r.mu.Unlock()
		for i := range 256 * (maxRecent + 4) {
			station := bacnet.RemoteStation(5, bacnet.MustMAC([]byte{byte(i >> 8), byte(i)}))
			id, ok := r.allocateLocked(clientEP, station)
			if !ok {
				t.Fatal("no invoke ID")
			}
			r.endedLocked(id, &pendingReq{to: clientEP, dest: station})
		}
		for id, list := range r.recent {
			if len(list) != maxRecent {
				t.Fatalf("%d records of invoke ID %d, want %d", len(list), id, maxRecent)
			}
		}
		time.Sleep(200 * time.Millisecond)
		for range 256 {
			if _, ok := r.allocateLocked(clientEP, bacnet.Address{}); !ok {
				t.Fatal("no invoke ID")
			}
		}
		for id, list := range r.recent {
			if list != nil {
				t.Fatalf("%d expired records of invoke ID %d", len(list), id)
			}
		}
	})
}

// An invoke ID that comes round again is held back from the station whose
// request ended without an answer, for one APDU timeout, and from no other.
func TestInvokeIDReuse(t *testing.T) {
	station := func(mac byte) bacnet.Address { return bacnet.RemoteStation(5, bacnet.MustMAC([]byte{mac})) }
	for _, tc := range []struct {
		name     string
		answered bool // else cancelled
		wait     time.Duration
		ep       bip.Endpoint
		dest     bacnet.Address
		reused   bool
	}{
		{"same station", false, 0, clientEP, station(1), false},
		{"same station, just before the APDU timeout", false, 199 * time.Millisecond, clientEP, station(1), false},
		{"another station behind the same router", false, 0, clientEP, station(2), true},
		{"the router itself", false, 0, clientEP, bacnet.Address{}, true},
		{"the same station address behind another router", false, 0, sourceEP(9, 47808), station(1), true},
		{"answered at once", true, 0, clientEP, station(1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h := newHarness(t)
				ack := eventAnswers(t)["SimpleACK"]
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				old, done := h.invokeEvent(ctx, clientEP, station(1))
				if tc.answered {
					h.answerEvent(clientEP, station(1), ack(old))
				} else {
					cancel()
				}
				if err := <-done; (err == nil) != tc.answered {
					t.Fatal(err)
				}
				h.acknowledged(operatorEP, 255)
				time.Sleep(tc.wait)
				id, again := h.invokeEvent(context.Background(), tc.ep, tc.dest)
				h.answerEvent(tc.ep, tc.dest, ack(id))
				if err := <-again; err != nil || (id == old) != tc.reused {
					t.Fatalf("invoke ID %d after %d (%v), want it used again: %v", id, old, err, tc.reused)
				}
			})
		})
	}
}

// An answer from another station than its request went to is dropped and
// reported, and so is one for no pending request (a late one); one that
// arrives as a broadcast is only dropped.
func TestAnswerFromAnotherStationIsReported(t *testing.T) {
	station := func(mac byte) bacnet.Address { return bacnet.RemoteStation(5, bacnet.MustMAC([]byte{mac})) }
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		ack := eventAnswers(t)["SimpleACK"]
		id, done := h.invokeEvent(context.Background(), clientEP, station(1))
		h.injectFrom(clientEP, bvlc.FunctionOriginalBroadcastNPDU, npdu.NPDU{Version: npdu.Version1, Source: station(2), APDU: ack(id)})
		h.answerEvent(clientEP, station(2), ack(id+1))
		if got := h.diagnostics("wrong_source"); len(got) != 0 {
			t.Fatalf("reported %+v", got)
		}
		if got := h.diagnostics("unknown_invoke_id"); len(got) != 1 || got[0].Fields["invoke_id"] != id+1 || got[0].Fields["from"] != clientEP.String() || got[0].Fields["source"] != station(2).String() {
			t.Fatalf("reported %+v, want the answer for no pending request", got)
		}
		h.answerEvent(clientEP, station(2), ack(id))
		h.answerEvent(operatorEP, station(1), ack(id))
		got := h.diagnostics("wrong_source")
		if len(got) != 2 || got[0].Fields["invoke_id"] != id || got[0].Fields["source"] != station(2).String() || got[1].Fields["from"] != operatorEP.String() {
			t.Fatalf("reported %+v, want the two answers", got)
		}
		h.answerEvent(clientEP, station(1), ack(id))
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		// Again, now that the request has ended.
		h.injectFrom(clientEP, bvlc.FunctionOriginalBroadcastNPDU, npdu.NPDU{Version: npdu.Version1, Source: station(1), APDU: ack(id)})
		h.answerEvent(clientEP, station(1), ack(id))
		if got := h.diagnostics("unknown_invoke_id"); len(got) != 2 || got[1].Fields["invoke_id"] != id {
			t.Fatalf("reported %+v, want the late answer as well", got)
		}
	})
}
