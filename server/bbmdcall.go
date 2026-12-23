// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"fmt"
	"net/netip"
	"sync"

	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/clock"
)

// localOverrunLimit is how many calls of the BBMD's LocalBroadcast the
// server stopped waiting for, and that have not returned, there are before
// it makes no more. Calls in progress at the same time may each overrun.
const localOverrunLimit = 1

// errBBMDLeft is what a BBMD's send returns once the server went on
// without the call it was given to.
var errBBMDLeft = fmt.Errorf("server: the BBMD did not return by its deadline, nothing more is sent for the call: %w", context.DeadlineExceeded)

// bbmdSends is the send function of one call into the BBMD. It sends until
// the server goes on without the call, and records whether the BBMD
// answered to, so that a message gets one answer: the BBMD's, or the
// server's NAK.
type bbmdSends struct {
	s  *Server
	to bip.Endpoint

	mu       sync.Mutex
	left     bool
	answered int // answers to to that were sent or are being sent
}

func (b *bbmdSends) send(ctx context.Context, pkt bip.OutboundPacket) error {
	answer := !pkt.Broadcast && b.to.IsValid() && pkt.Destination.Equal(b.to)
	b.mu.Lock()
	if b.left {
		b.mu.Unlock()
		return errBBMDLeft
	}
	if answer {
		b.answered++
	}
	b.mu.Unlock()
	err := b.s.sendPacket(ctx, pkt)
	if err != nil && answer {
		b.mu.Lock()
		b.answered--
		b.mu.Unlock()
	}
	return err
}

// leave ends the sends of the call and reports whether it answered.
func (b *bbmdSends) leave() (answered bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left = true
	return b.answered > 0
}

// callBBMD runs fn, a call into the BBMD for a message of src (not valid
// for a broadcast of the server's own), as callBounded does: on a goroutine
// of its own, waited for until the APDU timeout, when fn's context ends,
// and overrunGrace. inTime reports that the context had not ended when the
// wait did.
func (s *Server) callBBMD(o *overruns, inside bool, src netip.Prefix, name string, fields map[string]any, fn func(ctx context.Context)) (out callOutcome, inTime bool) {
	ctx, cancel := clock.ContextWithTimeout(s.ctx, s.clock, s.cfg.apduTimeout)
	defer cancel()
	bound, release := s.callBound(ctx)
	defer release()
	out = s.callBounded(o, inside, bound.Done(), src, name, fields, func() { fn(ctx) })
	return out, ctx.Err() == nil
}

// handleBVLC hands msg from the B/IP node from to the BBMD, on the link
// goroutine, and returns its result. A call that has not returned at its
// bound is left: nothing it sends or returns later is used, and until it
// returns the BBMD gets no message of from's source. A message whose
// BBMD call did not end in time, was not made, or panicked is dropped, and
// a function that has a NAK is answered with it unless the BBMD answered.
func (s *Server) handleBVLC(msg bvlc.Message, from bip.Endpoint) (deliver bool, origin bip.Endpoint) {
	sends := &bbmdSends{s: s, to: from}
	// d and o are read only once the call returned.
	var d bool
	var o bip.Endpoint
	out, inTime := s.callBBMD(&s.bbmdCalls, true, sourceOf(from.Addr), "BBMD.HandleBVLC", map[string]any{"function": int(msg.Function)}, func(ctx context.Context) {
		d, o = s.cfg.bbmd.HandleBVLC(ctx, msg, from, sends.send)
	})
	switch out {
	case callReturned:
		if inTime {
			return d, o
		}
	case callClosed:
		return false, bip.Endpoint{}
	default:
	}
	if !sends.leave() {
		s.nak(msg.Function, from)
	}
	return false, bip.Endpoint{}
}

// forwardLocal hands a broadcast of the local device to the BBMD, when
// there is one, which sends it to its peers and foreign devices; the
// caller has broadcast it on the local network before. inside
// reports that the caller is one of the server's goroutines, within guard.
func (s *Server) forwardLocal(inside bool, npdu []byte) {
	if s.cfg.bbmd == nil {
		return
	}
	sends := &bbmdSends{s: s}
	out, _ := s.callBBMD(&s.bbmdLocal, inside, netip.Prefix{}, "BBMD.LocalBroadcast", nil, func(ctx context.Context) {
		s.cfg.bbmd.LocalBroadcast(ctx, npdu, sends.send)
	})
	if out != callReturned {
		sends.leave()
	}
}
