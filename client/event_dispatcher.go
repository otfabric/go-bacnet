// SPDX-License-Identifier: MIT

package client

import (
	"sync"
	"sync/atomic"

	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/internal/group"
)

// EventOverflowPolicy controls dispatcher queue overflow.
type EventOverflowPolicy uint8

const (
	EventOverflowDropNewest EventOverflowPolicy = iota
	EventOverflowDropOldest
)

// EventDispatcherConfig configures an optional asynchronous event dispatcher.
//
// When unset, EventNotificationHandler runs from the client's handler queue,
// one call at a time (see EventNotificationHandler). With Workers=1, delivery order matches enqueue order. Panic recovery is
// always applied. Client.Close stops queueing, lets the workers deliver what
// is queued up to the close timeout (WithCloseTimeout), and then discards
// the rest, counted (Client.Abandoned).
type EventDispatcherConfig struct {
	Workers    int
	BufferSize int
	Overflow   EventOverflowPolicy
	Handler    EventNotificationHandler // required when enabling the dispatcher
}

type eventDispatcher struct {
	cfg       EventDispatcherConfig
	ch        chan EventNotificationDelivery
	diag      diag.Sink
	gr        *group.Group
	mu        sync.Mutex
	closed    bool
	dropped   atomic.Uint64
	closeOnce sync.Once
}

// newEventDispatcher starts the workers as goroutines of gr, the client's,
// so that Client.Close waits for them and bounds that wait.
func newEventDispatcher(cfg EventDispatcherConfig, sink diag.Sink, gr *group.Group) *eventDispatcher {
	if cfg.Workers <= 0 {
		cfg.Workers = 1
	}
	if cfg.BufferSize <= 0 {
		cfg.BufferSize = 128
	}
	d := &eventDispatcher{
		cfg:  cfg,
		ch:   make(chan EventNotificationDelivery, cfg.BufferSize),
		diag: sink,
		gr:   gr,
	}
	for i := 0; i < cfg.Workers; i++ {
		gr.Go(d.loop)
	}
	return d
}

// loop delivers until the queue is closed and empty. Once the client
// abandoned its callbacks, or Close was called from a handler on this
// worker, the handler is no longer called: what is left is discarded,
// counted by the client's group.
func (d *eventDispatcher) loop() {
	for delivery := range d.ch {
		runHandler(d.diag, d.gr, "EventDispatcher handler panic", func() { d.cfg.Handler(delivery) })
	}
}

// publish queues delivery for the workers. An overflow is reported after
// d.mu is released: the diagnostic function and the logger are the
// application's code, and may call Client.Close, which takes d.mu.
func (d *eventDispatcher) publish(delivery EventNotificationDelivery) {
	dropped, total := d.enqueue(delivery)
	if !dropped {
		return
	}
	d.diag.Report(diag.Event{
		Kind:    diag.KindUnexpectedAPDU,
		Message: "EventDispatcher overflow",
		Fields:  map[string]any{"dropped_total": total, "policy": d.cfg.Overflow},
	})
}

// enqueue queues delivery under d.mu, applying the overflow policy, and
// reports whether a delivery was dropped and the drops so far.
func (d *eventDispatcher) enqueue(delivery EventNotificationDelivery) (dropped bool, total uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false, 0
	}
	select {
	case d.ch <- delivery:
		return false, 0
	default:
	}
	total = d.dropped.Add(1)
	switch d.cfg.Overflow {
	case EventOverflowDropOldest:
		select {
		case <-d.ch:
		default:
		}
		select {
		case d.ch <- delivery:
		default:
		}
	case EventOverflowDropNewest:
		// Drop the new delivery.
	}
	return true, total
}

// close stops queueing; the workers end once the queue is empty, and the
// client's Close waits for them.
func (d *eventDispatcher) close() {
	d.closeOnce.Do(func() {
		d.mu.Lock()
		d.closed = true
		close(d.ch)
		d.mu.Unlock()
	})
}

// Dropped returns the number of overflow drops observed.
func (d *eventDispatcher) Dropped() uint64 { return d.dropped.Load() }
