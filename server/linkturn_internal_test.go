// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/npdu"
)

// slowRoutes is a route decision that takes a second for the routes of one
// source and refuses them, and allows the others at once. It records when
// each network was asked about.
type slowRoutes struct {
	slow bip.Endpoint
	mu   sync.Mutex
	at   map[uint16][]time.Time
}

func (d *slowRoutes) decide(ctx context.Context, r Request) error {
	d.mu.Lock()
	if d.at == nil {
		d.at = make(map[uint16][]time.Time)
	}
	d.at[r.Network] = append(d.at[r.Network], time.Now())
	d.mu.Unlock()
	if r.Requester.Via != d.slow {
		return nil
	}
	uniformCode(ctx, time.Second)
	return errRefused
}

func (d *slowRoutes) asked(network uint16) []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.at[network]
}

// networks returns n network numbers from first on.
func networks(first, n int) []uint16 {
	out := make([]uint16, n)
	for i := range out {
		out[i] = uint16(first + i)
	}
	return out
}

func allowAll(context.Context, Request) error { return nil }

// The link goroutine asks at most one route decision in a source's turn: a
// router that lists many networks, each of which needs a decision that
// takes a second, delays another source's link-layer work by about one
// decision, not by its whole list. The list is still decided to its end,
// each network once, and holds one place of the source's share meanwhile.
func TestRouteListLeavesOtherSourcesTheirTurn(t *testing.T) {
	slow, other := sourceEP(1, 47808), sourceEP(2, 47808)
	const listed = 20
	for _, tc := range []struct {
		name string
		bbmd bool
	}{{"Authorizer", false}, {"BBMD", true}} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				d := &slowRoutes{slow: slow}
				opts := []Option{WithRouteDecision(d.decide), WithTransactionOptions(3*time.Second, 3, 2*time.Second)}
				var h *harness
				if tc.bbmd {
					h, _, _ = bbmdHarness(t, opts...)
				} else {
					h = newHarness(t, append(opts, WithAuthorizer(allowAll))...)
				}
				h.iAmRouter(slow, networks(100, listed)...)
				idle()
				start := time.Now()
				h.iAmRouter(other, 7)
				if tc.bbmd {
					h.register(other)
				}
				time.Sleep(3500 * time.Millisecond)
				idle()
				if at := d.asked(7); len(at) != 1 || at[0].Sub(start) > 2*time.Second {
					t.Fatalf("the other source's route asked at %v, want once within 2 s of %v", at, start)
				}
				if codes := h.answers(other); tc.bbmd && (len(codes) != 1 || codes[0] != bvlc.ResultSuccessfulCompletion) {
					t.Fatalf("the other source's registration answered %v within 3.5 s, want one success", codes)
				}
				if n := h.s.links.held(sourceOf(slow.Addr)); n != 1 {
					t.Fatalf("the list holds %d places of its source's share, want 1", n)
				}
				time.Sleep(listed * time.Second)
				idle()
				for _, n := range networks(100, listed) {
					if at := d.asked(n); len(at) != 1 {
						t.Fatalf("network %d asked %d times, want once", n, len(at))
					}
				}
				if n := h.s.links.holders(); n != 0 {
					t.Fatalf("%d sources hold places once all is decided", n)
				}
			})
		})
	}
}

// A list that names a refused network several times has it decided once.
func TestRouteListAsksARepeatedNetworkOnce(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		d := &slowRoutes{slow: sourceEP(1, 47808)}
		h := newHarness(t, WithRouteDecision(d.decide), WithAuthorizer(allowAll), WithTransactionOptions(3*time.Second, 3, 2*time.Second))
		h.iAmRouter(d.slow, 9, 9, 9, 8, 9, 9)
		time.Sleep(10 * time.Second)
		idle()
		if a, b := len(d.asked(9)), len(d.asked(8)); a != 1 || b != 1 {
			t.Fatalf("network 9 asked %d times and 8 %d times, want once each", a, b)
		}
	})
}

// A source that holds its whole share of the link goroutine's queue still
// has every network of its lists decided: the rest of a list keeps the
// place its datagram has, it does not ask for another.
func TestRouteListsAtTheShareAreDecidedToTheEnd(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		d := &slowRoutes{slow: sourceEP(1, 47808)}
		h := newHarness(t, WithRouteDecision(d.decide), WithAuthorizer(allowAll), WithTransactionOptions(3*time.Second, 3, 2*time.Second))
		const each = 3
		for i := range linkShare {
			h.iAmRouter(d.slow, networks(100+i*each, each)...)
		}
		idle()
		if n := h.s.links.held(sourceOf(d.slow.Addr)); n != linkShare {
			t.Fatalf("%d places held, want %d", n, linkShare)
		}
		h.iAmRouter(d.slow, 9) // past the share
		time.Sleep((linkShare*each + 1) * time.Second)
		idle()
		for _, n := range networks(100, linkShare*each) {
			if at := d.asked(n); len(at) != 1 {
				t.Fatalf("network %d asked %d times, want once", n, len(at))
			}
		}
		if at := d.asked(9); len(at) != 0 {
			t.Fatal("a datagram past the share was served")
		}
	})
}

// The questions a list raises about answered routes (another router shows
// up for them) run the BBMD's LocalBroadcast, the application's code, on
// the link goroutine: one in a turn as well.
func TestRouterQuestionsOfAListLeaveOtherSourcesTheirTurn(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		slow, other := sourceEP(1, 47808), sourceEP(2, 47808)
		done := resultFrame(t, bvlc.ResultSuccessfulCompletion)
		b := &appBBMD{
			handle: func(ctx context.Context, msg bvlc.Message, from bip.Endpoint, send sendFn) (bool, bip.Endpoint) {
				if msg.Function == bvlc.FunctionRegisterForeignDevice {
					_ = send(ctx, bip.OutboundPacket{Data: done, Destination: from})
					return false, bip.Endpoint{}
				}
				return true, from
			},
			local: func(ctx context.Context, _ []byte, _ sendFn) { uniformCode(ctx, time.Second) },
		}
		h := newHarness(t, WithBBMD(b), WithTransactionOptions(3*time.Second, 3, 2*time.Second))
		nets := networks(100, 10)
		h.s.routes.mu.Lock()
		for _, n := range nets {
			h.s.routes.routes[n] = route{router: endpointN(1), seen: time.Now(), answered: true}
		}
		h.s.routes.mu.Unlock()
		h.iAmRouter(slow, nets...)
		idle()
		h.register(other)
		time.Sleep(2 * time.Second)
		idle()
		if codes := h.answers(other); len(codes) != 1 {
			t.Fatalf("the other source's registration answered %v within 2 s, want once", codes)
		}
		time.Sleep(10 * time.Second)
		idle()
		asked := 0
		for _, p := range h.tr.Outbox() {
			if s := decodeSent(t, p); s.npdu.NetworkMessage && s.npdu.NetMsgType == npdu.NetMsgWhoIsRouterToNetwork {
				asked++
			}
		}
		if asked != len(nets) {
			t.Fatalf("%d networks asked for, want %d", asked, len(nets))
		}
	})
}

// The route an NPDU reveals by its SNET/SADR is the one decision of the
// turn, too: the networks of the I-Am-Router-To-Network it carries wait for
// the next.
func TestSourceRouteCountsAsTheDecisionOfTheTurn(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		slow, other := sourceEP(1, 47808), sourceEP(2, 47808)
		d := &slowRoutes{slow: slow}
		h, _, _ := bbmdHarness(t, WithRouteDecision(d.decide), WithTransactionOptions(3*time.Second, 3, 2*time.Second))
		h.injectFrom(slow, bvlc.FunctionOriginalBroadcastNPDU, npdu.NPDU{Version: npdu.Version1, Source: bacnet.RemoteStation(50, bacnet.MustMAC([]byte{1})),
			NetworkMessage: true, NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 100}})
		idle()
		h.register(other)
		time.Sleep(1100 * time.Millisecond)
		idle()
		if codes := h.answers(other); len(codes) != 1 {
			t.Fatalf("the other source's registration answered %v within one decision, want once", codes)
		}
		time.Sleep(2 * time.Second)
		idle()
		if a, b := len(d.asked(50)), len(d.asked(100)); a != 1 || b != 1 {
			t.Fatalf("network 50 asked %d times and 100 %d times, want once each", a, b)
		}
	})
}

// Of two routers that announce a network the one heard last is kept,
// whichever is decided last.
func TestRouteHeardLastIsKept(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		first, last := sourceEP(1, 47808), sourceEP(2, 47808)
		h := newHarness(t, WithTransactionOptions(3*time.Second, 3, 2*time.Second), WithAuthorizer(allowAll),
			WithRouteDecision(func(ctx context.Context, _ Request) error { uniformCode(ctx, time.Second); return nil }))
		h.iAmRouter(first, networks(100, 10)...)
		time.Sleep(500 * time.Millisecond)
		h.iAmRouter(last, 100, 109) // 100 is being decided, 109 is still to be
		time.Sleep(30 * time.Second)
		idle()
		for _, n := range networks(100, 10) {
			want := first
			if n == 100 || n == 109 {
				want = last
			}
			if router, _ := h.s.routes.lookup(n); router != want {
				t.Errorf("network %d goes through %v, want %v", n, router, want)
			}
		}
	})
}

// A route heard before the one the table has changes nothing, unless it is
// the answer to the server's question and the other is not; and what was
// heard before a question is no answer to it.
func TestRouteTableOrder(t *testing.T) {
	a, b := endpointN(1), endpointN(2)
	at := func(s int) time.Time { return time.Unix(int64(1000+s), 0) }
	const window = 10 * time.Second
	rt := newRouteTable(defaultRecipientLimits())
	rt.learn(7, b, at(5), true, window)
	if l := rt.learnIf(7, a, at(4), true, window, false); l != (learnt{}) {
		t.Fatalf("an older route: %+v", l)
	}
	rt.learn(7, b, at(3), true, window)
	if r := rt.routes[7]; r.router != b || !r.seen.Equal(at(5)) {
		t.Fatalf("the route went back in time: %+v", r)
	}
	if !rt.ask(7, at(6), window) {
		t.Fatal("not asked")
	}
	rt.learn(7, b, at(6).Add(-time.Second/2), true, window)
	if rt.routes[7].answered {
		t.Fatal("heard before the question, taken for its answer")
	}
	rt.learn(7, b, at(9), false, window)
	rt.learn(7, a, at(8), true, window)
	if r := rt.routes[7]; r.router != a || !r.answered {
		t.Fatalf("the answer did not replace a later observation: %+v", r)
	}
}
