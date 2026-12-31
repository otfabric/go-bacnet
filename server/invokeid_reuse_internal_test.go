// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// promptRequester sends its next request between the moment it has the
// answer and the moment Send returns at the server, as a requester does whose
// datagram overtakes the worker that answered it.
type promptRequester struct {
	*virtual.Transport
	next []func() // one for each datagram the server sends
}

func (p *promptRequester) Send(ctx context.Context, pkt bip.OutboundPacket) error {
	err := p.Transport.Send(ctx, pkt)
	if len(p.next) > 0 {
		f := p.next[0]
		p.next = p.next[1:]
		if f != nil {
			f()
			// The bubble's clock moves when the receive loop has handled it.
			time.Sleep(time.Millisecond)
		}
	}
	return err
}

func promptHarness(t *testing.T) (*harness, *promptRequester) {
	p := &promptRequester{Transport: virtual.New(serverEP, nil, 512)}
	h := newHarness(t, WithTransport(p))
	h.tr = p.Transport
	return h, p
}

// Another request with the invoke ID of a transaction that was answered is
// served, also when it arrives before the worker has ended that transaction.
func TestInvokeIDUsedAgainAtOnce(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h, p := promptHarness(t)
		write := mustEncode(t)(service.EncodeWriteProperty(service.WritePropertyRequest{Object: av1, Property: pvRef, Value: bacnet.RealValue(5)}))
		p.next = []func(){
			// after the ComplexACK
			func() { h.confirmed(1, apdu.ServiceWriteProperty, write) },
			// after the SimpleACK
			func() { h.confirmed(1, apdu.ServiceReadProperty, nil) },
			// after the Reject: a segmented request
			func() {
				h.request(apdu.ConfirmedRequest{SegmentedMessage: true, MoreFollows: true, ProposedWindowSize: 1, MaxAPDU: 5, InvokeID: 1, ServiceChoice: apdu.ServiceReadProperty, Payload: readPV(t)[:2]})
			},
		}
		h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
		h.expectType(apdu.TypeComplexACK)
		h.expectType(apdu.TypeSimpleACK)
		h.expectType(apdu.TypeReject)
		h.expectType(apdu.TypeSegmentACK)
		h.request(apdu.ConfirmedRequest{SegmentedMessage: true, SequenceNumber: 1, ProposedWindowSize: 1, MaxAPDU: 5, InvokeID: 1, ServiceChoice: apdu.ServiceReadProperty, Payload: readPV(t)[2:]})
		h.expectType(apdu.TypeSegmentACK)
		h.expectType(apdu.TypeComplexACK)
		idle()
		if open, octets, tx := h.reassembly(); open != 0 || octets != 0 || tx != 0 {
			t.Fatalf("left: %d reassemblies, %d octets, %d transactions", open, octets, tx)
		}
		h.quiet(time.Second)
	})
}

// An equal request in that moment may be a repeat that was under way: a write
// is not carried out twice for it.
func TestRepeatInTheMomentOfTheAnswerDropped(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h, p := promptHarness(t)
		write := mustEncode(t)(service.EncodeWriteProperty(service.WritePropertyRequest{Object: av1, Property: pvRef, Value: bacnet.RealValue(5)}))
		p.next = []func(){func() { h.confirmed(1, apdu.ServiceWriteProperty, write) }}
		h.confirmed(1, apdu.ServiceWriteProperty, write)
		h.expectType(apdu.TypeSimpleACK)
		h.quiet(time.Second)
		if !h.diagnosed("transaction") {
			t.Fatal("the repeat was not reported")
		}

		// The same for a segmented one: its first segment again.
		first := apdu.ConfirmedRequest{SegmentedMessage: true, MoreFollows: true, ProposedWindowSize: 1, MaxAPDU: 5, InvokeID: 2, ServiceChoice: apdu.ServiceWriteProperty, Payload: write[:4]}
		p.next = []func(){nil, nil, func() { h.request(first) }}
		h.request(first)
		h.expectType(apdu.TypeSegmentACK)
		h.request(apdu.ConfirmedRequest{SegmentedMessage: true, SequenceNumber: 1, ProposedWindowSize: 1, MaxAPDU: 5, InvokeID: 2, ServiceChoice: apdu.ServiceWriteProperty, Payload: write[4:]})
		h.expectType(apdu.TypeSegmentACK)
		h.expectType(apdu.TypeSimpleACK)
		h.quiet(time.Second)
	})
}

// segmentedReply has the server send the first segment of a segmented answer
// with invoke ID 1.
func segmentedReply(t *testing.T, h *harness) {
	h.request(apdu.ConfirmedRequest{SegmentedResponseAccepted: true, MaxAPDU: 0, InvokeID: 1, ServiceChoice: apdu.ServiceReadPropertyMultiple, Payload: readAll(t)})
	h.segment()
	idle()
}

// A write that was answered arrives a second time while the requester uses
// its invoke ID for a segmented answer: it is not carried out again, and the
// answer goes on.
func TestLateDuplicateDuringSegmentedReply(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		writes := 0
		h := newHarness(t, WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
			writes++
			return nil
		}}))
		write := mustEncode(t)(service.EncodeWriteProperty(service.WritePropertyRequest{Object: av1, Property: pvRef, Value: bacnet.RealValue(5)}))
		h.confirmed(1, apdu.ServiceWriteProperty, write)
		h.expectType(apdu.TypeSimpleACK)
		idle()
		segmentedReply(t, h)
		h.confirmed(1, apdu.ServiceWriteProperty, write)
		idle()
		h.segmentACK(1, 0, 1, false)
		if got := h.segment(); got.SequenceNumber != 1 {
			t.Fatalf("segment %d, want 1", got.SequenceNumber)
		}
		idle()
		if writes != 1 {
			t.Fatalf("%d writes, want 1", writes)
		}
	})
}

// The requester has the last segment and uses the invoke ID again before its
// SegmentACK is handled, or without one: the request is served, and nothing
// more is sent for the earlier answer.
func TestInvokeIDUsedAgainAfterTheLastSegment(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		segmentedReply(t, h)
		for seq := uint8(0); ; seq++ {
			h.segmentACK(1, seq, 1, false)
			if !h.segment().MoreFollows {
				break
			}
		}
		idle()
		h.confirmed(1, apdu.ServiceReadProperty, readPV(t))
		if got := h.expectType(apdu.TypeComplexACK).pdu.ComplexACK; got.SegmentedMessage || got.ServiceChoice != apdu.ServiceReadProperty {
			t.Fatalf("answer %+v", got)
		}
		h.quiet(5 * time.Second)
		h.s.resp.mu.Lock()
		defer h.s.resp.mu.Unlock()
		if len(h.s.resp.tx) != 0 || h.s.resp.replies != 0 || len(h.s.resp.repliesFrom) != 0 {
			t.Errorf("left: %d transactions, %d replies", len(h.s.resp.tx), h.s.resp.replies)
		}
	})
}

// An Abort is sent only while the invoke ID is that transaction's.
func TestNoAbortForASupersededTransaction(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		r := h.s.resp
		p := peer{immediate: clientEP}
		old := &rtx{key: p.key(1), peer: p, invokeID: 1}
		r.mu.Lock()
		r.tx[old.key] = &rtx{key: old.key, peer: p, invokeID: 1}
		r.mu.Unlock()
		r.abort(old, bacnet.AbortReasonTSMTimeout)
		h.quiet(time.Second)
		r.mu.Lock()
		r.tx[old.key] = old
		r.mu.Unlock()
		r.abort(old, bacnet.AbortReasonTSMTimeout)
		h.expectAbort(bacnet.AbortReasonTSMTimeout)
		r.done(old)
	})
}

// The transaction has ended when the work that follows its answer begins,
// which may take its time.
func TestTransactionEndsBeforeItsAfter(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h := newHarness(t)
		r := h.s.resp
		p := peer{immediate: clientEP}
		tx := &rtx{key: p.key(1), peer: p, invokeID: 1}
		r.mu.Lock()
		r.tx[tx.key] = tx
		r.mu.Unlock()
		res, called := ack(), false
		res.after = func() {
			called = true
			if _, _, open := h.reassembly(); open != 0 {
				t.Errorf("%d transactions open", open)
			}
		}
		r.finish(context.Background(), tx, &apdu.ConfirmedRequest{InvokeID: 1, MaxAPDU: 5, ServiceChoice: apdu.ServiceSubscribeCOV}, res)
		h.expectType(apdu.TypeSimpleACK)
		if !called {
			t.Error("after was not called")
		}
	})
}

// The requester has an Abort for its request and uses the invoke ID again
// before the worker that sent it has ended the transaction.
func TestInvokeIDUsedAgainAfterAbort(t *testing.T) {
	large := func(id, maxSegments uint8) apdu.ConfirmedRequest {
		return apdu.ConfirmedRequest{SegmentedResponseAccepted: true, MaxSegments: maxSegments, MaxAPDU: 0, InvokeID: id, ServiceChoice: apdu.ServiceReadPropertyMultiple, Payload: readAll(t)}
	}
	for _, tc := range []struct {
		name   string
		reason uint8
		start  func(h *harness)
		before func(h *harness) int // datagrams before the Abort
	}{
		{"more segments than the requester accepts", bacnet.AbortReasonBufferOverflow, func(h *harness) {
			h.request(large(2, 1))
		}, func(*harness) int { return 0 }},
		{"reply limit reached", bacnet.AbortReasonOutOfResources, func(h *harness) {
			h.request(large(1, 0))
			h.segment()
			idle() // the segment's Send has returned: it uses the requester's list too
			h.request(large(2, 0))
		}, func(*harness) int { return 1 }},
		{"no SegmentACK", bacnet.AbortReasonTSMTimeout, func(h *harness) {
			h.request(large(2, 0))
			for range h.s.cfg.retries + 1 {
				h.segment()
			}
		}, func(h *harness) int { return h.s.cfg.retries + 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				p := &promptRequester{Transport: virtual.New(serverEP, nil, 512)}
				h := newHarness(t, WithTransport(p), WithSegmentLimits(SegmentLimits{RepliesPerOrigin: 1}))
				h.tr = p.Transport
				p.next = append(make([]func(), tc.before(h)), func() { h.confirmed(2, apdu.ServiceReadProperty, readPV(t)) })
				tc.start(h)
				h.expectAbort(tc.reason)
				if got := h.expectType(apdu.TypeComplexACK).pdu.ComplexACK; got.InvokeID != 2 || got.ServiceChoice != apdu.ServiceReadProperty {
					t.Fatalf("answer %+v", got)
				}
			})
		})
	}
}

// The same for the Aborts of an answer that needs segments and cannot have
// them. ReadPropertyMultiple finds out itself; ReadProperty does not.
func TestInvokeIDUsedAgainAfterAbortOfReadProperty(t *testing.T) {
	list := mustEncode(t)(service.EncodeReadProperty(service.ReadPropertyRequest{
		Object: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 100}, Property: bacnet.PropertyReference{Identifier: bacnet.PropertyObjectList},
	}))
	for _, tc := range []struct {
		name     string
		accepted bool
		reason   uint8
	}{
		{"more segments than the requester accepts", true, bacnet.AbortReasonBufferOverflow},
		{"no segmented answer accepted", false, bacnet.AbortReasonSegmentationNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				h, p := promptHarness(t)
				for i := range uint32(25) {
					av, err := object.NewAnalogValue(object.PointConfig{Instance: 10 + i, Name: fmt.Sprintf("AV-%d", 10+i)})
					if err != nil {
						t.Fatal(err)
					}
					if err := h.dev.Add(av); err != nil {
						t.Fatal(err)
					}
				}
				p.next = []func(){func() { h.confirmed(2, apdu.ServiceReadProperty, readPV(t)) }}
				h.request(apdu.ConfirmedRequest{SegmentedResponseAccepted: tc.accepted, MaxSegments: 1, InvokeID: 2, ServiceChoice: apdu.ServiceReadProperty, Payload: list})
				h.expectAbort(tc.reason)
				if got := h.expectType(apdu.TypeComplexACK).pdu.ComplexACK; got.InvokeID != 2 || got.SegmentedMessage {
					t.Fatalf("answer %+v", got)
				}
			})
		})
	}
}

// A segmented answer that ended gets no more segments, also not the rest of
// the window that is being sent.
func TestNoSegmentsAfterTheEnd(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		h, p := promptHarness(t)
		p.next = []func(){nil, func() { h.inject(apdu.AppendAbort(nil, apdu.AbortPDU{InvokeID: 1, Reason: bacnet.AbortReasonOther})) }}
		segmentedReply(t, h)
		h.segmentACK(1, 0, 4, false)
		if got := h.segment(); got.SequenceNumber != 1 {
			t.Fatalf("segment %d, want 1", got.SequenceNumber)
		}
		h.quiet(5 * time.Second)
	})
}
