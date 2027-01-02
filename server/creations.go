// SPDX-License-Identifier: MIT

package server

import (
	"context"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/lane"
)

// Creation is an object a client created with CreateObject
// (Hooks.AfterCreate).
type Creation struct {
	Object bacnet.ObjectIdentifier
	// Requester is who sent the request, as RequesterOf returns it, and
	// RequestID the request's identifier (RequestIDOf).
	Requester Requester
	RequestID uint64
	// LostBefore counts the creations dropped just before this one because
	// their queue was full (ObservationQueue).
	LostBefore uint64
}

// startCreations sets up the delivery of creations to the AfterCreate
// hook, in a queue and on a goroutine of their own: a hook that does not
// return then holds up no fact (a password check needs the place of its
// fact), no diagnostic and no request.
func (s *Server) startCreations() {
	if s.cfg.hooks.AfterCreate == nil {
		return
	}
	s.creations = lane.New(ObservationQueue, nil)
	s.creationsDone = run(s.creations)
}

// afterCreate queues the creation of id by the request whose context ctx
// is, without waiting.
func (s *Server) afterCreate(ctx context.Context, id bacnet.ObjectIdentifier) {
	h := s.cfg.hooks.AfterCreate
	if h == nil {
		return
	}
	c := Creation{Object: id}
	if r, ok := ctx.Value(requesterKey{}).(requestInfo); ok {
		c.Requester, c.RequestID = r.Requester, r.id
	}
	s.creations.Submit(func(lost uint64) {
		c.LostBefore = lost
		r := s.deliveryCall(func() { h(c) })
		if r.skipped {
			s.creations.Undelivered()
		}
		if r.failed() {
			s.diag.Report(callbackEvent("AfterCreate", r.how, r.stack, map[string]any{"object": id.String(), "request_id": c.RequestID}))
		}
	})
}

// CreationsDropped reports how many creations Hooks.AfterCreate did not
// learn of because their queue (ObservationQueue) was full or Close reached
// its bound. FactsDropped and ObservationsDropped do not count them.
func (s *Server) CreationsDropped() uint64 { return droppedOf(s.creations) }
