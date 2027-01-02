// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
)

// BVLCOperationError is a non-success BVLC-Result for a management operation.
type BVLCOperationError struct {
	Operation string
	Code      uint16
}

func (e *BVLCOperationError) Error() string {
	return fmt.Sprintf("bacnet: BVLC %s result code=%d", e.Operation, e.Code)
}

func (e *BVLCOperationError) Unwrap() error { return bacnet.ErrProtocolViolation }

type bvlcPending struct {
	peer bip.Endpoint
	want bvlc.Function // the function of the positive answer: FunctionResult for a write or delete
	nak  uint16        // the BVLC-Result code that refuses this operation
	op   string
	ch   chan bvlcPendingResult
	// sent is set (bvlcOps.mu) once an answer may come: until then the
	// operation waits for its turn (bvlcTurn) and takes none.
	sent bool
	// behind says that a registration with the same BBMD waited already when
	// this write began, and so goes first.
	behind bool
}

// writes reports whether p changes a table: a BVLC-Result is then its
// positive answer too.
func (p *bvlcPending) writes() bool { return p.want == bvlc.FunctionResult }

// answers reports whether a BVLC-Result with code answers p. Annex J.2.1.1
// gives each operation its own NAK code, so that of another one, which may
// arrive late, does not: a write that it ended would be reported as refused
// while the BBMD may carry it out. A read succeeds with its ACK (Annex J.2.4,
// J.2.8), so a successful-completion Result (0x0000) only answers a write or
// delete. A read takes any Result when that of a write or registration cannot
// come (others): there is nothing it could be wrong about.
func (p *bvlcPending) answers(code uint16, others bool) bool {
	if !p.writes() && !others {
		return true
	}
	if code == bvlc.ResultSuccessfulCompletion {
		return p.writes()
	}
	return code == p.nak || !operationNAK(code)
}

// operationNAK reports whether code is one of the NAKs of Annex J.2.1.1, each
// of which refuses one operation.
func operationNAK(code uint16) bool {
	switch code {
	case bvlc.ResultWriteBroadcastDistributionTableNAK, bvlc.ResultReadBroadcastDistributionTableNAK,
		bvlc.ResultRegisterForeignDeviceNAK, bvlc.ResultReadForeignDeviceTableNAK,
		bvlc.ResultDeleteForeignDeviceTableEntryNAK, bvlc.ResultDistributeBroadcastToNetworkNAK:
		return true
	}
	return false
}

type bvlcPendingResult struct {
	msg bvlc.Message
}

// bvlcOps matches the answers of a BBMD to the client's table operations.
// The BVLC-Result that accepts a write, a delete or a foreign-device
// registration is the same for all three and names none of them. So with one
// BBMD only one of these is under way at a time, and after one that ended
// without an answer the next waits until a late one can no longer be taken
// for its own: one APDU timeout, as an invoke ID is held back.
type bvlcOps struct {
	mu      sync.Mutex
	pending *bvlcPending
	// registering is the BBMD of the registration under way.
	registering bip.Endpoint
	// waiting is the BBMD of the registration that waits for its turn.
	waiting bip.Endpoint
	// overlap says that the registration under way began while the Result of
	// an earlier one could come: when it is answered, one may still follow.
	overlap bool
	// late is until when a Result without an owner may still come, by BBMD.
	late map[bip.Endpoint]lateResult
	// changed is closed when pending or registering ends.
	changed chan struct{}
}

type lateResult struct {
	until        time.Time
	registration bool
}

// bvlcTurn waits until a Result from peer can only answer the caller: a write or
// delete (p), or a registration (p nil). It then marks the caller as under
// way. They go in the order in which they came, so that neither repeated
// writes keep a registration from being renewed nor the reverse. A
// registration does not wait for the late Result of an earlier one, which
// says the same as its own.
// expiry is that of the registration being renewed, nil for p.
func (c *Client) bvlcTurn(ctx context.Context, peer bip.Endpoint, p *bvlcPending, expiry *fdExpiry) error {
	o := &c.bvlcOps
	if p == nil {
		defer o.registrationWaited()
	}
	for {
		o.mu.Lock()
		now := c.clock.Now()
		for ep, l := range o.late {
			if !now.Before(l.until) {
				delete(o.late, ep)
			}
		}
		var busy bool
		if p != nil {
			busy = o.registering == peer || p.behind && o.waiting == peer
		} else {
			w := o.pending
			busy = w != nil && w.writes() && w.peer == peer && (w.sent || !w.behind)
		}
		l, late := o.late[peer]
		overlap := late && l.registration
		late = late && (p != nil || !l.registration)
		if !busy && !late {
			if p != nil {
				p.sent = true
			} else {
				o.registering, o.overlap = peer, overlap
				if o.pending != nil {
					o.pending.behind = false // it is next
				}
			}
			o.mu.Unlock()
			return nil
		}
		if p == nil {
			o.waiting = peer
		}
		if o.changed == nil {
			o.changed = make(chan struct{})
		}
		changed := o.changed
		o.mu.Unlock()
		var after, expired <-chan time.Time
		if expiry != nil {
			expired = expiry.C()
		}
		var t clock.Timer
		if !busy {
			t = c.clock.NewTimer(l.until.Sub(now))
			after = t.C()
		}
		var err error
		select {
		case <-changed:
		case <-after:
		case <-expired:
			c.fdExpired(expiry)
		case <-ctx.Done():
			err = ctx.Err()
		case <-c.closeCh:
			err = bacnet.ErrClosed
		}
		if t != nil {
			t.Stop()
		}
		if err != nil {
			return err
		}
	}
}

// changedLocked wakes the ones that wait in bvlcTurn.
func (o *bvlcOps) changedLocked() {
	if o.changed != nil {
		close(o.changed)
		o.changed = nil
	}
}

// unansweredLocked records that a Result from peer may still come.
func (o *bvlcOps) unansweredLocked(peer bip.Endpoint, l lateResult) {
	if o.late == nil {
		o.late = make(map[bip.Endpoint]lateResult)
	}
	o.late[peer] = l
}

// registrationWaited ends the wait of a registration for its turn.
func (o *bvlcOps) registrationWaited() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.waiting.IsValid() {
		o.waiting = bip.Endpoint{}
		o.changedLocked()
	}
}

// registrationEnded ends the turn of a registration. A Result for it may
// still come until late when it was sent and not answered, or when the one
// that answered it may have been that of an earlier registration.
func (o *bvlcOps) registrationEnded(peer bip.Endpoint, unanswered bool, late time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.registering = bip.Endpoint{}
	if unanswered || o.overlap {
		o.unansweredLocked(peer, lateResult{until: late, registration: true})
	}
	o.changedLocked()
}

func (o *bvlcOps) begin(p *bvlcPending) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.pending != nil {
		return fmt.Errorf("%w: BVLC management operation already in flight", bacnet.ErrBusy)
	}
	o.pending = p
	p.behind = p.writes() && o.waiting == p.peer
	return nil
}

// clear ends p. late is until when an answer to it may still come, zero when
// it was answered, never sent, or changes nothing: a read's answers name it.
func (o *bvlcOps) clear(p *bvlcPending, late time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.pending == p {
		o.pending = nil
	}
	if !late.IsZero() {
		o.unansweredLocked(p.peer, lateResult{until: late})
	}
	o.changedLocked()
}

// deliver hands msg to the pending operation if it is its answer.
func (o *bvlcOps) deliver(msg bvlc.Message, from bip.Endpoint, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	p := o.pending
	if p == nil || !p.sent || !from.Equal(p.peer) {
		return false
	}
	if msg.Function == bvlc.FunctionResult {
		others := o.registering == from || now.Before(o.late[from].until)
		if !p.answers(msg.ResultCode, others) {
			return false
		}
	} else if msg.Function != p.want {
		return false
	}
	select {
	case p.ch <- bvlcPendingResult{msg: msg}:
	default:
	}
	return true
}

// bvlcExchange sends req to a BBMD and waits for its answer. For a write or
// delete, a failure after it was sent is an unknown outcome, as for a
// state-changing confirmed request.
func (c *Client) bvlcExchange(ctx context.Context, peer bip.Endpoint, req bvlc.Message, wantAck bvlc.Function, nak uint16, op string) (_ bvlc.Message, err error) {
	if c.isClosed() {
		return bvlc.Message{}, bacnet.ErrClosed
	}
	if !peer.IsValid() {
		return bvlc.Message{}, fmt.Errorf("%w: BBMD endpoint invalid", bacnet.ErrMalformed)
	}
	frame, err := bvlc.Append(nil, req)
	if err != nil {
		return bvlc.Message{}, err
	}
	p := &bvlcPending{peer: peer, want: wantAck, nak: nak, op: op, ch: make(chan bvlcPendingResult, 1), sent: wantAck != bvlc.FunctionResult}
	if err := c.bvlcOps.begin(p); err != nil {
		return bvlc.Message{}, err
	}
	var late time.Time
	defer func() { c.bvlcOps.clear(p, late) }()
	if p.writes() {
		if err := c.bvlcTurn(ctx, peer, p, nil); err != nil {
			return bvlc.Message{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return bvlc.Message{}, err
	}
	if c.isClosed() {
		return bvlc.Message{}, bacnet.ErrClosed
	}
	unanswered := func(cause error) (bvlc.Message, error) {
		if !p.writes() {
			return bvlc.Message{}, cause
		}
		late = c.clock.Now().Add(c.cfg.apduTimeout)
		return bvlc.Message{}, &bacnet.OutcomeUnknownError{Operation: op, Cause: cause}
	}
	if err := c.send(ctx, OutboundPacket{Data: frame, Destination: peer}); err != nil {
		return unanswered(err) // a transport error does not prove non-delivery
	}
	timer := c.clock.NewTimer(c.cfg.apduTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return unanswered(ctx.Err())
	case <-c.closeCh:
		return unanswered(bacnet.ErrClosed)
	case <-timer.C():
		return unanswered(bacnet.ErrTimeout)
	case res := <-p.ch:
		if res.msg.Function == bvlc.FunctionResult && res.msg.ResultCode != bvlc.ResultSuccessfulCompletion {
			return bvlc.Message{}, &BVLCOperationError{Operation: op, Code: res.msg.ResultCode}
		}
		return res.msg, nil
	}
}

// ReadBroadcastDistributionTable reads the BDT from bbmd.
func (c *Client) ReadBroadcastDistributionTable(ctx context.Context, bbmd bip.Endpoint) ([]bvlc.BDTEntry, error) {
	msg, err := c.bvlcExchange(ctx, bbmd, bvlc.Message{Function: bvlc.FunctionReadBroadcastDistributionTable}, bvlc.FunctionReadBroadcastDistributionTableAck, bvlc.ResultReadBroadcastDistributionTableNAK, "Read-BDT")
	if err != nil || msg.Function == bvlc.FunctionResult {
		return nil, err
	}
	return bvlc.DecodeBDTEntries(msg.Payload, c.limits)
}

// WriteBroadcastDistributionTable writes the BDT on bbmd.
// Requires WithNetworkManagementEnabled.
//
// It is a legacy operation, for BBMDs of earlier revisions. One of
// ANSI/ASHRAE 135-2024 refuses it (J.4.4.2), which is a *BVLCOperationError
// with bvlc.ResultWriteBroadcastDistributionTableNAK and no fault of the BBMD:
// its table is configured through the BBMD_Broadcast_Distribution_Table
// property of its Network Port object (J.4.4): WriteNetworkPortBDT.
//
// It is sent once. A failure after it was sent is a
// *bacnet.OutcomeUnknownError. It waits first while a registration of this
// client with the same BBMD is under way, and up to one APDU timeout after a
// write, delete or registration that the BBMD did not answer: the BVLC-Result
// does not say which of them it accepts. ctx bounds the wait.
func (c *Client) WriteBroadcastDistributionTable(ctx context.Context, bbmd bip.Endpoint, entries []bvlc.BDTEntry) error {
	if !c.cfg.networkManagementEnabled {
		return ErrNetworkManagementDisabled
	}
	payload, err := bvlc.EncodeBDTEntries(nil, entries)
	if err != nil {
		return err
	}
	_, err = c.bvlcExchange(ctx, bbmd, bvlc.Message{
		Function: bvlc.FunctionWriteBroadcastDistributionTable,
		Payload:  payload,
	}, bvlc.FunctionResult, bvlc.ResultWriteBroadcastDistributionTableNAK, "Write-BDT")
	return err
}

// ReadForeignDeviceTable reads the FDT from bbmd.
func (c *Client) ReadForeignDeviceTable(ctx context.Context, bbmd bip.Endpoint) ([]bvlc.FDTEntry, error) {
	msg, err := c.bvlcExchange(ctx, bbmd, bvlc.Message{Function: bvlc.FunctionReadForeignDeviceTable}, bvlc.FunctionReadForeignDeviceTableAck, bvlc.ResultReadForeignDeviceTableNAK, "Read-FDT")
	if err != nil || msg.Function == bvlc.FunctionResult {
		return nil, err
	}
	return bvlc.DecodeFDTEntries(msg.Payload, c.limits)
}

// DeleteForeignDeviceTableEntry deletes one FDT entry on bbmd, which ends the
// broadcasts of that foreign device until it registers again.
// Requires WithNetworkManagementEnabled.
//
// It is sent once, waits and reports a failure as
// WriteBroadcastDistributionTable does.
func (c *Client) DeleteForeignDeviceTableEntry(ctx context.Context, bbmd bip.Endpoint, entry bip.Endpoint) error {
	if !c.cfg.networkManagementEnabled {
		return ErrNetworkManagementDisabled
	}
	payload, err := bvlc.EncodeDeleteFDTEntry(nil, entry)
	if err != nil {
		return err
	}
	_, err = c.bvlcExchange(ctx, bbmd, bvlc.Message{
		Function: bvlc.FunctionDeleteForeignDeviceTableEntry,
		Payload:  payload,
	}, bvlc.FunctionResult, bvlc.ResultDeleteForeignDeviceTableEntryNAK, "Delete-FDT")
	return err
}

func (c *Client) handleBVLCManagement(msg bvlc.Message, from bip.Endpoint) bool {
	switch msg.Function {
	case bvlc.FunctionResult,
		bvlc.FunctionReadBroadcastDistributionTableAck,
		bvlc.FunctionReadForeignDeviceTableAck:
		// A Result that the pending table operation cannot own is the
		// foreign-device registration's, if any (bvlcPending.answers). A
		// Distribute-Broadcast-To-Network-NAK from the BBMD is always the
		// foreign device's: it never answers a table operation (J.2.1.1).
		if !dbtnNAKFrom(c.fd, msg, from) && c.bvlcOps.deliver(msg, from, c.clock.Now()) {
			return true
		}
		if msg.Function == bvlc.FunctionResult && c.fd != nil {
			c.fd.handleResult(msg.ResultCode, from)
			return true
		}
		c.diag.Report(diag.Event{
			Kind:    diag.KindBVLC,
			Message: "unsolicited BVLC management response",
			Fields:  map[string]any{"function": uint8(msg.Function), "from": from.String()},
		})
		return true
	default:
		return false
	}
}

func dbtnNAKFrom(f *fdState, msg bvlc.Message, from bip.Endpoint) bool {
	return f != nil && msg.Function == bvlc.FunctionResult &&
		msg.ResultCode == bvlc.ResultDistributeBroadcastToNetworkNAK && from.Equal(f.bbmd)
}
