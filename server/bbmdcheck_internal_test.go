// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"testing"

	"github.com/otfabric/go-bacnet/bbmd"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

// The answers to the questions of bbmd.Config.CheckRegistrations reach the
// BBMD, without the Authorizer and without an answer of the server; without
// the option they are dropped, as by a server without a BBMD.
func TestBBMDAnswersToItsQuestions(t *testing.T) {
	mask := bvlc.IPv4Mask{0xFF, 0xFF, 0xFF, 0xFF}
	bdt := []bvlc.BDTEntry{{Endpoint: serverEP, Mask: mask}, {Endpoint: endpointN(9), Mask: mask}}
	table, err := bvlc.EncodeBDTEntries(nil, bdt)
	if err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, true} {
		inBubble(t, func(t *testing.T) {
			var suspected []bip.Endpoint
			b, err := bbmd.New(bbmd.Config{Self: serverEP, BDT: bdt, CheckRegistrations: on, Observe: func(f bbmd.Fact) {
				if f.Kind == bbmd.FactLoopSuspected {
					suspected = append(suspected, f.Entry)
				}
			}})
			if err != nil {
				t.Fatal(err)
			}
			var d decisions
			h := newHarness(t, WithBBMD(b), WithAuthorizer(d.authorizer(func(context.Context, Request) error { return nil })))
			register(h, endpointN(1))
			idle()
			sent, want := len(h.tr.Outbox()), 1
			if on {
				want = 2 // the Result and the question
			}
			if sent != want {
				t.Fatalf("option %v: %d messages after the registration, want %d", on, sent, want)
			}
			h.injectBVLC(endpointN(1), bvlc.Message{Function: bvlc.FunctionResult, ResultCode: bvlc.ResultReadBroadcastDistributionTableNAK})
			h.injectBVLC(endpointN(1), bvlc.Message{Function: bvlc.FunctionReadBroadcastDistributionTableAck, Payload: table})
			idle()
			if (len(suspected) == 1) != on || len(b.FDT()) != 1 {
				t.Errorf("option %v: suspected %v, %d registrations", on, suspected, len(b.FDT()))
			}
			if n := len(h.tr.Outbox()); n != sent {
				t.Errorf("option %v: %d messages sent for the answers", on, n-sent)
			}
			if n := len(d.requests()); n != 1 {
				t.Errorf("option %v: the Authorizer was asked %d times, want once for the registration", on, n)
			}
		})
	}
}
