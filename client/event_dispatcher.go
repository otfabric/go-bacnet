// SPDX-License-Identifier: MIT

package client

import (
	"sync"
	"sync/atomic"

	"github.com/otfabric/go-bacnet/internal/diag"
)

// EventOverflowPolicy controls dispatcher queue overflow.
type EventOverflowPolicy uint8

const (
	EventOverflowDropNewest EventOverflowPolicy = iota
	EventOverflowDropOldest
)

// EventDispatcherConfig configures an optional asynchronous event dispatcher.
//
// When unset, EventNotificationHandler remains synchronous on the receive path.
// With Workers=1, delivery order matches enqueue order. Panic recovery is
// always applied. Close drains or abandons the queue and stops workers.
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
	wg        sync.WaitGroup
	mu        sync.Mutex
	closed    bool
	dropped   atomic.Uint64
	closeOnce sync.Once
}

func newEventDispatcher(cfg EventDispatcherConfig, sink diag.Sink) *eventDispatcher {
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
	}
	for i := 0; i < cfg.Workers; i++ {
		d.wg.Add(1)
		go d.loop()
	}
	return d
}

func (d *eventDispatcher) loop() {
	defer d.wg.Done()
	for delivery := range d.ch {
		if d.cfg.Handler != nil {
			runHandler(d.diag, "EventDispatcher handler panic", func() { d.cfg.Handler(delivery) })
		}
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

func (d *eventDispatcher) close() {
	d.closeOnce.Do(func() {
		d.mu.Lock()
		d.closed = true
		close(d.ch)
		d.mu.Unlock()
		d.wg.Wait()
	})
}

// Dropped returns the number of overflow drops observed.
func (d *eventDispatcher) Dropped() uint64 { return d.dropped.Load() }
