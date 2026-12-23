// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/group"
	"github.com/otfabric/go-bacnet/internal/lane"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/npdu"
	"github.com/otfabric/go-bacnet/service"
)

type askLog struct {
	mu    sync.Mutex
	asked []Indication
	facts []Fact
}

func (l *askLog) authorizer(answer func(context.Context, Indication) error) Authorizer {
	return func(ctx context.Context, ind Indication) error {
		l.mu.Lock()
		ind.Payload = append([]byte(nil), ind.Payload...)
		l.asked = append(l.asked, ind)
		l.mu.Unlock()
		return answer(ctx, ind)
	}
}

func (l *askLog) observe(f Fact) {
	l.mu.Lock()
	l.facts = append(l.facts, f)
	l.mu.Unlock()
}

func (l *askLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.asked)
}

func (l *askLog) snapshot() ([]Indication, []Fact) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Indication(nil), l.asked...), append([]Fact(nil), l.facts...)
}

var errNo = errors.New("refused by the test")

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}

// sentAPDUs decodes the APDUs the client sent from index since.
func sentAPDUs(t *testing.T, tr *virtual.Transport, since int) []apdu.PDU {
	t.Helper()
	var out []apdu.PDU
	for _, p := range tr.Outbox()[since:] {
		msg, err := bvlc.Parse(p.Data, bacnet.DefaultDecodeLimits())
		if err != nil {
			t.Fatal(err)
		}
		n, _, err := npdu.Parse(msg.Payload, bacnet.DefaultDecodeLimits())
		if err != nil || n.NetworkMessage {
			continue
		}
		pdu, err := apdu.Parse(n.APDU, bacnet.DefaultDecodeLimits())
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, pdu)
	}
	return out
}

func iAmAPDU(t *testing.T, instance uint32) []byte {
	t.Helper()
	b, err := service.EncodeIAmAPDU(service.IAm{Device: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: instance}, MaxAPDULength: 1476, VendorID: 1})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func eventNotification(t *testing.T) []byte {
	t.Helper()
	b, err := service.EncodeEventNotification(service.EventNotification{ProcessIdentifier: 1,
		InitiatingDevice: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 7},
		EventObject:      bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAuthorizerRefusesEveryIndication sends every unconfirmed and
// confirmed service choice to a client whose Authorizer refuses all: each
// one the client acts on is asked once, a refused confirmed request is
// answered with Error services/service-request-denied, and nothing reaches
// the registry or a handler.
func TestAuthorizerRefusesEveryIndication(t *testing.T) {
	var log askLog
	var handled atomic.Int64
	env := newVirtualPair(t, WithAuthorizer(log.authorizer(func(context.Context, Indication) error { return errNo })), WithObserver(log.observe),
		WithEventNotificationHandler(func(EventNotificationDelivery) { handled.Add(1) }))
	env.Client.SetWhoAmIHandler(func(WhoAmIDelivery) { handled.Add(1) })
	ih, err := service.EncodeIHaveAPDU(service.IHave{Device: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 7}, Object: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 1}, Name: bacnet.CharacterString{Value: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	payloads := map[uint8][]byte{
		apdu.ServiceUnconfirmedEventNotification: eventNotification(t),
		apdu.ServiceWhoAmI:                       whoAmIRequest(t)[2:],
	}
	served := 0
	for choice := 0; choice < 256; choice++ {
		svc := uint8(choice)
		var a []byte
		switch svc {
		case apdu.ServiceIAm:
			a = iAmAPDU(t, 7)
		case apdu.ServiceIHave:
			a = ih
		default:
			p, ok := payloads[svc]
			if !ok {
				p = []byte{0x09, 0x01}
			}
			a = apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: svc, Payload: p})
		}
		if servedUnconfirmed(svc) {
			served++
		}
		injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), a)
		if choice%16 == 15 {
			// The receive loop takes datagrams in order: once it answered
			// this request it has taken the ones before it.
			n := len(env.ClientTr.Outbox())
			injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{MaxAPDU: 5, InvokeID: 255, ServiceChoice: 200}))
			waitUntil(t, func() bool { return len(env.ClientTr.Outbox()) > n })
		}
	}
	waitUntil(t, func() bool { return log.count() >= served })
	since := len(env.ClientTr.Outbox())
	confirmed := 0
	for choice := 0; choice < 256; choice++ {
		svc := uint8(choice)
		p := []byte{0x09, 0x01}
		if svc == apdu.ServiceConfirmedEventNotification {
			p = eventNotification(t)
		}
		n := len(env.ClientTr.Outbox())
		injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{MaxAPDU: 5, InvokeID: svc, ServiceChoice: svc, Payload: p}))
		waitUntil(t, func() bool { return len(env.ClientTr.Outbox()) > n })
		if servedConfirmed(svc) {
			confirmed++
		}
	}
	waitUntil(t, func() bool { return len(env.ClientTr.Outbox())-since >= 256 })
	for _, pdu := range sentAPDUs(t, env.ClientTr, since) {
		switch pdu.Type {
		case apdu.TypeError:
			svc := pdu.Error.ServiceChoice
			c, k, err := apdu.DecodeErrorClassCode(pdu.Error.Payload, bacnet.DefaultDecodeLimits())
			if !servedConfirmed(svc) || err != nil || c != bacnet.ErrorClassServices || k != bacnet.ErrorCodeServiceRequestDenied {
				t.Fatalf("Error %+v", pdu.Error)
			}
		case apdu.TypeReject:
			if servedConfirmed(pdu.Reject.InvokeID) || pdu.Reject.Reason != bacnet.RejectReasonUnrecognizedService {
				t.Fatalf("Reject %+v", pdu.Reject)
			}
		default:
			t.Fatalf("sent %+v", pdu)
		}
	}
	asked, facts := log.snapshot()
	if len(asked) != served+confirmed || len(facts) != len(asked) {
		t.Fatalf("asked %d, facts %d, want %d", len(asked), len(facts), served+confirmed)
	}
	for i, ind := range asked {
		if ind.ID == 0 || ind.Immediate != env.Peer || ind.Origin != env.Peer || facts[i].Indication.ID != ind.ID || !errors.Is(facts[i].Err, errNo) || facts[i].Indication.Payload != nil {
			t.Fatalf("indication %+v, fact %+v", ind, facts[i])
		}
		if (ind.Kind == IndicationUnconfirmed && !servedUnconfirmed(ind.Service)) || (ind.Kind == IndicationConfirmed && !servedConfirmed(ind.Service)) {
			t.Fatalf("asked about %+v", ind)
		}
	}
	if len(env.Client.Devices()) != 0 || len(env.Client.Objects()) != 0 || handled.Load() != 0 {
		t.Fatal("a refused indication reached the registry or a handler")
	}
}

// TestAuthorizerSelectsTheRefusal: the error type selects Reject, Abort or
// the Error's class and code; an allowed indication is acted on.
func TestAuthorizerSelectsTheRefusal(t *testing.T) {
	type box struct{ err error }
	var answer atomic.Pointer[box]
	answer.Store(&box{})
	env := newVirtualPair(t, WithAuthorizer(func(context.Context, Indication) error { return answer.Load().err }))
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), iAmAPDU(t, 7))
	waitUntil(t, func() bool { return len(env.Client.Devices()) == 1 })
	for i, tc := range []struct {
		err  error
		want apdu.PDUType
	}{
		{&bacnet.RejectError{Reason: bacnet.RejectReasonOther}, apdu.TypeReject},
		{&bacnet.AbortError{Reason: bacnet.AbortReasonSecurityError}, apdu.TypeAbort},
		{&bacnet.ErrorResponse{Class: bacnet.ErrorClassSecurity, Code: bacnet.ErrorCodeAccessDenied}, apdu.TypeError},
	} {
		answer.Store(&box{tc.err})
		since := len(env.ClientTr.Outbox())
		injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{MaxAPDU: 5, InvokeID: uint8(i), ServiceChoice: apdu.ServiceConfirmedEventNotification, Payload: eventNotification(t)}))
		waitUntil(t, func() bool { return len(env.ClientTr.Outbox()) > since })
		got := sentAPDUs(t, env.ClientTr, since)
		if len(got) != 1 || got[0].Type != tc.want {
			t.Fatalf("%v: sent %+v", tc.err, got)
		}
		if tc.want == apdu.TypeError {
			if c, k, _ := apdu.DecodeErrorClassCode(got[0].Error.Payload, bacnet.DefaultDecodeLimits()); c != bacnet.ErrorClassSecurity || k != bacnet.ErrorCodeAccessDenied {
				t.Fatalf("error %d/%d", c, k)
			}
		}
	}
}

// TestAuthorizerRefusesRouterMessages: a refused network layer message
// leaves the router table as it was.
func TestAuthorizerRefusesRouterMessages(t *testing.T) {
	for _, allow := range []bool{false, true} {
		var log askLog
		env := newVirtualPair(t, WithAuthorizer(log.authorizer(func(context.Context, Indication) error {
			if allow {
				return nil
			}
			return errNo
		})))
		injectUnicastNPDUWithSource(t, env.ClientTr, env.Peer, time.Now(), npdu.NPDU{Version: npdu.Version1, NetworkMessage: true, NetMsgType: npdu.NetMsgIAmRouterToNetwork, NetMsgData: []byte{0, 5}})
		waitUntil(t, func() bool { return log.count() == 1 })
		asked, _ := log.snapshot()
		if asked[0].Kind != IndicationNetwork || asked[0].Message != npdu.NetMsgIAmRouterToNetwork || string(asked[0].Payload) != "\x00\x05" {
			t.Fatalf("asked %+v", asked[0])
		}
		if allow {
			waitUntil(t, func() bool { return len(env.Client.Routes(5)) == 1 })
			continue
		}
		time.Sleep(20 * time.Millisecond)
		if len(env.Client.Routes(5)) != 0 {
			t.Fatal("refused route learnt")
		}
	}
}

// TestAuthorizerFailuresRefuse: a decision that panics, calls
// runtime.Goexit or allows after its deadline refuses, and the decisions
// go on.
func TestAuthorizerFailuresRefuse(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
		fail func(ctx context.Context, env *virtualPair)
	}{
		{"panic", ErrDecisionFailed, func(context.Context, *virtualPair) { panic("decision panics") }},
		{"Goexit", ErrDecisionFailed, func(context.Context, *virtualPair) { runtime.Goexit() }},
		{"late", ErrLateDecision, func(ctx context.Context, env *virtualPair) {
			env.Clk.Advance(2 * time.Second)
			<-ctx.Done()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log askLog
			var env *virtualPair
			ready := make(chan struct{})
			env = newVirtualPair(t, WithObserver(log.observe), WithAuthorizer(func(ctx context.Context, ind Indication) error {
				<-ready
				if ind.Service == apdu.ServiceIAm && ind.Payload[4] == 7 {
					tc.fail(ctx, env)
				}
				return nil
			}))
			close(ready)
			injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), iAmAPDU(t, 7))
			waitUntil(t, func() bool { _, facts := log.snapshot(); return len(facts) == 1 })
			injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), iAmAPDU(t, 8))
			waitUntil(t, func() bool { return len(env.Client.Devices()) == 1 })
			if d := env.Client.Devices(); d[0].Instance != 8 {
				t.Fatalf("devices %+v", d)
			}
			// The fact of the second decision follows the device's entry.
			waitUntil(t, func() bool { _, facts := log.snapshot(); return len(facts) >= 2 })
			_, facts := log.snapshot()
			if len(facts) != 2 || !errors.Is(facts[0].Err, tc.want) || facts[1].Err != nil {
				t.Fatalf("facts %+v", facts)
			}
		})
	}
}

// TestApplicationCallbacksCannotStopTheClient: a diagnostic function, an
// event handler, a Who-Am-I handler, an event dispatcher handler or an
// observer that panics or calls runtime.Goexit ends neither the receive
// loop nor the process (before, a panicking diagnostic function ended the
// process and a Goexit the receive loop).
func TestApplicationCallbacksCannotStopTheClient(t *testing.T) {
	for _, fail := range []func(){func() { panic("callback panics") }, runtime.Goexit} {
		var diags atomic.Int64
		env := newVirtualPair(t,
			WithDiagnosticFunc(func(Diagnostic) { diags.Add(1); fail() }),
			WithEventNotificationHandler(func(EventNotificationDelivery) { fail() }),
			WithObserver(func(Fact) { fail() }),
			WithAuthorizer(func(context.Context, Indication) error { return nil }))
		env.Client.SetWhoAmIHandler(func(WhoAmIDelivery) { fail() })
		env.ClientTr.Inject(virtual.InboundPacket{Data: []byte{0x81, 0x0A, 0x00, 0x09}, ImmediatePeer: env.Peer, ReceivedAt: time.Now()})
		injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceUnconfirmedEventNotification, Payload: eventNotification(t)}))
		injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), whoAmIRequest(t))
		injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), iAmAPDU(t, 9))
		waitUntil(t, func() bool { return len(env.Client.Devices()) == 1 })
		waitUntil(t, func() bool { return diags.Load() > 0 })

		var handled atomic.Int64
		d := newVirtualPair(t, WithEventDispatcher(EventDispatcherConfig{Workers: 1, BufferSize: 4, Handler: func(EventNotificationDelivery) {
			if handled.Add(1) == 1 {
				fail()
			}
		}}))
		for i := 0; i < 2; i++ {
			injectBroadcastNPDU(t, d.ClientTr, d.Peer, time.Now(), apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceUnconfirmedEventNotification, Payload: eventNotification(t)}))
		}
		waitUntil(t, func() bool { return handled.Load() == 2 })
	}
}

// TestNilClientDecisionPoints: a nil Authorizer or observer is invalid.
func TestNilClientDecisionPoints(t *testing.T) {
	for _, o := range []Option{WithAuthorizer(nil), WithObserver(nil)} {
		if _, err := New(o); !errors.Is(err, bacnet.ErrInvalidConfig) {
			t.Fatalf("New: %v", err)
		}
	}
	names := map[string]bool{}
	for _, k := range []IndicationKind{IndicationConfirmed, IndicationUnconfirmed, IndicationNetwork, 0} {
		names[k.String()] = true
	}
	names[FactDecided.String()+"!"] = true
	names[FactKind(0).String()+"!"] = true
	if len(names) != 6 {
		t.Fatalf("names %v", names)
	}
}

// TestDiagnosticFunctionFailureIsLogged: a diagnostic function that panics
// or calls runtime.Goexit is reported to the logger as a callback at Error
// level, and the diagnostic itself is still logged.
func TestDiagnosticFunctionFailureIsLogged(t *testing.T) {
	for _, fail := range []func(){func() { panic("diagnostic function panics") }, runtime.Goexit} {
		var buf bytes.Buffer
		obs := lane.New(0, nil)
		sink := newDiagSink(slog.New(slog.NewTextHandler(&buf, nil)), func(Diagnostic) { fail() }, new(group.Group).Call, obs)
		sink.Report(diag.Event{Kind: diag.KindTransport, Message: "the diagnostic"})
		obs.Close()
		obs.Run()
		out := buf.String()
		if !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "callback=\"diagnostic function\"") || !strings.Contains(out, "the diagnostic") {
			t.Fatalf("log %q", out)
		}
	}
}
