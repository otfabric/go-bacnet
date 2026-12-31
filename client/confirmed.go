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
	"github.com/otfabric/go-bacnet/service"
)

// wrapOutcomeUnknown marks side-effecting confirmed services whose request may
// have executed remotely when no definitive response (an acknowledgement, an
// Error or a Reject) was observed after send.
func wrapOutcomeUnknown(serviceChoice uint8, cause error) error {
	p, ok := ConfirmedServicePolicyFor(serviceChoice)
	if !ok || !p.OutcomeUnknownAfterSend {
		return cause
	}
	return &bacnet.OutcomeUnknownError{Operation: p.Name, Cause: cause}
}

// unusableAnswer is the error for a positive answer to service choice that
// the client cannot use (another type of acknowledgement, content that does
// not decode), nil for a nil cause. The device said that it carried the
// request out, so for a state-changing service this is no refusal: the
// outcome is unknown.
func unusableAnswer(serviceChoice uint8, cause error) error {
	if cause == nil {
		return nil
	}
	return wrapOutcomeUnknown(serviceChoice, cause)
}

// Target identifies a remote BACnet device for confirmed requests.
//
// For a device reachable directly over BACnet/IP, Endpoint alone is enough:
// a zero Address is filled in as the local station at that endpoint. For a
// device behind a BACnet router, Address is the remote station (network and
// MAC) and Endpoint is the router; see ResolveTarget. DeviceObservation.Target
// builds either form from a discovery result.
//
// Responses are only accepted from the path the Target describes.
type Target struct {
	Address  bacnet.Address
	Endpoint bip.Endpoint // immediate B/IP peer (device or router); required
	Origin   bip.Endpoint // optional forwarded origin expectation
	// MaxAPDU is the largest APDU the device accepts. Zero uses the value
	// from its I-Am when the device was discovered, else a conservative 480.
	MaxAPDU uint16
}

// normalizeTarget validates target and fills in the local-station address of
// a directly addressed device.
func normalizeTarget(target Target) (Target, error) {
	if !target.Endpoint.IsValid() {
		return Target{}, fmt.Errorf("%w: target endpoint is not a valid IPv4 address and port", bacnet.ErrMalformed)
	}
	if target.Address.Scope() == bacnet.AddressLocalStation && target.Address.MAC().IsZero() {
		addr, ok := bipMACAddress(target.Endpoint)
		if !ok {
			return Target{}, fmt.Errorf("%w: target endpoint has no BACnet/IP MAC", bacnet.ErrMalformed)
		}
		target.Address = addr
	}
	return target, nil
}

func (c *Client) confirmedRequest(ctx context.Context, target Target, serviceChoice uint8, payload []byte, policy RetransmitPolicy) (apdu.PDU, error) {
	return c.confirmedRequestOpts(ctx, target, serviceChoice, payload, confirmedOpts{
		policy:                    policy,
		segmentedResponseAccepted: true,
	})
}

type confirmedOpts struct {
	policy                    RetransmitPolicy
	segmentedResponseAccepted bool
	forceOutcomeUnknown       bool
	outcomeUnknownName        string
}

func (o confirmedOpts) maybeUnknown(serviceChoice uint8, cause error, sent bool) error {
	if !sent {
		return cause
	}
	if o.forceOutcomeUnknown {
		name := o.outcomeUnknownName
		if name == "" {
			name = "InvokeConfirmed"
		}
		return &bacnet.OutcomeUnknownError{Operation: name, Cause: cause}
	}
	return wrapOutcomeUnknown(serviceChoice, cause)
}

func (c *Client) confirmedRequestOpts(ctx context.Context, target Target, serviceChoice uint8, payload []byte, opts confirmedOpts) (apdu.PDU, error) {
	if c.isClosed() {
		return apdu.PDU{}, bacnet.ErrClosed
	}
	target, err := normalizeTarget(target)
	if err != nil {
		return apdu.PDU{}, err
	}
	if err := c.allowSend(OutboundRequest{Confirmed: true, Service: serviceChoice, Destination: target.Endpoint, Address: target.Address}); err != nil {
		return apdu.PDU{}, err
	}
	// Every confirmed request passes here, the raw ones too. A service
	// without a registry entry has no class.
	if p, ok := ConfirmedServicePolicyFor(serviceChoice); ok {
		if err := c.checkPolicyClass(p); err != nil {
			return apdu.PDU{}, err
		}
	}
	// MaxAPDU in the confirmed-request header advertises *local* receive capacity.
	localMax, err := c.advertisedMaxAPDU()
	if err != nil {
		return apdu.PDU{}, err
	}
	localCode, err := apdu.EncodeMaxAPDUSize(localMax)
	if err != nil {
		return apdu.PDU{}, err
	}
	remoteMax := c.resolveRemoteMaxAPDU(target)
	maxSegCode := apdu.EncodeMaxSegments(c.limits.MaxSegments)
	probe := apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{
		SegmentedResponseAccepted: opts.segmentedResponseAccepted,
		MaxSegments:               uint8(maxSegCode),
		MaxAPDU:                   uint8(localCode),
		ServiceChoice:             serviceChoice,
		Payload:                   payload,
		InvokeID:                  0,
	})
	needSegments := len(probe) > int(remoteMax)
	peerSeg := c.peerAcceptsSegmentedRequests(target)
	if needSegments && !peerSeg {
		return apdu.PDU{}, &bacnet.APDUTooLargeError{
			EncodedSize:           len(probe),
			RemoteMax:             int(remoteMax),
			SegmentationSupported: false,
		}
	}

	// Nothing was sent for a context that ended before the call, so that its
	// error is no unknown outcome and no invoke ID is held back.
	if err := ctx.Err(); err != nil {
		return apdu.PDU{}, err
	}
	id, err := c.allocateInvokeID(ctx)
	if err != nil {
		return apdu.PDU{}, err
	}
	req := apdu.ConfirmedRequest{
		SegmentedResponseAccepted: opts.segmentedResponseAccepted,
		MaxSegments:               uint8(maxSegCode),
		MaxAPDU:                   uint8(localCode),
		InvokeID:                  id,
		ServiceChoice:             serviceChoice,
		Payload:                   payload,
	}

	retries := 0
	if opts.policy == RetransmitEnabled {
		retries = c.cfg.retryCount
	}
	timer := c.clock.NewTimer(c.cfg.apduTimeout)
	tx := &pendingTx{
		invokeID:    id,
		service:     serviceChoice,
		opts:        opts,
		address:     target.Address,
		origin:      target.Origin,
		immediate:   target.Endpoint,
		retriesLeft: retries,
		result:      make(chan txResult, 1),
		timer:       timer,
		phase:       txAwaitingInitial,
		ended:       make(chan struct{}),
	}
	c.tx.register(tx)
	defer timer.Stop()

	if needSegments {
		segments, segErr := buildConfirmedSegments(req, int(remoteMax), c.cfg.segmentSendWindow)
		if segErr != nil {
			tooLarge := &bacnet.APDUTooLargeError{
				EncodedSize:           len(probe),
				RemoteMax:             int(remoteMax),
				SegmentationSupported: true,
			}
			if c.finishTx(tx, txResult{err: tooLarge}, 0) {
				return apdu.PDU{}, tooLarge
			}
			res := <-tx.result
			return res.pdu, res.err
		}
		if len(segments) > c.limits.MaxSegments {
			tooLarge := &bacnet.APDUTooLargeError{
				EncodedSize:           len(probe),
				RemoteMax:             int(remoteMax),
				SegmentationSupported: true,
			}
			if c.finishTx(tx, txResult{err: tooLarge}, 0) {
				return apdu.PDU{}, tooLarge
			}
			res := <-tx.result
			return res.pdu, res.err
		}
		if !c.tx.enterSendingSegments(id) {
			res := <-tx.result
			return res.pdu, res.err
		}
		ackCh := c.seg.send.register(tx)
		defer c.seg.send.unregister(tx)
		if err := c.sendConfirmedSegments(ctx, target, tx, segments, ackCh); err != nil {
			if c.finishTx(tx, txResult{err: err}, c.cfg.apduTimeout) {
				return apdu.PDU{}, err
			}
			res := <-tx.result
			return res.pdu, res.err
		}
		if !c.tx.enterAwaitingResponse(id, c.cfg.apduTimeout) {
			res := <-tx.result
			return res.pdu, res.err
		}
	} else {
		encoded := apdu.AppendConfirmedRequest(nil, req)
		tx.encodedAPDU = append([]byte(nil), encoded...)
		if !c.maySend(tx, true) {
			if c.finishTx(tx, txResult{err: bacnet.ErrClosed}, 0) {
				return apdu.PDU{}, bacnet.ErrClosed
			}
			res := <-tx.result
			return res.pdu, res.err
		}
		if err := c.sendAPDU(ctx, target.Endpoint, false, target.Address, true, encoded); err != nil {
			err = tx.failure(err)
			if c.finishTx(tx, txResult{err: err}, c.cfg.apduTimeout) {
				return apdu.PDU{}, err
			}
			res := <-tx.result
			return res.pdu, res.err
		}
	}

	for {
		select {
		case <-ctx.Done():
			cause := tx.failure(ctx.Err())
			if c.finishTx(tx, txResult{err: cause}, c.cfg.apduTimeout) {
				return apdu.PDU{}, cause
			}
			res := <-tx.result
			return res.pdu, res.err
		case <-c.closeCh:
			cause := tx.failure(bacnet.ErrClosed)
			if c.finishTx(tx, txResult{err: cause}, 0) {
				return apdu.PDU{}, cause
			}
			res := <-tx.result
			return res.pdu, res.err
		case <-timer.C():
			switch c.tx.onTimeout(id, opts.policy == RetransmitEnabled) {
			case timeoutGone:
				res := <-tx.result
				return res.pdu, res.err
			case timeoutIgnoreSegmented:
				// APDU timer ownership transferred; ignore late fire.
				continue
			case timeoutRetransmit:
				if err := c.sendAPDU(ctx, target.Endpoint, false, target.Address, true, tx.encodedAPDU); err != nil {
					c.diag.Report(diag.Event{
						Kind:    diag.KindTransaction,
						Message: "retransmit send failed",
						Fields: map[string]any{
							"invoke_id": id,
							"service":   serviceChoice,
							"error":     err.Error(),
						},
					})
				}
				timer.Reset(c.cfg.apduTimeout)
				continue
			default: // timeoutFail
				err := tx.failure(bacnet.ErrTimeout)
				if c.finishTx(tx, txResult{err: err}, c.cfg.apduTimeout) {
					return apdu.PDU{}, err
				}
				res := <-tx.result
				return res.pdu, res.err
			}
		case res := <-tx.result:
			return res.pdu, res.err
		}
	}
}

// maySend marks an APDU of tx as sent (markSent), before Send because a
// transport error does not prove non-delivery. It reports false, and nothing
// may be sent, once the transaction ended, and for the first APDU once the
// client is closed: Close marks the client closed before it
// asks which transactions were sent (abortAll), so either Close finds the
// mark or this finds the client closed, and no request goes out that Close
// reported as not sent. The reverse can happen: a request that Close kept from
// being sent may be reported as an unknown outcome.
func (c *Client) maySend(tx *pendingTx, last bool) bool {
	first := !tx.sent.Load()
	return c.tx.markSent(tx, last) && (!first || !c.isClosed())
}

// finishTx completes the transaction and clears segmentation state when this
// caller wins. Returns whether this caller published the terminal outcome.
// It ends tx only, not a later transaction with the same invoke ID.
func (c *Client) finishTx(tx *pendingTx, res txResult, quarantine time.Duration) bool {
	won := c.tx.complete(tx, res, quarantine)
	if won {
		c.seg.remove(tx.invokeID)
	}
	return won
}

// failTx ends the transaction for a local cause found outside the requesting
// goroutine.
func (c *Client) failTx(invokeID uint8, cause error, quarantine time.Duration) {
	if tx := c.tx.lookup(invokeID); tx != nil {
		c.finishTx(tx, txResult{err: cause, failed: true}, quarantine)
	}
}

func (c *Client) resolveRemoteMaxAPDU(target Target) uint16 {
	if target.MaxAPDU != 0 {
		return target.MaxAPDU
	}
	if caps, ok := c.reg.ResolveCapabilities(target); ok {
		return caps.MaxAPDUOr(480)
	}
	return 480
}

func (c *Client) allocateInvokeID(ctx context.Context) (uint8, error) {
	for {
		c.tx.mu.Lock()
		id, ok := c.tx.tryAllocLocked()
		c.tx.mu.Unlock()
		if ok {
			return id, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-c.closeCh:
			return 0, bacnet.ErrClosed
		case <-c.clock.After(5 * time.Millisecond):
		}
	}
}

func (c *Client) handleConfirmedResponse(pdu apdu.PDU, src packetSource) {
	var invokeID uint8
	var svc uint8
	switch pdu.Type {
	case apdu.TypeSimpleACK:
		invokeID = pdu.SimpleACK.InvokeID
		svc = pdu.SimpleACK.ServiceChoice
	case apdu.TypeComplexACK:
		if pdu.ComplexACK.SegmentedMessage {
			full, done, segErr := c.seg.accept(pdu.ComplexACK, src, c)
			if segErr != nil {
				c.failTx(pdu.ComplexACK.InvokeID, segErr, c.cfg.apduTimeout)
				return
			}
			if !done {
				return
			}
			pdu = full
		}
		invokeID = pdu.ComplexACK.InvokeID
		svc = pdu.ComplexACK.ServiceChoice
	case apdu.TypeError:
		invokeID = pdu.Error.InvokeID
		svc = pdu.Error.ServiceChoice
	case apdu.TypeReject:
		invokeID = pdu.Reject.InvokeID
	case apdu.TypeAbort:
		invokeID = pdu.Abort.InvokeID
	default:
		return
	}

	tx := c.tx.lookup(invokeID)
	if tx == nil {
		c.diag.Report(diag.Event{Kind: diag.KindUnknownInvokeID, Message: fmt.Sprintf("invoke %d", invokeID)})
		return
	}
	if !c.tx.matchSource(tx, src) {
		c.diag.Report(diag.Event{Kind: diag.KindWrongSource, Message: fmt.Sprintf("invoke %d", invokeID)})
		return
	}
	// Service choice 0 (AcknowledgeAlarm) is valid; never treat 0 as "unknown".
	// Reject/Abort do not carry a service choice.
	if pdu.Type != apdu.TypeReject && pdu.Type != apdu.TypeAbort && tx.service != svc {
		c.diag.Report(diag.Event{
			Kind:    diag.KindWrongService,
			Message: fmt.Sprintf("invoke %d", invokeID),
			Fields:  map[string]any{"requested": tx.service, "answered": svc, "pdu": fmt.Sprint(pdu.Type)},
		})
		// An acknowledgement for another service cannot be decoded as the
		// answer and is dropped. An Error is different: invoke ID and source
		// already tie it to this request, it carries no service-specific
		// result, and at least one stack (BACnet4J) puts another error-choice
		// in it. Dropping it would turn a definite refusal into a timeout,
		// and for a write into an outcome-unknown.
		if pdu.Type != apdu.TypeError {
			return
		}
	}

	if res, ok := c.answerResult(tx, pdu, src, svc); ok {
		c.finishTx(tx, res, c.cfg.apduTimeout)
	}
}

// answerResult is what an answer to tx with the service choice svc means. The
// request can go out until finishTx has ended tx, so that nothing here
// decides whether its outcome is unknown (complete does).
func (c *Client) answerResult(tx *pendingTx, pdu apdu.PDU, src packetSource, svc uint8) (txResult, bool) {
	invokeID := tx.invokeID
	res := txResult{pdu: pdu, src: src}
	var err error
	switch pdu.Type {
	case apdu.TypeError:
		if tx.service == apdu.ServiceWritePropertyMultiple && svc == tx.service {
			wpmErr, e := service.DecodeWritePropertyMultipleError(pdu.Error.Payload, c.limits)
			if e == nil {
				err = wpmErr
			} else if class, code, plain := apdu.DecodeErrorClassCode(pdu.Error.Payload, c.limits); plain == nil {
				// Not every stack sends the WritePropertyMultiple-Error
				// structure: System.IO.BACnet answers with a plain Error.
				// The class and code are still the device's definite answer;
				// which write failed is then unknown.
				err = &bacnet.ErrorResponse{InvokeID: invokeID, Service: svc, Class: class, Code: code}
			} else {
				err = e
			}
		} else {
			class, code, e := apdu.DecodeErrorClassCode(pdu.Error.Payload, c.limits)
			if e != nil {
				err = e
			} else {
				err = &bacnet.ErrorResponse{InvokeID: invokeID, Service: svc, Class: class, Code: code}
			}
		}
	case apdu.TypeReject:
		err = &bacnet.RejectError{InvokeID: invokeID, Reason: pdu.Reject.Reason}
	case apdu.TypeAbort:
		res.aborted = true
		err = &bacnet.AbortError{InvokeID: invokeID, Server: pdu.Abort.Server, Reason: pdu.Abort.Reason}
	case apdu.TypeSimpleACK, apdu.TypeComplexACK:
		if !tx.allSent.Load() {
			// An acknowledgement of a request the device does not have in
			// full: no success, and no refusal either. What was sent is
			// looked up as the transaction ends.
			err = fmt.Errorf("%w: acknowledged before the last segment was sent", bacnet.ErrProtocolViolation)
			res.failed = true
		}
	default:
		return txResult{}, false
	}
	res.err = err
	return res, true
}

// handleConfirmedIndication answers confirmed requests addressed to the
// client. Only notification services are served; everything else is refused
// with a Reject so the peer's transaction ends instead of retrying into
// silence.
func (c *Client) handleConfirmedIndication(req *apdu.ConfirmedRequest, src packetSource, dest bacnet.Address) {
	if req == nil {
		return
	}
	// A DNET other than the global broadcast means the NPDU is in transit to
	// another network. The client is not a router and must not answer it.
	if s := dest.Scope(); s == bacnet.AddressRemoteStation || s == bacnet.AddressRemoteBroadcast {
		return
	}
	if req.SegmentedMessage {
		// The client advertises no segmented-request reception.
		c.diag.Report(diag.Event{
			Kind:    diag.KindUnexpectedAPDU,
			Message: "segmented confirmed request aborted",
			Fields:  map[string]any{"service": req.ServiceChoice, "invoke_id": req.InvokeID},
		})
		c.sendIndicationAbort(req.InvokeID, bacnet.AbortReasonSegmentationNotSupported, src)
		return
	}
	if c.cfg.authorizer != nil && servedConfirmed(req.ServiceChoice) {
		own := *req
		own.Payload = bytes.Clone(req.Payload)
		c.decide(indication(IndicationConfirmed, req.ServiceChoice, req.InvokeID, req.Payload, src),
			func() { c.serveConfirmed(&own, src) },
			func(err error) { c.refuseIndication(&own, err, src) })
		return
	}
	c.serveConfirmed(req, src)
}

// serveConfirmed answers and acts on a confirmed request that is not
// segmented, addressed to the client, and allowed by the Authorizer, if
// any; it rejects a service the client does not serve.
func (c *Client) serveConfirmed(req *apdu.ConfirmedRequest, src packetSource) {
	malformed := func(err error) {
		c.diag.Report(diag.Event{Kind: diag.KindMalformed, Message: err.Error()})
		c.sendReject(req.InvokeID, rejectReasonFor(err), src)
	}
	switch req.ServiceChoice {
	case apdu.ServiceConfirmedCOVNotification:
		note, err := decodeCOVNotification(req.Payload, c.limits)
		if err != nil {
			malformed(err)
			return
		}
		c.sendSimpleACK(req.InvokeID, req.ServiceChoice, src, diag.KindCOV, "confirmed COV SimpleACK send failed")
		c.subs.deliver(SubscriptionEvent{
			Notification: note,
			State:        SubscriptionActive,
		}, note.ProcessIdentifier, src)
	case apdu.ServiceConfirmedCOVNotificationMultiple:
		note, err := service.DecodeCOVNotificationMultiple(req.Payload, c.limits)
		if err != nil {
			malformed(err)
			return
		}
		c.sendSimpleACK(req.InvokeID, req.ServiceChoice, src, diag.KindCOV, "confirmed COVMultiple SimpleACK send failed")
		c.deliverCOVNotificationMultiple(note, true, src)
	case apdu.ServiceConfirmedEventNotification:
		note, err := service.DecodeEventNotification(req.Payload, c.limits)
		if err != nil {
			malformed(err)
			return
		}
		c.sendSimpleACK(req.InvokeID, req.ServiceChoice, src, diag.KindEvent, "confirmed EventNotification SimpleACK send failed")
		c.deliverEventNotification(note, true, src)
	case apdu.ServiceConfirmedAuditNotification:
		notes, err := service.DecodeAuditNotificationRequest(req.Payload, c.limits)
		if err != nil {
			malformed(err)
			return
		}
		c.sendSimpleACK(req.InvokeID, req.ServiceChoice, src, diag.KindEvent, "confirmed AuditNotification SimpleACK send failed")
		for _, note := range notes {
			c.deliverAuditNotification(note, true)
		}
	default:
		c.diag.Report(diag.Event{
			Kind:    diag.KindUnexpectedAPDU,
			Message: "confirmed request rejected: service not served by a client",
			Fields:  map[string]any{"service": req.ServiceChoice, "invoke_id": req.InvokeID},
		})
		c.sendReject(req.InvokeID, bacnet.RejectReasonUnrecognizedService, src)
	}
}

// rejectReasonFor maps a local decode failure to the Reject reason sent back.
func rejectReasonFor(err error) uint8 {
	switch {
	case errors.Is(err, bacnet.ErrLimitExceeded):
		return bacnet.RejectReasonBufferOverflow
	case errors.Is(err, bacnet.ErrTrailingData):
		return bacnet.RejectReasonTooManyArguments
	default:
		return bacnet.RejectReasonInvalidTag
	}
}

func (c *Client) sendReject(invokeID, reason uint8, src packetSource) {
	c.sendIndicationReply(apdu.AppendReject(nil, apdu.RejectPDU{InvokeID: invokeID, Reason: reason}),
		invokeID, src, diag.KindUnexpectedAPDU, "Reject send failed")
}

func (c *Client) sendIndicationAbort(invokeID, reason uint8, src packetSource) {
	// Server=true: the client is the responding side of this transaction.
	c.sendIndicationReply(apdu.AppendAbort(nil, apdu.AbortPDU{Server: true, InvokeID: invokeID, Reason: reason}),
		invokeID, src, diag.KindUnexpectedAPDU, "Abort send failed")
}

func (c *Client) sendSimpleACK(invokeID, serviceChoice uint8, src packetSource, kind diag.Kind, failMsg string) {
	ack := apdu.AppendSimpleACK(nil, apdu.SimpleACK{InvokeID: invokeID, ServiceChoice: serviceChoice})
	c.sendIndicationReply(ack, invokeID, src, kind, failMsg)
}

func (c *Client) sendIndicationReply(reply []byte, invokeID uint8, src packetSource, kind diag.Kind, failMsg string) {
	destAddr := responseDestination(src)
	ackCtx, cancel := clock.ContextWithTimeout(context.Background(), c.clock, c.cfg.apduTimeout)
	if err := c.sendAPDU(ackCtx, src.immediate, false, destAddr, false, reply); err != nil {
		c.diag.Report(diag.Event{
			Kind:    kind,
			Message: failMsg,
			Fields:  map[string]any{"error": err.Error(), "invoke": invokeID},
		})
	}
	cancel()
}

// responseDestination returns the BACnet destination for replies to an indication.
func responseDestination(src packetSource) bacnet.Address {
	switch src.bacnetAddress.Scope() {
	case bacnet.AddressRemoteStation, bacnet.AddressRemoteBroadcast:
		return src.bacnetAddress
	default:
		return bacnet.Address{}
	}
}
