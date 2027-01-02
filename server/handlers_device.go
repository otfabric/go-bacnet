// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"sync"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// dccState is the DeviceCommunicationControl state (clause 16.1).
type dccState struct {
	mu    sync.Mutex
	mode  service.EnableDisable
	until time.Time // zero: indefinite
}

func (d *dccState) current(now time.Time) service.EnableDisable {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.mode != service.EnableDisableEnable && !d.until.IsZero() && !now.Before(d.until) {
		d.mode = service.EnableDisableEnable
	}
	return d.mode
}

func (d *dccState) expire(now time.Time) { d.current(now) }

// EnableCommunication ends a DeviceCommunicationControl period that
// disabled communication or initiation, as an ENABLE request would: the
// way the application takes back the grant it gave such a request.
func (s *Server) EnableCommunication() {
	s.dcc.set(service.EnableDisableEnable, time.Time{})
}

func (d *dccState) set(mode service.EnableDisable, until time.Time) {
	d.mu.Lock()
	d.mode, d.until = mode, until
	d.mu.Unlock()
}

// respondsTo reports whether a request may be answered. With "disable" the
// device answers only DeviceCommunicationControl and ReinitializeDevice;
// unconfirmed requests (service 0xFF here) are ignored (clause 16.1).
func (d *dccState) respondsTo(now time.Time, confirmedService uint8) bool {
	if d.current(now) != service.EnableDisableDisable {
		return true
	}
	return confirmedService == apdu.ServiceDeviceCommunicationControl || confirmedService == apdu.ServiceReinitializeDevice
}

// mayInitiate reports whether the device may initiate services (I-Am,
// notifications). "disable-initiation" stops them, but I-Am still answers
// Who-Is (clause 16.1).
func (d *dccState) mayInitiate(now time.Time) bool {
	return d.current(now) == service.EnableDisableEnable
}

// checkPassword compares a request password with the configured one; with
// none configured every request passes (clauses 16.1, 16.4). The two are
// compared as SHA-256 digests in constant time, so the time taken depends
// on neither password, and the result is reported as a FactPassword. A
// check whose fact the observer would not get (the queue full) fails
// whatever the password, so that a check an application counts toward a
// lockout is never one that went uncounted: the requester learns nothing
// from it.
func (s *Server) checkPassword(ctx context.Context, req *apdu.ConfirmedRequest, p *bacnet.CharacterString) error {
	if s.cfg.password == "" {
		return nil
	}
	var got []byte
	if p != nil {
		got = []byte(p.Value)
	}
	want, have := sha256.Sum256([]byte(s.cfg.password)), sha256.Sum256(got)
	var fact error
	if p == nil || subtle.ConstantTimeCompare(want[:], have[:]) != 1 {
		fact = ErrPasswordFailure
	}
	if s.cfg.observer != nil {
		r := Request{Kind: RequestConfirmed, Service: req.ServiceChoice, InvokeID: req.InvokeID}
		if info, ok := ctx.Value(requesterKey{}).(requestInfo); ok {
			r.ID, r.Requester = info.id, info.Requester
		}
		if !s.observe(Fact{Kind: FactPassword, Request: r, Err: fact}) {
			fact = ErrPasswordFailure
		}
	}
	if fact != nil {
		return object.Err(bacnet.ErrorClassSecurity, bacnet.ErrorCodePasswordFailure)
	}
	return nil
}

func (s *Server) deviceCommunicationControl(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	r, err := service.DecodeDeviceCommunicationControl(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	if err := s.checkPassword(ctx, req, r.Password); err != nil {
		return fail(err)
	}
	if r.EnableDisable == service.EnableDisableDisable && s.dev.Config().ProtocolRevision >= 20 {
		// DISABLE is deprecated from protocol revision 20 and answered with
		// services/service-request-denied (as bacnet-stack does, h_dcc.c).
		return fail(object.Err(bacnet.ErrorClassServices, bacnet.ErrorCodeServiceRequestDenied))
	}
	var until time.Time
	if r.TimeDuration != nil && r.EnableDisable != service.EnableDisableEnable {
		until = s.clock.Now().Add(time.Duration(*r.TimeDuration) * time.Minute)
	}
	s.dcc.set(r.EnableDisable, until)
	return ack()
}

func (s *Server) reinitializeDevice(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	r, err := service.DecodeReinitializeDevice(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	if err := s.checkPassword(ctx, req, r.Password); err != nil {
		return fail(err)
	}
	h := s.cfg.hooks.Reinitialize
	activate := s.activation(r.State)
	if h != nil || activate != nil {
		err := s.hook(ctx, "Reinitialize", func(ctx context.Context) error {
			if h != nil {
				if err := h(ctx, r.State); err != nil {
					return err
				}
			}
			for _, a := range activate {
				if err := ctx.Err(); err != nil {
					return err // the request was given up
				}
				if err := a.ActivateChanges(ctx); err != nil {
					return err
				}
			}
			return nil
		})
		if s.late(ctx, "Reinitialize", err == nil || isHookOverrun(err)) {
			// The answer is not sent: what the hook did is not known
			// to the requester, whose request timed out.
			return result{silent: true}
		}
		if err != nil {
			return fail(err)
		}
		return ack()
	}
	if r.State >= service.ReinitializedStartBackup && r.State <= service.ReinitializedAbortRestore {
		// Without a hook the server has no backup or restore procedure
		// (clause 19.1): refuse it rather than acknowledge a backup that
		// will not happen. Recorded devices without backup support refuse
		// START_BACKUP too: a WattStopper LMBC-300 with
		// services/service-request-denied.
		return fail(object.Err(bacnet.ErrorClassServices, bacnet.ErrorCodeServiceRequestDenied))
	}
	return ack()
}

// activation returns the objects whose pending changes a ReinitializeDevice
// with this state activates (clause 12.56.15).
func (s *Server) activation(state service.ReinitializedStateOfDevice) []object.ChangesActivator {
	if state != service.ReinitializedActivateChanges && state != service.ReinitializedWarmstart {
		return nil
	}
	var out []object.ChangesActivator
	for _, id := range s.dev.ObjectIdentifiers() {
		if o, ok := s.dev.Object(id); ok {
			if a, ok := o.(object.ChangesActivator); ok {
				out = append(out, a)
			}
		}
	}
	return out
}

func (s *Server) timeSynchronization(ctx context.Context, req *apdu.UnconfirmedRequest, _ peer) {
	s.timeSync(ctx, req, false)
}

func (s *Server) utcTimeSynchronization(ctx context.Context, req *apdu.UnconfirmedRequest, _ peer) {
	s.timeSync(ctx, req, true)
}

func (s *Server) timeSync(ctx context.Context, req *apdu.UnconfirmedRequest, utc bool) {
	t, err := service.DecodeTimeSynchronization(req.Payload, s.limits)
	if err != nil {
		return
	}
	_ = s.hook(ctx, "TimeSync", func(context.Context) error { s.cfg.hooks.TimeSync(t, utc); return nil })
}

func (s *Server) confirmedPrivateTransfer(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	p, err := service.DecodePrivateTransfer(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	var block []bacnet.Element
	err = s.hook(ctx, "PrivateTransfer", func(ctx context.Context) (err error) {
		block, err = s.cfg.hooks.PrivateTransfer(ctx, p, true)
		return err
	})
	if s.late(ctx, "PrivateTransfer", err == nil || isHookOverrun(err)) {
		return result{silent: true}
	}
	if err != nil {
		// A ConfirmedPrivateTransfer-Error, not a bare Error (clause 21).
		return fail(&privateTransferError{err: object.AsError(err), vendor: p.VendorID, number: p.ServiceNumber})
	}
	// ConfirmedPrivateTransfer-ACK: vendorID [0], serviceNumber [1],
	// resultBlock [2] OPTIONAL (clause 16.2).
	payload, err := bacnet.AppendContextUnsigned(nil, 0, uint64(p.VendorID))
	if err == nil {
		payload, err = bacnet.AppendContextUnsigned(payload, 1, uint64(p.ServiceNumber))
	}
	if err == nil && len(block) > 0 {
		payload, err = bacnet.AppendContextTagged(payload, 2, block)
	}
	if err != nil {
		return fail(err)
	}
	return complexACK(payload)
}

func (s *Server) unconfirmedPrivateTransfer(ctx context.Context, req *apdu.UnconfirmedRequest, _ peer) {
	p, err := service.DecodePrivateTransfer(req.Payload, s.limits)
	if err != nil {
		return
	}
	_ = s.hook(ctx, "PrivateTransfer", func(ctx context.Context) error {
		_, err := s.cfg.hooks.PrivateTransfer(ctx, p, false)
		return err
	})
}

func (s *Server) confirmedTextMessage(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	m, err := service.DecodeTextMessage(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	err = s.hook(ctx, "TextMessage", func(ctx context.Context) error { return s.cfg.hooks.TextMessage(ctx, m, true) })
	if s.late(ctx, "TextMessage", err == nil || isHookOverrun(err)) {
		return result{silent: true}
	}
	if err != nil {
		return fail(err)
	}
	return ack()
}

func (s *Server) unconfirmedTextMessage(ctx context.Context, req *apdu.UnconfirmedRequest, _ peer) {
	m, err := service.DecodeTextMessage(req.Payload, s.limits)
	if err != nil {
		return
	}
	_ = s.hook(ctx, "TextMessage", func(ctx context.Context) error { return s.cfg.hooks.TextMessage(ctx, m, false) })
}

func (s *Server) writeGroup(ctx context.Context, req *apdu.UnconfirmedRequest, _ peer) {
	w, err := service.DecodeWriteGroup(req.Payload, s.limits)
	if err != nil {
		return
	}
	_ = s.hook(ctx, "WriteGroup", func(ctx context.Context) error { s.cfg.hooks.WriteGroup(ctx, w); return nil })
}
