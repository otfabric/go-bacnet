// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/server/object"
)

type sendFn = func(context.Context, bip.OutboundPacket) error

// appBBMD is an application's own BBMD.
type appBBMD struct {
	handle func(ctx context.Context, msg bvlc.Message, from bip.Endpoint, send sendFn) (bool, bip.Endpoint)
	local  func(ctx context.Context, raw []byte, send sendFn)
	mu     sync.Mutex
	calls  map[bip.Endpoint]int
	locals int
}

func (b *appBBMD) HandleBVLC(ctx context.Context, msg bvlc.Message, from bip.Endpoint, send func(context.Context, bip.OutboundPacket) error) (bool, bip.Endpoint) {
	b.mu.Lock()
	if b.calls == nil {
		b.calls = make(map[bip.Endpoint]int)
	}
	b.calls[from]++
	b.mu.Unlock()
	if b.handle == nil {
		return false, bip.Endpoint{}
	}
	return b.handle(ctx, msg, from, send)
}

func (b *appBBMD) LocalBroadcast(ctx context.Context, raw []byte, send func(context.Context, bip.OutboundPacket) error) {
	b.mu.Lock()
	b.locals++
	b.mu.Unlock()
	if b.local != nil {
		b.local(ctx, raw, send)
	}
}

func (b *appBBMD) count(from bip.Endpoint) (calls, locals int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls[from], b.locals
}

func resultFrame(t *testing.T, code uint16) []byte {
	t.Helper()
	f, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionResult, ResultCode: code})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// answers returns the result codes sent to ep.
func (h *harness) answers(ep bip.Endpoint) (codes []uint16) {
	h.t.Helper()
	for _, p := range h.tr.Outbox() {
		m, err := bvlc.Parse(p.Data, h.s.limits)
		if err != nil {
			h.t.Fatal(err)
		}
		if p.Destination == ep && m.Function == bvlc.FunctionResult {
			codes = append(codes, m.ResultCode)
		}
	}
	return codes
}

// broadcasts returns how many local broadcasts were sent.
func (h *harness) broadcasts() (n int) {
	for _, p := range h.tr.Outbox() {
		if p.Broadcast {
			n++
		}
	}
	return n
}

func register(h *harness, from bip.Endpoint) {
	h.injectBVLC(from, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60})
}

// A BBMD whose HandleBVLC waits for ten seconds, or for its context, holds
// the link goroutine until its bound and no longer: the next source is
// served then, and the message is answered with its NAK, once.
func TestSlowBBMDLeavesOtherSourcesServed(t *testing.T) {
	slow, other := endpointN(1), endpointN(2)
	for _, tc := range []struct {
		name  string
		wait  func(ctx context.Context)
		bound time.Duration
		left  int // calls left running at the bound
	}{
		{"does not watch its context", func(context.Context) { time.Sleep(10 * time.Second) }, 300 * time.Millisecond, 1},
		{"watches its context", func(ctx context.Context) { <-ctx.Done() }, 200 * time.Millisecond, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				var late error
				b := &appBBMD{}
				b.handle = func(ctx context.Context, _ bvlc.Message, from bip.Endpoint, send sendFn) (bool, bip.Endpoint) {
					if from == slow {
						tc.wait(ctx)
						late = send(context.Background(), bip.OutboundPacket{Data: resultFrame(t, bvlc.ResultSuccessfulCompletion), Destination: clientEP})
						return true, from
					}
					_ = send(ctx, bip.OutboundPacket{Data: resultFrame(t, bvlc.ResultSuccessfulCompletion), Destination: from})
					return false, bip.Endpoint{}
				}
				h := newHarness(t, WithBBMD(b))
				start := time.Now()
				register(h, slow)
				idle()
				register(h, other)
				for len(h.answers(other)) == 0 {
					time.Sleep(time.Millisecond)
				}
				if took := time.Since(start); took < tc.bound || took > tc.bound+5*time.Millisecond {
					t.Errorf("the other source was answered after %v, want %v", took, tc.bound)
				}
				if got := h.answers(slow); len(got) != 1 || got[0] != bvlc.ResultRegisterForeignDeviceNAK {
					t.Errorf("answers to the slow source %v, want one NAK", got)
				}
				if a := h.s.Abandoned(); a.Running != tc.left {
					t.Errorf("abandoned %+v, want %d running", a, tc.left)
				}
				time.Sleep(20 * time.Second)
				idle()
				if tc.left == 1 && !errors.Is(late, context.DeadlineExceeded) {
					t.Errorf("late send: %v", late)
				}
				if a := h.s.Abandoned(); a.Running != 0 {
					t.Errorf("abandoned %+v once it returned", a)
				}
				if got := h.answers(slow); len(got) != 1 {
					t.Errorf("answers to the slow source %v after it returned", got)
				}
			})
		})
	}
}

// While a call for a source has not returned the BBMD gets no message of
// that source; the others' are handed over. Once it returned the source is
// served again. Broadcasts of the source are dropped, functions answered
// with their NAK, and the count reported.
func TestStuckBBMDCallCostsItsSourceOnly(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		stuck, other := endpointN(1), endpointN(2)
		gate := make(chan struct{})
		b := &appBBMD{handle: func(_ context.Context, _ bvlc.Message, from bip.Endpoint, _ sendFn) (bool, bip.Endpoint) {
			if from == stuck {
				<-gate
			}
			return false, bip.Endpoint{}
		}}
		h := newHarness(t, WithBBMD(b))
		register(h, stuck)
		time.Sleep(time.Second)
		register(h, stuck)
		h.injectBVLC(stuck, bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: []byte{1, 0, 0x10, 0x08}})
		register(h, other)
		idle()
		if n, _ := b.count(stuck); n != 1 {
			t.Errorf("%d calls for the stuck source, want 1", n)
		}
		if n, _ := b.count(other); n != 1 {
			t.Errorf("%d calls for the other source, want 1", n)
		}
		if got := h.answers(stuck); len(got) != 2 {
			t.Errorf("answers %v, want two NAKs", got)
		}
		time.Sleep(2 * time.Second)
		idle()
		if !h.reported("the BBMD gets no message of the source") || !h.reported("BVLC messages refused without the BBMD") {
			t.Errorf("diagnostics %+v", h.diag)
		}
		close(gate)
		idle()
		register(h, stuck)
		idle()
		if n, _ := b.count(stuck); n != 2 {
			t.Errorf("%d calls once it returned, want 2", n)
		}
	})
}

func (h *harness) reported(part string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range h.diag {
		if strings.Contains(d.Message, part) {
			return true
		}
	}
	return false
}

// A message gets one answer: a BBMD that answered and then does not
// return, or panics, is not followed by a NAK; one that panicked before is.
func TestBBMDMessageGetsOneAnswer(t *testing.T) {
	from := endpointN(1)
	for _, tc := range []struct {
		name   string
		answer bool
		end    func(gate chan struct{})
		want   uint16
	}{
		{"answered, does not return", true, func(gate chan struct{}) { <-gate }, bvlc.ResultSuccessfulCompletion},
		{"answered, panics", true, func(chan struct{}) { panic("failed") }, bvlc.ResultSuccessfulCompletion},
		{"panics", false, func(chan struct{}) { panic("failed") }, bvlc.ResultRegisterForeignDeviceNAK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				gate := make(chan struct{})
				defer close(gate)
				h := newHarness(t, WithBBMD(&appBBMD{handle: func(ctx context.Context, _ bvlc.Message, from bip.Endpoint, send sendFn) (bool, bip.Endpoint) {
					if tc.answer {
						_ = send(ctx, bip.OutboundPacket{Data: resultFrame(t, bvlc.ResultSuccessfulCompletion), Destination: from})
					}
					tc.end(gate)
					return false, bip.Endpoint{}
				}}))
				register(h, from)
				time.Sleep(time.Second)
				idle()
				if got := h.answers(from); len(got) != 1 || got[0] != tc.want {
					t.Errorf("answers %v, want [%d]", got, tc.want)
				}
			})
		})
	}
}

// The send of a call that returned in time still works for a goroutine the
// BBMD started, with a context of its own.
func TestBBMDSendOutlivesACallInTime(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		from := endpointN(1)
		sent := make(chan error, 1)
		h := newHarness(t, WithBBMD(&appBBMD{handle: func(_ context.Context, _ bvlc.Message, from bip.Endpoint, send sendFn) (bool, bip.Endpoint) {
			go func() {
				time.Sleep(5 * time.Second)
				sent <- send(context.Background(), bip.OutboundPacket{Data: resultFrame(t, bvlc.ResultSuccessfulCompletion), Destination: from})
			}()
			return false, bip.Endpoint{}
		}}))
		register(h, from)
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		if got := h.answers(from); len(got) != 1 || got[0] != bvlc.ResultSuccessfulCompletion {
			t.Errorf("answers %v", got)
		}
	})
}

// A LocalBroadcast that does not return: IAm broadcasts on the local
// network first and returns at the bound, later broadcasts are not handed
// to the BBMD, and HandleBVLC still is. One that panics costs nothing else.
func TestStuckLocalBroadcast(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		b := &appBBMD{local: func(context.Context, []byte, sendFn) { <-gate }}
		h := newHarness(t, WithBBMD(b))
		start := time.Now()
		if err := h.s.IAm(); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 300*time.Millisecond {
			t.Errorf("IAm took %v", took)
		}
		start = time.Now()
		if err := h.s.IAm(); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("the second IAm took %v", took)
		}
		register(h, endpointN(1))
		idle()
		calls, locals := b.count(endpointN(1))
		if n := h.broadcasts(); n != 2 || locals != 1 || calls != 1 {
			t.Errorf("%d broadcasts, %d LocalBroadcast, %d HandleBVLC; want 2, 1, 1", n, locals, calls)
		}
		if a := h.s.Abandoned(); a.Running != 1 || a.Total != 1 {
			t.Errorf("abandoned %+v", a)
		}
		close(gate)
		idle()
		b.local = func(context.Context, []byte, sendFn) { panic("failed") }
		if err := h.s.IAm(); err != nil {
			t.Fatal(err)
		}
		if n := h.broadcasts(); n != 3 {
			t.Errorf("%d broadcasts, want 3", n)
		}
	})
}

// A Who-Is-Router-To-Network that a received NPDU causes does not run
// LocalBroadcast on the receive loop: a request is answered meanwhile.
func TestRouterQuestionLeavesTheReceiveLoop(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		b := &appBBMD{local: func(ctx context.Context, _ []byte, _ sendFn) { <-ctx.Done() }}
		h := newHarness(t, WithBBMD(b))
		answered, observed := endpointN(1), endpointN(2)
		h.s.routes.ask(7, h.s.clock.Now(), time.Second) // as for an event recipient
		h.injectFrom(answered, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, NetworkMessage: true,
			NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 7}})
		idle()
		time.Sleep(time.Hour) // the answer is old enough to be asked again
		start := time.Now()
		h.remoteRead(observed, 7, 9)
		h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
		idle()
		if h.broadcasts() != 1 {
			t.Fatal("no Who-Is-Router-To-Network")
		}
		if _, locals := b.count(observed); locals != 1 {
			t.Fatalf("%d LocalBroadcast, want 1", locals)
		}
		if took := time.Since(start); took != 0 {
			t.Fatalf("idle after %v", took)
		}
		var ack bool
		for _, p := range h.tr.Outbox() {
			if p.Destination == clientEP && decodeSent(t, p).pdu.Type == apdu.TypeComplexACK {
				ack = true
			}
		}
		if !ack {
			t.Error("the request was not answered while LocalBroadcast ran")
		}
	})
}

// Close does not wait for a BBMD past its bound, and a stuck hook of a
// source does not keep the BBMD from its messages.
func TestBBMDBesideAStuckHookAndClose(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		const closeTimeout = 100 * time.Millisecond
		b := &appBBMD{}
		h := newHarness(t, WithBBMD(b), WithCloseTimeout(closeTimeout), WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
			<-gate
			return nil
		}}))
		h.confirmed(1, apdu.ServiceWriteProperty, writeOf(t, av1, 5))
		time.Sleep(time.Second)
		register(h, clientEP)
		idle()
		if n, _ := b.count(clientEP); n != 1 {
			t.Errorf("%d calls of the BBMD beside a stuck hook, want 1", n)
		}
		b.handle = func(context.Context, bvlc.Message, bip.Endpoint, sendFn) (bool, bip.Endpoint) {
			<-gate
			return false, bip.Endpoint{}
		}
		register(h, clientEP)
		idle()
		start := time.Now()
		_ = h.s.Close() // before the call's own bound of 300 ms
		if took := time.Since(start); took != closeTimeout {
			t.Errorf("Close took %v, want %v", took, closeTimeout)
		}
		idle()
		if a := h.s.Abandoned(); a.Running != 2 { // the hook and the BBMD
			t.Errorf("abandoned %+v, want 2 running", a)
		}
		if got := h.answers(clientEP); len(got) != 0 {
			t.Errorf("answers %v after Close", got)
		}
		close(gate)
		idle()
		if a := h.s.Abandoned(); a.Running != 0 {
			t.Errorf("abandoned %+v", a)
		}
	})
}

// Close waits for the LocalBroadcast of an IAm in progress, within its
// bound, and counts it.
func TestCloseDuringIAm(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		const closeTimeout = 100 * time.Millisecond
		gate := make(chan struct{})
		h := newHarness(t, WithCloseTimeout(closeTimeout), WithBBMD(&appBBMD{local: func(context.Context, []byte, sendFn) { <-gate }}))
		done := make(chan error, 1)
		go func() { done <- h.s.IAm() }()
		idle()
		start := time.Now()
		_ = h.s.Close()
		if took := time.Since(start); took != closeTimeout {
			t.Errorf("Close took %v, want %v", took, closeTimeout)
		}
		if err := <-done; err != nil && !errors.Is(err, bacnet.ErrClosed) {
			t.Errorf("IAm during Close: %v", err)
		}
		idle() // the server's goroutine that waited has ended
		if a := h.s.Abandoned(); a.Running != 1 {
			t.Errorf("abandoned %+v, want 1 running", a)
		}
		if err := h.s.IAm(); !errors.Is(err, bacnet.ErrClosed) {
			t.Errorf("IAm after Close: %v", err)
		}
		close(gate)
		idle()
		if a := h.s.Abandoned(); a.Running != 0 {
			t.Errorf("abandoned %+v once it returned", a)
		}
	})
}

// routerHarness is a server with the BBMD b whose route to network 7, by
// the router it returns, was the answer to a question an hour ago.
func routerHarness(t *testing.T, b *appBBMD) (*harness, bip.Endpoint) {
	h, old := newHarness(t, WithBBMD(b)), endpointN(1)
	h.s.routes.ask(7, h.s.clock.Now(), time.Second)
	h.announce(old)
	idle()
	time.Sleep(time.Hour)
	return h, old
}

// announce is an I-Am-Router-To-Network for network 7.
func (h *harness) announce(router bip.Endpoint) {
	h.injectFrom(router, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, NetworkMessage: true,
		NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 7}})
}

// A question for a router that is refused at the link goroutine's queue,
// because its source holds its share, was not asked: the next NPDU from
// another source asks it.
func TestRefusedRouterQuestionIsAskedAgain(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		busy, router := endpointN(2), endpointN(3)
		h, _ := routerHarness(t, &appBBMD{handle: func(context.Context, bvlc.Message, bip.Endpoint, sendFn) (bool, bip.Endpoint) {
			<-gate
			return false, bip.Endpoint{}
		}})
		for range linkShare {
			register(h, busy)
		}
		h.remoteRead(busy, 7, 1)
		h.remoteRead(router, 7, 2)
		close(gate)
		idle()
		if n := h.broadcasts(); n != 1 {
			t.Fatalf("%d questions, want 1", n)
		}
		h.announce(router)
		idle()
		if r, ok := h.s.routes.lookup(7); !ok || r != router {
			t.Errorf("route %v %v, want %v", r, ok, router)
		}
	})
}

// The answer to a question that waited in the queue for longer than an
// answer may take is an answer all the same.
func TestLateRouterQuestionTakesItsAnswer(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		router := endpointN(3)
		h, _ := routerHarness(t, &appBBMD{handle: func(context.Context, bvlc.Message, bip.Endpoint, sendFn) (bool, bip.Endpoint) {
			time.Sleep(150 * time.Millisecond)
			return false, bip.Endpoint{}
		}})
		for i := range 4 {
			register(h, endpointN(10+i))
		}
		start := time.Now()
		h.remoteRead(router, 7, 1)
		for h.broadcasts() == 0 {
			time.Sleep(time.Millisecond)
		}
		if took := time.Since(start); took <= h.s.answerWindow() {
			t.Fatalf("asked after %v, want more than %v", took, h.s.answerWindow())
		}
		h.announce(router)
		idle()
		if r, ok := h.s.routes.lookup(7); !ok || r != router {
			t.Errorf("route %v %v, want %v", r, ok, router)
		}
	})
}
