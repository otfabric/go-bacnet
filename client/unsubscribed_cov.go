// SPDX-License-Identifier: MIT

package client

import (
	"slices"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/service"
)

// UnsubscribedCOVDelivery is an unsubscribed COV notification: an
// UnconfirmedCOVNotification whose 'Subscriber Process Identifier' is 0
// (Clause 13.1.1), sent without a subscription. A device's restart
// notification is one (Clause 19.3): its 'Monitored Object Identifier' is the
// Device object, its 'Time Remaining' 0, and its values System_Status,
// Time_Of_Device_Restart and Last_Restart_Reason.
type UnsubscribedCOVDelivery struct {
	Notification service.COVNotification
	// Address is the sender's BACnet address: its network and station
	// address behind a router, else its B/IP address on the local network.
	Address bacnet.Address
	// Origin is the B/IP node that sent the notification (the
	// Forwarded-NPDU's origin when a BBMD forwarded it); Immediate is the
	// node the datagram came from (a router or a BBMD, else Origin).
	Origin    bip.Endpoint
	Immediate bip.Endpoint
	// LostBefore is the number of handler calls the client dropped, because
	// their queue was full or the client was closed, just before this one
	// (see Client.ObservationsDropped).
	LostBefore uint64
}

// Restart reports whether the notification is a device restart notification
// as Clause 19.3 defines it: the initiating device's own Device object
// monitored, Time Remaining 0, and System_Status, Time_Of_Device_Restart and
// Last_Restart_Reason among the values. Any object, a Device object too, may
// send other properties without a subscription (Clause 13.1.1): those are no
// restart.
//
// A device sends it once its restart is complete. The notification is not
// authenticated: any node on the network can send one.
func (d UnsubscribedCOVDelivery) Restart() bool {
	n := d.Notification
	if n.MonitoredObject.Type != bacnet.ObjectTypeDevice || n.MonitoredObject != n.InitiatingDevice || n.TimeRemaining != 0 {
		return false
	}
	has := func(p bacnet.PropertyIdentifier) bool {
		return slices.ContainsFunc(n.Values, func(v service.PropertyValue) bool { return v.Property.Identifier == p })
	}
	return has(bacnet.PropertySystemStatus) && has(bacnet.PropertyTimeOfDeviceRestart) && has(bacnet.PropertyLastRestartReason)
}

// Target addresses the sender over the path its notification came on, as
// DeviceObservation.Target does.
func (d UnsubscribedCOVDelivery) Target() Target {
	return pathTarget(d.Address, d.Origin, d.Immediate)
}

// UnsubscribedCOVHandler receives unsubscribed COV notifications.
//
// The handler runs on a goroutine of its own, never on the receive loop,
// queued together with the EventNotification and Who-Am-I handlers' calls
// (see EventNotificationHandler for the bound, the order and LostBefore). A
// handler that blocks delays only the calls queued behind it; it may call
// the Client's methods, Close included. Handler panics are recovered and
// reported.
type UnsubscribedCOVHandler func(UnsubscribedCOVDelivery)

// WithUnsubscribedCOVHandler registers a handler for unsubscribed COV
// notifications (Clause 13.1.1), a device's restart notification among them
// (Clause 19.3). Nil disables the handler; without one they are ignored, as
// no subscription has process identifier 0. An unsubscribed
// UnconfirmedCOVNotificationMultiple (Clause 13.1.2) is not delivered.
func WithUnsubscribedCOVHandler(h UnsubscribedCOVHandler) Option {
	return func(c *config) { c.unsubscribedCOVHandler = h }
}

// SetUnsubscribedCOVHandler installs or clears the unsubscribed COV
// notification handler. It may be called concurrently with reception.
func (c *Client) SetUnsubscribedCOVHandler(h UnsubscribedCOVHandler) {
	c.eventMu.Lock()
	c.unsubscribedCOVHandler = h
	c.eventMu.Unlock()
}

func (c *Client) deliverUnsubscribedCOV(note service.COVNotification, src packetSource) {
	c.eventMu.Lock()
	h := c.unsubscribedCOVHandler
	c.eventMu.Unlock()
	if h == nil {
		return
	}
	d := UnsubscribedCOVDelivery{Notification: note, Address: src.bacnetAddress, Origin: src.origin, Immediate: src.immediate}
	c.queueHandler("unsubscribed COV handler", func(lostBefore uint64) {
		d.LostBefore = lostBefore
		c.runHandler("unsubscribed COV handler panic", func() { h(d) })
	})
}
