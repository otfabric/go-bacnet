// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"
)

// FactKind is the class of a Fact.
type FactKind uint8

const (
	// FactDecided is a decision of the Authorizer: Err is nil when it
	// allowed the request, else the refusal (ErrDecisionFailed and
	// ErrLateDecision included). It is reported before the request is
	// carried out or answered: it says what was decided, not what was done
	// or sent.
	FactDecided FactKind = iota + 1
	// FactPassword is the check of a DeviceCommunicationControl or
	// ReinitializeDevice password (WithPassword): Err is nil when the
	// password matched, else ErrPasswordFailure. Reported only when a
	// password is configured, before the answer is sent. The password is
	// never in it.
	FactPassword
	// FactMalformed is a datagram whose BVLC, NPDU or APDU header did not
	// decode; it was dropped, or answered with Reject invalid-tag when the
	// header of a confirmed request was readable. Err is the decode
	// error; Request holds the Requester (Endpoint and Via are the
	// sender) and, when they were read, Kind, Service and InvokeID.
	FactMalformed
	// FactLimit is input a limit refused: ErrWorkersBusy (the workers and
	// their queue, WithWorkers), ErrLinkBusy (the link goroutine and its
	// queue), ErrSegmentLimit (WithSegmentLimits) or ErrCOVLimit
	// (WithCOVLimits, WithCOVReferenceLimit). It is reported when the
	// server refuses, before the Abort, Error or NAK is sent. Link-layer
	// work refused at its source's share of the link goroutine's queue
	// (see Authorizer) is not a FactLimit: it is counted, and reported once
	// a second as a queue_drop diagnostic.
	FactLimit
)

// String returns the kind's name.
func (k FactKind) String() string {
	switch k {
	case FactDecided:
		return "decided"
	case FactPassword:
		return "password"
	case FactMalformed:
		return "malformed"
	case FactLimit:
		return "limit"
	default:
		return "unknown"
	}
}

// Fact is a security-relevant fact the server detected (WithObserver).
type Fact struct {
	Kind FactKind
	// Request is the request the fact is about. Its ID joins a decision,
	// the password check and the hooks of one request (RequestIDOf); its
	// Payload is nil.
	Request Request
	// Err is the fact's outcome (see the kinds).
	Err error
	// LostBefore counts the facts (those of a BBMD's Observe included)
	// dropped just before this one because their queue was full
	// (ObservationQueue, PasswordFactQueue).
	LostBefore uint64
}

// Errors of FactLimit and FactPassword.
var (
	ErrWorkersBusy     = errors.New("server: every worker busy and the queue full")
	ErrSegmentLimit    = errors.New("server: segmented transaction limits reached")
	ErrCOVLimit        = errors.New("server: COV subscription limits reached")
	ErrPasswordFailure = errors.New("server: password failure")
	// ErrLinkBusy: the link goroutine, which runs the BBMD, the Authorizer
	// for BVLC and network layer messages and the route decision, is busy
	// and its queue full.
	ErrLinkBusy = errors.New("server: link goroutine busy and its queue full")
)

// WithObserver receives the server's security-relevant facts (Fact). The
// goroutine that detected the fact (the receive loop, the link goroutine,
// a request worker, housekeeping) queues it without waiting, and the
// observer runs on the delivery goroutine of the facts, one fact at a
// time, in the order they were detected: a fact may arrive after the
// request it is about was answered. The diagnostic function and the
// logger's handler run on another goroutine, with a queue of their own, so
// they neither delay a fact nor take its place, and may run at the same
// time as the observer. While the observer is slow its queue fills
// (ObservationQueue), and a fact that does not fit is dropped and counted
// (FactsDropped, Fact.LostBefore). Nothing it does changes what the
// server does next: its return, a panic or runtime.Goexit in it (reported
// as a callback diagnostic) and a change to its argument are ignored. A
// nil function is invalid.
//
// One property is deliberate: the password check of
// DeviceCommunicationControl and ReinitializeDevice requires its audit
// record. A check whose FactPassword cannot be queued, because the
// observer does not return and the places set aside for its source
// (PasswordFactQueue) are taken, fails whatever the password. With an
// observer that has stopped returning, those two services are refused once
// the places are taken (4 for one source, 32 in all), until it returns, and
// while a slow observer is behind by as many checks. A server without an
// observer has no such requirement.
func WithObserver(fn func(Fact)) Option {
	return func(c *config) {
		if fn == nil {
			c.invalid("nil observer")
		}
		c.observer = fn
	}
}

// observe reports a fact to the observer, when there is one. It reports
// false when there is one and the fact was dropped (the queue full, or the
// server closing).
func (s *Server) observe(f Fact) bool {
	if s.cfg.observer != nil {
		return s.deliver(f)
	}
	return true
}

// deliver queues f for the observer on the facts' delivery goroutine and reports
// whether it was queued. A FactPassword takes the places set aside for it
// (PasswordFactQueue), within its source's share. It is apart from observe
// so that a Fact escapes to the heap only when there is an observer.
func (s *Server) deliver(f Fact) bool {
	fn := s.cfg.observer
	f.Request.Payload = nil
	entry := func(lost uint64) {
		f.LostBefore = lost
		r := s.deliveryCall(func() { fn(f) })
		if r.skipped {
			s.facts.Undelivered()
		}
		if r.failed() {
			s.diag.Report(callbackEvent("observer", r.how, r.stack, map[string]any{"fact": f.Kind.String()}))
		}
	}
	if f.Kind == FactPassword {
		return s.facts.SubmitReserved(sourceOf(f.Request.Requester.Via.Addr), entry)
	}
	return s.facts.Submit(entry)
}

// limitReached reports a FactLimit for the request ctx belongs to.
func (s *Server) limitReached(ctx context.Context, r Request, err error) {
	if s.cfg.observer == nil {
		return
	}
	if info, ok := ctx.Value(requesterKey{}).(requestInfo); ok {
		r.ID, r.Requester = info.id, info.Requester
	}
	s.observe(Fact{Kind: FactLimit, Request: r, Err: err})
}
