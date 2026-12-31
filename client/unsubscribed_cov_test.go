// SPDX-License-Identifier: MIT

package client

import (
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/npdu"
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

var restartedAt = service.DateTime{
	Date: bacnet.Date{Year: 126, Month: 6, Day: 5, Weekday: 5},
	Time: bacnet.Time{Hour: 12, Minute: 30, Second: 15},
}

// restartNote is a device's restart notification (Clause 19.3): process identifier 0, the Device object, Time
// Remaining 0, and System_Status (operational), Time_Of_Device_Restart (a BACnetTimeStamp, dateTime [2]) and
// Last_Restart_Reason (coldstart).
func restartNote(device uint32) service.COVNotification {
	dev := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: device}
	stamp := bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: []bacnet.Element{{
		Context: true, TagNumber: 2, Value: bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: []bacnet.Element{
			{Value: bacnet.DateValue(restartedAt.Date)}, {Value: bacnet.TimeValue(restartedAt.Time)},
		}},
	}}}
	return service.COVNotification{
		ProcessIdentifier: 0, InitiatingDevice: dev, MonitoredObject: dev, TimeRemaining: 0,
		Values: []service.PropertyValue{
			{Property: bacnet.PropertyReference{Identifier: bacnet.PropertySystemStatus}, Value: bacnet.EnumValue(0)},
			{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyTimeOfDeviceRestart}, Value: stamp},
			{Property: bacnet.PropertyReference{Identifier: bacnet.PropertyLastRestartReason}, Value: bacnet.EnumValue(1)},
		},
	}
}

func restartNotification(t *testing.T, device uint32) []byte {
	t.Helper()
	return unconfirmedCOV(t, restartNote(device))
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
	if !d.Restart() || d.Notification.InitiatingDevice.Instance != 1001 || len(d.Notification.Values) != 3 {
		t.Fatalf("delivery %+v", d)
	}
	ts, err := service.DecodeTimeStamp(d.Notification.Values[1].Value.Elements[0])
	if err != nil || ts.Choice != service.TimeStampDateTime || ts.DateTime != restartedAt {
		t.Fatalf("Time_Of_Device_Restart %+v, %v, want %+v", ts, err, restartedAt)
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

// Restart is the notification of Clause 19.3 and no other that a Device object may send without a subscription
// (Clause 13.1.1).
func TestRestartIsTheNotificationOfClause19_3(t *testing.T) {
	without := func(p bacnet.PropertyIdentifier) func(*service.COVNotification) {
		return func(n *service.COVNotification) {
			var kept []service.PropertyValue
			for _, v := range n.Values {
				if v.Property.Identifier != p {
					kept = append(kept, v)
				}
			}
			n.Values = kept
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*service.COVNotification)
		want   bool
	}{
		{"as Clause 19.3 has it", func(*service.COVNotification) {}, true},
		{"values in another order", func(n *service.COVNotification) { n.Values[0], n.Values[2] = n.Values[2], n.Values[0] }, true},
		{"System_Status alone", func(n *service.COVNotification) { n.Values = n.Values[:1] }, false},
		{"without System_Status", without(bacnet.PropertySystemStatus), false},
		{"without Time_Of_Device_Restart", without(bacnet.PropertyTimeOfDeviceRestart), false},
		{"without Last_Restart_Reason", without(bacnet.PropertyLastRestartReason), false},
		{"another device's Device object", func(n *service.COVNotification) { n.MonitoredObject.Instance++ }, false},
		{"another object type", func(n *service.COVNotification) { n.MonitoredObject.Type = bacnet.ObjectTypeAnalogValue }, false},
		{"Time Remaining not 0", func(n *service.COVNotification) { n.TimeRemaining = 60 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := restartNote(12)
			tc.change(&n)
			if got := (UnsubscribedCOVDelivery{Notification: n}).Restart(); got != tc.want {
				t.Fatalf("Restart() = %v, want %v", got, tc.want)
			}
		})
	}
}

// The delivery's Target goes back the way the notification came: to the device itself when a BBMD forwarded it, to
// the router when the device is on another network.
func TestUnsubscribedCOVTargetByPath(t *testing.T) {
	got := make(chan UnsubscribedCOVDelivery, 1)
	env := newVirtualPair(t, WithUnsubscribedCOVHandler(func(d UnsubscribedCOVDelivery) { got <- d }))

	nraw, err := npdu.Append(nil, npdu.NPDU{Version: npdu.Version1, APDU: restartNotification(t, 21)})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: [4]byte{10, 9, 0, 7}, OriginPort: 47808, Payload: nraw})
	if err != nil {
		t.Fatal(err)
	}
	env.ClientTr.Inject(virtual.InboundPacket{Data: frame, ImmediatePeer: env.Peer, ReceivedAt: time.Now()})
	d := waitUnsubscribed(t, got)
	if d.Immediate != env.Peer || d.Origin.String() != "10.9.0.7:47808" || d.Target().Endpoint != d.Origin {
		t.Fatalf("forwarded: origin %v, immediate %v, Target %+v", d.Origin, d.Immediate, d.Target())
	}

	src := bacnet.RemoteStation(2001, bacnet.MustMAC([]byte{5}))
	injectUnicastNPDUWithSource(t, env.ClientTr, env.Peer, time.Now(), npdu.NPDU{Version: npdu.Version1, Source: src, APDU: restartNotification(t, 22)})
	d = waitUnsubscribed(t, got)
	if tgt := d.Target(); tgt.Endpoint != env.Peer || !tgt.Address.Equal(src) {
		t.Fatalf("routed: Target %+v, want %v through %v", tgt, src, env.Peer)
	}
}
