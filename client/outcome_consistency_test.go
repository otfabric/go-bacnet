// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/service"
)

// What a state-changing operation reports: a caller that is told of a
// failure other than *bacnet.OutcomeUnknownError may conclude that nothing
// was carried out, and one that is told of an unknown outcome that something
// was sent.

func isUnknown(err error) bool {
	_, ok := errors.AsType[*bacnet.OutcomeUnknownError](err)
	return ok
}

// writeOp is one typed confirmed helper that changes something.
type writeOp struct {
	name string
	call func(ctx context.Context, c *Client, tg Target) error
}

func writeOps() []writeOp {
	dev := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 1}
	file := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 1}
	spec := []service.WriteAccessSpecification{{Object: contractObject, Properties: []service.WritePropertyValue{{Property: contractProperty, Value: bacnet.RealValue(1)}}}}
	list := service.ListElementRequest{Object: contractObject, Property: contractProperty, Elements: []bacnet.Element{{Value: bacnet.UnsignedValue(1)}}}
	return []writeOp{
		{"WriteProperty", func(ctx context.Context, c *Client, tg Target) error {
			return c.WriteProperty(ctx, tg, contractObject, contractProperty, bacnet.RealValue(1), nil)
		}},
		{"WritePriority", func(ctx context.Context, c *Client, tg Target) error {
			return c.WritePriority(ctx, tg, contractObject, 8, bacnet.RealValue(1))
		}},
		{"RelinquishPriority", func(ctx context.Context, c *Client, tg Target) error {
			return c.RelinquishPriority(ctx, tg, contractObject, 8)
		}},
		{"WritePropertyMultiple", func(ctx context.Context, c *Client, tg Target) error { return c.WritePropertyMultiple(ctx, tg, spec) }},
		{"WritePropertyMultipleBatched", func(ctx context.Context, c *Client, tg Target) error {
			_, err := c.WritePropertyMultipleBatched(ctx, tg, spec, WPMBatchOptions{})
			return err
		}},
		{"AtomicWriteFile", func(ctx context.Context, c *Client, tg Target) error {
			_, err := c.AtomicWriteFile(ctx, tg, service.AtomicWriteFileRequest{File: file, Access: service.FileAccessStream, StartPosition: -1, Data: []byte("x")})
			return err
		}},
		{"WriteFileStream", func(ctx context.Context, c *Client, tg Target) error {
			_, err := c.WriteFileStream(ctx, tg, file, -1, []byte("x"), FileWriteOptions{})
			return err
		}},
		{"AddListElement", func(ctx context.Context, c *Client, tg Target) error { return c.AddListElement(ctx, tg, list) }},
		{"RemoveListElement", func(ctx context.Context, c *Client, tg Target) error { return c.RemoveListElement(ctx, tg, list) }},
		{"CreateObject", func(ctx context.Context, c *Client, tg Target) error {
			ty := bacnet.ObjectTypeAnalogValue
			_, err := c.CreateObject(ctx, tg, service.CreateObjectRequest{ObjectType: &ty})
			return err
		}},
		{"DeleteObject", func(ctx context.Context, c *Client, tg Target) error {
			return c.DeleteObject(ctx, tg, service.DeleteObjectRequest{Object: contractObject})
		}},
		{"AcknowledgeAlarm", func(ctx context.Context, c *Client, tg Target) error {
			return c.AcknowledgeAlarm(ctx, tg, service.AcknowledgeAlarmRequest{ProcessIdentifier: 1, EventObject: contractObject,
				TimeStamp:            service.TimeStamp{Choice: service.TimeStampSequence, Sequence: 1},
				AcknowledgmentSource: bacnet.CharacterString{Value: "x"},
				TimeOfAcknowledgment: service.TimeStamp{Choice: service.TimeStampSequence, Sequence: 2}})
		}},
		{"SubscribeCOV", func(ctx context.Context, c *Client, tg Target) error {
			_, err := c.SubscribeCOV(ctx, tg, contractObject, COVOptions{})
			return err
		}},
		{"SubscribeCOVProperty", func(ctx context.Context, c *Client, tg Target) error {
			_, err := c.SubscribeCOVProperty(ctx, tg, contractObject, contractProperty, COVOptions{}, nil)
			return err
		}},
		{"SubscribeCOVMultiple", func(ctx context.Context, c *Client, tg Target) error {
			_, err := c.SubscribeCOVMultiple(ctx, tg, []service.COVMultipleSubscription{{Object: contractObject, Properties: []service.COVPropertyReference{{Property: contractProperty}}}}, COVMultipleOptions{})
			return err
		}},
		{"ConfirmedPrivateTransfer", func(ctx context.Context, c *Client, tg Target) error {
			return c.ConfirmedPrivateTransfer(ctx, tg, service.PrivateTransfer{VendorID: 1, ServiceNumber: 1})
		}},
		{"ConfirmedTextMessage", func(ctx context.Context, c *Client, tg Target) error {
			return c.ConfirmedTextMessage(ctx, tg, service.TextMessage{TextMessageSourceDevice: dev, Message: "x"})
		}},
		{"DeviceCommunicationControl", func(ctx context.Context, c *Client, tg Target) error {
			return c.DeviceCommunicationControl(ctx, tg, service.DeviceCommunicationControlRequest{})
		}},
		{"ReinitializeDevice", func(ctx context.Context, c *Client, tg Target) error {
			return c.ReinitializeDevice(ctx, tg, service.ReinitializeDeviceRequest{})
		}},
		{"LifeSafetyOperation", func(ctx context.Context, c *Client, tg Target) error {
			return c.LifeSafetyOperation(ctx, tg, service.LifeSafetyOperationRequest{RequestingSource: "x"})
		}},
		{"VTOpen", func(ctx context.Context, c *Client, tg Target) error {
			_, err := c.VTOpen(ctx, tg, service.VTOpenRequest{})
			return err
		}},
		{"VTClose", func(ctx context.Context, c *Client, tg Target) error {
			return c.VTClose(ctx, tg, service.VTCloseRequest{RemoteVTSessionIdentifiers: []uint8{1}})
		}},
		{"VTData", func(ctx context.Context, c *Client, tg Target) error {
			_, err := c.VTData(ctx, tg, service.VTDataRequest{VTSessionIdentifier: 1, VTNewData: []byte{1}})
			return err
		}},
		{"AuthRequest", func(ctx context.Context, c *Client, tg Target) error {
			return c.AuthRequest(ctx, tg, service.AuthRequest{})
		}},
	}
}

// TestWriteOutcomes: every helper sends its request once, whatever happens.
// Without an answer, after a positive one the client cannot use, and after an
// Abort of any reason, the outcome is unknown; after a refusal it is not, nor when the context ended
// before the call, for which nothing is sent and no invoke ID held back.
func TestWriteOutcomes(t *testing.T) {
	// The helpers that accept both kinds of acknowledgement and do not look
	// into it: there is no answer they cannot use.
	anyACK := map[string]bool{"ConfirmedPrivateTransfer": true, "AuthRequest": true}
	for _, op := range writeOps() {
		t.Run(op.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := bubblePair(t, WithDeviceManagementEnabled(DeviceManagementConfirm))
				sent := 0
				run := func(answer func(r *apdu.ConfirmedRequest) []byte) error {
					t.Helper()
					errCh := make(chan error, 1)
					go func() { errCh <- op.call(context.Background(), env.Client, env.Target) }()
					sent++
					r := lastRequest(t, env, sent)
					if answer != nil {
						injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), answer(r))
					}
					err := <-errCh
					lastRequest(t, env, sent) // not sent again
					return err
				}
				if err := run(nil); !isUnknown(err) || !errors.Is(err, bacnet.ErrTimeout) {
					t.Errorf("no answer: %v", err)
				}
				err := run(func(r *apdu.ConfirmedRequest) []byte {
					return apdu.AppendComplexACK(nil, apdu.ComplexACK{InvokeID: r.InvokeID, ServiceChoice: r.ServiceChoice, Payload: []byte{0xFF}})
				})
				if anyACK[op.name] {
					if err != nil {
						t.Errorf("acknowledged: %v", err)
					}
				} else if !isUnknown(err) {
					t.Errorf("a positive answer that cannot be used: %v", err)
				}
				err = run(func(r *apdu.ConfirmedRequest) []byte {
					return apdu.AppendReject(nil, apdu.RejectPDU{InvokeID: r.InvokeID, Reason: bacnet.RejectReasonUnrecognizedService})
				})
				if _, ok := errors.AsType[*bacnet.RejectError](err); !ok || isUnknown(err) {
					t.Errorf("refused: %v", err)
				}
				for reason := range uint8(12) { // one after the last defined
					for _, server := range []bool{true, false} {
						err = run(func(r *apdu.ConfirmedRequest) []byte {
							return apdu.AppendAbort(nil, apdu.AbortPDU{Server: server, InvokeID: r.InvokeID, Reason: reason})
						})
						if a, ok := errors.AsType[*bacnet.AbortError](err); !ok || a.Reason != reason || !isUnknown(err) {
							t.Errorf("aborted (%s): %v", bacnet.AbortReasonName(reason), err)
						}
					}
				}
				held := len(env.Client.tx.quarantine)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if err := op.call(ctx, env.Client, env.Target); !errors.Is(err, context.Canceled) || isUnknown(err) {
					t.Errorf("context ended before the call: %v", err)
				}
				lastRequest(t, env, sent)
				if n := len(env.Client.tx.quarantine); n > held {
					t.Error("an invoke ID is held back for a request that was not sent")
				}
			})
		})
	}
}

// TestReadAborted: a read changes nothing, so its Abort is a plain error,
// unless the caller of the raw call says that it has a side effect.
func TestReadAborted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := bubblePair(t)
		for i, call := range []func() error{
			func() error {
				_, err := env.Client.ReadProperty(context.Background(), env.Target, contractObject, contractProperty)
				return err
			},
			func() error {
				_, err := env.Client.InvokeConfirmed(context.Background(), env.Target, unregisteredService, nil, ConfirmedInvokeOptions{})
				return err
			},
			func() error {
				_, err := env.Client.InvokeConfirmed(context.Background(), env.Target, unregisteredService, nil, ConfirmedInvokeOptions{SideEffecting: true})
				return err
			},
		} {
			errCh := make(chan error, 1)
			go func() { errCh <- call() }()
			injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendAbort(nil,
				apdu.AbortPDU{Server: true, InvokeID: lastRequest(t, env, i+1).InvokeID, Reason: bacnet.AbortReasonBufferOverflow}))
			err := <-errCh
			if _, ok := errors.AsType[*bacnet.AbortError](err); !ok || isUnknown(err) != (i == 2) {
				t.Errorf("call %d: %v", i, err)
			}
		}
	})
}

// TestBatchUnknown: a batch with an answer that cannot be used, or an Abort,
// is not Failed, which says that it was refused.
func TestBatchUnknown(t *testing.T) {
	for name, answer := range map[string]func(id uint8) []byte{
		"unusable answer": func(id uint8) []byte {
			return apdu.AppendComplexACK(nil, apdu.ComplexACK{InvokeID: id, ServiceChoice: apdu.ServiceWritePropertyMultiple})
		},
		// What BACpypes3 0.2.2 sends after it applied the first of the writes
		// (interop, TestBACpypes3WritePropertyMultipleFirstFailed).
		"abort": func(id uint8) []byte {
			return apdu.AppendAbort(nil, apdu.AbortPDU{Server: true, InvokeID: id, Reason: bacnet.AbortReasonApplicationExceededReplyTime})
		},
	} {
		t.Run(name, func(t *testing.T) { testBatchUnknown(t, answer) })
	}
}

func testBatchUnknown(t *testing.T, answer func(id uint8) []byte) {
	synctest.Test(t, func(t *testing.T) {
		env := bubblePair(t)
		specs := []service.WriteAccessSpecification{{Object: contractObject, Properties: []service.WritePropertyValue{{Property: contractProperty, Value: bacnet.RealValue(1)}}}}
		var res BatchWriteResult
		done := make(chan struct{})
		go func() {
			defer close(done)
			res, _ = env.Client.WritePropertyMultipleBatched(context.Background(), env.Target, specs, WPMBatchOptions{})
		}()
		id := lastRequest(t, env, 1).InvokeID
		injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), answer(id))
		if <-done; res.Batches[0].State != BatchWriteUnknown {
			t.Errorf("state %d, want %d", res.Batches[0].State, BatchWriteUnknown)
		}
	})
}

// TestAppendStopsWithoutAPosition: the ACK of the first chunk repeats the
// start position -1 instead of saying where the chunk went. A second one at
// -1+10 would overwrite the start of the file.
func TestAppendStopsWithoutAPosition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := bubblePair(t)
		file := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 1}
		for i, size := range []int{20, 10} { // two chunks, and one, which is complete
			errCh := make(chan error, 1)
			go func() {
				_, err := env.Client.WriteFileStream(context.Background(), env.Target, file, -1, make([]byte, size), FileWriteOptions{ChunkSize: 10})
				errCh <- err
			}()
			r := lastRequest(t, env, i+1)
			payload, err := service.EncodeAtomicWriteFileACK(service.AtomicWriteFileACK{Access: service.FileAccessStream, StartPosition: -1})
			if err != nil {
				t.Fatal(err)
			}
			injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendComplexACK(nil,
				apdu.ComplexACK{InvokeID: r.InvokeID, ServiceChoice: r.ServiceChoice, Payload: payload}))
			if err := <-errCh; errors.Is(err, bacnet.ErrProtocolViolation) != (size > 10) {
				t.Errorf("%d octets: %v", size, err)
			}
			lastRequest(t, env, i+1) // no second chunk
		}
	})
}

// TestCloseNeverReportsASentWriteAsUnsent closes the client between the
// registration of a transaction and its Send. The large payload widens the
// window: the request is encoded in it.
func TestCloseNeverReportsASentWriteAsUnsent(t *testing.T) {
	plain, unknown, unsent := 0, 0, 0
	const rounds = 4000
	payload := make([]byte, 60000)
	local := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
	peer := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.2:47808"))
	for i := range rounds {
		tr := virtual.New(local, nil, 4)
		c, err := New(WithTransport(AdaptVirtual(tr)))
		if err != nil {
			t.Fatal(err)
		}
		errCh := make(chan error, 1)
		go func() {
			_, err := c.InvokeConfirmed(context.Background(), Target{Endpoint: peer, MaxAPDU: 65000}, apdu.ServiceAtomicWriteFile, payload, ConfirmedInvokeOptions{})
			errCh <- err
		}()
		for c.tx.lookup(0) == nil { // registered
			runtime.Gosched()
		}
		for end := time.Now().Add(time.Duration(i%20) * time.Microsecond); time.Now().Before(end); {
		}
		_ = c.Close()
		err = <-errCh
		switch {
		case len(tr.Outbox()) == 0:
			unsent++
		case isUnknown(err):
			unknown++
		default:
			plain++
		}
	}
	t.Logf("%d rounds: sent and plain ErrClosed %d, sent and unknown %d, not sent %d", rounds, plain, unknown, unsent)
	if plain > 0 {
		t.Error("a write that went out was reported as not sent")
	}
}

func segmentedWrite(env *virtualPair, o bacnet.ObjectIdentifier) error {
	return env.Client.WriteProperty(context.Background(), env.Target, o, contractProperty, bacnet.ApplicationValue{
		Kind: bacnet.ValueCharacterString, Character: bacnet.CharacterString{Value: string(make([]byte, 100))}}, nil)
}

// TestAcknowledgedBeforeTheLastSegment: a SimpleACK after the first of
// several segments is no success.
func TestAcknowledgedBeforeTheLastSegment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := segmentingPair(t)
		errCh := make(chan error, 1)
		go func() { errCh <- segmentedWrite(env, contractObject) }()
		r := lastRequest(t, env, 1)
		injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(),
			apdu.AppendSimpleACK(nil, apdu.SimpleACK{InvokeID: r.InvokeID, ServiceChoice: r.ServiceChoice}))
		err := <-errCh
		if !isUnknown(err) || !errors.Is(err, bacnet.ErrProtocolViolation) {
			t.Errorf("one segment of several sent, got %v", err)
		}
	})
}

// TestSegmentSenderEndsWithItsTransaction: a refusal between segments, with
// a segment timeout longer than the APDU timeout. The sender went on until
// its timeout, hid the refusal and then acted on the invoke ID, which
// another request had by then.
func TestSegmentSenderEndsWithItsTransaction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := segmentingPair(t, WithTransactionOptions(time.Second, 0, 5*time.Second))
		c := env.Client
		first := make(chan error, 1)
		go func() { first <- segmentedWrite(env, contractObject) }()
		id := lastRequest(t, env, 1).InvokeID
		injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendAbort(nil, apdu.AbortPDU{Server: true, InvokeID: id, Reason: 4}))
		time.Sleep(4500 * time.Millisecond) // the quarantine is over
		c.tx.mu.Lock()
		c.tx.nextID = id // 255 other requests later
		c.tx.mu.Unlock()
		second := make(chan error, 1)
		go func() {
			second <- c.WriteProperty(context.Background(), env.Target, contractObject, contractProperty, bacnet.RealValue(1), nil)
		}()
		err1 := <-first
		err2 := <-second
		if a, ok := errors.AsType[*bacnet.AbortError](err1); !ok || !a.Server {
			t.Errorf("the first caller did not get the device's Abort: %v", err1)
		}
		if isUnknown(err1) {
			t.Errorf("the device did not have the whole request: %v", err1)
		}
		if !errors.Is(err2, bacnet.ErrTimeout) {
			t.Errorf("the second request was ended by the first one's sender: %v", err2)
		}
	})
}

// tableClient is a client and its BBMD, and a function that has the BBMD
// answer with a BVLC-Result.
func tableClient(t *testing.T, opts ...Option) (*Client, *virtual.Transport, bip.Endpoint, func(uint16)) {
	local := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.5:47808"))
	bbmd := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
	tr := virtual.New(local, nil, 16)
	c, err := New(append(opts, WithTransport(AdaptVirtual(tr)), WithTransactionOptions(time.Second, 3, 0), WithNetworkManagementEnabled(NetworkManagementConfirm))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, tr, bbmd, func(code uint16) {
		frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionResult, ResultCode: code})
		if err != nil {
			t.Fatal(err)
		}
		tr.Inject(virtual.InboundPacket{Data: frame, ImmediatePeer: bbmd, ReceivedAt: time.Now()})
	}
}

// sentFunctions counts the BVLC messages of function fn the client sent.
func sentFunctions(t *testing.T, tr *virtual.Transport, fn bvlc.Function) (n int) {
	t.Helper()
	for _, pkt := range tr.Outbox() {
		msg, err := bvlc.Parse(pkt.Data, bacnet.DefaultDecodeLimits())
		if err != nil {
			t.Fatal(err)
		}
		if msg.Function == fn {
			n++
		}
	}
	return n
}

// TestTableWritesNeedTheOptIn: without it nothing is sent.
func TestTableWritesNeedTheOptIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := bubblePair(t)
		if err := env.Client.WriteBroadcastDistributionTable(context.Background(), env.Peer, nil); !errors.Is(err, ErrNetworkManagementDisabled) {
			t.Errorf("Write-BDT: %v", err)
		}
		if err := env.Client.DeleteForeignDeviceTableEntry(context.Background(), env.Peer, env.Peer); !errors.Is(err, ErrNetworkManagementDisabled) {
			t.Errorf("Delete-FDT: %v", err)
		}
		if n := len(env.ClientTr.Outbox()); n != 0 {
			t.Errorf("%d datagrams sent", n)
		}
	})
}

// TestSentAndEndedAreOneDecision: an answer that is no reaction to the
// request, such as a late Abort, can end the transaction at any moment around
// Send. Either the request does not go out any more, or the answer knows that
// it did.
func TestSentAndEndedAreOneDecision(t *testing.T) {
	abort := txResult{err: &bacnet.AbortError{Reason: bacnet.AbortReasonOutOfResources}, aborted: true}
	failure := txResult{err: bacnet.ErrProtocolViolation, failed: true}
	for _, tc := range []struct {
		name        string
		res         txResult
		sent, last  bool
		wantUnknown bool
	}{
		{name: "aborted before anything was sent", res: abort},
		{name: "aborted after a segment", res: abort, sent: true},
		{name: "aborted after the last", res: abort, sent: true, last: true, wantUnknown: true},
		{name: "failed before anything was sent", res: failure},
		{name: "failed after a segment", res: failure, sent: true, wantUnknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newVirtualPair(t)
			c := env.Client
			tx := &pendingTx{invokeID: 7, service: apdu.ServiceWriteProperty, result: make(chan txResult, 1), ended: make(chan struct{})}
			c.tx.register(tx)
			if tc.sent && !c.maySend(tx, tc.last) {
				t.Fatal("not sent")
			}
			if !c.finishTx(tx, tc.res, 0) {
				t.Fatal("not ended")
			}
			if c.maySend(tx, true) {
				t.Error("the request goes out after its transaction ended")
			}
			if err := (<-tx.result).err; isUnknown(err) != tc.wantUnknown || !errors.Is(err, tc.res.err) {
				t.Errorf("outcome %v", err)
			}
		})
	}
}

// TestAnswerJudgedBeforeTheRequestGoesOut: a stray answer is read before the
// request goes out and ends the transaction after it. The write that is then
// on its way is not reported as if it had not been sent.
func TestAnswerJudgedBeforeTheRequestGoesOut(t *testing.T) {
	for name, tc := range map[string]struct {
		pdu   apdu.PDU
		cause error
	}{
		"SimpleACK": {apdu.PDU{Type: apdu.TypeSimpleACK, SimpleACK: &apdu.SimpleACK{InvokeID: 7, ServiceChoice: apdu.ServiceWriteProperty}}, bacnet.ErrProtocolViolation},
		"Abort":     {apdu.PDU{Type: apdu.TypeAbort, Abort: &apdu.AbortPDU{InvokeID: 7, Server: true, Reason: bacnet.AbortReasonOther}}, nil},
	} {
		for _, sent := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, sent %t", name, sent), func(t *testing.T) {
				c := newVirtualPair(t).Client
				tx := &pendingTx{invokeID: 7, service: apdu.ServiceWriteProperty, result: make(chan txResult, 1), ended: make(chan struct{})}
				c.tx.register(tx)
				res, ok := c.answerResult(tx, tc.pdu, packetSource{}, apdu.ServiceWriteProperty)
				if !ok {
					t.Fatal("no result")
				}
				if sent && !c.maySend(tx, true) {
					t.Fatal("not sent")
				}
				if !c.finishTx(tx, res, 0) {
					t.Fatal("not ended")
				}
				err := (<-tx.result).err
				if err == nil || isUnknown(err) != sent {
					t.Errorf("outcome %v", err)
				}
				if tc.cause != nil && !errors.Is(err, tc.cause) {
					t.Errorf("cause %v, want %v", err, tc.cause)
				}
			})
		}
	}
}

// TestTableWriteOutcomes: the writes to a BBMD's tables report like the
// confirmed ones.
func TestTableWriteOutcomes(t *testing.T) {
	ops := map[string]func(context.Context, *Client, bip.Endpoint) error{
		"write BDT": func(ctx context.Context, c *Client, bbmd bip.Endpoint) error {
			return c.WriteBroadcastDistributionTable(ctx, bbmd, []bvlc.BDTEntry{{Endpoint: bbmd}})
		},
		"delete FDT entry": func(ctx context.Context, c *Client, bbmd bip.Endpoint) error {
			return c.DeleteForeignDeviceTableEntry(ctx, bbmd, bbmd)
		},
	}
	for name, op := range ops {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, tr, bbmd, result := tableClient(t)
				ended, cancel := context.WithCancel(context.Background())
				cancel()
				if err := op(ended, c, bbmd); !errors.Is(err, context.Canceled) || isUnknown(err) || len(tr.Outbox()) != 0 {
					t.Errorf("context ended before the call: %v, %d sent", err, len(tr.Outbox()))
				}
				if err := op(context.Background(), c, bbmd); !isUnknown(err) || !errors.Is(err, bacnet.ErrTimeout) || len(tr.Outbox()) != 1 {
					t.Errorf("no answer: %v, %d sent", err, len(tr.Outbox()))
				}
				run := func(wait time.Duration, end func()) error {
					errCh := make(chan error, 1)
					go func() { errCh <- op(context.Background(), c, bbmd) }()
					time.Sleep(wait)
					synctest.Wait()
					end()
					return <-errCh
				}
				// A code of no operation is taken for the answer.
				// The late answer to the one before may come for 1 s.
				if err := run(1100*time.Millisecond, func() { result(0x0070) }); isUnknown(err) {
					t.Errorf("refused: %v", err)
				} else if nak, ok := errors.AsType[*BVLCOperationError](err); !ok || nak.Code != 0x0070 {
					t.Errorf("refused: %v", err)
				}
				if err := run(0, func() { result(bvlc.ResultSuccessfulCompletion) }); err != nil {
					t.Errorf("accepted: %v", err)
				}
				if err := run(0, func() { _ = c.Close() }); !isUnknown(err) || !errors.Is(err, bacnet.ErrClosed) {
					t.Errorf("closed while waiting: %v", err)
				}
			})
		})
	}
}

// TestLateTableResultAnswersNothingElse: a BVLC-Result does not say which
// write it accepts, so the next one to that BBMD waits until the Result of
// an unanswered one can no longer come. A read does not wait: its ACK names
// it, and another operation's Result does not end it.
func TestLateTableResultAnswersNothingElse(t *testing.T) {
	for _, code := range []uint16{bvlc.ResultSuccessfulCompletion, bvlc.ResultWriteBroadcastDistributionTableNAK} {
		synctest.Test(t, func(t *testing.T) {
			c, tr, bbmd, result := tableClient(t)
			other := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.2:47808"))
			if err := c.WriteBroadcastDistributionTable(context.Background(), bbmd, []bvlc.BDTEntry{{Endpoint: bbmd}}); !isUnknown(err) {
				t.Fatal(err)
			}
			readErr := make(chan error, 1)
			go func() { _, err := c.ReadBroadcastDistributionTable(context.Background(), bbmd); readErr <- err }()
			synctest.Wait()
			if n := sentFunctions(t, tr, bvlc.FunctionReadBroadcastDistributionTable); n != 1 {
				t.Fatalf("%d reads sent, want 1 at once", n)
			}
			result(code)
			synctest.Wait()
			payload, err := bvlc.EncodeBDTEntries(nil, []bvlc.BDTEntry{{Endpoint: bbmd}})
			if err != nil {
				t.Fatal(err)
			}
			frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionReadBroadcastDistributionTableAck, Payload: payload})
			if err != nil {
				t.Fatal(err)
			}
			tr.Inject(virtual.InboundPacket{Data: frame, ImmediatePeer: bbmd, ReceivedAt: time.Now()})
			if err := <-readErr; err != nil {
				t.Errorf("read ended by the late result %#04x: %v", code, err)
			}

			del := make(chan error, 1)
			go func() { del <- c.DeleteForeignDeviceTableEntry(context.Background(), bbmd, bbmd) }()
			synctest.Wait()
			if n := sentFunctions(t, tr, bvlc.FunctionDeleteForeignDeviceTableEntry); n != 0 {
				t.Fatal("the delete was sent while the result of the write may come")
			}
			result(code)
			time.Sleep(time.Second)
			synctest.Wait()
			if n := sentFunctions(t, tr, bvlc.FunctionDeleteForeignDeviceTableEntry); n != 1 {
				t.Fatalf("%d deletes sent after the wait", n)
			}
			if err := <-del; !isUnknown(err) {
				t.Errorf("a delete nobody answered: %v", err)
			}
			// Another BBMD has nothing to do with it, and the wait ends with
			// the caller's context, with nothing sent.
			go func() { del <- c.DeleteForeignDeviceTableEntry(context.Background(), other, bbmd) }()
			synctest.Wait()
			if n := sentFunctions(t, tr, bvlc.FunctionDeleteForeignDeviceTableEntry); n != 2 {
				t.Errorf("%d deletes sent, want the one to the other BBMD at once", n)
			}
			if err := <-del; !isUnknown(err) {
				t.Errorf("a delete the other BBMD did not answer: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()
			if err := c.DeleteForeignDeviceTableEntry(ctx, other, bbmd); !errors.Is(err, context.DeadlineExceeded) || isUnknown(err) {
				t.Errorf("context ended while waiting: %v", err)
			}
			if err := c.DeleteForeignDeviceTableEntry(context.Background(), bip.Endpoint{}, bbmd); !errors.Is(err, bacnet.ErrMalformed) {
				t.Errorf("no BBMD: %v", err)
			}
		})
	}
}

// TestTableWriteAndRegistrationTakeTurns: with the BBMD the client is
// registered with, a write waits for the registration under way, whose
// Result would be the same, and a renewal waits for the write.
func TestTableWriteAndRegistrationTakeTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bbmd := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
		c, tr, _, result := tableClient(t, WithForeignDevice(ForeignDeviceConfig{BBMD: bbmd, TTL: 10 * time.Second}))
		synctest.Wait()
		sent := func(fn bvlc.Function, want int, when string) {
			t.Helper()
			synctest.Wait()
			if n := sentFunctions(t, tr, fn); n != want {
				t.Fatalf("%s: function %#02x sent %d times, want %d", when, uint8(fn), n, want)
			}
		}
		del := make(chan error, 1)
		remove := func() { del <- c.DeleteForeignDeviceTableEntry(context.Background(), bbmd, bbmd) }
		go remove()
		sent(bvlc.FunctionRegisterForeignDevice, 1, "at the start")
		sent(bvlc.FunctionDeleteForeignDeviceTableEntry, 0, "registration under way")
		result(bvlc.ResultSuccessfulCompletion)
		sent(bvlc.FunctionDeleteForeignDeviceTableEntry, 1, "registered")
		if !c.ForeignDeviceRegistered() {
			t.Fatal("the result of the registration went elsewhere")
		}
		result(bvlc.ResultSuccessfulCompletion)
		if err := <-del; err != nil {
			t.Fatal(err)
		}
		// Sent just before the renewal (after 5 s) and not answered: the
		// renewal goes once no result of the write can come, 1 s after its
		// timeout.
		time.Sleep(4900 * time.Millisecond)
		go remove()
		sent(bvlc.FunctionDeleteForeignDeviceTableEntry, 2, "before the renewal")
		if err := <-del; !isUnknown(err) {
			t.Fatal(err)
		}
		time.Sleep(900 * time.Millisecond)
		sent(bvlc.FunctionRegisterForeignDevice, 1, "result of the write may come")
		time.Sleep(200 * time.Millisecond)
		sent(bvlc.FunctionRegisterForeignDevice, 2, "after that")
		if !c.ForeignDeviceRegistered() {
			t.Error("the registration ended while the renewal waited")
		}
	})
}

// TestRegistrationExpiresWhileTheRenewalWaits: waiting for its turn does not
// keep a registration alive.
func TestRegistrationExpiresWhileTheRenewalWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bbmd := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
		c, _, _, result := tableClient(t, WithForeignDevice(ForeignDeviceConfig{BBMD: bbmd, TTL: 2 * time.Second}))
		synctest.Wait()
		result(bvlc.ResultSuccessfulCompletion)
		time.Sleep(900 * time.Millisecond) // renewal after 1 s
		if err := c.DeleteForeignDeviceTableEntry(context.Background(), bbmd, bbmd); !isUnknown(err) {
			t.Fatal(err)
		}
		if !c.ForeignDeviceRegistered() {
			t.Fatal("not registered 1.9 s after the registration")
		}
		time.Sleep(200 * time.Millisecond) // 2.1 s; the renewal waits until 2.9 s
		if c.ForeignDeviceRegistered() {
			t.Error("registered after its lifetime without a renewal")
		}
	})
}

// TestLateReadRefusalIsNotTheWrites: the NAK of a read that timed out does
// not make the write after it a refused one.
func TestLateReadRefusalIsNotTheWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _, bbmd, result := tableClient(t)
		if _, err := c.ReadBroadcastDistributionTable(context.Background(), bbmd); !errors.Is(err, bacnet.ErrTimeout) {
			t.Fatal(err)
		}
		del := make(chan error, 1)
		go func() { del <- c.DeleteForeignDeviceTableEntry(context.Background(), bbmd, bbmd) }()
		synctest.Wait()
		result(bvlc.ResultReadBroadcastDistributionTableNAK)
		if err := <-del; !isUnknown(err) {
			t.Errorf("a delete the BBMD did not answer: %v", err)
		}
	})
}

// TestRepeatedWritesDoNotStarveTheRegistration: a caller repeats a delete
// that the BBMD ignores. The renewal that waits goes before the next one.
func TestRepeatedWritesDoNotStarveTheRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bbmd := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
		c, tr, _, result := tableClient(t, WithForeignDevice(ForeignDeviceConfig{BBMD: bbmd, TTL: 10 * time.Second}))
		synctest.Wait()
		result(bvlc.ResultSuccessfulCompletion)
		synctest.Wait()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			for ctx.Err() == nil {
				if err := c.DeleteForeignDeviceTableEntry(ctx, bbmd, bbmd); err == nil {
					t.Error("a delete the BBMD did not answer succeeded")
				}
			}
		}()
		for seen, end := 1, time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if n := sentFunctions(t, tr, bvlc.FunctionRegisterForeignDevice); n > seen {
				seen = n
				result(bvlc.ResultSuccessfulCompletion)
				synctest.Wait()
			}
			if !c.ForeignDeviceRegistered() {
				t.Errorf("not registered with %v to go, after %d registrations", time.Until(end), seen)
				break
			}
		}
		cancel()
		<-done
		if n := sentFunctions(t, tr, bvlc.FunctionDeleteForeignDeviceTableEntry); n < 20 {
			t.Errorf("%d deletes sent in a minute: the registration keeps them waiting", n)
		}
	})
}

// TestSecondResultOfARegistration: a BBMD answers each registration after
// 1.5 s, with an APDU timeout of 1 s. The Result of the first one is taken
// for that of the second, whose own Result must not accept a delete.
func TestSecondResultOfARegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bbmd := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
		c, tr, _, result := tableClient(t, withFDJitter(func(time.Duration) time.Duration { return 400 * time.Millisecond }),
			WithForeignDevice(ForeignDeviceConfig{BBMD: bbmd, TTL: 60 * time.Second}))
		time.Sleep(1450 * time.Millisecond) // sent at 0 and 1.4 s
		synctest.Wait()
		if n := sentFunctions(t, tr, bvlc.FunctionRegisterForeignDevice); n != 2 {
			t.Fatalf("%d registrations sent, want 2", n)
		}
		time.Sleep(50 * time.Millisecond)
		result(bvlc.ResultSuccessfulCompletion) // of the first
		synctest.Wait()
		if !c.ForeignDeviceRegistered() {
			t.Fatal("not registered")
		}
		del := make(chan error, 1)
		go func() { del <- c.DeleteForeignDeviceTableEntry(context.Background(), bbmd, bbmd) }()
		time.Sleep(1400 * time.Millisecond)
		result(bvlc.ResultSuccessfulCompletion) // of the second
		if err := <-del; !isUnknown(err) {
			t.Errorf("a delete the BBMD did not answer: %v", err)
		}
	})
}

type slowSend struct {
	Transport
	d time.Duration
}

func (s *slowSend) Send(ctx context.Context, p OutboundPacket) error {
	time.Sleep(s.d)
	return s.Transport.Send(ctx, p)
}

// TestSlowSendDoesNotShortenTheWait: Send of the registration takes 1.5 s
// with an APDU timeout of 1 s, and the BBMD answers 1.2 s after it left.
func TestSlowSendDoesNotShortenTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bbmd := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
		slow := &slowSend{d: 1500 * time.Millisecond}
		tr := virtual.New(bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.5:47808")), nil, 16)
		slow.Transport = AdaptVirtual(tr)
		c, err := New(WithTransport(slow), WithTransactionOptions(time.Second, 0, 0), WithNetworkManagementEnabled(NetworkManagementConfirm), WithForeignDevice(ForeignDeviceConfig{BBMD: bbmd, TTL: 60 * time.Second}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		result := func(code uint16) {
			frame, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionResult, ResultCode: code})
			tr.Inject(virtual.InboundPacket{Data: frame, ImmediatePeer: bbmd, ReceivedAt: time.Now()})
		}
		synctest.Wait()
		del := make(chan error, 1)
		go func() { del <- c.DeleteForeignDeviceTableEntry(context.Background(), bbmd, bbmd) }()
		time.Sleep(1600 * time.Millisecond)
		slow.d = 0
		time.Sleep(1100 * time.Millisecond) // 2.7 s: 1.2 s after it left
		synctest.Wait()
		result(0)
		if err := <-del; !isUnknown(err) {
			t.Errorf("a delete nobody answered: %v", err)
		}
	})
}

// TestLateReadRefusalIsNotTheRegistrations: the NAK of a read that timed out
// arrives while a renewal is under way.
func TestLateReadRefusalIsNotTheRegistrations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bbmd := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808"))
		c, tr, _, result := tableClient(t, WithForeignDevice(ForeignDeviceConfig{BBMD: bbmd, TTL: 10 * time.Second}))
		synctest.Wait()
		result(0)
		time.Sleep(3950 * time.Millisecond)
		if _, err := c.ReadBroadcastDistributionTable(context.Background(), bbmd); !errors.Is(err, bacnet.ErrTimeout) {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		if n := sentFunctions(t, tr, bvlc.FunctionRegisterForeignDevice); n != 2 {
			t.Fatalf("%d registrations sent, want 2", n)
		}
		result(bvlc.ResultReadBroadcastDistributionTableNAK)
		synctest.Wait()
		if !c.ForeignDeviceRegistered() {
			t.Error("the read's NAK ended the registration")
		}
	})
}
