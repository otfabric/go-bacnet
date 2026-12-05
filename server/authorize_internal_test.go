// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bbmd"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// decisions records what an Authorizer was asked and the facts the server
// reported.
type decisions struct {
	mu    sync.Mutex
	asked []Request
	facts []Fact
}

func (d *decisions) authorizer(answer func(context.Context, Request) error) Authorizer {
	return func(ctx context.Context, r Request) error {
		d.mu.Lock()
		r.Payload = append([]byte(nil), r.Payload...)
		d.asked = append(d.asked, r)
		d.mu.Unlock()
		return answer(ctx, r)
	}
}

func (d *decisions) observe(f Fact) {
	d.mu.Lock()
	d.facts = append(d.facts, f)
	d.mu.Unlock()
}

func (d *decisions) requests() []Request {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Request(nil), d.asked...)
}

func (d *decisions) factsOf(kind FactKind) []Fact {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []Fact
	for _, f := range d.facts {
		if f.Kind == kind {
			out = append(out, f)
		}
	}
	return out
}

// effects counts the calls of every hook.
type effects struct{ n atomic.Int64 }

func (e *effects) hooks() Hooks {
	return Hooks{
		BeforeWrite:  func(context.Context, bacnet.ObjectIdentifier, object.Write) error { e.n.Add(1); return nil },
		BeforeDelete: func(context.Context, bacnet.ObjectIdentifier) error { e.n.Add(1); return nil },
		Reinitialize: func(context.Context, service.ReinitializedStateOfDevice) error { e.n.Add(1); return nil },
		TimeSync:     func(service.TimeSynchronization, bool) { e.n.Add(1) },
		PrivateTransfer: func(context.Context, service.PrivateTransfer, bool) ([]bacnet.Element, error) {
			e.n.Add(1)
			return nil, nil
		},
		TextMessage: func(context.Context, service.TextMessage, bool) error { e.n.Add(1); return nil },
		WriteGroup:  func(context.Context, service.WriteGroup) { e.n.Add(1) },
	}
}

var errRefused = errors.New("refused by the test")

func refuseAll(context.Context, Request) error { return errRefused }

// confirmedPayloads are well-formed requests for the services whose effect
// would be visible, so that a request that passed the decision would act.
func confirmedPayloads(t *testing.T) map[uint8][]byte {
	enc := mustEncode(t)
	prio := uint8(8)
	return map[uint8][]byte{
		apdu.ServiceReadProperty:  readPV(t),
		apdu.ServiceWriteProperty: enc(service.EncodeWriteProperty(service.WritePropertyRequest{Object: av1, Property: pvRef, Value: bacnet.RealValue(99), Priority: &prio})),
		apdu.ServiceWritePropertyMultiple: enc(service.EncodeWritePropertyMultiple([]service.WriteAccessSpecification{{
			Object: av1, Properties: []service.WritePropertyValue{{Property: pvRef, Value: bacnet.RealValue(98)}},
		}})),
		apdu.ServiceDeviceCommunicationControl: enc(service.EncodeDeviceCommunicationControl(service.DeviceCommunicationControlRequest{EnableDisable: service.EnableDisableDisableInitiation})),
		apdu.ServiceReinitializeDevice:         enc(service.EncodeReinitializeDevice(service.ReinitializeDeviceRequest{State: service.ReinitializedWarmstart})),
		apdu.ServiceSubscribeCOV:               enc(service.EncodeSubscribeCOV(service.SubscribeCOVRequest{ProcessIdentifier: 1, MonitoredObject: av1, Lifetime: 60})),
		apdu.ServiceSubscribeCOVPropertyMultiple: enc(service.EncodeSubscribeCOVPropertyMultiple(service.SubscribeCOVPropertyMultipleRequest{
			SubscriberProcessIdentifier: 2, Subscriptions: []service.COVMultipleSubscription{{Object: av1, Properties: []service.COVPropertyReference{{Property: pvRef}}}},
		})),
		apdu.ServiceConfirmedPrivateTransfer: enc(service.EncodePrivateTransfer(service.PrivateTransfer{VendorID: 999, ServiceNumber: 7})),
		apdu.ServiceConfirmedTextMessage:     enc(service.EncodeTextMessage(service.TextMessage{TextMessageSourceDevice: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 5}, Message: "hi"})),
	}
}

// wrapped lists the services whose Error carries more than class and code.
var wrapped = map[uint8]bool{
	apdu.ServiceWritePropertyMultiple: true, apdu.ServiceCreateObject: true, apdu.ServiceAddListElement: true,
	apdu.ServiceRemoveListElement: true, apdu.ServiceSubscribeCOVPropertyMultiple: true, apdu.ServiceConfirmedPrivateTransfer: true,
}

// TestAuthorizerRefusesEveryConfirmedService sends every confirmed
// service choice to a server whose Authorizer refuses everything: each
// served one is asked once and answered with the refusal, nothing else is
// asked, and no hook, write, subscription or communication state changed.
func TestAuthorizerRefusesEveryConfirmedService(t *testing.T) {
	var d decisions
	var fx effects
	h := newHarness(t, WithHooks(fx.hooks()), WithAuthorizer(d.authorizer(refuseAll)), WithObserver(d.observe))
	payloads := confirmedPayloads(t)
	before := len(h.dev.ObjectIdentifiers())
	served := 0
	for choice := 0; choice < 256; choice++ {
		svc := uint8(choice)
		payload, ok := payloads[svc]
		if !ok {
			payload = []byte{0x09, 0x01}
		}
		h.confirmed(svc, svc, payload)
		got := h.next()
		if _, ok := confirmedServices[svc]; !ok {
			if got.pdu.Type != apdu.TypeReject || got.pdu.Reject.Reason != bacnet.RejectReasonUnrecognizedService {
				t.Fatalf("service %d: %+v, want Reject unrecognized-service", svc, got.pdu)
			}
			continue
		}
		served++
		if got.pdu.Type != apdu.TypeError || got.pdu.Error.ServiceChoice != svc || got.pdu.Error.InvokeID != svc {
			t.Fatalf("service %d: %+v, want Error", svc, got.pdu)
		}
		e, err := apdu.DecodeError(got.pdu.Error.Payload, bacnet.DefaultDecodeLimits())
		if err != nil || e.Class != bacnet.ErrorClassServices || e.Code != bacnet.ErrorCodeServiceRequestDenied || e.Wrapped != wrapped[svc] {
			t.Fatalf("service %d: error %+v (%v), want services/service-request-denied, wrapped %v", svc, e, err, wrapped[svc])
		}
	}
	asked := d.requests()
	if len(asked) != served {
		t.Fatalf("asked %d times, want once for each of the %d served services", len(asked), served)
	}
	seen := map[uint8]bool{}
	for _, r := range asked {
		if r.Kind != RequestConfirmed || r.InvokeID != r.Service || r.Requester.Via != clientEP || r.Requester.Endpoint != clientEP || r.ID == 0 || seen[r.Service] {
			t.Fatalf("request %+v", r)
		}
		seen[r.Service] = true
	}
	if n := fx.n.Load(); n != 0 {
		t.Fatalf("%d hook calls behind refused requests", n)
	}
	if v, _ := h.av.ReadProperty(context.Background(), pvRef); v.Real != 1 {
		t.Fatalf("present value %v after refused writes", v.Real)
	}
	if len(h.s.cov.activeSubscriptions()) != 0 || !h.s.dcc.mayInitiate(time.Now()) || len(h.dev.ObjectIdentifiers()) != before {
		t.Fatal("a refused request changed the server's state")
	}
	h.flush()
	if f := d.factsOf(FactDecided); len(f) != served || !errors.Is(f[0].Err, errRefused) || f[0].Request.Payload != nil {
		t.Fatalf("%d decided facts, want %d with the refusal and no payload", len(f), served)
	}
}

// TestAuthorizerRefusesEveryUnconfirmedService: each served unconfirmed
// choice is asked once and dropped; Who-Is and Who-Has get no answer and
// no hook runs.
func TestAuthorizerRefusesEveryUnconfirmedService(t *testing.T) {
	var d decisions
	var fx effects
	h := newHarness(t, WithHooks(fx.hooks()), WithAuthorizer(d.authorizer(refuseAll)))
	enc := mustEncode(t)
	payloads := map[uint8][]byte{
		apdu.ServiceWhoIs:  enc(service.EncodeWhoIs(service.WhoIs{})),
		apdu.ServiceWhoHas: enc(service.EncodeWhoHas(service.WhoHas{Object: &av1})),
		apdu.ServiceIAm:    enc(service.EncodeIAm(service.IAm{Device: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 9}, MaxAPDULength: 1476, VendorID: 1})),
	}
	served := 0
	for choice := 0; choice < 256; choice++ {
		svc := uint8(choice)
		payload, ok := payloads[svc]
		if !ok {
			payload = []byte{0x09, 0x01}
		}
		if _, ok := unconfirmedServices[svc]; ok {
			served++
		}
		h.unconfirmed(svc, payload)
	}
	deadline := time.Now().Add(nextTimeout)
	for len(d.requests()) < served && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	h.quiet(100 * time.Millisecond)
	asked := d.requests()
	if len(asked) != served {
		t.Fatalf("asked %d times, want %d", len(asked), served)
	}
	for _, r := range asked {
		if _, ok := unconfirmedServices[r.Service]; !ok || r.Kind != RequestUnconfirmed || r.Requester.Via != clientEP {
			t.Fatalf("request %+v", r)
		}
	}
	if n := fx.n.Load(); n != 0 {
		t.Fatalf("%d hook calls behind refused requests", n)
	}
}

// TestAuthorizerAllowsAndJoins: an allowed request is carried out, and the
// decision, the hook's context and the fact share the request's ID.
func TestAuthorizerAllowsAndJoins(t *testing.T) {
	var d decisions
	var hookID atomic.Uint64
	h := newHarness(t, WithAuthorizer(d.authorizer(func(context.Context, Request) error { return nil })), WithObserver(d.observe),
		WithHooks(Hooks{BeforeWrite: func(ctx context.Context, _ bacnet.ObjectIdentifier, _ object.Write) error {
			id, ok := RequestIDOf(ctx)
			if !ok {
				t.Error("no request ID in the hook's context")
			}
			hookID.Store(id)
			return nil
		}}))
	payload := confirmedPayloads(t)[apdu.ServiceWriteProperty]
	h.confirmed(1, apdu.ServiceWriteProperty, payload)
	h.expectType(apdu.TypeSimpleACK)
	h.flush()
	f := d.factsOf(FactDecided)
	if len(f) != 1 || f[0].Err != nil || f[0].Request.ID != hookID.Load() || f[0].Request.ID == 0 {
		t.Fatalf("facts %+v, hook ID %d", f, hookID.Load())
	}
	if _, ok := RequestIDOf(context.Background()); ok {
		t.Fatal("RequestIDOf on a plain context")
	}
	if v, _ := h.av.ReadProperty(context.Background(), pvRef); v.Real != 99 {
		t.Fatalf("present value %v, want the allowed write", v.Real)
	}
}

// TestAuthorizerRefusalForms: the error a decision returns selects the
// answer, and a service with its own Error form gets it.
func TestAuthorizerRefusalForms(t *testing.T) {
	type box struct{ err error }
	var answer atomic.Pointer[box]
	h := newHarness(t, WithHooks((&effects{}).hooks()), WithAuthorizer(func(context.Context, Request) error { return answer.Load().err }))
	p := confirmedPayloads(t)
	answer.Store(&box{&bacnet.RejectError{Reason: bacnet.RejectReasonOther}})
	h.confirmed(1, apdu.ServiceReadProperty, p[apdu.ServiceReadProperty])
	h.expectReject(bacnet.RejectReasonOther)
	answer.Store(&box{&bacnet.AbortError{Reason: bacnet.AbortReasonSecurityError}})
	h.confirmed(2, apdu.ServiceReadProperty, p[apdu.ServiceReadProperty])
	h.expectAbort(bacnet.AbortReasonSecurityError)
	answer.Store(&box{object.ErrWriteAccessDenied})
	h.confirmed(3, apdu.ServiceWriteProperty, p[apdu.ServiceWriteProperty])
	h.expectError(bacnet.ErrorClassProperty, bacnet.ErrorCodeWriteAccessDenied)

	h.confirmed(4, apdu.ServiceWritePropertyMultiple, p[apdu.ServiceWritePropertyMultiple])
	got := h.expectType(apdu.TypeError)
	wpm, err := service.DecodeWritePropertyMultipleError(got.pdu.Error.Payload, bacnet.DefaultDecodeLimits())
	if err != nil || wpm.Code != bacnet.ErrorCodeWriteAccessDenied || wpm.FirstFailed != av1 || wpm.FirstProperty != pvRef {
		t.Fatalf("WritePropertyMultiple-Error %+v (%v)", wpm, err)
	}
	h.confirmed(5, apdu.ServiceConfirmedPrivateTransfer, p[apdu.ServiceConfirmedPrivateTransfer])
	h.expectPrivateTransferError(bacnet.ErrorClassProperty, bacnet.ErrorCodeWriteAccessDenied, 999, 7)
	h.confirmed(6, apdu.ServiceSubscribeCOVPropertyMultiple, p[apdu.ServiceSubscribeCOVPropertyMultiple])
	got = h.expectType(apdu.TypeError)
	if e, err := apdu.DecodeError(got.pdu.Error.Payload, bacnet.DefaultDecodeLimits()); err != nil || !e.Wrapped || e.Code != bacnet.ErrorCodeWriteAccessDenied {
		t.Fatalf("SubscribeCOVPropertyMultiple-Error %+v (%v)", e, err)
	}
	h.confirmed(7, apdu.ServiceCreateObject, []byte{0x09, 0x01})
	h.expectWrappedError(bacnet.ErrorClassProperty, bacnet.ErrorCodeWriteAccessDenied, 0)

	// The forms that name the request's first element decode it: a
	// malformed one is rejected, as without a decision.
	for i, svc := range []uint8{apdu.ServiceWritePropertyMultiple, apdu.ServiceSubscribeCOVPropertyMultiple, apdu.ServiceConfirmedPrivateTransfer} {
		h.confirmed(uint8(10+i), svc, []byte{0xFF})
		h.expectType(apdu.TypeReject)
	}
}

func (h *harness) expectPrivateTransferError(class, code uint16, vendor uint16, number uint32) {
	h.t.Helper()
	got := h.expectType(apdu.TypeError)
	e, err := apdu.DecodeError(got.pdu.Error.Payload, bacnet.DefaultDecodeLimits())
	if err != nil || !e.Wrapped || e.Class != class || e.Code != code || len(e.Parameters) != 2 {
		h.t.Fatalf("ConfirmedPrivateTransfer-Error %+v (%v)", e, err)
	}
	v, err1 := bacnet.ContextUnsigned32(e.Parameters[0])
	n, err2 := bacnet.ContextUnsigned32(e.Parameters[1])
	if err1 != nil || err2 != nil || e.Parameters[0].TagNumber != 1 || e.Parameters[1].TagNumber != 2 || v != uint32(vendor) || n != number {
		h.t.Fatalf("ConfirmedPrivateTransfer-Error parameters %+v", e.Parameters)
	}
}

// TestPrivateTransferHookError: a refusal of the PrivateTransfer hook is a
// ConfirmedPrivateTransfer-Error, not a bare Error.
func TestPrivateTransferHookError(t *testing.T) {
	h := newHarness(t, WithHooks(Hooks{PrivateTransfer: func(context.Context, service.PrivateTransfer, bool) ([]bacnet.Element, error) {
		return nil, object.Err(bacnet.ErrorClassServices, bacnet.ErrorCodeServiceRequestDenied)
	}}))
	h.confirmed(1, apdu.ServiceConfirmedPrivateTransfer, confirmedPayloads(t)[apdu.ServiceConfirmedPrivateTransfer])
	h.expectPrivateTransferError(bacnet.ErrorClassServices, bacnet.ErrorCodeServiceRequestDenied, 999, 7)
	if msg := (&privateTransferError{}).Error(); msg == "" {
		t.Fatal("privateTransferError has no message")
	}
}

// TestAuthorizerFailures: a decision that panics or calls runtime.Goexit
// refuses, the worker that waited goes on, and the failure is reported.
func TestAuthorizerFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func()
	}{
		{"panic", func() { panic("decision panics") }},
		{"Goexit", runtime.Goexit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d decisions
			var fx effects
			h := newHarness(t, WithWorkers(1, 4), WithHooks(fx.hooks()), WithObserver(d.observe), WithAuthorizer(func(_ context.Context, r Request) error {
				if r.Service == apdu.ServiceWriteProperty {
					tc.fail()
				}
				return nil
			}))
			for i := uint8(0); i < 3; i++ {
				h.confirmed(i, apdu.ServiceWriteProperty, confirmedPayloads(t)[apdu.ServiceWriteProperty])
				h.expectError(bacnet.ErrorClassServices, bacnet.ErrorCodeServiceRequestDenied)
			}
			h.confirmed(9, apdu.ServiceReadProperty, readPV(t))
			h.expectType(apdu.TypeComplexACK)
			if fx.n.Load() != 0 {
				t.Fatal("a failed decision reached the hook")
			}
			h.flush()
			f := d.factsOf(FactDecided)
			if len(f) != 4 || !errors.Is(f[0].Err, ErrDecisionFailed) || f[3].Err != nil {
				t.Fatalf("facts %+v", f)
			}
			if !h.diagnosed("callback") {
				t.Fatal("no callback diagnostic")
			}
		})
	}
}

// TestAuthorizerLateAllow: an allow after the decision's deadline, or one
// given while the server closes, refuses.
func TestAuthorizerLateAllow(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		var d decisions
		var fx effects
		h := newHarness(t, WithHooks(fx.hooks()), WithObserver(d.observe), WithAuthorizer(func(ctx context.Context, _ Request) error {
			<-ctx.Done()
			return nil
		}))
		h.confirmed(1, apdu.ServiceWriteProperty, confirmedPayloads(t)[apdu.ServiceWriteProperty])
		h.expectError(bacnet.ErrorClassServices, bacnet.ErrorCodeServiceRequestDenied)
		h.flush()
		if f := d.factsOf(FactDecided); len(f) != 1 || !errors.Is(f[0].Err, ErrLateDecision) || fx.n.Load() != 0 {
			t.Fatalf("facts %+v, hook calls %d", f, fx.n.Load())
		}
	})
	var d decisions
	var fx effects
	release, asked := make(chan struct{}), make(chan struct{}, 1)
	h := newHarness(t, WithHooks(fx.hooks()), WithObserver(d.observe), WithAuthorizer(func(context.Context, Request) error {
		asked <- struct{}{}
		<-release
		return nil
	}))
	h.confirmed(1, apdu.ServiceWriteProperty, confirmedPayloads(t)[apdu.ServiceWriteProperty])
	<-asked
	closed := make(chan error, 1)
	go func() { closed <- h.s.Close() }()
	for !h.s.closed.Load() {
		time.Sleep(time.Millisecond)
	}
	close(release)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	h.flush()
	if f := d.factsOf(FactDecided); len(f) != 1 || !errors.Is(f[0].Err, ErrLateDecision) || fx.n.Load() != 0 {
		t.Fatalf("facts %+v, hook calls %d", f, fx.n.Load())
	}
}

// TestNilDecisionPoints: a nil Authorizer or observer is a configuration
// error, not a decision point that is silently unused.
func TestNilDecisionPoints(t *testing.T) {
	dev, _ := object.NewDevice(object.DeviceConfig{Instance: 1, Name: "d"})
	tr := virtual.New(serverEP, nil, 4)
	defer func() { _ = tr.Close() }()
	for _, o := range []Option{WithAuthorizer(nil), WithObserver(nil)} {
		if _, err := New(dev, WithTransport(tr), o); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("New: %v, want ErrInvalidConfig", err)
		}
	}
}

// bbmdHarness is a harness with a BBMD whose BDT has one peer.
func bbmdHarness(t *testing.T, opts ...Option) (*harness, *bbmd.BBMD, bip.Endpoint) {
	t.Helper()
	peerBBMD := bip.NewEndpoint(netip.MustParseAddrPort("10.0.1.1:47808"))
	mask := bvlc.IPv4Mask{0xFF, 0xFF, 0xFF, 0xFF}
	b, err := bbmd.New(bbmd.Config{Self: serverEP, BDT: []bvlc.BDTEntry{{Endpoint: serverEP, Mask: mask}, {Endpoint: peerBBMD, Mask: mask}}})
	if err != nil {
		t.Fatal(err)
	}
	return newHarness(t, append([]Option{WithBBMD(b)}, opts...)...), b, peerBBMD
}

func (h *harness) injectBVLC(from bip.Endpoint, msg bvlc.Message) {
	h.t.Helper()
	frame, err := bvlc.Append(nil, msg)
	if err != nil {
		h.t.Fatal(err)
	}
	h.tr.Inject(bip.InboundPacket{Data: frame, ImmediatePeer: from})
}

// TestAuthorizerRefusesEveryBVLCFunction: with a BBMD, each function it
// acts on is asked first; a refused one with a NAK is answered with it,
// a refused broadcast is neither distributed nor delivered, and the tables
// do not change.
func TestAuthorizerRefusesEveryBVLCFunction(t *testing.T) {
	var d decisions
	h, b, peerBBMD := bbmdHarness(t, WithAuthorizer(d.authorizer(refuseAll)), WithObserver(d.observe))
	whoIs := apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceWhoIs})
	raw, err := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, APDU: whoIs})
	if err != nil {
		t.Fatal(err)
	}
	other := bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.9:47808"))
	b.HandleBVLC(context.Background(), bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, other,
		func(context.Context, bip.OutboundPacket) error { return nil })
	del, err := bvlc.EncodeDeleteFDTEntry(nil, other)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		msg  bvlc.Message
		from bip.Endpoint
		nak  uint16 // 0: dropped
	}{
		{bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, clientEP, bvlc.ResultRegisterForeignDeviceNAK},
		{bvlc.Message{Function: bvlc.FunctionDeleteForeignDeviceTableEntry, Payload: del}, clientEP, bvlc.ResultDeleteForeignDeviceTableEntryNAK},
		{bvlc.Message{Function: bvlc.FunctionReadBroadcastDistributionTable}, clientEP, bvlc.ResultReadBroadcastDistributionTableNAK},
		{bvlc.Message{Function: bvlc.FunctionWriteBroadcastDistributionTable}, clientEP, bvlc.ResultWriteBroadcastDistributionTableNAK},
		{bvlc.Message{Function: bvlc.FunctionReadForeignDeviceTable}, clientEP, bvlc.ResultReadForeignDeviceTableNAK},
		{bvlc.Message{Function: bvlc.FunctionDistributeBroadcastToNetwork, Payload: raw}, other, bvlc.ResultDistributeBroadcastToNetworkNAK},
		{bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: raw}, clientEP, 0},
		{bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: [4]byte{10, 0, 2, 2}, OriginPort: 47808, Payload: raw}, peerBBMD, 0},
	}
	for _, tc := range cases {
		h.injectBVLC(tc.from, tc.msg)
		if tc.nak == 0 {
			h.quiet(50 * time.Millisecond)
			continue
		}
		got := h.next()
		if got.bvlc.Function != bvlc.FunctionResult || got.bvlc.ResultCode != tc.nak || got.pkt.Destination != tc.from {
			t.Fatalf("%v: sent %+v, want NAK %#x", tc.msg.Function, got.bvlc, tc.nak)
		}
	}
	asked := d.requests()
	if len(asked) != len(cases) {
		t.Fatalf("asked %d times, want %d", len(asked), len(cases))
	}
	for i, r := range asked {
		if r.Kind != RequestBVLC || r.Function != cases[i].msg.Function || r.Requester.Via != cases[i].from {
			t.Fatalf("request %d %+v", i, r)
		}
	}
	if fw := asked[len(asked)-1]; fw.Requester.Endpoint.String() != "10.0.2.2:47808" || !fw.Broadcast {
		t.Fatalf("Forwarded-NPDU requester %+v", fw.Requester)
	}
	if fdt := b.FDT(); len(fdt) != 1 || fdt[0].Address != other {
		t.Fatalf("FDT %+v after refused requests", fdt)
	}

	// Allowed, the same request reaches the BBMD.
	var allowed decisions
	h, b, _ = bbmdHarness(t, WithAuthorizer(allowed.authorizer(func(context.Context, Request) error { return nil })))
	h.injectBVLC(clientEP, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60})
	if got := h.next(); got.bvlc.Function != bvlc.FunctionResult || got.bvlc.ResultCode != bvlc.ResultSuccessfulCompletion {
		t.Fatalf("allowed registration answered %+v", got.bvlc)
	}
	if fdt := b.FDT(); len(fdt) != 1 || fdt[0].Address != clientEP || len(allowed.requests()) != 1 {
		t.Fatalf("FDT %+v after an allowed registration", fdt)
	}
}

// TestCallOffServerGoroutine: application code called from a goroutine
// the server did not start runs and is guarded the same way.
func TestCallOffServerGoroutine(t *testing.T) {
	h := newHarness(t)
	ran := false
	if !h.s.call("test", nil, func() { ran = true }) || !ran {
		t.Fatal("call did not run fn")
	}
	if h.s.call("test", nil, runtime.Goexit) {
		t.Fatal("a Goexit returned")
	}
}

// TestAuthorizerRefusesRouterAnnouncement: a refused
// I-Am-Router-To-Network leaves the router table as it was.
func TestAuthorizerRefusesRouterAnnouncement(t *testing.T) {
	for _, allow := range []bool{false, true} {
		var d decisions
		h := newHarness(t, WithAuthorizer(d.authorizer(func(context.Context, Request) error {
			if allow {
				return nil
			}
			return errRefused
		})))
		h.injectFrom(clientEP, bvlc.FunctionOriginalUnicastNPDU, npdu.NPDU{Version: npdu.Version1, NetworkMessage: true, NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 5}})
		deadline := time.Now().Add(nextTimeout)
		for len(d.requests()) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		r := d.requests()
		if len(r) != 1 || r[0].Kind != RequestNetwork || r[0].Message != npdu.NetMsgIAmRouterToNetwork || string(r[0].Payload) != "\x00\x05" {
			t.Fatalf("requests %+v", r)
		}
		if _, ok := h.s.routes.lookup(5); ok != allow {
			t.Fatalf("allow %v: route known %v", allow, ok)
		}
	}
}

// TestFactsOfInputAndLimits: malformed input, a full queue, a COV limit
// and the password checks are reported as typed facts.
func TestFactsOfInputAndLimits(t *testing.T) {
	var d decisions
	block, entered := make(chan struct{}), make(chan struct{}, 4)
	h := newHarness(t, WithWorkers(1, 1), WithCOVLimits(1, 0), WithPassword("secret"), WithObserver(d.observe),
		WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
			entered <- struct{}{}
			<-block
			return nil
		}}))
	h.injectRaw([]byte{0x81, 0x0A, 0x00, 0x09})
	h.injectRaw([]byte{0x81, 0x0A, 0x00, 0x05, 0xFF})
	h.inject([]byte{0x00, 0x0F, 0x07, 0x0C})
	h.expectReject(bacnet.RejectReasonInvalidTag)

	// The write holds the one worker; a job of the test's own fills the
	// queue, so the read finds the workers busy.
	h.confirmed(1, apdu.ServiceWriteProperty, confirmedPayloads(t)[apdu.ServiceWriteProperty])
	<-entered
	filled := 0
	for h.s.submit(clientEP, func(context.Context) {}) {
		filled++
	}
	if filled != 1 {
		t.Fatalf("queue took %d jobs, want 1", filled)
	}
	h.confirmed(2, apdu.ServiceReadProperty, readPV(t))
	h.expectAbort(bacnet.AbortReasonOutOfResources)
	close(block)
	h.expectType(apdu.TypeSimpleACK)

	wrong := bacnet.CharacterString{Value: "guess"}
	right := bacnet.CharacterString{Value: "secret"}
	h.confirmed(5, apdu.ServiceReinitializeDevice, mustEncode(t)(service.EncodeReinitializeDevice(service.ReinitializeDeviceRequest{State: service.ReinitializedWarmstart, Password: &wrong})))
	h.expectError(bacnet.ErrorClassSecurity, bacnet.ErrorCodePasswordFailure)
	h.confirmed(6, apdu.ServiceDeviceCommunicationControl, mustEncode(t)(service.EncodeDeviceCommunicationControl(service.DeviceCommunicationControlRequest{EnableDisable: service.EnableDisableEnable, Password: &right})))
	h.expectType(apdu.TypeSimpleACK)
	h.confirmed(7, apdu.ServiceReinitializeDevice, mustEncode(t)(service.EncodeReinitializeDevice(service.ReinitializeDeviceRequest{State: service.ReinitializedWarmstart})))
	h.expectError(bacnet.ErrorClassSecurity, bacnet.ErrorCodePasswordFailure)

	sub := confirmedPayloads(t)[apdu.ServiceSubscribeCOV]
	h.confirmed(3, apdu.ServiceSubscribeCOV, sub)
	h.expectType(apdu.TypeSimpleACK)
	h.confirmed(4, apdu.ServiceSubscribeCOV, mustEncode(t)(service.EncodeSubscribeCOV(service.SubscribeCOVRequest{ProcessIdentifier: 9, MonitoredObject: av1, Lifetime: 60})))
	for {
		if got := h.next(); got.pdu.Type == apdu.TypeError {
			break
		}
	}
	h.flush()
	m := d.factsOf(FactMalformed)
	if len(m) != 3 || m[0].Request.Requester.Via != clientEP || m[1].Request.Requester.Endpoint != clientEP || m[2].Request.Kind != RequestConfirmed || m[2].Request.InvokeID != 0x07 || m[2].Request.Service != 0x0C || m[0].Err == nil {
		t.Fatalf("malformed facts %+v", m)
	}
	h.flush()
	l := d.factsOf(FactLimit)
	if len(l) != 2 || !errors.Is(l[0].Err, ErrWorkersBusy) || l[0].Request.InvokeID != 2 || !errors.Is(l[1].Err, ErrCOVLimit) || l[1].Request.ID == 0 || l[1].Request.InvokeID != 4 {
		t.Fatalf("limit facts %+v", l)
	}
	h.flush()
	p := d.factsOf(FactPassword)
	if len(p) != 3 || !errors.Is(p[0].Err, ErrPasswordFailure) || p[1].Err != nil || !errors.Is(p[2].Err, ErrPasswordFailure) || p[0].Request.ID == 0 || p[0].Request.Service != apdu.ServiceReinitializeDevice || p[0].Request.Requester.Via != clientEP {
		t.Fatalf("password facts %+v", p)
	}
	kinds := map[string]bool{}
	for _, k := range []FactKind{FactDecided, FactPassword, FactMalformed, FactLimit, 0} {
		kinds[k.String()] = true
	}
	for _, k := range []RequestKind{RequestConfirmed, RequestUnconfirmed, RequestBVLC, RequestNetwork, 0} {
		kinds["r:"+k.String()] = true
	}
	if len(kinds) != 10 {
		t.Fatalf("kind names %v", kinds)
	}
}

// TestObserverFailureChangesNothing: an observer that panics or calls
// runtime.Goexit leaves the outcome as it was.
func TestObserverFailureChangesNothing(t *testing.T) {
	for _, fail := range []func(){func() { panic("observer panics") }, runtime.Goexit} {
		h := newHarness(t, WithWorkers(1, 4), WithAuthorizer(func(context.Context, Request) error { return nil }), WithObserver(func(f Fact) {
			f.Request.Requester.Via = bip.Endpoint{}
			fail()
		}))
		for i := uint8(0); i < 3; i++ {
			h.confirmed(i, apdu.ServiceReadProperty, readPV(t))
			h.expectType(apdu.TypeComplexACK)
		}
		if !h.diagnosed("callback") {
			t.Fatal("no callback diagnostic")
		}
	}
}

// TestApplicationGoexitKeepsServer: a hook, an object or the diagnostic
// function that calls runtime.Goexit no longer ends the worker or the
// receive loop: the request is answered with Abort (other) and the server
// goes on (before, each such call ended one goroutine for good).
func TestApplicationGoexitKeepsServer(t *testing.T) {
	h := newHarness(t, WithWorkers(1, 4), WithHooks(Hooks{BeforeWrite: func(context.Context, bacnet.ObjectIdentifier, object.Write) error {
		runtime.Goexit()
		return nil
	}}))
	for i := uint8(0); i < 3; i++ {
		h.confirmed(i, apdu.ServiceWriteProperty, confirmedPayloads(t)[apdu.ServiceWriteProperty])
		h.expectAbort(bacnet.AbortReasonOther)
	}
	h.confirmed(9, apdu.ServiceReadProperty, readPV(t))
	h.expectType(apdu.TypeComplexACK)

	var exits atomic.Int64
	g := newHarness(t, WithDiagnosticFunc(func(d Diagnostic) {
		if d.Kind == "malformed" && exits.Add(1) <= 3 {
			runtime.Goexit()
		}
	}))
	for i := 0; i < 3; i++ {
		g.injectRaw([]byte{0x81, 0x0A, 0x00, 0x05, 0xFF})
	}
	g.confirmed(1, apdu.ServiceReadProperty, readPV(t))
	g.expectType(apdu.TypeComplexACK)

	var polls atomic.Int64
	k := newHarness(t)
	if err := k.dev.Add(&goexitPoller{Point: mustPoint(t, 7), polls: &polls}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(nextTimeout)
	for polls.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if polls.Load() < 3 {
		t.Fatalf("%d polls: housekeeping not replaced", polls.Load())
	}
}

type goexitPoller struct {
	*object.Point
	polls *atomic.Int64
}

func (p *goexitPoller) Poll(context.Context, time.Time, *object.Device) {
	p.polls.Add(1)
	runtime.Goexit()
}

func mustPoint(t *testing.T, inst uint32) *object.Point {
	t.Helper()
	p, err := object.NewAnalogValue(object.PointConfig{Instance: inst, Name: "AV-goexit"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestEndingGrants: the application takes back a COV subscription and a
// DeviceCommunicationControl period it allowed.
func TestEndingGrants(t *testing.T) {
	h := newHarness(t)
	h.confirmed(1, apdu.ServiceSubscribeCOV, confirmedPayloads(t)[apdu.ServiceSubscribeCOV])
	h.expectType(apdu.TypeSimpleACK)
	if n := h.s.CancelSubscriptions(func(r Requester) bool { return r.Via != clientEP }); n != 0 {
		t.Fatalf("cancelled %d of another requester", n)
	}
	if n := h.s.CancelSubscriptions(func(r Requester) bool { return r.Via == clientEP }); n != 1 || len(h.s.cov.activeSubscriptions()) != 0 {
		t.Fatalf("cancelled %d", n)
	}
	h.confirmed(2, apdu.ServiceDeviceCommunicationControl, confirmedPayloads(t)[apdu.ServiceDeviceCommunicationControl])
	for {
		if got := h.next(); got.pdu.Type == apdu.TypeSimpleACK {
			break
		}
	}
	if h.s.dcc.mayInitiate(time.Now()) {
		t.Fatal("initiation still enabled")
	}
	h.s.EnableCommunication()
	if !h.s.dcc.mayInitiate(time.Now()) {
		t.Fatal("EnableCommunication did not end the period")
	}
}

// TestUnsetPathAllocations pins the allocations of the request path with
// no Authorizer and no observer: a request costs what the path of v0.12.0
// costs (the service check, the requester and the APDU deadline in the
// context, the handler), measured in the same build, so instrumentation
// such as -coverpkg moves both alike. At v0.12.0 with go1.27.4
// darwin/arm64 that was 14 allocations for a ReadProperty and 6 for an
// unconfirmed Who-Is; an I-Am-Router-To-Network datagram costs 2 and the
// facts nothing.
func TestUnsetPathAllocations(t *testing.T) {
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 100, Name: "dev", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	av, err := object.NewAnalogValue(object.PointConfig{Instance: 1, Name: "AV-1", Value: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := dev.Add(av); err != nil {
		t.Fatal(err)
	}
	tr := virtual.New(serverEP, nil, 512)
	s, err := New(dev, WithTransport(tr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := peer{immediate: clientEP, origin: clientEP}
	ctx := context.Background()
	req := &apdu.ConfirmedRequest{MaxAPDU: 5, InvokeID: 1, ServiceChoice: apdu.ServiceReadProperty, Payload: readPV(t)}
	lo, hi := uint32(1), uint32(2)
	ureq := &apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceWhoIs, Payload: mustEncode(t)(service.EncodeWhoIs(service.WhoIs{LowLimit: &lo, HighLimit: &hi}))}
	raw, _ := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, NetworkMessage: true, NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 5}})
	frame, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: raw})
	pkt := bip.InboundPacket{Data: frame, ImmediatePeer: clientEP}
	// The path of v0.12.0, without the request ID and the decision.
	readProperty := confirmedServices[apdu.ServiceReadProperty].h
	before := func() {
		if s.serviceEnabled(true, req.ServiceChoice) {
			c, cancel := context.WithTimeout(withRequester(ctx, p, 0), s.cfg.apduTimeout)
			_ = readProperty(s, c, req, p)
			cancel()
		}
	}
	confirmedBudget := testing.AllocsPerRun(200, before)
	unconfirmedBudget := testing.AllocsPerRun(200, func() { (*Server).whoIs(s, withRequester(ctx, p, 0), ureq, p) })
	t.Logf("v0.12.0 path: %v allocations for ReadProperty, %v for Who-Is", confirmedBudget, unconfirmedBudget)
	for _, tc := range []struct {
		name   string
		budget float64
		fn     func()
	}{
		{"confirmed ReadProperty", confirmedBudget, func() { _ = s.handleConfirmed(ctx, req, p, time.Now()) }},
		{"unconfirmed Who-Is", unconfirmedBudget, func() { s.handleUnconfirmed(ctx, (*Server).whoIs, ureq, p) }},
		{"I-Am-Router-To-Network", 2, func() { s.handlePacket(pkt) }},
		{"facts", 0, func() {
			s.observe(Fact{Kind: FactLimit})
			s.malformed(Request{}, errRefused)
			s.limitReached(ctx, Request{}, ErrWorkersBusy)
		}},
	} {
		if n := testing.AllocsPerRun(200, tc.fn); n > tc.budget {
			t.Errorf("%s: %v allocations, budget %v", tc.name, n, tc.budget)
		}
	}
}
