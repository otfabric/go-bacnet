// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
)

// The client waits for a decision of the Authorizer until the indication's
// deadline at most, whatever the Authorizer does with its context: one that
// does not return by then refuses its indication (ErrDecisionTimeout), is
// counted (DecisionsOverrun, Abandoned) and reported as a callback
// diagnostic. Until it returns, the client asks nothing more and refuses
// each indication without asking (ErrDecisionBusy, DecisionsSkipped); then
// it asks again. Before, the decisions waited for it without a bound:
// every later indication was refused late or dropped, and none was asked
// again until it returned.
func TestDecisionBoundedByItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log askLog
		gate := make(chan struct{})
		var held atomic.Bool
		var diags atomic.Int32
		env := bubblePair(t, WithAuthorizer(log.authorizer(func(context.Context, Indication) error {
			if held.CompareAndSwap(false, true) {
				<-gate // ignores its context
			}
			return nil
		})), WithObserver(log.observe), WithDiagnosticFunc(func(d Diagnostic) {
			if d.Kind == "callback" {
				diags.Add(1)
			}
		}))
		injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), iAmAPDU(t, 7))
		time.Sleep(contractAPDUTimeout + decisionGrace + time.Millisecond)
		synctest.Wait()
		_, facts := log.snapshot()
		if len(facts) != 1 || !errors.Is(facts[0].Err, ErrDecisionTimeout) || !errors.Is(facts[0].Err, ErrLateDecision) {
			t.Fatalf("facts %+v, want one ErrDecisionTimeout", facts)
		}
		if n := env.Client.DecisionsOverrun(); n != 1 {
			t.Fatalf("DecisionsOverrun %d, want 1", n)
		}
		if a := env.Client.Abandoned(); a.Running != 1 || a.Total != 1 {
			t.Fatalf("Abandoned while the decision runs: %+v, want 1 running of 1", a)
		}
		if n := diags.Load(); n != 1 {
			t.Fatalf("%d callback diagnostics, want 1", n)
		}
		injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), iAmAPDU(t, 8))
		synctest.Wait()
		asked, facts := log.snapshot()
		if len(asked) != 1 || len(facts) != 2 || !errors.Is(facts[1].Err, ErrDecisionBusy) {
			t.Fatalf("asked %d, facts %+v; want the second refused without asking", len(asked), facts)
		}
		if n := env.Client.DecisionsSkipped(); n != 1 {
			t.Fatalf("DecisionsSkipped %d, want 1", n)
		}
		close(gate)
		synctest.Wait()
		if a := env.Client.Abandoned(); a.Running != 0 || a.Total != 1 {
			t.Fatalf("Abandoned once the decision returned: %+v, want 0 running of 1", a)
		}
		if n := len(env.Client.Devices()); n != 0 {
			t.Fatalf("%d devices recorded from refused I-Ams", n)
		}
		injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), iAmAPDU(t, 9))
		synctest.Wait()
		if d := env.Client.Devices(); len(d) != 1 || d[0].Instance != 9 {
			t.Fatalf("devices %+v, want the third I-Am", d)
		}
	})
}

// A confirmed request whose decision did not return in time, or that
// arrives while such a decision runs, is answered with an Abort
// out-of-resources, as one for a full queue.
func TestDecisionTimeoutAnswersAbort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		defer close(gate)
		env := bubblePair(t, WithAuthorizer(func(context.Context, Indication) error {
			<-gate
			return nil
		}))
		for _, at := range []time.Duration{0, contractAPDUTimeout + time.Millisecond} {
			time.Sleep(at)
			sent := len(env.ClientTr.Outbox())
			confirmedEventNotification(t, env, 1)
			time.Sleep(contractAPDUTimeout + decisionGrace + time.Millisecond)
			synctest.Wait()
			got := sentAPDUs(t, env.ClientTr, sent)
			if len(got) != 1 {
				t.Fatalf("%d answers, want 1", len(got))
			}
			if got[0].Abort == nil || got[0].Abort.Reason != bacnet.AbortReasonOutOfResources {
				t.Fatalf("answer %+v, want an Abort out-of-resources", got[0])
			}
		}
	})
}

// A decision that returns as its context ends is waited for: its allow is
// refused as late (ErrLateDecision), not as one that did not return, and
// the client goes on asking.
func TestDecisionReturningAtItsDeadlineIsNotOverrun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log askLog
		env := bubblePair(t, WithAuthorizer(log.authorizer(func(ctx context.Context, _ Indication) error {
			<-ctx.Done()
			return nil
		})), WithObserver(log.observe))
		for i := range 3 {
			injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), iAmAPDU(t, uint32(7+i)))
			time.Sleep(contractAPDUTimeout + decisionGrace + time.Millisecond)
			synctest.Wait()
		}
		asked, facts := log.snapshot()
		if len(asked) != 3 || len(facts) != 3 {
			t.Fatalf("asked %d, facts %+v; want each indication asked", len(asked), facts)
		}
		for _, f := range facts {
			if !errors.Is(f.Err, ErrLateDecision) || errors.Is(f.Err, ErrDecisionTimeout) {
				t.Fatalf("fact %+v, want a late decision, not one that did not return", f)
			}
		}
		if n := env.Client.DecisionsOverrun(); n != 0 {
			t.Fatalf("DecisionsOverrun %d, want 0", n)
		}
	})
}
