// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/group"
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
// It runs on a goroutine of its own, never on the receive loop: the
// client queues each indication its checks admit and asks the Authorizer
// about them one at a time, in the order they arrived, and acts on each it
// allows once it returns. The receive loop goes on meanwhile, so a blocking
// decision delays only the indications queued behind it, never the answers
// the client waits for. At most 64 indications wait for a decision; one
// that does not fit is refused without asking (ErrDecisionQueueFull): a
// confirmed request is answered with an Abort out-of-resources, any other
// indication is dropped, and the refusal is reported as a FactDecided and
// a queue-drop diagnostic. Close discards the indications still waiting
// (Abandonment.Discarded).
//
// The context carries as its deadline the APDU timeout
// (WithTransactionOptions) from the indication's arrival. An indication
// whose time ran out while it waited, or that is reached after Close, is
// refused without asking (ErrLateDecision); so is a decision that returns
// nil after its deadline or after Close. One that panics or calls
// runtime.Goexit refuses (ErrDecisionFailed), and the decisions go on.
// The Indication's Payload is a copy the Authorizer may keep or change.
//
// The deadline also bounds the client's wait: a decision that has not
// returned 100 ms after it refuses its indication (ErrDecisionTimeout), whatever
// the Authorizer does with its context. The client stops waiting for it,
// counts it (Client.DecisionsOverrun, Abandoned) and reports a callback
// diagnostic; its answer changes nothing. Until it returns, the client asks
// the Authorizer nothing more and refuses each indication it reaches
// (ErrDecisionBusy, Client.DecisionsSkipped), so that one decision that
// does not return holds no more than one goroutine and leaves no
// indication waiting past its deadline. A refusal for either is answered
// as one for a full queue: an Abort out-of-resources for a confirmed
// request.
type Authorizer func(ctx context.Context, ind Indication) error

// maxPendingDecisions is the number of indications that wait for the
// Authorizer.
const maxPendingDecisions = 64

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
	// undecoded: package service decodes a service request. The Authorizer
	// is given a copy of its own.
	Payload []byte
}

// Errors of a decision that did not return an answer the client can use.
var (
	// ErrDecisionFailed is the refusal of a decision that panicked or
	// called runtime.Goexit.
	ErrDecisionFailed = errors.New("client: the decision did not return")
	// ErrLateDecision is the refusal of a decision that allowed after its
	// context ended or after Close, and of an indication whose time ran
	// out while it waited for the Authorizer, or that it reached after
	// Close.
	ErrLateDecision = errors.New("client: the decision allowed too late")
	// ErrDecisionQueueFull is the refusal of an indication that arrived
	// while the most indications the client holds were waiting for the
	// Authorizer; the Authorizer was not asked.
	ErrDecisionQueueFull = errors.New("client: too many indications waiting for a decision")
	// ErrDecisionTimeout is the refusal of a decision that had not
	// returned by its context's deadline; the client stopped waiting for
	// it (Authorizer).
	// It wraps ErrLateDecision.
	ErrDecisionTimeout = fmt.Errorf("%w: it did not return by its deadline", ErrLateDecision)
	// ErrDecisionBusy is the refusal of an indication that reached the
	// Authorizer while a decision that did not return in time still ran;
	// the Authorizer was not asked.
	ErrDecisionBusy = errors.New("client: a decision that did not return in time still runs")
)

// FactKind is the class of a Fact.
type FactKind uint8

const (
	// FactDecided is a decision of the Authorizer: Err is nil when it
	// allowed, else the refusal. It is queued for the observer before the
	// client acts on the indication or answers it.
	FactDecided FactKind = iota + 1
	// FactSendRefused is a request of the application that the allow-list
	// refused (WithAllowedConfirmedServices,
	// WithAllowedUnconfirmedServices): Outbound says which, Err is the
	// error the call returns (ErrServiceNotAllowed). It is reported before
	// the call returns; nothing was sent.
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
	// LostBefore is the number of facts the client dropped, because their
	// queue was full or the client was closed, just before this
	// FactDecided (see Client.FactsDropped).
	LostBefore uint64
}

// WithObserver receives the client's security-relevant facts (Fact). A
// FactDecided is queued, without waiting, in a queue of 256 that holds
// facts only, and delivered on a goroutine of its own in the order the
// decisions were made; one that does not fit is dropped and counted
// (Client.FactsDropped, Fact.LostBefore). Diagnostics and log entries
// (WithDiagnosticFunc) neither delay a fact nor take its place. A
// FactSendRefused is delivered on a goroutine of its own while the
// application's call that was refused waits; one of a call refused once
// Close has begun is dropped and counted (Client.FactsDropped). Its return, a panic or
// runtime.Goexit in it (reported as a callback diagnostic) and a change to
// its argument change nothing the client does; Close may be called from
// it. A nil function is invalid.
func WithObserver(fn func(Fact)) Option {
	return func(c *config) {
		if fn == nil {
			c.invalid("nil observer")
		}
		c.observer = fn
	}
}

// decide asks the Authorizer about ind, off the receive loop, and then
// calls act when it allowed, else refuse (when not nil) with the refusal;
// the caller checks that there is an Authorizer. act and refuse run on the
// goroutine that decides, after the decision was queued for the observer,
// or, for an indication that does not fit the queue, refuse runs at once
// with ErrDecisionQueueFull. ind.Payload and whatever act uses must not be
// borrowed from the caller.
func (c *Client) decide(ind Indication, act func(), refuse func(error)) {
	ind.ID = c.indications.Add(1)
	arrival := c.clock.Now()
	queued := c.decisions.Submit(func(uint64) {
		err := c.authorize(ind, arrival)
		c.observeDecision(ind, err)
		if err == nil {
			act()
		} else if refuse != nil {
			refuse(err)
		}
	})
	if queued {
		return
	}
	c.diag.Report(diag.Event{
		Kind:    diag.KindQueueDrop,
		Message: "indication refused: too many waiting for a decision",
		Fields:  map[string]any{"id": ind.ID, "kind": ind.Kind.String(), "service": ind.Service, "message": ind.Message},
	})
	c.observeDecision(ind, ErrDecisionQueueFull)
	if refuse != nil {
		refuse(ErrDecisionQueueFull)
	}
}

// decisionGrace is how long past the deadline of its context the client
// waits for a decision (Authorizer): one that watches its context returns
// within it, and its late answer is refused as such (ErrLateDecision).
const decisionGrace = 100 * time.Millisecond

// authorize asks the Authorizer about ind, which arrived at arrival, and
// returns its decision: nil lets the client act on ind. It waits for the
// decision until ind's deadline at most (Authorizer).
func (c *Client) authorize(ind Indication, arrival time.Time) error {
	left := arrival.Add(c.cfg.apduTimeout).Sub(c.clock.Now())
	if left <= 0 || c.isClosed() {
		return ErrLateDecision
	}
	if c.overrun.Load() {
		c.decisionsSkipped.Add(1)
		return ErrDecisionBusy
	}
	ctx, cancel := clock.ContextWithTimeout(context.Background(), c.clock, left)
	defer cancel()
	// The wait ends decisionGrace after the deadline: a decision that
	// watches its context returns within it.
	bound, boundCancel := clock.ContextWithTimeout(context.Background(), c.clock, left+decisionGrace)
	defer boundCancel()
	a := c.cfg.authorizer
	// A decision whose wait ended before it started is not asked
	// (group.Pending). aerr is read only once it returned.
	var call group.Pending
	var aerr error
	r := c.gr.CallWithin(bound.Done(), func() { call.Run(func() { aerr = a(ctx, ind) }) })
	switch {
	case r.Abandoned && c.gr.Abandoning():
		// Close stopped waiting: counted as abandoned.
		return ErrLateDecision
	case r.Abandoned:
		// One that still runs holds the client's decisions until it
		// returns (ErrDecisionBusy).
		call.End(func() { c.overrun.Store(true) }, func() { c.overrun.Store(false) })
		c.decisionsOverrun.Add(1)
		c.diag.Report(diag.Event{
			Kind:    diag.KindCallback,
			Message: "Authorizer did not return within its deadline: the client asks it nothing more until it does",
			Fields:  map[string]any{"callback": "Authorizer", "id": ind.ID, "kind": ind.Kind.String()},
		})
		return ErrDecisionTimeout
	case !r.Returned:
		c.callbackFailed("Authorizer", r)
		return ErrDecisionFailed
	case aerr == nil && (ctx.Err() != nil || c.isClosed()):
		return ErrLateDecision
	}
	return aerr
}

// DecisionsOverrun returns how many decisions of the Authorizer did not
// return by their deadline: the client refused their indications
// (ErrDecisionTimeout) without waiting for them.
func (c *Client) DecisionsOverrun() uint64 { return c.decisionsOverrun.Load() }

// DecisionsSkipped returns how many indications the client refused
// without asking the Authorizer, because a decision that did not return
// by its deadline still ran (ErrDecisionBusy).
func (c *Client) DecisionsSkipped() uint64 { return c.decisionsSkipped.Load() }

// observeDecision queues the FactDecided of ind for the observer.
func (c *Client) observeDecision(ind Indication, err error) {
	fn := c.cfg.observer
	if fn == nil {
		return
	}
	ind.Payload = nil
	c.facts.Submit(func(lostBefore uint64) {
		c.callObserver(Fact{Kind: FactDecided, Indication: ind, Err: err, LostBefore: lostBefore})
	})
}

// observeRefusal hands a FactSendRefused to the observer and waits for it.
// The call was made by the application, on a goroutine Close does not wait
// for: the observer is called from one of the client's, so that Close waits
// for it within its bound and then abandons and counts it. Once Close has
// begun it is not called.
func (c *Client) observeRefusal(f Fact) {
	done := make(chan struct{})
	if !c.gr.Go(func() {
		defer close(done)
		c.callObserver(f)
	}) {
		c.refusalsUnobserved.Add(1)
		return
	}
	<-done
}

func (c *Client) callObserver(f Fact) {
	fn := c.cfg.observer
	if r := c.gr.Call(func() { fn(f) }); !r.Returned {
		c.callbackFailed("observer", r)
	}
}

// runHandler runs an application handler on a goroutine of its own
// (group.Group.Call): one that panics or calls runtime.Goexit is reported
// with msg, and the calling goroutine (the handler queue, a dispatcher
// worker) goes on.
func (c *Client) runHandler(msg string, fn func()) { runHandler(c.diag, c.gr, msg, fn) }

func runHandler(sink diag.Sink, gr *group.Group, msg string, fn func()) {
	if r := gr.Call(fn); !r.Returned && !r.Abandoned {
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

// indication is the Indication of a request from src, with a copy of
// payload of its own.
func indication(kind IndicationKind, service, invokeID uint8, payload []byte, src packetSource) Indication {
	return Indication{Kind: kind, Service: service, InvokeID: invokeID, Address: src.bacnetAddress, Origin: src.origin, Immediate: src.immediate, Payload: bytes.Clone(payload)}
}

// refuseIndication answers a confirmed request the Authorizer refused.
func (c *Client) refuseIndication(req *apdu.ConfirmedRequest, err error, src packetSource) {
	var rj *bacnet.RejectError
	var ab *bacnet.AbortError
	switch {
	case errors.Is(err, ErrDecisionQueueFull), errors.Is(err, ErrDecisionTimeout), errors.Is(err, ErrDecisionBusy):
		c.sendIndicationAbort(req.InvokeID, bacnet.AbortReasonOutOfResources, src)
		return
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
