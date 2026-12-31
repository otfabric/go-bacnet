// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"errors"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/service"
)

// Authorizer is the application's decision point for what the server
// carries out (WithAuthorizer). It returns nil to allow the request and an
// error to refuse it. It is supplemental: the server asks it after the
// checks the standard and its own configuration make (the service is
// served, DeviceCommunicationControl lets the request through, the limits
// admit it) and before any effect, and it can only refuse what they allow.
// The password of DeviceCommunicationControl and ReinitializeDevice is
// checked after the decision, by the handler.
//
// A decision grants one request: one confirmed or unconfirmed service, one
// BVLC function, one network layer message. Nothing is remembered between
// two. What a request starts that lasts (a COV subscription, a
// foreign-device registration, a DeviceCommunicationControl period, a
// route) is decided once, when it is asked for or renewed, and ends as the
// standard says (its lifetime, a cancellation, a
// Delete-Foreign-Device-Table-Entry, Close); a COV notification the
// subscription causes is not asked again. The application ends such a
// grant itself with Server.CancelSubscriptions, Server.EnableCommunication
// and bbmd.BBMD.DeleteForeignDevice.
//
// The context carries the deadline the server gives the decision (the APDU
// timeout of WithTransactionOptions, and no later than the request's own
// deadline) and ends at Close. A decision that returns nil after its
// context ended or after Close refuses (ErrLateDecision). One that panics
// or calls runtime.Goexit refuses (ErrDecisionFailed); it runs on a
// goroutine of its own, so the server's goroutine goes on. While it has
// not returned nothing is carried out.
//
// The server waits for a decision until that deadline, and 100 ms for it
// to return once its context ended, not longer, whether or not the
// decision watches its context. One that has not returned by
// then refuses (an error that matches ErrLateDecision), is counted in
// Server.Abandoned until it returns and is reported as a callback
// diagnostic. Until it returns, the server asks the Authorizer nothing
// about the requests of the same source (the datagram sender's IPv4
// address, or its IPv6 /64) and calls none of the Hooks for them: they are
// refused the same way, counted, and reported once a second as one
// callback diagnostic. The server leaves at most 64 such calls (decisions
// and hooks) running at a time; past that it makes none until one
// returns.
//
// The goroutine that waits for it: a request worker for a confirmed or
// unconfirmed request, so a slow decision holds that worker up to its
// deadline. The workers take the requests of the source with the fewest
// running first, the sources in turn, and once half of the queue is taken
// one source holds at most an eighth of it (WithWorkers), so that a source whose decisions are
// slow delays another source's requests by no more than the work already
// running. With every worker held and the queue full, or the source's
// share of it taken, requests get Abort out-of-resources. The link
// goroutine for a BVLC function or a network layer message, so a slow
// decision there holds the link-layer work behind it (BBMD functions,
// network layer messages, route decisions) and not the receive loop. The
// link goroutine takes the work of the sources in turn, one datagram each,
// and of an I-Am-Router-To-Network one network that needs a decision, so
// that a source whose decisions are slow delays another source's by about
// one turn: the Authorizer's decision about the datagram, where it asks
// one, and one route decision. With the link goroutine held and its queue
// full (64 datagrams), the next such work is refused at once: a BVLC
// function that has a NAK is answered with it, a broadcast, a network layer
// message or a route is dropped, each reported as a FactLimit with
// ErrLinkBusy and a queue_drop diagnostic. One source holds at most 8 of
// those places, queued or running: the datagrams of one IPv4 address,
// whatever their port (an IPv4 address mapped into IPv6 counts as the IPv4
// address), so that it takes 8 sources to fill the queue. A source's next
// such work is refused the same way while the work of other sources is
// still queued; that refusal is counted rather than reported on the receive
// loop, and the server's expiry goroutine reports the count once a second
// as one queue_drop diagnostic, not as a FactLimit. A source address can be
// forged over UDP: the share binds the senders that do not forge it, and
// the queue's bound caps the others.
//
// The Request is the Authorizer's: its Payload is a copy made for the
// call, so nothing the Authorizer does to it, then or later, changes what
// the server decodes or answers.
type Authorizer func(ctx context.Context, r Request) error

// WithAuthorizer installs the application's decision point (see
// Authorizer). Without it the server carries out every request the
// standard and its configuration admit. A nil Authorizer is invalid.
func WithAuthorizer(a Authorizer) Option {
	return func(c *config) {
		if a == nil {
			c.invalid("nil Authorizer")
		}
		c.authorizer = a
	}
}

// RequestKind is the class of a Request.
type RequestKind uint8

const (
	// RequestConfirmed is a confirmed service request (Service and
	// InvokeID), asked once it is complete (after the reassembly of a
	// segmented one) and before it is decoded. A refusal is answered as
	// the error Authorizer returns selects (ERRORS.md, "Server
	// refusals").
	RequestConfirmed RequestKind = iota + 1
	// RequestUnconfirmed is an unconfirmed service request (Service),
	// I-Am, Who-Is and Who-Has included. A refusal is silence: the
	// request is dropped.
	RequestUnconfirmed
	// RequestBVLC is a BVLC function that a BBMD acts on (Function), asked
	// only when the server has one (WithBBMD), before it is handed to the
	// BBMD: Register-Foreign-Device, Delete-Foreign-Device-Table-Entry,
	// Read- and Write-Broadcast-Distribution-Table, Read-Foreign-Device-
	// Table, Distribute-Broadcast-To-Network, and the Original-Broadcast-
	// NPDU and Forwarded-NPDU that it distributes. A refused function
	// that has a NAK (Annex J.2.1) is answered with its BVLC-Result NAK;
	// a refused broadcast is neither distributed nor delivered.
	RequestBVLC
	// RequestNetwork is a network layer message the server acts on
	// (Message): I-Am-Router-To-Network, which fills the router table. A
	// refusal drops it; the other network layer messages are dropped
	// whoever sends them.
	RequestNetwork
	// RequestRoute is a route the router table would record (Network),
	// asked only of the decision of WithRouteDecision, never of the
	// Authorizer. Requester.Endpoint is the router the route would go
	// through, Requester.Via the datagram's source. Requester.Source is
	// the SNET/SADR of the NPDU the route was learnt from (clause 6.2.2),
	// claimed by the router or by whoever sent the datagram; it is the zero
	// Address for a network an I-Am-Router-To-Network announced, which the
	// Authorizer decided before as a RequestNetwork when there is one. A
	// refusal leaves the table as it was; the NPDU is processed as
	// without the route.
	RequestRoute
)

// String returns the kind's name.
func (k RequestKind) String() string {
	switch k {
	case RequestConfirmed:
		return "confirmed"
	case RequestUnconfirmed:
		return "unconfirmed"
	case RequestBVLC:
		return "bvlc"
	case RequestNetwork:
		return "network"
	case RequestRoute:
		return "route"
	default:
		return "unknown"
	}
}

// Request is one operation a peer asks the server to carry out.
type Request struct {
	// ID is the server's number for the request, given when it is asked
	// for and never given twice while the server runs; the key of Fact
	// and of RequestIDOf. Zero in a Fact about input that is not yet a
	// request (FactMalformed, and FactLimit before execution).
	ID uint64
	// Kind says which of the fields below are set.
	Kind RequestKind
	// Service is the service choice (apdu.Service…) of a confirmed or
	// unconfirmed request.
	Service uint8
	// InvokeID is the invoke ID of a confirmed request. The requester
	// chooses it and reuses it; it is not a key.
	InvokeID uint8
	// Function is the BVLC function of a RequestBVLC.
	Function bvlc.Function
	// Message is the network layer message type (npdu.NetMsg…) of a
	// RequestNetwork.
	Message uint8
	// Network is the network number of a RequestRoute.
	Network uint16
	// Requester is where the request came from. Each field says how it
	// was established (Requester); none is authenticated.
	Requester Requester
	// Broadcast is true for a request that arrived in a BVLC function that
	// carries a broadcast (Original-Broadcast-NPDU, Forwarded-NPDU,
	// Distribute-Broadcast-To-Network) or, for a request read from an NPDU,
	// with the global broadcast as its DNET. For a RequestBVLC it follows
	// from the function alone. It does not say that the datagram was sent to
	// a broadcast address: the transport does not report that.
	Broadcast bool
	// Payload is the service request (confirmed, unconfirmed), the BVLC
	// payload (the NPDU of a broadcast, the BDT entries of a
	// Write-Broadcast-Distribution-Table, the address of a
	// Delete-Foreign-Device-Table-Entry; empty for the others) or the
	// network layer message's data, undecoded: package service decodes a
	// service request. An Authorizer receives a copy of its own.
	Payload []byte
}

// Errors of a decision that did not return an answer the server can use.
var (
	// ErrDecisionFailed is the refusal of a decision that panicked or
	// called runtime.Goexit.
	ErrDecisionFailed = errors.New("server: the decision did not return")
	// ErrLateDecision is the refusal of a decision that allowed after its
	// context ended or after Close.
	ErrLateDecision = errors.New("server: the decision allowed too late")
)

// authorize asks the Authorizer, when there is one, and reports the
// decision. ctx bounds the decision with the APDU timeout.
func (s *Server) authorize(ctx context.Context, r Request) error {
	return s.decide(ctx, "Authorizer", s.cfg.authorizer, r)
}

// decide asks the decision point a (named name in a diagnostic) about r
// and reports the decision as a FactDecided. ctx bounds the decision with
// the APDU timeout.
func (s *Server) decide(ctx context.Context, name string, a Authorizer, r Request) error {
	ctx, cancel := clock.ContextWithTimeout(ctx, s.clock, s.cfg.apduTimeout)
	defer cancel()
	// The server waits for the decision until its deadline at most, not
	// until Close: Close abandons it itself.
	bound, release := s.callBound(ctx)
	defer release()
	r.Payload = bytes.Clone(r.Payload) // the decision point's own copy
	// decision is read only once a returned: one that returns later writes
	// it while the refusal is under way.
	var decision, err error
	fields := map[string]any{"kind": r.Kind.String(), "service": r.Service, "function": int(r.Function), "network": r.Network, "request_id": r.ID}
	switch s.callBounded(&s.overrun, bound.Done(), sourceOf(r.Requester.Via.Addr), name, fields, func() { decision = a(ctx, r) }) {
	case callReturned:
		err = decision
		if err == nil && (ctx.Err() != nil || s.closed.Load()) {
			err = ErrLateDecision
		}
	case callOverrun:
		err = errDecisionOverrun
	case callSkipped:
		err = errDecisionSkipped
	default:
		err = ErrDecisionFailed
	}
	s.observe(Fact{Kind: FactDecided, Request: r, Err: err})
	return err
}

// confirmedRequest is the Request of a confirmed service.
func confirmedRequest(id uint64, req *apdu.ConfirmedRequest, p peer) Request {
	return Request{ID: id, Kind: RequestConfirmed, Service: req.ServiceChoice, InvokeID: req.InvokeID, Requester: p.requester(), Broadcast: p.broadcast, Payload: req.Payload}
}

// refusal is the answer to a confirmed request the Authorizer refused. A
// *bacnet.RejectError selects a Reject, a *bacnet.AbortError an Abort and
// a *bacnet.ErrorResponse (object.Err) the Error's class and code; any
// other error is answered with services/service-request-denied. A service
// whose Error carries more than class and code (clause 21) gets its own
// form, which names the first element of the request where it has to.
func (s *Server) refusal(req *apdu.ConfirmedRequest, err error) result {
	var rj *bacnet.RejectError
	var ab *bacnet.AbortError
	switch {
	case errors.As(err, &rj):
		return fail(&rejectError{rj.Reason})
	case errors.As(err, &ab):
		return fail(&abortError{ab.Reason})
	}
	e := &bacnet.ErrorResponse{Class: bacnet.ErrorClassServices, Code: bacnet.ErrorCodeServiceRequestDenied}
	var er *bacnet.ErrorResponse
	if errors.As(err, &er) {
		e = &bacnet.ErrorResponse{Class: er.Class, Code: er.Code}
	}
	switch req.ServiceChoice {
	case apdu.ServiceWritePropertyMultiple:
		specs, derr := service.DecodeWritePropertyMultiple(req.Payload, s.limits)
		if derr != nil {
			return rejectFor(derr)
		}
		f := &service.WritePropertyMultipleError{Class: e.Class, Code: e.Code}
		if len(specs) > 0 {
			f.FirstFailed = specs[0].Object
			if len(specs[0].Properties) > 0 {
				f.FirstProperty = specs[0].Properties[0].Property
			}
		}
		return fail(f)
	case apdu.ServiceCreateObject, apdu.ServiceAddListElement, apdu.ServiceRemoveListElement:
		// firstFailedElementNumber 0: the failure is not in an element
		// of the request (clause 15.3.1.3.2, 15.1.1.3.2, 15.2.1.3.2).
		return fail(&createObjectError{class: e.Class, code: e.Code})
	case apdu.ServiceSubscribeCOVPropertyMultiple:
		r, derr := service.DecodeSubscribeCOVPropertyMultiple(req.Payload, s.limits)
		if derr != nil {
			return rejectFor(derr)
		}
		f := &covMultipleError{err: e}
		if len(r.Subscriptions) > 0 {
			f.obj, f.prop = r.Subscriptions[0].Object, firstProp(r.Subscriptions[0])
		}
		return fail(f)
	case apdu.ServiceConfirmedPrivateTransfer:
		p, derr := service.DecodePrivateTransfer(req.Payload, s.limits)
		if derr != nil {
			return rejectFor(derr)
		}
		return fail(&privateTransferError{err: e, vendor: p.VendorID, number: p.ServiceNumber})
	default:
		return fail(e)
	}
}

// privateTransferError is a ConfirmedPrivateTransfer-Error: errorType
// [0], vendorID [1], serviceNumber [2] (clause 21).
type privateTransferError struct {
	err    *bacnet.ErrorResponse
	vendor uint16
	number uint32
}

func (e *privateTransferError) Error() string { return "confirmed private transfer failed" }

func (e *privateTransferError) encode() ([]byte, error) {
	body, err := bacnet.EncodeBACnetError([]byte{0x0E}, e.err.Class, e.err.Code)
	body = append(body, 0x0F)
	if err == nil {
		body, err = bacnet.AppendContextUnsigned(body, 1, uint64(e.vendor))
	}
	if err == nil {
		body, err = bacnet.AppendContextUnsigned(body, 2, uint64(e.number))
	}
	return body, err
}

// errLateHook is the refusal of a write, delete or other change whose hook
// allowed it after the request's deadline or after Close: the change is not
// applied. It matches ErrLateDecision and is answered with
// services/service-request-denied.
var errLateHook error = lateHookError{}

type lateHookError struct{}

func (lateHookError) Error() string { return ErrLateDecision.Error() }

func (lateHookError) Is(target error) bool { return target == ErrLateDecision }

func (lateHookError) As(target any) bool {
	if e, ok := target.(**bacnet.ErrorResponse); ok {
		*e = &bacnet.ErrorResponse{Class: bacnet.ErrorClassServices, Code: bacnet.ErrorCodeServiceRequestDenied}
		return true
	}
	return false
}

// late reports whether the hook named name, which has just returned for the
// request whose context ctx is, returned after that request's deadline or
// after Close. Its result is then discarded: what it allowed is not
// applied, and what it did is not acknowledged. A diagnostic of kind
// "transaction" says so; uncertain is true for a hook whose own action
// (a reinitialization, a text message, a private transfer) may have
// happened.
func (s *Server) late(ctx context.Context, name string, uncertain bool) bool {
	if ctx.Err() == nil && !s.closed.Load() {
		return false
	}
	fields := map[string]any{"callback": name, "uncertain": uncertain}
	if id, ok := RequestIDOf(ctx); ok {
		fields["request_id"] = id
	}
	if s.closed.Load() {
		fields["reason"] = "closed"
	} else {
		fields["reason"] = ctx.Err().Error()
	}
	s.report(diag.KindTransaction, "late result of a hook discarded", fields)
	return true
}
