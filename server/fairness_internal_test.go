// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// confirmedFrom sends a confirmed request from the B/IP node from.
func (h *harness) confirmedFrom(from bip.Endpoint, invokeID, svc uint8, payload []byte) {
	h.t.Helper()
	h.injectFrom(from, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, ExpectingReply: true,
		APDU: apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{SegmentedResponseAccepted: true, MaxSegments: 7, MaxAPDU: 5,
			InvokeID: invokeID, ServiceChoice: svc, Payload: payload})})
}

// answeredTo reports whether the server sent anything to to.
func (h *harness) answeredTo(to bip.Endpoint) bool {
	for _, o := range h.tr.Outbox() {
		if decodeSent(h.t, o).pkt.Destination == to {
			return true
		}
	}
	return false
}

// answersTo returns the APDUs the server sent to to, in order.
func (h *harness) answersTo(to bip.Endpoint) []apdu.PDU {
	var got []apdu.PDU
	for _, o := range h.tr.Outbox() {
		if s := decodeSent(h.t, o); s.pkt.Destination == to {
			got = append(got, s.pdu)
		}
	}
	return got
}

// One source whose requests each take a second of the application's code
// (a BeforeWrite hook, or the Authorizer), within their deadline, at a
// dozen requests a second, holds every worker. Another source's
// ReadProperty is still answered within 1.5 s: the workers take the
// requests of the source with the fewest running first, the sources in
// turn, and one source holds an eighth of the queue at most. Before, the
// workers took the requests in the order they arrived: the other source's
// waited behind the queue the first filled, or found it full.
func TestWorkersServeEachSource(t *testing.T) {
	slowCode := func(ctx context.Context) {
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
	slow, other := sourceEP(1, 47808), sourceEP(2, 47808)
	wp := mustEncode(t)(service.EncodeWriteProperty(service.WritePropertyRequest{Object: av1, Property: pvRef, Value: bacnet.RealValue(99)}))
	for _, tc := range []struct {
		name string
		opt  Option
		svc  uint8
		req  []byte
	}{
		{"hook", WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
			slowCode(ctx)
			return nil
		}}), apdu.ServiceWriteProperty, wp},
		{"Authorizer", WithAuthorizer(func(ctx context.Context, r Request) error {
			if r.Kind == RequestConfirmed && r.Requester.Via == slow {
				slowCode(ctx)
			}
			return nil
		}), apdu.ServiceReadProperty, readPV(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h := newHarness(t, tc.opt, WithTransactionOptions(3*time.Second, 3, 2*time.Second))
				var id uint8
				start := time.Now()
				var sentAt, answeredAt time.Duration
				for tick := range 70 { // 7 s
					if tick%10 == 0 || tick%10 == 3 || tick%10 == 6 {
						for range 4 {
							h.confirmedFrom(slow, id, tc.svc, tc.req)
							id++
						}
					}
					if tick == 40 {
						sentAt = time.Since(start)
						h.confirmedFrom(other, 1, apdu.ServiceReadProperty, readPV(t))
					}
					time.Sleep(100 * time.Millisecond)
					if sentAt > 0 && answeredAt == 0 && h.answeredTo(other) {
						answeredAt = time.Since(start)
					}
				}
				time.Sleep(4 * time.Second)
				idle()
				if answeredAt == 0 || answeredAt-sentAt > 1500*time.Millisecond {
					t.Fatalf("the other source's ReadProperty, sent at %v, answered at %v (0: not within the load)", sentAt, answeredAt)
				}
				if got := h.answersTo(other); len(got) != 1 || got[0].Type != apdu.TypeComplexACK {
					t.Fatalf("the other source got %+v, want one ComplexACK", got)
				}
			})
		})
	}
}

// The link goroutine takes the sources' work in turn: one source whose
// BVLC decisions each take a second, within their deadline, and that
// holds its whole share of the queue delays another source's registration
// by about one decision, within 2 s. Before, the link goroutine took the
// work in the order it arrived: the other source waited for the first
// source's whole share.
func TestLinkGoroutineServesEachSource(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		slowVia := sourceEP(1, 47808).Addr.Addr()
		a := func(ctx context.Context, r Request) error {
			if r.Kind == RequestBVLC && r.Requester.Via.Addr.Addr() == slowVia {
				select {
				case <-time.After(time.Second):
				case <-ctx.Done():
				}
			}
			return nil
		}
		h, _, _ := bbmdHarness(t, WithAuthorizer(a), WithTransactionOptions(3*time.Second, 3, 2*time.Second))
		for i := range linkShare {
			h.register(sourceEP(1, uint16(47808+i)))
		}
		other := sourceEP(2, 47808)
		start := time.Now()
		h.register(other)
		for range linkShare + 1 {
			got := h.next()
			if got.bvlc.Function == bvlc.FunctionResult && got.pkt.Destination == other {
				if waited := time.Since(start); waited > 2*time.Second {
					t.Fatalf("the other source's registration answered after %v", waited)
				}
				if got.bvlc.ResultCode != bvlc.ResultSuccessfulCompletion {
					t.Fatalf("the other source's registration: %v", got.bvlc.ResultCode)
				}
				return
			}
		}
		t.Fatal("the other source's registration was not answered")
	})
}

// gatedCode blocks the calls it is asked to block until release, whatever
// their context does, and counts every call.
type gatedCode struct {
	calls   atomic.Int32
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func newGatedCode() *gatedCode {
	return &gatedCode{entered: make(chan struct{}, 256), gate: make(chan struct{})}
}

func (g *gatedCode) run(block bool) {
	g.calls.Add(1)
	if block {
		g.entered <- struct{}{}
		<-g.gate
	}
}

func (g *gatedCode) release() { g.once.Do(func() { close(g.gate) }) }

// The server waits for a hook until the request's deadline at most: one
// that does not return by then refuses its request
// (services/service-request-denied), and is counted (Abandoned) and
// reported as a callback diagnostic until it returns. Until then the
// server calls no hook for that source's requests, which are refused the
// same way and reported, counted, once a second; other sources' hooks are
// called. What the hook allows once it returns is not applied. Before, the
// worker waited for the hook without a bound.
func TestHookBoundedByTheRequestDeadline(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		g := newGatedCode()
		defer g.release()
		first := sourceEP(1, 47808)
		var firstCalled atomic.Bool
		h := newHarness(t, WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
			r, _ := RequesterOf(ctx)
			g.run(r.Via == first && firstCalled.CompareAndSwap(false, true))
			return nil
		}}))
		other := sourceEP(2, 47808)
		h.confirmedFrom(first, 1, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
		<-g.entered
		time.Sleep(350 * time.Millisecond) // past the 200 ms deadline and overrunGrace
		idle()
		denied := func(to bip.Endpoint, n int) {
			t.Helper()
			got := h.answersTo(to)
			if len(got) != n || !isDenied(got[n-1]) {
				t.Fatalf("answers to %v: %+v, want %d, the last services/service-request-denied", to, got, n)
			}
		}
		denied(first, 1)
		if a := h.s.Abandoned(); a.Running != 1 || a.Total != 1 {
			t.Fatalf("Abandoned while the hook runs: %+v, want 1 running of 1", a)
		}
		if !h.diagnosedWith("callback", "did not return by the request's deadline") {
			t.Fatal("no callback diagnostic for the hook")
		}
		h.confirmedFrom(first, 2, apdu.ServiceWriteProperty, writeOf(t, av1, 6))
		idle()
		denied(first, 2)
		if n := g.calls.Load(); n != 1 {
			t.Fatalf("%d hook calls, want the first source's second request refused without one", n)
		}
		h.confirmedFrom(other, 3, apdu.ServiceWriteProperty, writeOf(t, av1, 7))
		idle()
		if got := h.answersTo(other); len(got) != 1 || got[0].Type != apdu.TypeSimpleACK {
			t.Fatalf("the other source got %+v, want a SimpleACK", got)
		}
		time.Sleep(time.Second) // the expiry goroutine's report
		idle()
		if !h.diagnosedWith("callback", "requests refused without the application's code") {
			t.Fatal("the refusal without the hook was not reported")
		}
		g.release()
		idle()
		if a := h.s.Abandoned(); a.Running != 0 || a.Total != 1 {
			t.Fatalf("Abandoned once the hook returned: %+v, want 0 running of 1", a)
		}
		if v, _ := h.av.ReadProperty(context.Background(), pvRef); v.Real != 7 {
			t.Fatalf("present value %v, want 7: what the late hook allowed is not applied", v.Real)
		}
		h.confirmedFrom(first, 4, apdu.ServiceWriteProperty, writeOf(t, av1, 8))
		idle()
		if got := h.answersTo(first); len(got) != 3 || got[2].Type != apdu.TypeSimpleACK {
			t.Fatalf("the first source got %+v, want its hook called again", got)
		}
	})
}

// A hook of an unconfirmed request, which has no deadline of its own, is
// waited for up to the APDU timeout: one that does not return frees its
// worker then. Before, it held the worker until it returned.
func TestUnconfirmedHookBounded(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		g := newGatedCode()
		defer g.release()
		var deadline atomic.Bool
		h := newHarness(t, WithWorkers(1, 4), WithHooks(Hooks{
			TimeSync: func(service.TimeSynchronization, bool) { g.run(true) },
			TextMessage: func(ctx context.Context, _ service.TextMessage, _ bool) error {
				_, ok := ctx.Deadline()
				deadline.Store(ok)
				return nil
			},
		}))
		h.unconfirmed(apdu.ServiceTimeSynchronization, timeSyncPayload(t))
		<-g.entered
		time.Sleep(350 * time.Millisecond)
		idle()
		h.confirmedFrom(sourceEP(2, 47808), 1, apdu.ServiceReadProperty, readPV(t))
		idle()
		if got := h.answersTo(sourceEP(2, 47808)); len(got) != 1 || got[0].Type != apdu.TypeComplexACK {
			t.Fatalf("answers %+v: the worker is still held", got)
		}
		tm := mustEncode(t)(service.EncodeTextMessage(service.TextMessage{TextMessageSourceDevice: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 9}, Message: "m"}))
		h.injectFrom(sourceEP(3, 47808), bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1,
			APDU: apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceUnconfirmedTextMessage, Payload: tm})})
		idle()
		if !deadline.Load() {
			t.Fatal("the hook of an unconfirmed request has no deadline")
		}
	})
}

// The server waits for a decision until its deadline at most: one that
// does not return by then refuses its request (ErrLateDecision), and is
// counted and reported as the hooks are. Until it returns the Authorizer
// is not asked about that source's requests, which are refused; other
// sources are asked. Before, the worker waited for it without a bound.
func TestDecisionBoundedByItsDeadline(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		g := newGatedCode()
		defer g.release()
		first, other := sourceEP(1, 47808), sourceEP(2, 47808)
		var firstCalled atomic.Bool
		var mu sync.Mutex
		var decided []Fact
		h := newHarness(t, WithAuthorizer(func(_ context.Context, r Request) error {
			g.run(r.Requester.Via == first && firstCalled.CompareAndSwap(false, true))
			return nil
		}), WithObserver(func(f Fact) {
			if f.Kind == FactDecided {
				mu.Lock()
				decided = append(decided, f)
				mu.Unlock()
			}
		}))
		h.confirmedFrom(first, 1, apdu.ServiceReadProperty, readPV(t))
		<-g.entered
		time.Sleep(350 * time.Millisecond)
		idle()
		h.confirmedFrom(first, 2, apdu.ServiceReadProperty, readPV(t))
		h.confirmedFrom(other, 3, apdu.ServiceReadProperty, readPV(t))
		idle()
		got := h.answersTo(first)
		if len(got) != 2 || !isDenied(got[0]) || !isDenied(got[1]) {
			t.Fatalf("the first source got %+v, want two refusals", got)
		}
		if got := h.answersTo(other); len(got) != 1 || got[0].Type != apdu.TypeComplexACK {
			t.Fatalf("the other source got %+v", got)
		}
		if n := g.calls.Load(); n != 2 {
			t.Fatalf("%d decisions, want 2: the first source's second request not asked", n)
		}
		// The facts of different sources are delivered in no set order.
		mu.Lock()
		var late, allowed int
		for _, f := range decided {
			switch {
			case f.Request.Requester.Via == first && errors.Is(f.Err, ErrLateDecision):
				late++
			case f.Request.Requester.Via == other && f.Err == nil:
				allowed++
			}
		}
		if late != 2 || allowed != 1 {
			t.Errorf("decisions %+v: %d of the first source's refused late, want 2; %d of the other's allowed, want 1", decided, late, allowed)
		}
		mu.Unlock()
		if a := h.s.Abandoned(); a.Running != 1 || a.Total != 1 {
			t.Fatalf("Abandoned while the decision runs: %+v", a)
		}
		g.release()
		idle()
		h.confirmedFrom(first, 4, apdu.ServiceReadProperty, readPV(t))
		idle()
		if got := h.answersTo(first); len(got) != 3 || got[2].Type != apdu.TypeComplexACK {
			t.Fatalf("the first source got %+v, want it asked again", got)
		}
	})
}

// However many sources there are, the server goes on without at most
// overrunLimit calls of the application's code at a time: past it, it
// calls none until one returns.
func TestOverrunsBounded(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		g := newGatedCode()
		defer g.release()
		var block atomic.Bool
		block.Store(true)
		h := newHarness(t, WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
			g.run(block.Load())
			return nil
		}}))
		n := 0
		for n < overrunLimit {
			for range 4 { // one per worker
				h.confirmedFrom(sourceEP(n+1, 47808), 1, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
				select {
				case <-g.entered:
				case <-time.After(time.Minute):
					t.Fatalf("the hook of source %d not called: %+v", n+1, h.s.Abandoned())
				}
				n++
			}
			time.Sleep(350 * time.Millisecond)
			idle()
		}
		if a := h.s.Abandoned(); a.Running != overrunLimit {
			t.Fatalf("Abandoned %+v, want %d running", a, overrunLimit)
		}
		block.Store(false)
		last := sourceEP(250, 47808)
		h.confirmedFrom(last, 1, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
		idle()
		if c := g.calls.Load(); c != overrunLimit {
			t.Fatalf("%d calls, want none past %d left running", c, overrunLimit)
		}
		g.release()
		idle()
		h.confirmedFrom(last, 2, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
		idle()
		if got := h.answersTo(last); len(got) != 2 || got[1].Type != apdu.TypeSimpleACK {
			t.Fatalf("answers %+v, want the hook called once the others returned", got)
		}
	})
}

// diagnosedWith reports whether a diagnostic of kind whose message
// contains text was delivered.
func (h *harness) diagnosedWith(kind, text string) bool {
	for _, d := range h.diagnostics(kind) {
		if strings.Contains(d.Message, text) {
			return true
		}
	}
	return false
}

// isDenied reports whether p is an Error services/service-request-denied.
func isDenied(p apdu.PDU) bool {
	if p.Type != apdu.TypeError {
		return false
	}
	c, k, err := apdu.DecodeErrorClassCode(p.Error.Payload, bacnet.DefaultDecodeLimits())
	return err == nil && c == bacnet.ErrorClassServices && k == bacnet.ErrorCodeServiceRequestDenied
}

// A hook is not called once its request's context ended or after Close: it
// refuses as late (errLateHook). One for a context that is not a request's
// has no source and is called. The refusals of a hook the server did not
// wait for match ErrLateDecision and are answered with
// services/service-request-denied.
func TestHookRefusals(t *testing.T) {
	h := newHarness(t)
	called := 0
	fn := func(context.Context) error { called++; return nil }
	if err := h.s.hook(context.Background(), "BeforeWrite", fn); err != nil || called != 1 {
		t.Fatalf("hook without a request: %v, %d calls", err, called)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.s.hook(ctx, "BeforeWrite", fn); !errors.Is(err, errLateHook) {
		t.Fatalf("hook for an ended context: %v, want errLateHook", err)
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.s.hook(context.Background(), "BeforeWrite", fn); !errors.Is(err, errLateHook) {
		t.Fatalf("hook after Close: %v, want errLateHook", err)
	}
	if called != 1 {
		t.Fatalf("%d calls, want none past the first", called)
	}
	for _, err := range []error{errHookOverrun, errHookSkipped} {
		var er *bacnet.ErrorResponse
		if err.Error() == "" || !errors.Is(err, ErrLateDecision) || errors.Is(err, ErrDecisionFailed) ||
			!errors.As(err, &er) || er.Class != bacnet.ErrorClassServices || er.Code != bacnet.ErrorCodeServiceRequestDenied {
			t.Fatalf("%v: not a late refusal answered as service-request-denied", err)
		}
		if isHookOverrun(err) != (err == errHookOverrun) {
			t.Fatalf("isHookOverrun(%v) = %v", err, err != errHookOverrun)
		}
	}
}

// uniformCode is application code that takes d for every request, or ends
// with its context.
func uniformCode(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

// burstsAndOthers runs a server whose hook or Authorizer (opt) takes 1.6 s
// for every request, with a deadline of 3 s. One source sends bursts of 4
// writes every 1.65 s; 10 ms after the third burst each of others sends
// one write. It returns how long each of others waited for its answer, and
// the answer.
func burstsAndOthers(t *testing.T, opt Option, others []bip.Endpoint) ([]time.Duration, []apdu.PDU) {
	h := newHarness(t, opt, WithTransactionOptions(3*time.Second, 3, 2*time.Second))
	burst := sourceEP(1, 47808)
	var id uint8
	var sentAt time.Time
	waited := make([]time.Duration, len(others))
	for n := range 5 {
		for range 4 {
			h.confirmedFrom(burst, id, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
			id++
		}
		if n == 2 {
			time.Sleep(10 * time.Millisecond)
			sentAt = time.Now()
			for _, o := range others {
				h.confirmedFrom(o, 1, apdu.ServiceWriteProperty, writeOf(t, av1, 6))
			}
		}
		for range 164 {
			time.Sleep(10 * time.Millisecond)
			for i, o := range others {
				if waited[i] == 0 && h.answeredTo(o) {
					waited[i] = time.Since(sentAt)
				}
			}
		}
	}
	got := make([]apdu.PDU, len(others))
	for i, o := range others {
		if a := h.answersTo(o); len(a) == 1 {
			got[i] = a[0]
		}
	}
	return waited, got
}

// One source that sends bursts of 4 writes faster than the hook, or the
// Authorizer, answers them runs one of the 4 workers at most: another
// source's write is acknowledged within 2 s, about one call of that code.
// Before, a burst took every idle worker, and the other source's write
// waited for the burst's calls, then ran into its deadline and was
// refused.
func TestOneSourceRunsItsShareOfTheWorkers(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  Option
	}{
		{"hook", WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
			uniformCode(ctx, 1600*time.Millisecond)
			return nil
		}})},
		{"Authorizer", WithAuthorizer(func(ctx context.Context, r Request) error {
			if r.Kind == RequestConfirmed {
				uniformCode(ctx, 1600*time.Millisecond)
			}
			return nil
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				waited, got := burstsAndOthers(t, tc.opt, []bip.Endpoint{sourceEP(2, 47808)})
				if got[0].Type != apdu.TypeSimpleACK || waited[0] > 2*time.Second {
					t.Fatalf("the other source's write: %+v after %v, want a SimpleACK within 2 s", got[0], waited[0])
				}
			})
		})
	}
}

// Three other sources that each send a write just after one source's
// burst run on the three workers the burst leaves: each is acknowledged
// within its deadline.
func TestOtherSourcesRunBesideABurst(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		others := []bip.Endpoint{sourceEP(2, 47808), sourceEP(3, 47808), sourceEP(4, 47808)}
		waited, got := burstsAndOthers(t, WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
			uniformCode(ctx, 1600*time.Millisecond)
			return nil
		}}), others)
		for i := range others {
			if got[i].Type != apdu.TypeSimpleACK || waited[i] > 3*time.Second {
				t.Fatalf("source %d's write: %+v after %v, want a SimpleACK within its deadline", i+2, got[i], waited[i])
			}
		}
	})
}

// WithSourceWorkers sets how many workers one source runs at a time, at
// most all workers but one: however large it is, a source's burst leaves
// a worker to the other sources, whose requests are served within their
// deadline while the burst's hooks have not returned.
func TestSourceWorkers(t *testing.T) {
	for _, tc := range []struct {
		n, running int
	}{{2, 2}, {3, 3}, {4, 3}, {64, 3}} {
		t.Run(fmt.Sprint(tc.n), func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				g := newGatedCode()
				defer g.release()
				burst, other := sourceEP(1, 47808), sourceEP(2, 47808)
				h := newHarness(t, WithWorkers(4, 64), WithSourceWorkers(tc.n),
					WithTransactionOptions(3*time.Second, 3, 2*time.Second),
					WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
						g.run(requestSource(ctx) == sourceOf(burst.Addr))
						return nil
					}}))
				for i := range 8 {
					h.confirmedFrom(burst, uint8(i), apdu.ServiceWriteProperty, writeOf(t, av1, 5))
				}
				idle()
				if c := g.calls.Load(); int(c) != tc.running {
					t.Fatalf("%d of the burst's hooks running, want %d", c, tc.running)
				}
				h.confirmedFrom(other, 1, apdu.ServiceWriteProperty, writeOf(t, av1, 6))
				idle()
				if got := h.answersTo(other); len(got) != 1 || got[0].Type != apdu.TypeSimpleACK {
					t.Fatalf("the other source got %+v while the burst runs, want a SimpleACK", got)
				}
			})
		})
	}
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 100, Name: "dev", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(dev, WithTransport(virtual.New(serverEP, nil, 512)), WithSourceWorkers(0)); err == nil || !strings.Contains(err.Error(), "source workers") {
		t.Fatalf("WithSourceWorkers(0): %v", err)
	}
}

// A single worker serves the sources in turn: another source's write waits
// for the request that runs and at most one more of the source whose turn
// came before, not behind that source's whole queue.
func TestSingleWorkerServesSourcesInTurn(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		const d = 100 * time.Millisecond
		burst, other := sourceEP(1, 47808), sourceEP(2, 47808)
		h := newHarness(t, WithWorkers(1, 64), WithSourceWorkers(8),
			WithTransactionOptions(3*time.Second, 3, 2*time.Second),
			WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
				uniformCode(ctx, d)
				return nil
			}}))
		for i := range 8 {
			h.confirmedFrom(burst, uint8(i), apdu.ServiceWriteProperty, writeOf(t, av1, 5))
		}
		idle()
		start := time.Now()
		h.confirmedFrom(other, 1, apdu.ServiceWriteProperty, writeOf(t, av1, 6))
		for !h.answeredTo(other) {
			time.Sleep(time.Millisecond)
		}
		if waited := time.Since(start); waited > 3*d+10*time.Millisecond { // 10 ms: the polling step
			t.Fatalf("the other source's write answered after %v, want within three hooks (%v), not behind 8", waited, 3*d)
		}
		time.Sleep(time.Second)
		idle()
		if got := h.answersTo(burst); len(got) != 8 {
			t.Fatalf("%d of the burst's writes answered, want 8", len(got))
		}
	})
}

// With a queue smaller than the workers that one source leaves idle, the
// requests of that source past its running share do not have another
// source's request refused while workers wait.
func TestSmallQueueLeavesIdleWorkersToOthers(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		g := newGatedCode()
		defer g.release()
		burst, other := sourceEP(1, 47808), sourceEP(2, 47808)
		h := newHarness(t, WithWorkers(4, 0), WithSourceWorkers(1),
			WithTransactionOptions(3*time.Second, 3, 2*time.Second),
			WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
				g.run(requestSource(ctx) == sourceOf(burst.Addr))
				return nil
			}}))
		idle()
		for i := range 4 {
			h.confirmedFrom(burst, uint8(i), apdu.ServiceWriteProperty, writeOf(t, av1, 5))
			idle()
		}
		h.confirmedFrom(other, 1, apdu.ServiceWriteProperty, writeOf(t, av1, 6))
		idle()
		if got := h.answersTo(other); len(got) != 1 || got[0].Type != apdu.TypeSimpleACK {
			t.Fatalf("the other source got %+v while the burst runs, want a SimpleACK", got)
		}
		got := h.answersTo(burst)
		for _, p := range got {
			if p.Type != apdu.TypeAbort || p.Abort.Reason != bacnet.AbortReasonOutOfResources {
				t.Fatalf("the burst got %+v, want Abort out-of-resources", p)
			}
		}
		if len(got) != 2 {
			t.Fatalf("%d of the burst's requests refused, want 2: one runs and one waits behind it", len(got))
		}
	})
}
