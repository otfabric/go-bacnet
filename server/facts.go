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

// WithObserver receives the server's security-relevant facts (Fact). It
// is called synchronously on the goroutine that detected the fact (the
// receive loop, a request worker, housekeeping), on a goroutine of its own
// while that one waits: it must return at once, and what it delays is what
// that goroutine serves (every datagram for the receive loop). Nothing it
// does changes what the server does next: its return, a panic or
// runtime.Goexit in it (reported as a callback diagnostic) and a change to
// its argument are ignored. Facts are not queued, so none is dropped. A nil
// function is invalid.
func WithObserver(fn func(Fact)) Option {
	return func(c *config) {
		if fn == nil {
			c.invalid("nil observer")
		}
		c.observer = fn
	}
}

// observe reports a fact to the observer, when there is one.
func (s *Server) observe(f Fact) {
	if s.cfg.observer != nil {
		s.deliver(f)
	}
}

// deliver calls the observer. It is apart from observe so that a Fact
// escapes to the heap only when there is an observer.
func (s *Server) deliver(f Fact) {
	fn := s.cfg.observer
	f.Request.Payload = nil
	s.call("observer", map[string]any{"fact": f.Kind.String()}, func() { fn(f) })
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
