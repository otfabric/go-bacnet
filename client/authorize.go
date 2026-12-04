// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/goid"
	"github.com/otfabric/go-bacnet/internal/guard"
	"github.com/otfabric/go-bacnet/npdu"
)

// Authorizer is the application's decision point for what the client
// acts on without having asked for it (WithAuthorizer): the requests and
// network layer messages its peers send it. It returns nil to allow and
// an error to refuse. It is supplemental: the client asks it after its own
// checks (the service is one it serves, the NPDU is addressed to it, a
// foreign device takes broadcasts from its BBMD only) and before any
// effect: before it answers a confirmed notification, records an I-Am or
// I-Have, hands a notification to a subscription, a handler or a stream,
// or changes its router table. It can only refuse what those checks allow;
// the matching of a COV notification to its subscription still follows.
//
// A decision grants one indication; nothing is remembered between two.
// What the client asked for itself (the answers to its requests,
// SegmentACKs, BVLC-Results of its own foreign-device registration and
// management requests) is not asked: those are matched to the request
// that is waiting for them.
//
// It runs on the receive loop, on a goroutine of its own while the loop
// waits, so a blocking decision holds every datagram, the answers the
// client waits for included. The context carries the APDU timeout
// (WithTransactionOptions) as its deadline. A decision that returns nil
// after its deadline or after Close refuses (ErrLateDecision); one that
// panics or calls runtime.Goexit refuses (ErrDecisionFailed) and the
// receive loop goes on. The Indication's Payload is borrowed for the call.
type Authorizer func(ctx context.Context, ind Indication) error

// WithAuthorizer installs the application's decision point (Authorizer).
// Without it the client acts on every indication its checks admit. A nil
// Authorizer is invalid.
func WithAuthorizer(a Authorizer) Option {
	return func(c *config) {
		if a == nil {
			c.invalid("nil Authorizer")
		}
		c.authorizer = a
	}
}

// IndicationKind is the class of an Indication.
type IndicationKind uint8

const (
	// IndicationConfirmed is a confirmed request the client serves:
	// ConfirmedCOVNotification, ConfirmedCOVNotificationMultiple,
	// ConfirmedEventNotification, ConfirmedAuditNotification. A refusal is
	// answered as the error selects: a *bacnet.RejectError with a Reject,
	// a *bacnet.AbortError with an Abort, a *bacnet.ErrorResponse with an
	// Error of its class and code, any other error with Error
	// services/service-request-denied.
	IndicationConfirmed IndicationKind = iota + 1
	// IndicationUnconfirmed is an unconfirmed request the client acts on:
	// I-Am, I-Have, UnconfirmedCOVNotification(-Multiple),
	// UnconfirmedEventNotification, UnconfirmedAuditNotification,
	// Who-Am-I. A refusal drops it.
	IndicationUnconfirmed
	// IndicationNetwork is a network layer message that changes the router
	// table: I-Am-Router-To-Network, Router-Busy-To-Network,
	// Router-Available-To-Network, Reject-Message-To-Network. A refusal
	// drops it.
	IndicationNetwork
)

// String returns the kind's name.
func (k IndicationKind) String() string {
	switch k {
	case IndicationConfirmed:
		return "confirmed"
	case IndicationUnconfirmed:
		return "unconfirmed"
	case IndicationNetwork:
		return "network"
	default:
		return "unknown"
	}
}

// Indication is one request or message a peer sent the client unasked.
type Indication struct {
	// ID is the client's number for the indication, never given twice
	// while the client runs; the key of Fact.
	ID uint64
	// Kind says which of the fields below are set.
	Kind IndicationKind
	// Service is the service choice (apdu.Service…) of a request.
	Service uint8
	// InvokeID is the invoke ID of a confirmed request; the sender chooses
	// and reuses it.
	InvokeID uint8
	// Message is the network layer message type (npdu.NetMsg…).
	Message uint8
	// Address is the BACnet address of the sender: the NPDU source
	// (SNET/SADR), claimed by the router or the sender, or the B/IP
	// address of the datagram's origin.
	Address bacnet.Address
	// Origin is the B/IP node the NPDU came from: the originating address
	// a BBMD claims for a Forwarded-NPDU, else Immediate.
	Origin bip.Endpoint
	// Immediate is the source of the UDP datagram, a network address the
	// sender can forge.
	Immediate bip.Endpoint
	// Payload is the service request or the network layer message's data,
	// undecoded and borrowed for the call: package service decodes a
	// service request.
	Payload []byte
}

// Errors of a decision that did not return an answer the client can use.
var (
	// ErrDecisionFailed is the refusal of a decision that panicked or
	// called runtime.Goexit.
	ErrDecisionFailed = errors.New("client: the decision did not return")
	// ErrLateDecision is the refusal of a decision that allowed after its
	// context ended or after Close.
	ErrLateDecision = errors.New("client: the decision allowed too late")
)

// FactKind is the class of a Fact.
type FactKind uint8

const (
	// FactDecided is a decision of the Authorizer: Err is nil when it
	// allowed, else the refusal. It is reported before the client acts on
	// the indication or answers it.
	FactDecided FactKind = iota + 1
	// FactSendRefused is a request of the application that the allow-list
	// refused (WithAllowedConfirmedServices,
	// WithAllowedUnconfirmedServices): Outbound says which, Err is the
	// error the call returns (ErrServiceNotAllowed). It is reported on the
	// goroutine of the call, before the call returns; nothing was sent.
	FactSendRefused
)

// String returns the kind's name.
func (k FactKind) String() string {
	switch k {
	case FactDecided:
		return "decided"
	case FactSendRefused:
		return "send refused"
	default:
		return "unknown"
	}
}

// Fact is a security-relevant fact the client detected (WithObserver).
// What it drops for malformed input, wrong sources and full queues is a
// Diagnostic (OBSERVABILITY.md).
type Fact struct {
	Kind FactKind
	// Indication is what a FactDecided is about; its Payload is nil.
	Indication Indication
	// Outbound is the request of a FactSendRefused.
	Outbound OutboundRequest
	// Err is the fact's outcome (see the kinds).
	Err error
}

// WithObserver receives the client's security-relevant facts (Fact),
// synchronously on a goroutine of its own while the one that detected the
// fact waits: the receive loop for a FactDecided, so it must return at
// once, and the application's own call for a FactSendRefused. Its return, a panic or
// runtime.Goexit in it (reported as a callback diagnostic) and a change to
// its argument change nothing the client does. Facts are not queued. A nil
// function is invalid.
func WithObserver(fn func(Fact)) Option {
	return func(c *config) {
		if fn == nil {
			c.invalid("nil observer")
		}
		c.observer = fn
	}
}

// authorize asks the Authorizer about ind and reports the decision; the
// caller checks that there is one. A nil error lets the client act on ind.
func (c *Client) authorize(ind Indication) error {
	a := c.cfg.authorizer
	ind.ID = c.indications.Add(1)
	ctx, cancel := clock.ContextWithTimeout(context.Background(), c.clock, c.cfg.apduTimeout)
	defer cancel()
	var err error
	r := c.gr.CallLive(func() { err = a(ctx, ind) })
	switch {
	case !r.Returned:
		c.callbackFailed("Authorizer", r)
		err = ErrDecisionFailed
	case err == nil && (ctx.Err() != nil || c.isClosed()):
		err = ErrLateDecision
	}
	if fn := c.cfg.observer; fn != nil {
		ind.Payload = nil
		f := Fact{Kind: FactDecided, Indication: ind, Err: err}
		if r := c.gr.CallLive(func() { fn(f) }); !r.Returned {
			c.callbackFailed("observer", r)
		}
	}
	return err
}

// runHandler runs an application handler on a goroutine of its own
// (goid.Group.CallLive): one that panics or calls runtime.Goexit is reported
// with msg, and the calling goroutine (the receive loop, a dispatcher
// worker) goes on.
func (c *Client) runHandler(msg string, fn func()) { runHandler(c.diag, c.gr, msg, fn) }

func runHandler(sink diag.Sink, gr *goid.Group, msg string, fn func()) {
	if r := gr.CallLive(fn); !r.Returned && !r.Abandoned {
		sink.Report(diag.Event{Kind: diag.KindUnexpectedAPDU, Message: msg, Fields: map[string]any{"panic": r.String()}})
	}
}

// callbackFailed reports application code that did not return normally.
// One that Close abandoned, or did not start, is counted (Abandoned), not
// reported.
func (c *Client) callbackFailed(name string, r guard.Result) {
	if r.Abandoned {
		return
	}
	c.diag.Report(diag.Event{
		Kind:    diag.KindCallback,
		Message: "application code did not return normally",
		Fields:  map[string]any{"callback": name, "value": r.String(), "stack": string(r.Stack)},
	})
}

// indication is the Indication of a request from src.
func indication(kind IndicationKind, service, invokeID uint8, payload []byte, src packetSource) Indication {
	return Indication{Kind: kind, Service: service, InvokeID: invokeID, Address: src.bacnetAddress, Origin: src.origin, Immediate: src.immediate, Payload: payload}
}

// refuseIndication answers a confirmed request the Authorizer refused.
func (c *Client) refuseIndication(req *apdu.ConfirmedRequest, err error, src packetSource) {
	var rj *bacnet.RejectError
	var ab *bacnet.AbortError
	switch {
	case errors.As(err, &rj):
		c.sendReject(req.InvokeID, rj.Reason, src)
		return
	case errors.As(err, &ab):
		c.sendIndicationAbort(req.InvokeID, ab.Reason, src)
		return
	}
	class, code := bacnet.ErrorClassServices, bacnet.ErrorCodeServiceRequestDenied
	var er *bacnet.ErrorResponse
	if errors.As(err, &er) {
		class, code = er.Class, er.Code
	}
	// Two enumerations of 16 bits, which always encode.
	body, _ := bacnet.EncodeBACnetError(nil, class, code)
	c.sendIndicationReply(apdu.AppendError(nil, apdu.ErrorPDU{InvokeID: req.InvokeID, ServiceChoice: req.ServiceChoice, Payload: body}),
		req.InvokeID, src, diag.KindUnexpectedAPDU, "Error send failed")
}

// servedConfirmed reports whether the client serves a confirmed request
// (IndicationConfirmed); handleConfirmedIndication rejects the others.
func servedConfirmed(choice uint8) bool {
	switch choice {
	case apdu.ServiceConfirmedCOVNotification, apdu.ServiceConfirmedCOVNotificationMultiple,
		apdu.ServiceConfirmedEventNotification, apdu.ServiceConfirmedAuditNotification:
		return true
	default:
		return false
	}
}

// servedUnconfirmed reports whether the client acts on an unconfirmed
// request (IndicationUnconfirmed); handleUnconfirmed drops the others.
func servedUnconfirmed(choice uint8) bool {
	switch choice {
	case apdu.ServiceIAm, apdu.ServiceIHave, apdu.ServiceUnconfirmedCOV,
		apdu.ServiceUnconfirmedCOVNotificationMultiple, apdu.ServiceUnconfirmedEventNotification,
		apdu.ServiceWhoAmI, apdu.ServiceUnconfirmedAuditNotification:
		return true
	default:
		return false
	}
}

// routerMessage reports whether a network layer message changes the router
// table (IndicationNetwork).
func routerMessage(t uint8) bool {
	switch t {
	case npdu.NetMsgIAmRouterToNetwork, npdu.NetMsgRouterBusyToNetwork,
		npdu.NetMsgRouterAvailableToNetwork, npdu.NetMsgRejectMessageToNetwork:
		return true
	default:
		return false
	}
}
