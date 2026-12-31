// SPDX-License-Identifier: MIT

package client

import (
	"context"

	"github.com/otfabric/go-bacnet/apdu"
)

// ConfirmedInvokeOptions controls a low-level confirmed request.
//
// Typed helpers always look up ConfirmedServicePolicy. This escape hatch
// requires the caller to state retransmission and side-effect intent explicitly.
// The zero value repeats an unanswered request only for a service whose
// ConfirmedServicePolicy says RetransmitSafe. A failure after sending is an
// unknown outcome for the services whose ConfirmedServicePolicy says so; for a
// service without one it is the plain cause (bacnet.ErrTimeout …) unless
// SideEffecting is set.
type ConfirmedInvokeOptions struct {
	// SegmentedResponseAccepted is written into the confirmed-request header.
	SegmentedResponseAccepted bool
	// Retransmit controls exact-APDU retransmission. With RetransmitEnabled,
	// the zero value, a request is repeated only when its
	// ConfirmedServicePolicy says RetransmitSafe and SideEffecting is not
	// set. A state-changing request, and one of a service without a policy,
	// is sent once and waits one APDU timeout: whether to send it again is the
	// caller's decision.
	Retransmit RetransmitPolicy
	// SideEffecting, when true, wraps ambiguous post-send failures as
	// *bacnet.OutcomeUnknownError with Operation "InvokeConfirmed".
	SideEffecting bool
}

// InvokeConfirmed is a raw confirmed-request escape hatch.
//
// Prefer typed helpers for production traffic. See ConfirmedInvokeOptions for
// which requests are repeated and what a failure after sending returns. The answer
// is not decoded or checked for its type.
//
// The operation class of the service applies as for the typed helpers:
// DeviceCommunicationControl and ReinitializeDevice fail with
// bacnet.ErrDeviceManagementDisabled, and nothing is sent, without
// WithDeviceManagementEnabled. A service choice without a
// ConfirmedServicePolicy has no class; WithAllowedConfirmedServices
// restricts those.
func (c *Client) InvokeConfirmed(ctx context.Context, target Target, serviceChoice uint8, payload []byte, opts ConfirmedInvokeOptions) (apdu.PDU, error) {
	policy := opts.Retransmit
	if opts.SideEffecting || DefaultRetransmitPolicy(serviceChoice) != RetransmitEnabled {
		policy = RetransmitDisabled
	}
	pdu, err := c.confirmedRequestOpts(ctx, target, serviceChoice, payload, confirmedOpts{
		policy:                    policy,
		segmentedResponseAccepted: opts.SegmentedResponseAccepted,
		forceOutcomeUnknown:       opts.SideEffecting,
		outcomeUnknownName:        "InvokeConfirmed",
	})
	return pdu, err
}

// InvokeUnconfirmed sends an unconfirmed request to one device. The device's
// station address goes in the NPDU (DNET/DADR) when it is behind a router, as
// for a confirmed request; the typed unconfirmed helpers take a B/IP endpoint
// and reach a device on the local network or a broadcast. payload is the
// service request (service.EncodeTimeSynchronization, EncodeWriteGroup …).
func (c *Client) InvokeUnconfirmed(ctx context.Context, target Target, serviceChoice uint8, payload []byte) error {
	target, err := normalizeTarget(target)
	if err != nil {
		return err
	}
	if err := c.allowSend(OutboundRequest{Service: serviceChoice, Destination: target.Endpoint, Address: target.Address}); err != nil {
		return err
	}
	apduBytes := apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: serviceChoice, Payload: payload})
	return c.sendAPDU(ctx, target.Endpoint, false, target.Address, false, apduBytes)
}
