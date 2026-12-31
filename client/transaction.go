// SPDX-License-Identifier: MIT

package client

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bip"
)

// RetransmitPolicy controls exact-APDU retransmission within one transaction.
type RetransmitPolicy int

const (
	// RetransmitEnabled repeats an unanswered request after each APDU
	// timeout, as often as WithTransactionOptions says, if the service is
	// safe to repeat (ConfirmedServicePolicy.RetransmitSafe). It is the zero
	// value and cannot be told from a policy left out, so InvokeConfirmed
	// never repeats another request for it.
	RetransmitEnabled RetransmitPolicy = iota
	// RetransmitDisabled sends the request once.
	RetransmitDisabled
)

// DefaultRetransmitPolicy returns per-service exact-APDU retransmission defaults
// from the confirmed-service policy registry.
func DefaultRetransmitPolicy(serviceChoice uint8) RetransmitPolicy {
	p, ok := ConfirmedServicePolicyFor(serviceChoice)
	if !ok || !p.RetransmitSafe {
		return RetransmitDisabled
	}
	return RetransmitEnabled
}

type txPhase uint8

const (
	txAwaitingInitial txPhase = iota
	txReceivingSegments
	txSendingSegments
)

type pendingTx struct {
	invokeID    uint8
	service     uint8
	opts        confirmedOpts
	address     bacnet.Address
	origin      bip.Endpoint
	immediate   bip.Endpoint
	encodedAPDU []byte
	retriesLeft int
	result      chan txResult
	timer       interface {
		Stop() bool
		Reset(d time.Duration) bool
	}
	// sent is set by the requesting goroutine and read by Close (abortAll).
	sent atomic.Bool
	// allSent is set once the last APDU of the request was handed to Send.
	allSent atomic.Bool
	// ended is closed when the transaction ends (complete, abortAll).
	ended chan struct{}
	phase txPhase
}

// failure is what a request that ends for a local cause (timeout,
// cancellation, Close, a failed send or an unusable segment) returns: once it
// was sent, the outcome of a side-effecting request is unknown.
func (tx *pendingTx) failure(cause error) error {
	return tx.opts.maybeUnknown(tx.service, cause, tx.sent.Load())
}

type txResult struct {
	pdu apdu.PDU
	src packetSource
	err error
	// failed: err is a failure found outside the requesting goroutine;
	// aborted: err is the device's Abort. Whether the outcome is unknown then
	// depends on what was sent, which complete looks up as it ends the
	// transaction.
	failed, aborted bool
}

type txManager struct {
	mu         sync.Mutex
	nextID     uint8
	inUse      map[uint8]*pendingTx
	reserved   map[uint8]struct{}  // allocated, not yet registered
	quarantine map[uint8]time.Time // invoke ID -> reusable after
	max        int
	clockNow   func() time.Time
}

func newTxManager(max int, now func() time.Time) *txManager {
	if max <= 0 || max > 255 {
		max = 255
	}
	return &txManager{
		inUse:      make(map[uint8]*pendingTx),
		reserved:   make(map[uint8]struct{}),
		quarantine: make(map[uint8]time.Time),
		max:        max,
		clockNow:   now,
	}
}

// tryAllocLocked reserves a free invoke ID. The reservation counts against
// capacity and is skipped by later allocations until register claims it, so
// concurrent requests can never be handed the same ID.
func (m *txManager) tryAllocLocked() (uint8, bool) {
	if len(m.inUse)+len(m.reserved) >= m.max {
		return 0, false
	}
	now := m.clockNow()
	for range 256 {
		id := m.nextID
		m.nextID++
		if _, used := m.inUse[id]; used {
			continue
		}
		if _, held := m.reserved[id]; held {
			continue
		}
		if until, q := m.quarantine[id]; q && now.Before(until) {
			continue
		}
		delete(m.quarantine, id)
		m.reserved[id] = struct{}{}
		return id, true
	}
	return 0, false
}

func (m *txManager) register(tx *pendingTx) {
	m.mu.Lock()
	delete(m.reserved, tx.invokeID)
	m.inUse[tx.invokeID] = tx
	m.mu.Unlock()
}

// markSent records that an APDU of tx is about to be sent, last for the one
// that completes the request. It reports false, and nothing may be sent, when
// the transaction has ended: under the lock of complete, so that a request
// goes out neither after its caller was told how it ended nor unnoticed by
// that answer.
func (m *txManager) markSent(tx *pendingTx, last bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inUse[tx.invokeID] != tx {
		return false
	}
	tx.sent.Store(true)
	if last {
		tx.allSent.Store(true)
	}
	return true
}

// complete publishes a terminal outcome if this caller wins the race.
// Returns true when this call removed the pending transaction.
// Losers must consume the already-published result from the transaction channel.
// A later transaction with the same invoke ID is not ended.
func (m *txManager) complete(tx *pendingTx, res txResult, quarantine time.Duration) bool {
	m.mu.Lock()
	ok := m.inUse[tx.invokeID] == tx
	if ok {
		delete(m.inUse, tx.invokeID)
		if quarantine > 0 {
			m.quarantine[tx.invokeID] = m.clockNow().Add(quarantine)
		}
		// A device aborts also after it carried the request out, in full or in
		// part, and no reason says that it did not. Before the last segment
		// was sent it had nothing to carry out.
		if res.failed || res.aborted && tx.allSent.Load() {
			res.err = tx.failure(res.err)
		}
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	if tx.timer != nil {
		tx.timer.Stop()
	}
	select {
	case tx.result <- res:
	default:
	}
	tx.end()
	return true
}

// end tells the segment sender that the transaction ended. Whoever takes tx
// out of inUse calls it, once.
func (tx *pendingTx) end() {
	if tx.ended != nil {
		close(tx.ended)
	}
}

// enterSegmented stops the APDU timer and disables retransmission for the
// remainder of the transaction. Returns false if the transaction is gone.
func (m *txManager) enterSegmented(invokeID uint8) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, ok := m.inUse[invokeID]
	if !ok {
		return false
	}
	tx.phase = txReceivingSegments
	tx.retriesLeft = 0
	if tx.timer != nil {
		tx.timer.Stop()
	}
	return true
}

// enterSendingSegments marks segmented confirmed-request transmission. The
// APDU timer is stopped; the segment sender owns segment timeouts.
func (m *txManager) enterSendingSegments(invokeID uint8) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, ok := m.inUse[invokeID]
	if !ok {
		return false
	}
	tx.phase = txSendingSegments
	tx.retriesLeft = 0
	if tx.timer != nil {
		tx.timer.Stop()
	}
	return true
}

// enterAwaitingResponse resumes waiting for the service response after the
// last request segment was acknowledged.
func (m *txManager) enterAwaitingResponse(invokeID uint8, d time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, ok := m.inUse[invokeID]
	if !ok {
		return false
	}
	tx.phase = txAwaitingInitial
	if tx.timer != nil && d > 0 {
		tx.timer.Reset(d)
	}
	return true
}

type timeoutAction uint8

const (
	timeoutGone timeoutAction = iota
	timeoutIgnoreSegmented
	timeoutRetransmit
	timeoutFail
)

// onTimeout decides the APDU-timer outcome under the manager mutex so phase
// and retriesLeft cannot race with enterSegmented.
func (m *txManager) onTimeout(invokeID uint8, retransmitAllowed bool) timeoutAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, ok := m.inUse[invokeID]
	if !ok {
		return timeoutGone
	}
	if tx.phase == txReceivingSegments || tx.phase == txSendingSegments {
		return timeoutIgnoreSegmented
	}
	if retransmitAllowed && tx.retriesLeft > 0 {
		tx.retriesLeft--
		return timeoutRetransmit
	}
	return timeoutFail
}

func (m *txManager) phase(invokeID uint8) (txPhase, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx, ok := m.inUse[invokeID]
	if !ok {
		return 0, false
	}
	return tx.phase, true
}

func (m *txManager) lookup(invokeID uint8) *pendingTx {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inUse[invokeID]
}

func (m *txManager) matchSource(tx *pendingTx, src packetSource) bool {
	return matchTargetSource(Target{
		Address:  tx.address,
		Endpoint: tx.immediate,
		Origin:   tx.origin,
	}, src)
}

func (m *txManager) abortAll(err error) {
	m.mu.Lock()
	pending := make([]*pendingTx, 0, len(m.inUse))
	for _, tx := range m.inUse {
		pending = append(pending, tx)
	}
	m.inUse = make(map[uint8]*pendingTx)
	m.mu.Unlock()
	for _, tx := range pending {
		if tx.timer != nil {
			tx.timer.Stop()
		}
		select {
		case tx.result <- txResult{err: tx.failure(err)}:
		default:
		}
		tx.end()
	}
}
