// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/service"
)

// unregisteredService is a confirmed service choice without a policy.
const unregisteredService uint8 = 200

// segmentingPair is a bubblePair whose device accepts segmented requests of
// at most 50 octets each.
func segmentingPair(t *testing.T, opts ...Option) *virtualPair {
	t.Helper()
	env := bubblePair(t, opts...)
	env.Clk = clock.NewManual(time.Now())
	env.Target.MaxAPDU = 50
	seedPeerSegmentation(env, 50, segmentationBoth)
	return env
}

// lastRequest waits until the client is idle and returns the last of the
// want confirmed request APDUs it has sent.
func lastRequest(t *testing.T, env *virtualPair, want int) *apdu.ConfirmedRequest {
	t.Helper()
	synctest.Wait()
	var reqs []*apdu.ConfirmedRequest
	for _, pdu := range sentAPDUs(t, env.ClientTr, 0) {
		if pdu.ConfirmedRequest != nil {
			reqs = append(reqs, pdu.ConfirmedRequest)
		}
	}
	if len(reqs) != want {
		t.Fatalf("%d requests sent, want %d", len(reqs), want)
	}
	return reqs[want-1]
}

func injectSegmentACK(t *testing.T, env *virtualPair, ack apdu.SegmentACK) {
	t.Helper()
	ack.Server, ack.ActualWindowSize = true, 1
	injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendSegmentACK(nil, ack))
}

func requireOutcomeUnknown(t *testing.T, err error, operation string, cause error) {
	t.Helper()
	var unknown *bacnet.OutcomeUnknownError
	if !errors.As(err, &unknown) || unknown.Operation != operation {
		t.Fatalf("got %T %v, want outcome-unknown of %s", err, err, operation)
	}
	if cause != nil && !errors.Is(err, cause) {
		t.Fatalf("got %v, want the cause %v", err, cause)
	}
}

// A SegmentACK that names a segment never sent ends a write whose segments
// were all sent: the device may have executed it.
func TestSegmentedSendInvalidACKOutcomeUnknown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		negative bool
	}{{"positive", false}, {"negative", true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := segmentingPair(t)
				specs := []service.WriteAccessSpecification{{Object: contractObject, Properties: []service.WritePropertyValue{{
					Property: contractProperty,
					Value: bacnet.ApplicationValue{Kind: bacnet.ValueCharacterString,
						Character: bacnet.CharacterString{Value: string(make([]byte, 50))}},
				}}}}
				var res BatchWriteResult
				errCh := make(chan error, 1)
				go func() {
					var err error
					res, err = env.Client.WritePropertyMultipleBatched(context.Background(), env.Target, specs, WPMBatchOptions{})
					errCh <- err
				}()
				id := lastRequest(t, env, 1).InvokeID
				injectSegmentACK(t, env, apdu.SegmentACK{InvokeID: id})
				if lastRequest(t, env, 2).MoreFollows {
					t.Fatal("the request needs more than two segments")
				}
				injectSegmentACK(t, env, apdu.SegmentACK{InvokeID: id, SequenceNumber: 5, NegativeACK: tc.negative})
				requireOutcomeUnknown(t, <-errCh, "WritePropertyMultiple", bacnet.ErrProtocolViolation)
				if len(res.Batches) != 1 || res.Batches[0].State != BatchWriteUnknown {
					t.Fatalf("batches %+v", res.Batches)
				}
			})
		})
	}
}

// InvokeConfirmed with SideEffecting reports every local failure after the
// request was sent as outcome-unknown, also for a service without a policy;
// without it the cause comes back as it is.
func TestInvokeConfirmedSideEffectingOutsideRegistry(t *testing.T) {
	errCause := errors.New("cancelled by the test")
	for _, tc := range []struct {
		name    string
		payload int
		end     func(t *testing.T, env *virtualPair, id uint8, cancel context.CancelFunc)
		cause   error // nil: an Abort of the client
	}{
		{"segment timeout", 100, func(*testing.T, *virtualPair, uint8, context.CancelFunc) { time.Sleep(contractAPDUTimeout) }, nil},
		{"cancelled between segments", 100, func(_ *testing.T, _ *virtualPair, _ uint8, cancel context.CancelFunc) { cancel() }, context.Canceled},
		{"too many negative SegmentACKs", 100, func(t *testing.T, env *virtualPair, id uint8, _ context.CancelFunc) {
			for range 4 {
				injectSegmentACK(t, env, apdu.SegmentACK{InvokeID: id, SequenceNumber: 255, NegativeACK: true})
				synctest.Wait()
			}
		}, bacnet.ErrTimeout},
		{"invalid SegmentACK", 100, func(t *testing.T, env *virtualPair, id uint8, _ context.CancelFunc) {
			injectSegmentACK(t, env, apdu.SegmentACK{InvokeID: id, SequenceNumber: 5})
		}, bacnet.ErrProtocolViolation},
		{"client closed between segments", 100, func(_ *testing.T, env *virtualPair, _ uint8, _ context.CancelFunc) {
			env.Client.tx.abortAll(errCause)
			_ = env.Client.Close()
		}, errCause},
		{"client closed", 4, func(_ *testing.T, env *virtualPair, _ uint8, _ context.CancelFunc) {
			env.Client.tx.abortAll(errCause)
		}, errCause},
	} {
		for _, sideEffecting := range []bool{true, false} {
			name := tc.name + "/plain"
			if sideEffecting {
				name = tc.name + "/side-effecting"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					env := segmentingPair(t)
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					errCh := make(chan error, 1)
					go func() {
						_, err := env.Client.InvokeConfirmed(ctx, env.Target, unregisteredService, make([]byte, tc.payload),
							ConfirmedInvokeOptions{SideEffecting: sideEffecting})
						errCh <- err
					}()
					tc.end(t, env, lastRequest(t, env, 1).InvokeID, cancel)
					err := <-errCh
					if sideEffecting {
						requireOutcomeUnknown(t, err, "InvokeConfirmed", tc.cause)
					} else if _, ok := errors.AsType[*bacnet.OutcomeUnknownError](err); ok {
						t.Fatalf("got %v, want the plain cause", err)
					} else if tc.cause != nil && !errors.Is(err, tc.cause) {
						t.Fatalf("got %v, want %v", err, tc.cause)
					}
					if _, ok := errors.AsType[*bacnet.AbortError](err); tc.cause == nil && !ok {
						t.Fatalf("got %v, want an Abort", err)
					}
				})
			})
		}
	}
}

// A segmented answer to a state-changing request that the client cannot
// reassemble leaves the outcome unknown: no complete answer was seen.
func TestSegmentedAnswerFailureOutcomeUnknown(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []Option
		// segments are the sequence numbers of the answer's segments, all
		// with more to follow.
		segments []uint8
	}{
		{name: "segment timeout", segments: []uint8{0}},
		{name: "first segment missing", segments: []uint8{3}},
		{name: "too many segments", segments: []uint8{0, 1, 2}, opts: []Option{WithDecodeLimits(bacnet.DecodeLimits{MaxSegments: 2})}},
	} {
		for _, call := range []struct {
			operation string
			service   uint8
			invoke    ConfirmedInvokeOptions
		}{
			{"AtomicWriteFile", apdu.ServiceAtomicWriteFile, ConfirmedInvokeOptions{}},
			{"InvokeConfirmed", unregisteredService, ConfirmedInvokeOptions{SideEffecting: true}},
			{"", apdu.ServiceReadProperty, ConfirmedInvokeOptions{}},
		} {
			t.Run(tc.name+"/"+call.operation, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					env := bubblePair(t, tc.opts...)
					env.Clk = clock.NewManual(time.Now())
					call.invoke.SegmentedResponseAccepted = true
					errCh := make(chan error, 1)
					go func() {
						_, err := env.Client.InvokeConfirmed(context.Background(), env.Target, call.service, []byte{0}, call.invoke)
						errCh <- err
					}()
					id := lastRequest(t, env, 1).InvokeID
					for _, seq := range tc.segments {
						injectSegmentedComplexACK(t, env, id, seq, true, call.service, []byte{0})
						synctest.Wait()
					}
					err := <-errCh
					if call.operation == "" {
						if _, ok := errors.AsType[*bacnet.OutcomeUnknownError](err); ok || err == nil {
							t.Fatalf("a read: %v", err)
						}
						return
					}
					requireOutcomeUnknown(t, err, call.operation, nil)
				})
			})
		}
	}
}
