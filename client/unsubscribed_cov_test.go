// SPDX-License-Identifier: MIT

package client

import (
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/service"
)

func unconfirmedCOV(t *testing.T, note service.COVNotification) []byte {
	t.Helper()
	payload, err := service.EncodeCOVNotification(note)
	if err != nil {
		t.Fatal(err)
	}
	return apdu.AppendUnconfirmedRequest(nil, apdu.UnconfirmedRequest{ServiceChoice: apdu.ServiceUnconfirmedCOV, Payload: payload})
}

// restartNotification is a device's restart notification (Clause 19.3): process identifier 0, the Device object, Time
// Remaining 0; of its values System_Status (operational) and Last_Restart_Reason (coldstart).
func restartNotification(t *testing.T, device uint32) []byte {
	dev := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: device}
	return unconfirmedCOV(t, service.COVNotification{
		ProcessIdentifier: 0, InitiatingDevice: dev, MonitoredObject: dev, TimeRemaining: 0,
		Values: []service.PropertyValue{
			{Property: bacnet.PropertyReference{Identifier: bacnet.PropertySystemStatus}, Value: bacnet.EnumValue(0)},
			{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyIdentifier(196)}, Value: bacnet.EnumValue(1)},
		},
	})
}

func waitUnsubscribed(t *testing.T, got <-chan UnsubscribedCOVDelivery) UnsubscribedCOVDelivery {
	t.Helper()
	select {
	case d := <-got:
		return d
	case <-time.After(time.Second):
		t.Fatal("no unsubscribed COV notification delivered")
	}
	return UnsubscribedCOVDelivery{}
}

func TestARestartNotificationReachesTheHandler(t *testing.T) {
	got := make(chan UnsubscribedCOVDelivery, 4)
	env := newVirtualPair(t, WithUnsubscribedCOVHandler(func(d UnsubscribedCOVDelivery) { got <- d }))

	// Broadcast on the local network, the default of Restart_Notification_Recipients (Clause 12.11.42).
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), restartNotification(t, 1001))
	d := waitUnsubscribed(t, got)
	if !d.Restart() || d.Notification.InitiatingDevice.Instance != 1001 || len(d.Notification.Values) != 2 {
		t.Fatalf("delivery %+v", d)
	}
	if !d.Address.Equal(env.Target.Address) || d.Immediate != env.Peer {
		t.Fatalf("from %v via %v, want %v via %v", d.Address, d.Immediate, env.Target.Address, env.Peer)
	}
	if tgt := d.Target(); tgt.Endpoint != env.Peer {
		t.Fatalf("Target %+v, want the sender %v", tgt, env.Peer)
	}

	// Another object's unsubscribed notification (Clause 13.1.1) is delivered too, and is no restart.
	av := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeAnalogValue, Instance: 3}
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), unconfirmedCOV(t, service.COVNotification{
		InitiatingDevice: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 1001}, MonitoredObject: av,
		Values: []service.PropertyValue{{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}, Value: bacnet.RealValue(1.5)}},
	}))
	if d := waitUnsubscribed(t, got); d.Restart() || d.Notification.MonitoredObject != av {
		t.Fatalf("an analog value's unsubscribed notification: %+v", d)
	}

	// A notification of a subscription (process identifier not 0) is not the handler's.
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), unconfirmedCOV(t, service.COVNotification{
		ProcessIdentifier: 7, InitiatingDevice: bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: 1001}, MonitoredObject: av, TimeRemaining: 60,
		Values: []service.PropertyValue{{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyPresentValue}, Value: bacnet.RealValue(2)}},
	}))
	select {
	case d := <-got:
		t.Fatalf("a subscribed notification reached the unsubscribed handler: %+v", d)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestUnsubscribedCOVWithoutAHandlerOrSetLater(t *testing.T) {
	seen := make(chan WhoAmIDelivery, 1)
	env := newVirtualPair(t, WithWhoAmIHandler(func(d WhoAmIDelivery) { seen <- d }))
	// Without a handler it is ignored: the Who-Am-I behind it shows the receive loop has passed it.
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), restartNotification(t, 5))
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), whoAmIRequest(t))
	waitWhoAmI(t, seen)

	got := make(chan UnsubscribedCOVDelivery, 2)
	env.Client.SetUnsubscribedCOVHandler(func(d UnsubscribedCOVDelivery) { got <- d })
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), restartNotification(t, 6))
	if d := waitUnsubscribed(t, got); d.Notification.InitiatingDevice.Instance != 6 {
		t.Fatalf("delivery %+v", d)
	}
	env.Client.SetUnsubscribedCOVHandler(nil)
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), restartNotification(t, 7))
	select {
	case d := <-got:
		t.Fatalf("delivered after the handler was cleared: %+v", d)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAPanickingUnsubscribedCOVHandler(t *testing.T) {
	got := make(chan UnsubscribedCOVDelivery, 2)
	calls := 0
	env := newVirtualPair(t, WithUnsubscribedCOVHandler(func(d UnsubscribedCOVDelivery) {
		calls++ // the client calls the handler from one goroutine at a time
		if calls == 1 {
			panic("handler fault")
		}
		got <- d
	}))
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), restartNotification(t, 8))
	injectBroadcastNPDU(t, env.ClientTr, env.Peer, time.Now(), restartNotification(t, 9))
	if d := waitUnsubscribed(t, got); d.Notification.InitiatingDevice.Instance != 9 {
		t.Fatalf("after a panic: %+v", d)
	}
}
