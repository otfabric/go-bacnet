// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// The application's callbacks run on goroutines of their own, queued
// without waiting: the receive loop reads on whatever they do. Each queue is
// bounded and drops what does not fit, counted (ObservationsDropped,
// Abandonment.Discarded) and visible where it happened (LostBefore).

// funcLogHandler is a slog.Handler that calls fn for every record.
type funcLogHandler struct{ fn func(slog.Record) }

func (h funcLogHandler) Enabled(context.Context, slog.Level) bool      { return true }
func (h funcLogHandler) Handle(_ context.Context, r slog.Record) error { h.fn(r); return nil }
func (h funcLogHandler) WithAttrs([]slog.Attr) slog.Handler            { return h }
func (h funcLogHandler) WithGroup(string) slog.Handler                 { return h }

// lockedBuffer is a bytes.Buffer for a log handler on another goroutine.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// injectBatched injects n datagrams with inject, letting the receive loop
// read them in batches smaller than the transport's inbox.
func injectBatched(t *testing.T, env *virtualPair, n int, inject func(*testing.T, *virtualPair)) {
	t.Helper()
	for i := range n {
		inject(t, env)
		if i%16 == 15 {
			synctest.Wait()
		}
	}
	synctest.Wait()
}

func confirmedEventNotification(t *testing.T, env *virtualPair, invokeID uint8) {
	t.Helper()
	injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{
		MaxAPDU: 5, InvokeID: invokeID, ServiceChoice: apdu.ServiceConfirmedEventNotification, Payload: eventNotification(t),
	}))
}

// C1: while any of the application's callbacks blocks (each handler, the
// diagnostic function, the logger, the Authorizer, the observer), the
// client's own confirmed requests are answered at once.
func TestNoApplicationCodeOnTheReceiveLoop(t *testing.T) {
	kinds := append(callbackKinds[:len(callbackKinds):len(callbackKinds)], struct {
		name    string
		opt     func(cb func()) Option
		trigger func(t *testing.T, env *virtualPair)
	}{
		name:    "logger",
		opt:     func(cb func()) Option { return WithLogger(slog.New(funcLogHandler{func(slog.Record) { cb() }})) },
		trigger: injectMalformed,
	})
	for _, tc := range kinds {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				gate := make(chan struct{})
				defer close(gate)
				var blocked atomic.Bool
				env := bubblePair(t, tc.opt(func() {
					if blocked.CompareAndSwap(false, true) {
						<-gate
					}
				}))
				go servePresentValue(ctx, env)
				tc.trigger(t, env)
				synctest.Wait()
				if !blocked.Load() {
					t.Fatalf("the %s was not called", tc.name)
				}
				start := time.Now()
				v, err := env.Client.ReadProperty(ctx, env.Target, contractObject, contractProperty)
				if err != nil || v.Real != 21.5 || time.Since(start) != 0 {
					t.Fatalf("ReadProperty while the %s blocks: %+v, %v after %v; want 21.5 at once", tc.name, v, err, time.Since(start))
				}
			})
		})
	}
}

// C1: the EventNotification and Who-Am-I handler calls queue behind a
// handler that blocks, up to the bound; the rest are dropped, counted,
// reported, and the next delivery says how many were dropped before it.
func TestHandlerQueueDropsAndCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		var mu sync.Mutex
		var events []EventNotificationDelivery
		var whoAmI []WhoAmIDelivery
		drops := 0
		var first atomic.Bool
		env := bubblePair(t, WithEventNotificationHandler(func(d EventNotificationDelivery) {
			if first.CompareAndSwap(false, true) {
				<-gate
			}
			mu.Lock()
			events = append(events, d)
			mu.Unlock()
		}), WithWhoAmIHandler(func(d WhoAmIDelivery) {
			mu.Lock()
			whoAmI = append(whoAmI, d)
			mu.Unlock()
		}), WithDiagnosticFunc(func(d Diagnostic) {
			if d.Kind == "queue_drop" && d.Message == "EventNotification handler call dropped" {
				mu.Lock()
				drops++
				mu.Unlock()
			}
		}))
		injectEventNotification(t, env)
		synctest.Wait()
		injectBatched(t, env, lane.DefaultLimit+3, injectEventNotification)
		if n := env.Client.ObservationsDropped(); n != 3 {
			t.Fatalf("ObservationsDropped %d, want 3", n)
		}
		close(gate)
		synctest.Wait()
		injectWhoAmI(t, env)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(events) != 1+lane.DefaultLimit || drops != 3 {
			t.Fatalf("%d events delivered, %d drops reported; want %d and 3", len(events), drops, 1+lane.DefaultLimit)
		}
		for i, d := range events {
			if d.LostBefore != 0 {
				t.Fatalf("event %d: LostBefore %d", i, d.LostBefore)
			}
		}
		if len(whoAmI) != 1 || whoAmI[0].LostBefore != 3 {
			t.Fatalf("Who-Am-I deliveries %+v, want one with LostBefore 3", whoAmI)
		}
	})
}

// C1, OBS-R03: diagnostics and log entries queue behind a diagnostic
// function that blocks, up to the bound; the rest are dropped and counted,
// and the next one delivered, a diagnostic and its log entry, says how many
// were dropped before it. The facts have a queue and a goroutine of their
// own: they are delivered meanwhile and none is lost.
func TestObservationQueueDropsAndCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		var log askLog
		var logged lockedBuffer
		var mu sync.Mutex
		var diags []Diagnostic
		var first atomic.Bool
		env := bubblePair(t, WithAuthorizer(allowAll), WithObserver(log.observe),
			WithLogger(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))),
			WithDiagnosticFunc(func(d Diagnostic) {
				if first.CompareAndSwap(false, true) {
					<-gate
				}
				mu.Lock()
				diags = append(diags, d)
				mu.Unlock()
			}))
		injectMalformed(t, env)
		synctest.Wait()
		injectBatched(t, env, lane.DefaultLimit+3, injectMalformed)
		injectBatched(t, env, 2, injectEventNotification)
		if n := env.Client.ObservationsDropped(); n != 3 {
			t.Errorf("ObservationsDropped %d, want 3", n)
		}
		_, facts := log.snapshot()
		if n := env.Client.FactsDropped(); n != 0 || len(facts) != 2 || facts[0].LostBefore != 0 || facts[0].Err != nil {
			t.Errorf("while the diagnostic function blocks: FactsDropped %d, facts %+v, want two and none lost", n, facts)
		}
		close(gate)
		synctest.Wait()
		injectMalformed(t, env)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(diags) != 2+lane.DefaultLimit {
			t.Fatalf("%d diagnostics, want %d", len(diags), 2+lane.DefaultLimit)
		}
		for i, d := range diags[:1+lane.DefaultLimit] {
			if d.LostBefore != 0 {
				t.Fatalf("diagnostic %d: LostBefore %d", i, d.LostBefore)
			}
		}
		if last := diags[len(diags)-1]; last.LostBefore != 3 {
			t.Fatalf("last diagnostic %+v, want LostBefore 3", last)
		}
		if out := logged.String(); strings.Count(out, "lost_before=3") != 1 || strings.Count(out, "lost_before") != 1 {
			t.Fatalf("log:\n%s", out)
		}
	})
}

// OBS-R03, saturation of the facts themselves: behind an observer that
// blocks the facts wait up to the bound, the rest are dropped, counted in
// FactsDropped, and the next one delivered says how many. Diagnostics are
// delivered meanwhile. Close then delivers what is queued (shutdown).
func TestFactQueueDropsAndCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		var mu sync.Mutex
		var facts []Fact
		var first atomic.Bool
		var diags atomic.Int32
		env := bubblePair(t, WithAuthorizer(allowAll), WithDiagnosticFunc(func(Diagnostic) { diags.Add(1) }),
			WithObserver(func(f Fact) {
				if first.CompareAndSwap(false, true) {
					<-gate
				}
				mu.Lock()
				facts = append(facts, f)
				mu.Unlock()
			}))
		injectEventNotification(t, env)
		synctest.Wait()
		injectBatched(t, env, lane.DefaultLimit+3, injectEventNotification)
		if n := env.Client.FactsDropped(); n != 3 {
			t.Fatalf("FactsDropped %d, want 3", n)
		}
		before := diags.Load()
		injectMalformed(t, env)
		synctest.Wait()
		if diags.Load() != before+1 {
			t.Error("a diagnostic waited for the observer")
		}
		close(gate)
		synctest.Wait()
		injectEventNotification(t, env)
		synctest.Wait()
		if err := env.Client.Close(); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(facts) != 2+lane.DefaultLimit || facts[len(facts)-1].LostBefore != 3 || facts[len(facts)-2].LostBefore != 0 {
			t.Fatalf("%d facts, last %+v", len(facts), facts[len(facts)-1])
		}
		if n := env.Client.FactsDropped(); n != 3 {
			t.Fatalf("FactsDropped %d after Close, want 3", n)
		}
	})
}

// C2: the Authorizer decides one indication at a time, off the receive
// loop; behind one that blocks at most 64 indications wait. One more is
// refused without asking: a confirmed request with an Abort
// out-of-resources, an unconfirmed one dropped, both reported as facts and
// diagnostics. Once the Authorizer returns, the waiting ones are decided.
func TestAuthorizerQueueBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		var log askLog
		var mu sync.Mutex
		drops := 0
		var first atomic.Bool
		env := bubblePair(t, WithAuthorizer(log.authorizer(func(context.Context, Indication) error {
			if first.CompareAndSwap(false, true) {
				<-gate
			}
			return nil
		})), WithObserver(log.observe), WithDiagnosticFunc(func(d Diagnostic) {
			if d.Kind == "queue_drop" {
				mu.Lock()
				drops++
				mu.Unlock()
			}
		}))
		injectEventNotification(t, env)
		synctest.Wait()
		injectBatched(t, env, maxPendingDecisions, injectEventNotification)
		since := len(env.ClientTr.Outbox())
		confirmedEventNotification(t, env, 9)
		injectEventNotification(t, env)
		synctest.Wait()
		sent := sentAPDUs(t, env.ClientTr, since)
		if len(sent) != 1 || sent[0].Type != apdu.TypeAbort || sent[0].Abort.InvokeID != 9 ||
			sent[0].Abort.Reason != bacnet.AbortReasonOutOfResources || !sent[0].Abort.Server {
			t.Fatalf("sent %+v, want one Abort out-of-resources for invoke ID 9", sent)
		}
		asked, facts := log.snapshot()
		if len(asked) != 1 || len(facts) != 2 ||
			facts[0].Indication.Kind != IndicationConfirmed || !errors.Is(facts[0].Err, ErrDecisionQueueFull) ||
			facts[1].Indication.Kind != IndicationUnconfirmed || !errors.Is(facts[1].Err, ErrDecisionQueueFull) {
			t.Fatalf("asked %d, facts %+v", len(asked), facts)
		}
		mu.Lock()
		if drops != 2 {
			t.Fatalf("%d queue_drop diagnostics, want 2", drops)
		}
		mu.Unlock()
		close(gate)
		synctest.Wait()
		asked, facts = log.snapshot()
		if len(asked) != 1+maxPendingDecisions || len(facts) != 3+maxPendingDecisions {
			t.Fatalf("asked %d, %d facts after the Authorizer returned", len(asked), len(facts))
		}
		for _, f := range facts[2:] {
			if f.Err != nil {
				t.Fatalf("fact %+v", f)
			}
		}
	})
}

// C2: an indication's deadline runs from its arrival. One whose APDU
// timeout passed while it waited behind a slow decision is refused without
// asking the Authorizer.
func TestDecisionDeadlineRunsFromArrival(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log askLog
		var handled atomic.Int32
		env := bubblePair(t, WithAuthorizer(log.authorizer(func(ctx context.Context, _ Indication) error {
			time.Sleep(2 * contractAPDUTimeout)
			return nil
		})), WithObserver(log.observe), WithEventNotificationHandler(func(EventNotificationDelivery) { handled.Add(1) }))
		injectEventNotification(t, env)
		synctest.Wait()
		injectEventNotification(t, env)
		time.Sleep(3 * contractAPDUTimeout)
		synctest.Wait()
		asked, facts := log.snapshot()
		if len(asked) != 1 || len(facts) != 2 || !errors.Is(facts[0].Err, ErrLateDecision) || !errors.Is(facts[1].Err, ErrLateDecision) {
			t.Fatalf("asked %d, facts %+v; want 1 asked and two late refusals", len(asked), facts)
		}
		if n := handled.Load(); n != 0 {
			t.Fatalf("%d notifications handled", n)
		}
	})
}

// C3: the Authorizer's Payload is a copy of its own: changing it changes
// nothing the client decodes, and the client's later datagrams do not
// change what the Authorizer kept.
func TestAuthorizerPayloadIsACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var kept [][]byte
		var mu sync.Mutex
		var got []EventNotificationDelivery
		env := bubblePair(t, WithAuthorizer(func(_ context.Context, ind Indication) error {
			mu.Lock()
			defer mu.Unlock()
			if len(kept) > 0 && !bytes.Equal(kept[0], bytes.Repeat([]byte{0xFF}, len(kept[0]))) {
				t.Errorf("the kept payload changed: % x", kept[0])
			}
			kept = append(kept, ind.Payload)
			for i := range ind.Payload {
				ind.Payload[i] = 0xFF
			}
			return nil
		}), WithEventNotificationHandler(func(d EventNotificationDelivery) {
			mu.Lock()
			got = append(got, d)
			mu.Unlock()
		}))
		injectEventNotification(t, env)
		injectEventNotification(t, env)
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 2 || got[0].Notification.InitiatingDevice.Instance != 100 || got[1].Notification.EventObject != contractObject {
			t.Fatalf("delivered %+v", got)
		}
	})
}

// C4: Close discards the indications still waiting for the Authorizer,
// counted as discarded, and abandons a decision that does not return within
// the close timeout.
func TestCloseDiscardsUndecidedIndications(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		var log askLog
		var first atomic.Bool
		env := bubblePair(t, WithCloseTimeout(time.Second), WithAuthorizer(log.authorizer(func(context.Context, Indication) error {
			if first.CompareAndSwap(false, true) {
				<-gate
			}
			return nil
		})))
		for range 4 {
			injectEventNotification(t, env)
		}
		synctest.Wait()
		start := time.Now()
		_ = env.Client.Close()
		if d := time.Since(start); d != time.Second {
			t.Fatalf("Close after %v", d)
		}
		if a := env.Client.Abandoned(); a != (Abandonment{Running: 1, Total: 1, Discarded: 3}) {
			t.Fatalf("Abandoned %+v, want 1 running of 1, 3 discarded", a)
		}
		close(gate)
		synctest.Wait()
		if a := env.Client.Abandoned(); a.Running != 0 || a.Discarded != 3 || log.count() != 1 {
			t.Fatalf("Abandoned after the decision returned: %+v, asked %d", a, log.count())
		}
	})
}

// C4: Close delivers the handler calls still queued within the close
// timeout; past it, it abandons the one running and discards the rest,
// counted.
func TestCloseDrainsTheHandlerQueueWithinTheBound(t *testing.T) {
	t.Run("drained in time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var delivered atomic.Int32
			env := bubblePair(t, WithEventNotificationHandler(func(EventNotificationDelivery) {
				time.Sleep(100 * time.Millisecond)
				delivered.Add(1)
			}))
			for range 10 {
				injectEventNotification(t, env)
			}
			synctest.Wait()
			start := time.Now()
			_ = env.Client.Close()
			if d, n := time.Since(start), delivered.Load(); n != 10 || d != time.Second {
				t.Fatalf("Close after %v with %d of 10 delivered", d, n)
			}
			if a := env.Client.Abandoned(); a != (Abandonment{}) {
				t.Fatalf("Abandoned %+v", a)
			}
		})
	})
	t.Run("bound passed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			gate := make(chan struct{})
			var started atomic.Int32
			env := bubblePair(t, WithCloseTimeout(time.Second), WithWhoAmIHandler(func(WhoAmIDelivery) {
				if started.Add(1) == 1 {
					<-gate
				}
			}))
			for range 6 {
				injectWhoAmI(t, env)
			}
			synctest.Wait()
			start := time.Now()
			_ = env.Client.Close()
			if d := time.Since(start); d != time.Second {
				t.Fatalf("Close after %v", d)
			}
			synctest.Wait()
			if a := env.Client.Abandoned(); a != (Abandonment{Running: 1, Total: 1, Discarded: 5}) || started.Load() != 1 {
				t.Fatalf("Abandoned %+v with %d started, want 1 running of 1, 5 discarded", a, started.Load())
			}
			close(gate)
			synctest.Wait()
			if a := env.Client.Abandoned(); a.Running != 0 {
				t.Fatalf("Abandoned after the handler returned: %+v", a)
			}
		})
	})
}

// A confirmed indication the Authorizer allows is served once the decision
// returns, from the client's own copy of the request: the peer gets its
// SimpleACK for the invoke ID it sent.
func TestAllowedConfirmedIndicationServed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var asked atomic.Int32
		env := bubblePair(t, WithAuthorizer(func(_ context.Context, ind Indication) error {
			if ind.Kind == IndicationConfirmed {
				asked.Add(1)
			}
			return nil
		}))
		since := len(env.ClientTr.Outbox())
		confirmedEventNotification(t, env, 7)
		synctest.Wait()
		sent := sentAPDUs(t, env.ClientTr, since)
		if asked.Load() != 1 || len(sent) != 1 || sent[0].Type != apdu.TypeSimpleACK || sent[0].SimpleACK.InvokeID != 7 {
			t.Fatalf("asked %d, sent %+v; want one SimpleACK for invoke ID 7", asked.Load(), sent)
		}
	})
}
