// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"net/netip"
	"sync"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/clock"
	"github.com/otfabric/go-bacnet/internal/diag"
)

// requester sends the server's own confirmed requests (Confirmed COV and
// Event notifications) and matches their answers (clause 5.4.4). Requests
// are never segmented; a notification that does not fit is not sent.
//
// The 256 invoke IDs are one pool for all destinations. One destination
// holds at most RecipientLimits.PendingPerDestination of them at a time
// (WithRecipientLimits), so that a destination that does not answer leaves
// the rest of the pool to the others; what happens to a request beyond that
// is the caller's choice (invoke). How many destinations there are is the
// peers' choice, though: the stations behind one router, or the ports of
// one address, are one each. COV notifications therefore hold at most
// maxCOVInvokeIDs together, and the rest is there for event notifications,
// whose recipients are in the Recipient_Lists: the application's, and those
// of the peers it lets write them. Those of one B/IP address (sourceOf)
// hold at most maxCOVInvokeIDsPerAddress, so that one that does not answer
// leaves some to the subscribers at others. All stations behind a router,
// and all devices a BBMD forwards for, have its address: those share that
// bound, and wait while others of them that do not answer use it up.
//
// An ID whose request ended with an answer perhaps still on its way is not
// used for the same station within one APDU timeout (allocateLocked).
type requester struct {
	s       *Server
	mu      sync.Mutex
	next    uint8
	pending map[uint8]*pendingReq
	dests   map[string]*destination
	// recent holds, by invoke ID, the requests that ended lately with an
	// answer perhaps still on its way, the one that ended first in front.
	recent [256][]endedReq
	// covHeld counts the COV notifications admitted, covBy those of one
	// address, and waiting are those that wait to be (*waiter), the one
	// that came first in front.
	covHeld int
	covBy   map[netip.Prefix]int
	waiting list.List
}

// waiter is a COV notification that waits to be admitted. It holds nothing.
type waiter struct {
	d     *destination
	from  netip.Prefix
	ready chan struct{} // closed once it is admitted
}

// endedReq is a request that ended at at while an answer to it may still
// arrive: it timed out, was cancelled, or was sent more than once.
type endedReq struct {
	to   bip.Endpoint
	dest bacnet.Address // as in pendingReq
	at   time.Time
}

// maxRecent bounds the ended requests kept of one invoke ID: as many
// stations at a time do not get it.
const maxRecent = 8

// eventInvokeIDs is how many of the 256 invoke IDs COV notifications leave
// free for event notifications; maxCOVInvokeIDs is what they may hold, and
// maxCOVInvokeIDsPerAddress what those to one B/IP address may: 32 are left
// to the subscribers at other addresses.
const (
	eventInvokeIDs            = 32
	maxCOVInvokeIDs           = 256 - eventInvokeIDs
	maxCOVInvokeIDsPerAddress = maxCOVInvokeIDs - 32
)

// maxPendingPerDestination is the default of
// RecipientLimits.PendingPerDestination: the confirmed requests of the
// server that wait for an answer from one destination.
const maxPendingPerDestination = 8

// destination is the share of one destination in the requester: held counts
// its requests in flight, users those and the ones that wait (the entry is
// removed with the last one).
type destination struct {
	key         string
	held, users int
}

type pendingReq struct {
	to   bip.Endpoint
	dest bacnet.Address // the remote station (remoteStation); zero for the node itself
	svc  uint8
	ch   chan apdu.PDU
}

var (
	errNoInvokeID      = errors.New("server: no free invoke ID")
	errDestinationBusy = errors.New("server: too many requests pending for the destination")
)

func newRequester(s *Server) *requester {
	return &requester{s: s, pending: make(map[uint8]*pendingReq), dests: make(map[string]*destination), covBy: make(map[netip.Prefix]int)}
}

// admit takes what a request needs before it gets an invoke ID: a place of
// its destination and, for a COV notification (cov), one of the IDs those
// may hold, in all and of its address. A COV notification waits until it
// gets all of them at once or ctx ends, and holds none while it waits, so
// that it takes nothing from a request that needs only the others; an event
// notification that finds its destination full is errDestinationBusy. The
// returned function gives everything back.
func (r *requester) admit(ctx context.Context, to bip.Endpoint, dest bacnet.Address, cov bool) (release func(), err error) {
	key := to.String() + "|" + dest.String()
	from := sourceOf(to.Addr)
	r.mu.Lock()
	defer r.mu.Unlock()
	d := r.dests[key]
	if d == nil {
		d = &destination{key: key}
		r.dests[key] = d
	}
	d.users++
	release = func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.releaseLocked(d, from, cov)
	}
	if r.admitLocked(d, from, cov) {
		return release, nil
	}
	if !cov {
		r.leaveLocked(d)
		return nil, errDestinationBusy
	}
	w := &waiter{d: d, from: from, ready: make(chan struct{})}
	at := r.waiting.PushBack(w)
	r.mu.Unlock()
	select {
	case <-w.ready:
	case <-ctx.Done():
	}
	r.mu.Lock()
	select {
	case <-w.ready: // perhaps as ctx ended: the caller finds out
		return release, nil
	default:
	}
	r.waiting.Remove(at)
	r.leaveLocked(d)
	return nil, ctx.Err()
}

// admitLocked admits a request if what it needs is free.
func (r *requester) admitLocked(d *destination, from netip.Prefix, cov bool) bool {
	if d.held >= r.s.cfg.recipLimits.PendingPerDestination ||
		cov && (r.covHeld >= maxCOVInvokeIDs || r.covBy[from] >= maxCOVInvokeIDsPerAddress) {
		return false
	}
	d.held++
	if cov {
		r.covHeld++
		r.covBy[from]++
	}
	return true
}

// releaseLocked gives back what a request held, and admits the first
// waiting COV notification that can be now. One at most can: before, each
// lacked something of which one more is free now.
func (r *requester) releaseLocked(d *destination, from netip.Prefix, cov bool) {
	d.held--
	r.leaveLocked(d)
	if cov {
		r.covHeld--
		if r.covBy[from]--; r.covBy[from] == 0 {
			delete(r.covBy, from)
		}
	}
	for at := r.waiting.Front(); at != nil && r.covHeld < maxCOVInvokeIDs; at = at.Next() {
		if w := at.Value.(*waiter); r.admitLocked(w.d, w.from, true) {
			r.waiting.Remove(at)
			close(w.ready)
			return
		}
	}
}

// leaveLocked removes d with the last request that uses it.
func (r *requester) leaveLocked(d *destination) {
	if d.users--; d.users == 0 {
		delete(r.dests, d.key)
	}
}

// invoke sends a confirmed request and waits for its answer, retrying on
// timeout. A SimpleACK returns nil; Error, Reject and Abort are returned
// as the client package's error types.
//
// cov says that it is a COV notification, one of a bounded number: it waits
// for its turn while its destination has
// RecipientLimits.PendingPerDestination requests waiting for an answer, or
// COV notifications hold the invoke IDs they may (admit). An event
// notification, whose number the peers drive, returns errDestinationBusy at
// once instead.
func (r *requester) invoke(ctx context.Context, to bip.Endpoint, dest bacnet.Address, svc uint8, payload []byte, cov bool) error {
	release, err := r.admit(ctx, to, dest, cov)
	if err != nil {
		return err
	}
	defer release()
	_, err = r.request(ctx, to, dest, svc, payload, r.s.cfg.retries)
	return err
}

// request is invoke without a place of the destination, for a caller that
// bounds its requests itself, and returns the acknowledgement.
func (r *requester) request(ctx context.Context, to bip.Endpoint, dest bacnet.Address, svc uint8, payload []byte, retries int) (apdu.PDU, error) {
	s := r.s
	r.mu.Lock()
	station := remoteStation(dest)
	id, found := r.allocateLocked(to, station)
	if !found {
		r.mu.Unlock()
		return apdu.PDU{}, errNoInvokeID
	}
	pr := &pendingReq{to: to, dest: station, svc: svc, ch: make(chan apdu.PDU, 1)}
	r.pending[id] = pr
	r.mu.Unlock()
	late := false // an answer may still arrive once this returned
	defer func() {
		r.mu.Lock()
		delete(r.pending, id)
		if late {
			r.endedLocked(id, pr)
		}
		r.mu.Unlock()
	}()

	code, _ := apdu.EncodeMaxAPDUSize(s.cfg.maxAPDU)
	frame := apdu.AppendConfirmedRequest(nil, apdu.ConfirmedRequest{
		MaxAPDU: uint8(code), InvokeID: id, ServiceChoice: svc, Payload: payload,
	})
	for attempt := 0; attempt <= retries; attempt++ {
		late = true
		sctx, cancel := clock.ContextWithTimeout(ctx, s.clock, s.cfg.apduTimeout)
		if err := s.sendAPDU(sctx, to, false, dest, true, frame); err != nil {
			cancel()
			return apdu.PDU{}, err
		}
		select {
		case <-ctx.Done():
			cancel()
			return apdu.PDU{}, ctx.Err()
		case pdu := <-pr.ch:
			cancel()
			late = attempt > 0 // each transmission may be answered
			return pdu, responseError(pdu, id)
		case <-sctx.Done():
			cancel()
		}
	}
	return apdu.PDU{}, bacnet.ErrTimeout
}

// allocateLocked returns the invoke ID for a request to the station dest at
// to: the next one that no request holds and that no request to the same
// station gave back within one APDU timeout with an answer perhaps still on
// its way, which would complete this one. Other stations, also those behind
// the same router, are not kept from it: an answer is matched by the
// station (response). When every free ID is such a one, the ID given back
// longest ago is used: a request that a late answer may complete is better
// than none. An ID with which requests to more than maxRecent stations ended
// meanwhile is not kept from the first of them. ok is false when requests hold every ID.
func (r *requester) allocateLocked(to bip.Endpoint, dest bacnet.Address) (id uint8, ok bool) {
	expired := r.s.clock.Now().Add(-r.s.cfg.apduTimeout)
	var oldest time.Time
	for i := range 256 {
		cand := r.next + uint8(i)
		if _, used := r.pending[cand]; used {
			continue
		}
		at, recent := r.endedAtLocked(cand, to, dest, expired)
		if !recent {
			r.next = cand + 1
			return cand, true
		}
		if !ok || at.Before(oldest) {
			id, oldest, ok = cand, at, true
		}
	}
	if ok {
		r.next = id + 1
	}
	return id, ok
}

// endedAtLocked reports when a request with id to the station dest at to
// ended last, if that was after expired. It drops what ended before.
func (r *requester) endedAtLocked(id uint8, to bip.Endpoint, dest bacnet.Address, expired time.Time) (at time.Time, ok bool) {
	list := r.recent[id]
	for len(list) > 0 && !list[0].at.After(expired) {
		list = list[1:]
	}
	if len(list) == 0 {
		list = nil
	}
	r.recent[id] = list
	for _, e := range list {
		if e.dest == dest && e.to.Equal(to) {
			at, ok = e.at, true
		}
	}
	return at, ok
}

// endedLocked records that pr, with id, ended while an answer to it may
// still arrive. The oldest record of id makes room for it.
func (r *requester) endedLocked(id uint8, pr *pendingReq) {
	list := r.recent[id]
	if len(list) >= maxRecent {
		list = list[1:]
	}
	r.recent[id] = append(list, endedReq{to: pr.to, dest: pr.dest, at: r.s.clock.Now()})
}

func responseError(pdu apdu.PDU, id uint8) error {
	switch pdu.Type {
	case apdu.TypeSimpleACK, apdu.TypeComplexACK:
		return nil
	case apdu.TypeError:
		class, code, err := apdu.DecodeErrorClassCode(pdu.Error.Payload, bacnet.DefaultDecodeLimits())
		if err != nil {
			return err
		}
		return &bacnet.ErrorResponse{InvokeID: id, Service: pdu.Error.ServiceChoice, Class: class, Code: code}
	case apdu.TypeReject:
		return &bacnet.RejectError{InvokeID: id, Reason: pdu.Reject.Reason}
	default:
		return &bacnet.AbortError{InvokeID: id, Server: pdu.Abort.Server, Reason: pdu.Abort.Reason}
	}
}

// response delivers an answer to a pending request (receive loop). An
// answer completes the request it belongs to: same invoke ID, from the
// node the request went to and the station behind it, if it went to one (the
// SNET/SADR of the answer is the request's DNET/DADR), and, for the PDUs
// that name a service (ACKs and Error), for the service that was requested.
// Any other is dropped and reported (a late answer is one for no pending
// request); one that arrived as a broadcast is only dropped.
func (r *requester) response(pdu apdu.PDU, p peer) {
	var id, svc uint8
	named := true
	switch pdu.Type {
	case apdu.TypeSimpleACK:
		id, svc = pdu.SimpleACK.InvokeID, pdu.SimpleACK.ServiceChoice
	case apdu.TypeComplexACK:
		id, svc = pdu.ComplexACK.InvokeID, pdu.ComplexACK.ServiceChoice
	case apdu.TypeError:
		id, svc = pdu.Error.InvokeID, pdu.Error.ServiceChoice
	case apdu.TypeReject:
		id, named = pdu.Reject.InvokeID, false
	case apdu.TypeAbort:
		id, named = pdu.Abort.InvokeID, false
	default:
		return
	}
	r.mu.Lock()
	pr, ok := r.pending[id]
	r.mu.Unlock()
	if p.broadcast {
		return
	}
	if !ok {
		r.s.report(diag.KindUnknownInvokeID, "answer for no pending request dropped", map[string]any{"invoke_id": id, "from": p.immediate.String(), "source": p.source.String()})
		return
	}
	if !pr.to.Equal(p.immediate) || pr.dest != remoteStation(p.source) {
		r.s.report(diag.KindWrongSource, "answer from another station than the pending request went to dropped", map[string]any{"invoke_id": id, "from": p.immediate.String(), "source": p.source.String()})
		return
	}
	if named && svc != pr.svc {
		r.s.report(diag.KindWrongService, "answer for another service than the pending request dropped", map[string]any{"invoke_id": id, "service": svc, "from": p.immediate.String()})
		return
	}
	// The transport's buffer is not kept: the waiting goroutine decodes it.
	switch pdu.Type {
	case apdu.TypeComplexACK:
		ack := *pdu.ComplexACK
		ack.Payload = bytes.Clone(ack.Payload)
		pdu.ComplexACK = &ack
	case apdu.TypeError:
		e := *pdu.Error
		e.Payload = bytes.Clone(e.Payload)
		pdu.Error = &e
	default:
	}
	select {
	case pr.ch <- pdu:
	default:
	}
}

// remoteStation returns a when it is a station on a remote network, else
// the zero address: a request to the node itself has no address or its
// LocalStation, and the answer of that node none.
func remoteStation(a bacnet.Address) bacnet.Address {
	if a.Scope() == bacnet.AddressRemoteStation {
		return a
	}
	return bacnet.Address{}
}

// async runs fn on its own goroutine, which Close waits for. Nothing is
// started once Close has begun.
func (r *requester) async(fn func()) {
	r.s.spawn(fn)
}
