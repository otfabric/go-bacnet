// SPDX-License-Identifier: MIT

package client

import (
	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/diag"
	"github.com/otfabric/go-bacnet/service"
)

// EventNotificationDelivery is an inbound EventNotification plus source metadata.
type EventNotificationDelivery struct {
	Notification service.EventNotification
	Confirmed    bool
	Address      bacnet.Address
	Origin       bip.Endpoint
	Immediate    bip.Endpoint
	// LostBefore is the number of EventNotification, Who-Am-I and
	// unsubscribed COV handler calls the client dropped, because their queue was full or the client
	// was closed, just before this one (see Client.ObservationsDropped).
	// It is 0 for a delivery of the event dispatcher or the event stream,
	// which count their own (EventDispatcher.Dropped, EventStreamEvent.Gap).
	LostBefore uint64
}

// EventNotificationHandler receives decoded EventNotifications.
//
// Confirmed notifications are SimpleACK'd before the handler is invoked.
// Without an event dispatcher (WithEventDispatcher) the handler runs on a
// goroutine of its own, never on the receive loop: the client queues each
// delivery, together with the Who-Am-I and unsubscribed COV handlers',
// without waiting, and
// delivers them one at a time in the order they arrived. The queue holds
// 256 deliveries; one that does not fit, or that arrives once the client is
// closed, is dropped and counted (Client.ObservationsDropped), and the next
// one delivered carries the number dropped just before it (LostBefore). A
// handler that blocks delays only the deliveries queued behind it; it may
// call the Client's methods, Close included. Handler panics are recovered
// and reported.
type EventNotificationHandler func(EventNotificationDelivery)

// SetEventNotificationHandler installs or clears the inbound EventNotification
// handler. It may be called concurrently with reception.
func (c *Client) SetEventNotificationHandler(h EventNotificationHandler) {
	c.eventMu.Lock()
	c.eventHandler = h
	c.eventMu.Unlock()
}

func (c *Client) deliverEventNotification(note service.EventNotification, confirmed bool, src packetSource) {
	d := EventNotificationDelivery{
		Notification: note,
		Confirmed:    confirmed,
		Address:      src.bacnetAddress,
		Origin:       src.origin,
		Immediate:    src.immediate,
	}
	c.eventMu.Lock()
	h := c.eventHandler
	stream := c.eventStream
	dispatcher := c.eventDispatcher
	c.eventMu.Unlock()
	if stream != nil {
		stream.publish(d)
	}
	if dispatcher != nil {
		dispatcher.publish(d)
		return
	}
	if h == nil {
		return
	}
	c.queueHandler("EventNotification handler", func(lostBefore uint64) {
		d.LostBefore = lostBefore
		c.runHandler("EventNotification handler panic", func() { h(d) })
	})
}

// queueHandler queues a call of the application's handler named name on the
// handlers lane; one that does not fit is dropped, counted and reported.
func (c *Client) queueHandler(name string, fn func(lostBefore uint64)) {
	if c.handlers.Submit(fn) {
		return
	}
	c.diag.Report(diag.Event{Kind: diag.KindQueueDrop, Message: name + " call dropped", Fields: map[string]any{"dropped_total": c.handlers.Dropped()}})
}
