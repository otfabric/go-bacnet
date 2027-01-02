# go-bacnet Releases

## v0.32.0

**Date:** 2027-01-02
**Previous release:** v0.31.0

Requires **Go 1.26+**. A minor release that bounds what slow or hostile peers can make a BBMD and a BACnet/SC hub hold, and lets an application learn of the objects clients create. No exported name was removed or changed.

Not tested with a live physical device; not BTL listed.

### Before you update

- **BACnet/SC hub: a send queue is bounded in octets too**, 256 KiB for each connection by default. A node that reads too slowly can lose messages earlier than before when they are long: the limit holds 128 messages with an NPDU of 1497 octets, and about 45 of the longest (5705 octets, most of it header options). With `MaxBVLCLength` raised to 65535 it holds 4 of the longest. Raise `sc.HubConfig.SendQueueBytes` where that is too little.
- **Client: `ReadRangeAll` can report `Partial` where it did not.** See Fixed.

### Added

- **`sc.HubConfig.SendQueueBytes`** (default `sc.DefaultSendQueueBytes`, 256 KiB) beside `SendQueue`, which stays. A message that does not fit is dropped with a `FactLimit` (`ErrQueueFull`), as with a full `SendQueue`; the connection stays. One message is always taken when no other waits. A full queue takes about 270 KiB (measured with 64), so those of 1024 connections that stopped reading about 270 MiB; the limit of messages alone allowed about 750 MB.
- **`bbmd.Config.MaxForeignDevicesPerAddress`** bounds the foreign devices registered from one IP address, on whatever ports; one more is refused with a NAK (`ErrTooManyPerAddress`). A renewal is not, and deletion and expiry give the place back. No limit by default, since nodes behind a NAT address share it. It does not stop a sender that forges addresses.
- **`server.Hooks.AfterCreate`** gets a `server.Creation` for each object a client created, once it is in the device with its initial values. It runs on a goroutine and from a queue of its own, so that no request waits for it. It is best-effort: what does not fit is dropped and counted (`Server.CreationsDropped`, `Creation.LostBefore`). It is no audit record ([API.md](API.md#hooks)).

### Fixed

- **`Client.ReadRangeAll` reported a list as complete when the device had more** and returned a page without items, as go-bacnet's own server does for a record that does not fit its answer. The result is now `Partial`, with `StoppedReason` "empty page".

---

## v0.31.0

**Date:** 2027-01-02
**Previous release:** v0.30.0

Requires **Go 1.26+**. A minor release that configures a BBMD as the 2024 edition has it, through its Network Port object, in the client and the server. It also corrects minor defects of the client, the server, the BBMD and the BACnet/SC node. No exported name was removed or changed.

Not tested with a live physical device; not BTL listed.

### Before you update

- **Client: a target behind a BBMD is matched more strictly.** A local `Target` with an `Origin` no longer accepts answers from a station behind the router at that address. Give such a station as a remote `Target`.
- **Client: a file longer than `MaxTotal` is an error in every case.** See Fixed.
- **Server: ReinitializeDevice calls objects of the application** that have a method `ActivateChanges(context.Context) error`, for ACTIVATE_CHANGES and WARMSTART. An object that has one by chance is called too.

### Added

- **`Client.ReadNetworkPortBDT` and `Client.WriteNetworkPortBDT`** read and write `BBMD_Broadcast_Distribution_Table` of a Network Port object (135-2024, J.4.4, 12.56.38). The write needs `WithNetworkManagementEnabled`. The table takes effect with ReinitializeDevice ACTIVATE_CHANGES; bacnet-stack uses it at once.
- **`object.NewNetworkPort`**: a Network Port object for a B/IP port over IPv4. The server does not add it by itself. With `NetworkPortConfig.BBMD` (`bbmd.BBMD.Port()`) it shows the BBMD's tables. **Clients can change the table and the acceptance of registrations only with `WritableBBMD`**, off by default, where the standard asks for writable properties on a BBMD: BACnet/IP authenticates nobody, and who writes the table decides where broadcasts go. Restrict the writes with an `Authorizer`: a password guards only the activation ([SECURITY.md](SECURITY.md)). Host names in the table are refused, and the table is in memory only ([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md)).
- `bbmd.BBMD.Configure` and `AcceptsRegistrations`: the table and the acceptance of registrations can change while the BBMD runs.
- `object.ChangesActivator`: an object of the application whose written configuration takes effect with ReinitializeDevice ACTIVATE_CHANGES or WARMSTART.
- `bacnet.BDTEntry`, `FDTEntry` and their `Encode` and `Decode` functions, and the property identifiers of the Network Port object that were missing.

### Fixed

Client:

- **`Client.Close` ends an open `EventStream` and `AuditStream`.** A goroutine reading `Events()` waited for ever unless the application closed the stream itself.
- **Every call of `Client.Close` waits until the client is closed.** A second one returned at once while the first was still waiting. It returns nil; the first returns the error. A call from a callback or from the transport's `Close` does not wait for the other.
- **`ReadFileStream` and `ReadFileRecords` return no more than `MaxTotal`.** A device that answered with more than it was asked for made the result longer, without an error when it also reported the end of the file. The result is now cut and `ErrLimitExceeded` returned.
- **A local `Target` with an `Origin`** accepted an answer from a station behind the router at that address.
- `Abandoned().Running` missed a goroutine still running when `Close` had left both a transport's read and other application code behind.

Server and BBMD:

- A Schedule and a Trend Log call no further object once the time of their poll has ended.
- A scheduled value NaN no longer counts as a change at every poll.
- A COV notification is sent when a REAL value becomes NaN or is a number again; with an increment it was not. With increment 0, a value that stayed NaN was notified at every evaluation.
- A COV_Increment of infinity is refused with value-out-of-range.
- The BBMD refuses a registration from a multicast or unspecified address or from port 0.

BACnet/SC:

- The node reports a Connect-Accept whose message ID is not that of its Connect-Request (AB.3.1.3), or whose VMAC is zero or the broadcast VMAC, as `FactMalformed`, and connects as before. With such a VMAC it discards NPDUs that name no originating VMAC.

### Changed

- **Server: reading `Object_List` by index no longer builds the whole list.** The order of the objects is kept until an object is added or removed. Reading one item of a device with 10,000 objects took about 1.2 ms and 1.9 MB, and now takes less than 0.1 µs and no allocation. What is returned is the same.
- The server reports an answer for no pending request of its own, such as a late one, as a diagnostic; it dropped it without one.

### Documentation

- Bit 6 of the header marker of a BACnet/SC data option is 'Every Segment' and not 'Must Understand' (AB.2.3, as changed by Addendum 135-2020cf), so a message with an unknown data option is delivered and forwarded unchanged, as before.
- What the send queues of a hub can hold, when a refused hub connection gives its place back, what the cancel function of `Observe` leaves running, that the calls in progress can exceed the bounds on calls left running, and that the Foreign Device Table has no share per address.

### Tests

- `e2e/network_port_test.go`: a BBMD configured through its Network Port object, with the password, the pending state and the activation. `interop/network_port_test.go`: the table of BBMDs of bacnet-stack and BACpypes3, read, written and read back, without an activation. BACnet4J has no Network Port object there.

---

## v0.30.0

**Date:** 2027-01-01
**Previous release:** v0.29.0

Requires **Go 1.26+**. A minor release that corrects where a server sends alarms and answers, and a client its requests, on sites with several IP subnets and BBMDs. Adds an optional, report-only check of a BBMD for registrations that may cause a loop. No exported name was removed or changed.

Not tested with a live physical device; not BTL listed.

### Before you update

- **Alarm delivery changes for recipients behind a BBMD.** The server sends such a device its event notifications only once the device has answered a ReadProperty. Notifications before that are not sent and not repeated later, and a device that never answers gets none: give it in the `Recipient_List` by its address. Allow these requests in firewalls. False I-Am messages that keep coming can prevent the check.
- **Forwarded addresses are not authenticated.** The client sends requests for a device beyond a BBMD, writes included, to the address that the forwarded message names, without asking there first. Whoever can send the client a datagram can name another node. Give the `Target` yourself, or decide with `client.WithAuthorizer` which messages count, where that matters ([SECURITY.md](SECURITY.md)).
- **NAT.** A client no longer reaches a router that is the BBMD itself when that names an address the client cannot reach and the datagram came from an address of the same kind, as with NAT between two private networks. Give the `Target` with the BBMD's address as `Endpoint` ([LIMITATIONS.md](LIMITATIONS.md)). NAT between a private and a public network works as before.
- **The risk of a broadcast loop through a BBMD remains.** The limit on repeated broadcasts bounds it, but a loop with slow turns can go on. The new check is off by default, misses loops, suspects legitimate registrations and ends none ([SECURITY.md](SECURITY.md)).

### Added

- `bbmd.Config.CheckRegistrations`, **off by default**: the BBMD asks each node that registers as a foreign device for its Broadcast Distribution Table, and reports `bbmd.FactLoopSuspected` to `Config.Observe` when the registration may lead back to a BBMD, so that broadcasts could go round. **A report is a heuristic suspicion, not a confirmed loop**: legitimate registrations can be reported and loops missed, and the answers are not authenticated. It ends no registration, and the limit on repeated broadcasts works as before with or without it. The risk of a loop with slow turns that SECURITY.md names therefore remains, and is accepted; the report lets an operator find and end one. [docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md#suspected-loops) says what to check before ending a registration.

### Fixed

- **Event notifications reach a device recipient on another subnet.** When a BBMD had forwarded the device's I-Am, the server sent its notifications to the BBMD, which passes no unicast on: the alarms were lost, a confirmed one with a diagnostic, an unconfirmed one without any. The same held for a device behind a router beyond that BBMD. The server now sends them to the device's own address, or to that router. Recipients given by their address were not affected.
- **I-Am and I-Have for a remote network whose Who-Is or Who-Has a BBMD forwarded** are sent as a local broadcast with the DNET, which the BBMDs distribute and the router takes. They went to the BBMD by unicast and were lost.
- **The client reaches devices behind a router beyond a BBMD.** It took the BBMD that forwarded an I-Am, a Who-Am-I, a COV notification or an I-Am-Router-To-Network for the router, so requests to `DeviceObservation.Target()`, `WhoAmIDelivery.Target()`, `UnsubscribedCOVDelivery.Target()` or a route from the cache went to the BBMD and timed out. They now go to the router that the message names as its original source.
- **The client finds the capabilities of a device behind a BBMD** for its `Target`: a `Target` without `MaxAPDU` used 480 octets, and a request that needed segments was refused.

### Changed

- **A server with event recipients can now send ReadProperty.** The address in a forwarded I-Am is only a claim of the message, so the server first asks there for the device's Object_Identifier and uses the address once the device answered; notifications until then are skipped, as for any recipient whose address is not known yet. Who notices: a filter or a monitor that expects no requests but notifications from the server; and a recipient that is itself the BBMD, behind a NAT router and announcing its private address. It got its notifications before and still does, but only once it answered a ReadProperty, and, as the private address is tried first, 6 s later with the default timing. Details and limits: [docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md#alarms-and-events), [SECURITY.md](SECURITY.md).
- **The client uses the original source address of a forwarded message for routers too**, as it did for devices on the BBMD's subnet. Nothing authenticates that address, and the client does not ask there first ([SECURITY.md](SECURITY.md)). A router that names a private address, in a datagram from a public one, is still reached at the public one. Who notices: a client that reached a router that is the BBMD itself although that names an address the client cannot reach, for instance behind NAT between two private networks. Its requests now time out: give the `Target` with the BBMD's address as `Endpoint` ([LIMITATIONS.md](LIMITATIONS.md)). `Client.Routes` and the `router` diagnostics name the router instead of the BBMD.

### Documentation

- **Write-Broadcast-Distribution-Table is described as a legacy operation.** 135-2024 has a BBMD refuse it (J.4.4.2) and configures the table through its Network Port object. INTEROP.md had marked the refusal by bacnet-stack and BACpypes3 as a deviation, which was wrong. `WriteBroadcastDistributionTable` works as before, for devices of earlier revisions.

### Tests

- `client/forwarded_path_test.go`: requests, routes and capabilities for devices behind a BBMD, and behind a router beyond it.
- `server/forwarded_internal_test.go`: the corrections, false claims, their order and bounds. `interop/forwarded_recipient_test.go`: devices of bacnet-stack, BACpypes3, BACnet4J, legacy BACpypes and bacnet-js answer the question and are sent the notification; the test takes the place of the BBMD and writes the I-Am. It fails at v0.29.0.
- `interop/bbmd_loop_test.go`: the check and the limit on repeated broadcasts with BBMDs of bacnet-stack, BACnet4J, legacy BACpypes and BACpypes3; the further address of the peer is simulated. `bbmd/check_test.go`: false, forged, late and missing answers.

---

## v0.29.0

**Date:** 2027-01-01
**Previous release:** v0.28.0

Requires **Go 1.26+**. A minor release for BACnet/SC hubs: an optional limit on the connections of one certificate. **Updating alone does not protect a hub**: behaviour is as before until you set `sc.HubConfig.MaxConnectionsPerCertificate`. No exported name was removed or changed.

Not tested with a live physical device; not BTL listed.

### Added

- `sc.HubConfig.MaxConnectionsPerCertificate` bounds the nodes connected to a hub function at once with the same certificate. Up to twice as many connections may be open with it for a while, so that nodes can connect again before their lost connections end; `MaxConnections` has to be larger than that. The hub reports a connection it closed for it with `sc.ErrTooManyPerCertificate` (`FactLimit`). **It is a mitigation that has to be configured**: the default, 0, sets no limit, as before, and one certificate can then hold every place of `MaxConnections`. Nodes that share a certificate are why: set it to the largest number of nodes that do, 1 where none do ([SECURITY.md](SECURITY.md)).

---

## v0.28.0

**Date:** 2026-12-31
**Previous release:** v0.27.0

Requires **Go 1.26+**. A minor release with security corrections, for servers with COV or a BBMD, BACnet/SC hubs, and clients on a network they do not trust: update these first. No exported name was removed or changed, but **applications can notice changes of behaviour**. The steps for each are in [docs/upgrading.md](docs/upgrading.md):

- **A write that the device aborted returns `*bacnet.OutcomeUnknownError`**, and so does one with an answer that cannot be used. Test with `errors.Is` and `errors.As`.
- **`InvokeConfirmed` sends a request that is not safe to repeat once and waits one APDU timeout**: 3 s instead of 12 s with the defaults.
- **`InvokeConfirmed` with DeviceCommunicationControl or ReinitializeDevice needs `WithDeviceManagementEnabled`, and `DeleteForeignDeviceTableEntry` needs `WithNetworkManagementEnabled`.**
- **`Device.Remove` and `Device.Detach` end the COV subscriptions on the object.**
- **With `WithRouteDecision`, notifications to remote device recipients need an allowed route.**
- **BACnet/SC: a node gets no message longer than it declared, `sc.Node.Send` returns `ErrTooLong`, and a node waits before it dials again after a lost failover hub.**
- **The BBMD holds back repeated copies of a broadcast from its foreign devices, which deviates from J.4.5**: [Broadcast suppression](docs/SERVER_SUPPORT.md#broadcast-suppression).

Not tested with a live physical device; not BTL listed.

### Added

- `bip.UDPConfig.ReuseAddr`, `client.WithReuseAddr` and `server.WithReuseAddr` (Unix): the socket is bound with SO_REUSEADDR, so that it shares its port with other sockets that set it on other addresses of the host. A client or server on every address and a socket on a broadcast address of port 47808 then both receive the broadcasts to that address, and a unicast reaches only the one on every address, so an application can hear the local broadcasts of the BACnet port (a device's restart notification, Clause 19.3) beside a socket on another port, without taking the unicasts of the socket that serves the port. Up to v0.27.0 the sockets were bound without it, and a second socket on the port was refused (EADDRINUSE). On Linux another local process that sets the option too can take the port's unicasts (SECURITY.md). Windows refuses the option: there SO_REUSEADDR lets a socket take a port another holds.
- `WithUnsubscribedCOVHandler` / `SetUnsubscribedCOVHandler`: an UnconfirmedCOVNotification whose 'Subscriber Process Identifier' is 0, sent without a subscription (Clause 13.1.1), reaches the handler with the path it came on (`UnsubscribedCOVDelivery`, `Target()`). A device's restart notification is one (Clause 19.3: the Device object, Time Remaining 0, System_Status, Time_Of_Device_Restart and Last_Restart_Reason; `UnsubscribedCOVDelivery.Restart()`, which is false for other properties of a Device object), so a client learns that a device restarted, and that the COV subscriptions it held are gone, when the device finishes its restart. Up to v0.27.0 such a notification went to the subscription with process identifier 0, of which there is none, and was dropped.
- `PropertyLastRestartReason`, `PropertyRestartNotificationRecipients` and `PropertyTimeOfDeviceRestart`.

### Breaking

- **A hub function forwards a message only to nodes whose Max-BVLC-Length holds it.** `sc.Hub` compares each message as forwarded, the originating VMAC included, with the Max-BVLC-Length of the receiving node's Connect-Request (AB.2.10.1). A node it is too long for does not get it, the other nodes do, and the sender gets no answer. The hub reports one `FactLimit` with `sc.ErrTooLong` for the message, whose `Conn` is the connection it came from. Up to v0.27.0 the message was sent, and a node that enforces its limit, as `sc.Node` does, lost its hub connection. Who notices: a node that declares a smaller Max-BVLC-Length than it accepts no longer gets the messages in between; an application that reads `FactLimit` of a hub sees a new error in it.
- **`sc.Node.Send` returns `sc.ErrTooLong` for an NPDU whose message is longer than the Max-BVLC-Length the hub declared in its Connect-Accept**, besides one over `NodeConfig.MaxNPDULength`. Up to v0.27.0 it was sent, and a hub that enforces its limit ended the connection. The text of `ErrTooLong` changed. Who notices: a node on a hub that declares a smaller Max-BVLC-Length than it accepts, and code that compares the error's text rather than using `errors.Is`.
- **A node waits the reconnect timeout (`NodeConfig.Reconnect`, 10 s by default) after it lost a failover hub connection**, as after a lost primary one (AB.6.1). Up to v0.27.0 it dialed again at once, and repeated that without a pause while a failover hub admitted and then dropped it. Who notices: a node with a `FailoverHubURI` that loses its failover hub is without a hub connection for at least the reconnect timeout, also when the primary hub is back already.
- **`InvokeConfirmed` needs the operation class of the service.** DeviceCommunicationControl and ReinitializeDevice through the raw call fail with `bacnet.ErrDeviceManagementDisabled`, before an invoke ID is taken or anything is sent, unless the client has `WithDeviceManagementEnabled(DeviceManagementConfirm)`. Up to v0.27.0 only the typed helpers checked it. Service choices without a policy registry entry are sent as before. Who notices: an application that sends these two services through `InvokeConfirmed` without the opt-in. Migration: add the option.
- **`InvokeConfirmed` repeats only a request that is safe to repeat**: one whose `ConfirmedServicePolicy` says `RetransmitSafe`, without `SideEffecting`. Its documentation says that a request is sent once by default, but the zero value of `Retransmit` is `RetransmitEnabled`, so up to v0.27.0 an unanswered write was repeated. The zero value cannot be told from a choice, so `RetransmitEnabled` does not repeat a state-changing request either, nor one of a service outside the registry. The names and the numbers of the two constants are unchanged. It also waits one APDU timeout, not one for each repetition (3 s instead of 12 s with the defaults). Who notices: a caller that relied on the repetition of such a request, or calls a device that takes longer than one APDU timeout. Migration: call again, or raise the APDU timeout with `WithTransactionOptions`. The typed helpers are not affected.
- **An Abort of a state-changing request is an `*bacnet.OutcomeUnknownError`** whose cause is the `*bacnet.AbortError`. Up to v0.27.0 it was the plain `AbortError`, which reads as a refusal, and `WritePropertyMultipleBatched` reported `BatchWriteFailed`; it is `BatchWriteUnknown` now. A device can abort after it carried a request out, in full or in part: BACpypes3 0.2.2 does so after the first writes of a WritePropertyMultiple. An Abort before the last segment of the request was sent, and that of a read, stay plain. Who notices: code that uses a type assertion instead of `errors.As`, or takes the Abort of a write for a refusal.
- **`DeleteForeignDeviceTableEntry` needs `WithNetworkManagementEnabled(NetworkManagementConfirm)`**, as `WriteBroadcastDistributionTable` does; it returns `client.ErrNetworkManagementDisabled` otherwise, and nothing is sent. Up to v0.27.0 it was sent without. It ends the broadcasts of another node. Who notices: every application that calls it without the option.
- **A positive answer that a typed helper cannot use is an `*bacnet.OutcomeUnknownError`** for a state-changing service: the wrong kind of acknowledgement, or a payload that does not decode. Up to v0.27.0 it was the plain `ErrProtocolViolation` or `ErrMalformed`, which reads as if nothing had been done, and `WritePropertyMultipleBatched` reported the batch as `BatchWriteFailed`; it is `BatchWriteUnknown` now. `errors.Is` still finds the cause. Who notices: code that compares with `==`.
- **`WriteBroadcastDistributionTable` and `DeleteForeignDeviceTableEntry` return `*bacnet.OutcomeUnknownError`** when they fail after sending, as confirmed writes do; up to v0.27.0 it was the plain `ErrTimeout`, `ErrClosed` or `ctx.Err()`, which `errors.Is` still finds. They and the client's own registration are under way one at a time for each BBMD, in the order in which they came, and the next one waits up to one APDU timeout after one the BBMD did not answer, bounded by its context. Other table calls fail with `ErrBusy` for as long. Who notices: code that compares with `==`, and a caller with a short deadline just after a timeout, which gets `context.DeadlineExceeded` with nothing sent.
- **`Device.Remove` and `Device.Detach` end the COV subscriptions on the object**, as DeleteObject does. Up to v0.27.0 they stayed, kept their places among the limits, and applied to a later object with the same identifier. Applications that replace an object with `Remove` and `Add` notice it: subscribers have to subscribe again. See [upgrading](docs/upgrading.md#v0270-to-v0280).
- **With `WithRouteDecision`, event notifications to a device recipient on a remote network go through the router table**, not to the node that sent the device's I-Am. Without an allowed route (refused, removed with `ForgetRoute`, or dropped from a full table) a confirmed notification is skipped, reported as an `event` diagnostic and not sent later; an unconfirmed one is broadcast on the local network with its DNET. Servers without the option are not affected. See [upgrading](docs/upgrading.md#v0270-to-v0280).

### Security

What a node on the network could cause. No authentication exists in BACnet/IP, so any node that reaches the UDP port counts; in BACnet/SC a node whose certificate the hub accepts. These are the corrections without a change of the API; the entries under Breaking on Max-BVLC-Length, the failover hub connection, the operation class of `InvokeConfirmed`, `Device.Remove` and `WithRouteDecision` belong to them too.

- BBMD: Register-Foreign-Device from a broadcast address that reaches the BBMD or a BDT peer is answered with the NAK (`ErrPeerRegistration`), and the FDT distribution skips such an address. These are a BDT entry's address ORed with its inverted mask, the same address ANDed with its mask (not for an all-ones mask or a /31), and 255.255.255.255. Before, a broadcast forwarded by a peer could be sent on to a BBMD that already had it, and be repeated. Who notices: only a host whose own address is a broadcast address computed from a BDT mask that does not match its subnet, for example 10.0.2.255 in a /23 whose BDT entry says /24. The text of `ErrPeerRegistration` names the new case; its identity is unchanged. The addresses that the BDT does not tell (those of an entry with an all-ones mask, and a further unicast address of a BBMD) can still register, but a broadcast that goes round through them comes to an end (SECURITY.md names the exception, a cycle with slow turns): what a peer forwards is sent to the foreign devices only while it comes by the peer from which that broadcast came first, and at most 8 times in the 10 s from the first copy. Who notices: a foreign device gets fewer duplicates, and misses equal broadcasts that one sender behind another BBMD repeats more often than that.
- A peer that announces networks can no longer stall the client's receive goroutine and make its requests time out: the route cache keeps no entry for a network it has no route to, and its work for one announced network no longer grows with the cache.
- COV notifications hold at most 224 of the 256 invoke IDs, and those to one B/IP address at most 192; the others wait, holding nothing. Subscribers that do not answer no longer keep a confirmed event notification from being sent, and those at one address do not delay the subscribers at others.
- An I-Am-Router-To-Network that lists many networks no longer holds the link goroutine for all their route decisions: one is made in a turn, the other sources' work goes in between, and a repeated network is decided once. An announcement that was decided late no longer replaces a route heard after it.
- Requests of a source that already runs on all the workers it may have no longer take the queue places that idle workers give. One of them still waits without a place while a worker is idle, so a client that sends one request at a time is not refused while another worker is idle.
- What a hub connection sends after a new one of the same Device UUID replaced it is not forwarded. Up to v0.27.0 the hub still forwarded it, with a VMAC that was free or another connection's by then, until the replaced connection was closed (`HubConfig.DisconnectWait` at most). Who notices: a device that goes on sending on its earlier connection after it connected again.
- A decision of the server's `Authorizer` or `WithRouteDecision` function that allows just after the server stopped waiting for it no longer replaces the refusal: the request is refused, as documented. In v0.24.0 to v0.27.0 such a request could be carried out. A decision that refused was never turned into one that allows.
- An answer to the server's own request counts only from the station the request went to (SNET/SADR for a remote one), and not when it arrives as a broadcast. An answer from another station is reported as a `wrong_source` diagnostic.
- The invoke ID of a request that timed out, was cancelled or was sent more than once is not used again for the same station within one APDU timeout, so that a late answer does not complete a later request.
- A SegmentACK or Abort that arrives as a broadcast is ignored.
- A malformed confirmed request that arrives as a broadcast is not answered. Up to v0.27.0 the node that sent the datagram got a Reject; a well-formed one was ignored already.
- `AddListElements` and `RemoveListElements` of `Calendar` and `NotificationClass` pass their context on to the property they read.
- `Client.Close` no longer waits without limit for a COV subscription request held by the observer or by the transport's `Send`. An observer called for a refused request is waited for within the close timeout, then abandoned and counted, and the refused call returns. A request refused once `Close` has begun does not call the observer; its fact counts in `FactsDropped`.

### Fixed

Operational correctness: what the library did or reported wrongly without anybody attacking it. The entries under Breaking on Aborts, positive answers that cannot be used, the writes to a BBMD's tables and the repetition by `InvokeConfirmed` belong to them too.

- `Client.Close` and `Server.Close` over an `sc.Node` (`WithTransport`) disconnect from the hub again: the node sends a Disconnect-Request, waits for the Disconnect-ACK up to `NodeConfig.DisconnectWait` (AB.6.2.2) and reports its `FactClosed`. In v0.26.0 and v0.27.0 the node took such a `Close` for one called from a callback and ended the connection at once, so the hub saw a lost connection. The `Close` of the client or server therefore takes until the hub answers, within its own close timeout: with a hub that does not answer it returns at `WithCloseTimeout` (5 s by default, less than the default `DisconnectWait` of 10 s) with an error that matches `context.DeadlineExceeded`, and `Abandoned` counts the node's `Close` until it ends. Called from a callback, `Close` still waits for nothing. `sc.Node.Close` called directly was not affected.
- A hub connection is disconnected once when `Hub.Close` comes while a new connection of the same device replaces it: one Disconnect-Request, and its `FactClosed` keeps `sc.ErrReplaced`. Up to v0.27.0 both could disconnect it, which was also a data race.
- A state-changing request that ends because of an invalid SegmentACK, also when not all of its segments were sent, or because its segmented answer could not be reassembled, returns `*bacnet.OutcomeUnknownError` with the cause. `WritePropertyMultipleBatched` reports such a batch as `BatchWriteUnknown`. `InvokeConfirmed` with `SideEffecting` does so for every local failure after sending, also for services outside the policy registry. Who notices: code that compares these errors with `==` rather than `errors.Is` or `errors.As`.
- A late BVLC-Result to a Write-BDT, Delete-FDT or registration no longer completes the next of them, or ends a table read; nor does the NAK of a table read end a write or a registration.
- `Client.Close` no longer returns the plain `ErrClosed` for a write that goes out while the client closes.
- A confirmed request whose context has ended before the call sends nothing and returns `ctx.Err()`. Up to v0.27.0 a state-changing one was reported as `OutcomeUnknownError` and its invoke ID held back.
- An acknowledgement that arrives before the last segment of the request was sent is a protocol violation, for a state-changing request an unknown outcome. Up to v0.27.0 it was success, although the device could not have the whole request.
- A device's Error, Reject or Abort between two segments ends the request at once with that error. Up to v0.27.0 the client could go on waiting for a SegmentACK, report its own Abort instead, and end a later request that had the same invoke ID by then.
- `WriteFileStream` that appends (start -1) in several chunks stops with `ErrProtocolViolation` when the device does not say where the first chunk went. Up to v0.27.0 the next chunk was written near the start of the file.
- `ConfirmedServicePolicyFor` gives ComplexACK as the `SuccessResponse` of VT-Data, whose acknowledgement has parameters; it said SimpleACK. `VTData` itself expected the ComplexACK already.
- The invoke ID of a request whose `Send` failed is held back for one APDU timeout, as after a timeout: the request may have been sent, and its late SimpleACK could complete a later write. Who notices: a client that makes more than 256 requests in one APDU timeout while its transport fails waits for a free invoke ID.
- A request that uses the invoke ID of an answered one again is served also when it arrives before the server has ended the earlier transaction. Up to v0.27.0 it could be dropped, and the requester had to repeat it. An equal request in that moment still counts as a repeat.
- COV subscriptions on an object end when its CreateObject fails. A SubscribeCOV whose object is deleted while the request is checked is answered with object/unknown-object.
- A CreateObject that does not complete leaves no object, also when the application's code panics or takes its notifier after the deadline. The rollback does not remove another object that has the identifier by then.
- DeleteObject does not delete an object that the application put in place of the requested one during `BeforeDelete`; it answers object/unknown-object.
- `object.Device.Add` does not keep an object whose `SetNotifier` panics.
- The facts and diagnostics that `Server.Close` leaves undelivered are all counted in `FactsDropped` and `ObservationsDropped`, as documented. Up to v0.27.0 those still queued when `Close` abandoned the application's code, at its close timeout or because that code had called it, could be counted in `Abandoned().Discarded` only.

### Documentation

- The BBMD's documents and comments said one-hop for the distribution through the peer BBMD (all-ones mask) and two-hop for the directed broadcast; Annex J.4.3.1 names them the other way round.

---

## v0.27.0

**Date:** 2026-12-23
**Previous release:** v0.26.0

Requires **Go 1.26+**. Interop pins unchanged. A minor release that bounds the last of the application's code the server waited for without limit: an application's own BBMD (`server.BBMD`, `WithBBMD`). Servers without a BBMD and servers with the library's `bbmd.BBMD` need no change. The exported API is unchanged. `scws` is unchanged and needs no release.

Consumers in otfabric: **bacnetctl** and **bacnet-interop `own/go-bacnet`** pass no BBMD of their own. Neither needs a code change.

### Breaking

- **The server waits for a call into the BBMD until the APDU timeout, and 100 ms, at most.** Up to v0.26.0 the link goroutine waited for `HandleBVLC` until it returned, and the link-layer work of every other source with it: registrations, BBMD functions, I-Am-Router-To-Network messages and route decisions. A worker, the event engine or the caller of `IAm` waited for `LocalBroadcast` in the same way. Now:
  - The call runs on a goroutine of its own, and its context ends at the APDU timeout, at `Close` and when the call returned. `HandleBVLC` got a context that ended at `Close` only.
  - What a call that took longer returns is not used, and what it sends afterwards is refused. Its message is dropped; a function that has a NAK is answered with it, unless the BBMD had already answered. So is one whose call panicked or called `runtime.Goexit`, which up to v0.26.0 got no answer.
  - It is counted in `Abandoned` until it returns, and reported as a `callback` diagnostic (`BBMD.HandleBVLC`, `BBMD.LocalBroadcast`). Until then the BBMD gets no message of the same source, and at 64 such calls none at all. After a `LocalBroadcast` that has not returned, the device's broadcasts reach the local network only.
  - `HandleBVLC` may be called while an earlier call for another source still runs; up to v0.26.0 the calls never overlapped. A BBMD must be safe for that.
  - These calls are counted apart from the hooks and decisions, so a hook that does not return for a peer BBMD's address does not stop its broadcasts.

  Who notices: an application whose own BBMD takes longer than the APDU timeout, or keeps the context of `HandleBVLC` for a goroutine that outlives the call. Migration: [docs/upgrading.md](docs/upgrading.md#v0260-to-v0270).
- **A broadcast of the device is sent on the local network before the BBMD forwards it.** Up to v0.26.0 `LocalBroadcast` was called first, and a slow one delayed the broadcast.

### Fixed

- `Close` waits, within its bound, for the `LocalBroadcast` of an `IAm` in progress, and counts it in `Abandoned` when it goes on without it.
- A Who-Is-Router-To-Network that a received NPDU causes no longer runs the BBMD's `LocalBroadcast` on the receive loop. It is queued for the link goroutine. The time for its answer counts from when it is sent; one refused at that queue is reported with `ErrLinkBusy`, and the next NPDU that calls for it asks again.

### Tests

`server/bbmdcall_internal_test.go`. Fail at v0.26.0: `TestSlowBBMDLeavesOtherSourcesServed`, `TestStuckBBMDCallCostsItsSourceOnly`, `TestBBMDMessageGetsOneAnswer`, `TestStuckLocalBroadcast`, `TestRouterQuestionLeavesTheReceiveLoop`. Guard the new code: `TestBBMDSendOutlivesACallInTime`, `TestBBMDBesideAStuckHookAndClose`, `TestCloseDuringIAm`, `TestRefusedRouterQuestionIsAskedAgain`, `TestLateRouterQuestionTakesItsAnswer`.

---

## v0.26.0

**Date:** 2026-12-23
**Previous release:** v0.25.0

Requires **Go 1.26+**. Interop pins unchanged. A minor release that moves the library to otfabric/engineering policy 1.11 (CONC-R01, CONC-R02, OBS-R03). It bounds the rest of the application's code that the library waits for, and gives the security-relevant facts a queue that nothing else takes places in:

- the server waits for the application's objects until the request's deadline at most;
- facts and diagnostics are queued and delivered apart, in the server and the client;
- the functions of `Device.Observe` no longer run on the goroutine that changed the object;
- `Close` waits for a transport's or acceptor's `Close` within its bound.

The exported API has additions only. `scws` is unchanged and needs no release: scws/v0.6.0 requires go-bacnet v0.20.0 and works with this release.

Consumers in otfabric:

- **bacnetctl** `server run` uses the library's objects without `Get` or `Set` functions of its own, no observer in the server and no `Device.Observe`; its factories return at once. With a BACnet/SC node as the transport, a `Close` whose hub does not answer now ends after 5 s instead of up to 15 s; the command ignores that error.
- **bacnet-interop `own/go-bacnet`** uses the library's objects, no observer and UDP transports.

Neither needs a code change.

### Breaking

- **The server waits for a call into the application's objects until the request's deadline, and 100 ms, at most.** Up to v0.25.0 a request worker, a COV sender or the event engine waited for a method of an object of the application's own type, and for a `Property`'s `Get`, `Set`, `GetContext` or `SetContext`, until it returned. Code that did not return kept its worker, and with every worker kept, other requests waited until they were refused. Now:
  - The call runs on a goroutine of its own. One that has not returned by then is answered with device/operational-problem, as any failure of an object is (clause 18; in a ReadPropertyMultiple, for that property). It is counted in `Server.ObjectCallsOverrun` and `Abandoned`, and reported as a `callback` diagnostic.
  - Until it returns, the server does not call that object again for the same source, whose requests about it are answered with device/busy, counted in `Server.ObjectCallsSkipped`. At most 32 such calls are left running for one source and for one object, and 256 in all.
  - What it returns later is not used. A write whose `Set` returns late may have happened although the requester got an error. An object a factory returns late is not added.
  - A COV notification whose read overran, or was not made because of an earlier overrun, is not lost: the subscription is evaluated again once the call returned, then after 1, 2, 4 s and so on, at most a minute apart, while the object goes on taking too long. No notification without the object's values is sent.
  - SubscribeCOVProperty is refused when Status_Flags cannot be read in time.
  - What decides is the server's own bound, not the error: an object that returns a timeout of its own (one that matches `context.DeadlineExceeded` included) before the bound has answered, as up to v0.25.0. The property is left out of a COV notification, and the object's others are notified.
  - An acknowledgment that the object makes late is still notified to the recipients.
  - CreateObject whose initial values are not taken in time leaves no object behind.
  - GetAlarmSummary, GetEnrollmentSummary and GetEventInformation fail when an object does not give its status in time, instead of leaving it out.
  - Code of an object that panics or calls `runtime.Goexit` still ends its request with Abort (other); the diagnostic's `callback` field is now `object`.

  Who notices: an object whose code takes longer than the APDU timeout. Migration: answer from data the application already holds, or watch the context; see [docs/upgrading.md](docs/upgrading.md#v0250-to-v0260).
- **Facts and diagnostics are queued and delivered apart.** Up to v0.25.0 the server's observer, a BBMD's `Observe`, the diagnostic function and the logger's handler shared one queue and one goroutine, as did the client's observer, diagnostic function and logger. A diagnostic function or log handler that was slow, or did not return, then delayed the facts and could cause them to be dropped; in the server, password checks failed once their facts no longer fitted. Now the facts have a queue of 256 (and the 32 places of `FactPassword`) and a goroutine of their own. Who notices:
  - An observer and a diagnostic function that share state: they may run at the same time, and have no common order. Guard the state.
  - A reader of `Fact.LostBefore`, `bbmd.Fact.LostBefore` or `Diagnostic.LostBefore`: each counts the drops of its own queue only.
- **The functions of `Device.Observe` run on goroutines of their own.** Up to v0.25.0 such a function ran on the goroutine that made the change (a request worker, the event engine, a `Poll`, the application's caller), before the call returned, and one that did not return held it. Now changes are queued for each function (`object.ChangeQueue`, 256) and delivered in order; what does not fit is dropped and counted in `Device.ChangesDropped`. A function that panics loses that change only, reported by the server as a `callback` diagnostic. Who notices: code that expects the function to have run when `SetPresentValue`, `Add`, `Remove` or `Rename` returns.
- **`Close` bounds the wait for the transport's `Close`.** Up to v0.25.0 `Server.Close` and `Client.Close` waited for the transport's `Close`, and `sc.Hub.Close` for its `Acceptor`'s, until it returned; the hub's own bound started after it. Now it is waited for within the close timeout (the hub: `DisconnectWait` plus `CloseTimeout` from the call). One that has not returned by then is abandoned, counted in `Abandoned`, and `Close` returns an error that matches `context.DeadlineExceeded`; one that panics gives an error that says so. Who notices: a server or client on a BACnet/SC node whose hub does not answer the Disconnect-Request: `Close` returns after 5 s, and the node goes on closing. Migration: `WithCloseTimeout`.
- **The context of a `Poll` ends at `PollBound`.** Up to v0.25.0 it ended at `Close` only, so a Schedule's write that `BeforeWrite` allowed long after the bound was still made. Now such a write is not made, and a Trend Log does not record a sample read after it, but reads its source once more at its next `Poll`; when that is late too, the sample is given up until the next interval. The references a Schedule had not come to are written by its next `Poll`, those that its list still has. The context lasts until the bound also when the `Poll` returned before. Who notices: a `BeforeWrite` or a `Poll` that takes longer than a second.
- **In a BACnet/SC node or hub, repeated facts take at most 192 of the 256 places.** `FactLimit`, `FactMalformed`, `FactNAKSent` and `FactNAKReceived` leave the rest to the facts about connections and decisions. Up to v0.25.0 they could take every place. Who notices: an observer that falls more than 192 such facts behind.

### Added

- `Server.FactsDropped`, `Client.FactsDropped`: the facts not delivered. `ObservationsDropped` remains the total.
- `Server.ObjectCallsOverrun`, `Server.ObjectCallsSkipped`.
- `object.ChangeQueue`, `Device.ChangesDropped`.
- `Device.CreateContext`: `Create` that does not add an object whose factory returned after the context ended.
- `Device.Detach`: `Remove` without a call of the object. `Device.IdentifierByName`.
- `Base.RunsApplicationCode`: whether a property has a function of the application.

### Fixed

- The recipients of a Notification Class are read without a lock of the event engine: a `Recipient_List` with an application's `Get` that did not return held up every notification.

### Documented

- The password check requires its audit record, deliberately: with an observer that does not return, DeviceCommunicationControl and ReinitializeDevice are refused once the places of `FactPassword` are taken (since v0.23.0). A slow observer has that effect while it is as many checks behind. The share of one source, 4 places, binds only senders that do not forge their address: over UDP, the checks of 8 addresses take all 32. There is no option to pass a check without its fact. What changed is that a diagnostic function or log handler can no longer cause it.
- The function given to `object.Base`'s `Update` or `View` is a critical section of its caller: what waits for it, and that it must return at once and not call the object.
- OBSERVABILITY.md has the admission, saturation, delivery and shutdown of facts (OBS-R03); TESTING.md the tests of each, and rows C1 to C12 of the callback evidence complete.

### Tests

Fail at v0.25.0:

- `server/objectcall_internal_test.go`: each method of an application's object and each `Property` function, held for six sources with four workers, with other requests, COV notifications and Who-Has served meanwhile; a late factory object.
- `server/isolation_internal_test.go`: the transport's `Close` (`TestCloseBoundsTheTransportsClose`, `TestCloseFromTheTransportsClose`), a blocked and a failing function of `Device.Observe`, a late write of a Schedule, a recipient list read without the lock.
- `server/observations_internal_test.go`: `TestFactsBesideABlockedDiagnosticConsumer`, `TestDiagnosticsBesideABlockedObserver`.
- `server/objectlate_internal_test.go`: `TestLateScheduleKeepsToTheListNow`.
- `server/object/observe_test.go`: the queue of `Device.Observe`, `CreateContext`, late samples and evaluations.
- `client/callback_queue_test.go`: `TestObservationQueueDropsAndCounts`, `TestFactQueueDropsAndCounts`; `client/transport_close_test.go`.
- `sc/capacity_test.go`: `TestConnectionFactsKeepTheirPlaces`, `TestHubCloseBoundsTheAcceptorsClose`.

Guard the new code: the rest of `server/objectlate_internal_test.go` (COV, errors of the application that look like a timeout, the reads of a Trend Log with a slow source, acknowledgments, the rollback of CreateObject and Who-Has once a call of an object overran; the context of a `Poll`), `TestObjectCallLimits`, `TestPasswordFactsOfEightSourcesTakeEveryPlace` (`server`), `TestDetach`, `TestRunsApplicationCode`, `TestPollGivesUpALateSample` (`server/object`), `TestLaneSubmitWithin` (`internal/lane`), `TestGroupRelease` (`internal/group`).

Rewritten, because their expectation changed:

- `TestLostBeforeInDiagnosticsAndLog` and `TestObservationQueueDropsAndCounts`: they blocked the observer and expected diagnostics to be dropped, or the reverse. Each now blocks the consumer of the queue it fills.
- `TestCloseAbandonsApplicationCode`: the rows that hold a `Property` function use a longer APDU timeout, since the request's deadline would otherwise end the wait before `Close` does.
- `TestDeviceAddRemove`, `TestDeviceRename`, `TestRenameFromANotifier`: they wait for the function of `Device.Observe`.
- `TestBBMDFactsShareTheDeliveryQueue` is `TestBBMDFactsShareTheFactQueue`.

---

## v0.25.0

**Date:** 2026-12-05
**Previous release:** v0.24.0

Requires **Go 1.26+**. Interop pins unchanged. A minor release that bounds the rest of the application's code that the client and BACnet/SC wait for, and lets `Close` recognise the application's code that called it without goroutine identifiers. In particular:

- the client's `Authorizer`;
- a BACnet/SC node's Dialer, its Conn and `VerifyOptions.Revoked` while it connects;
- the hub's `VerifyOptions.Revoked` after the handshake, and the abort of connections over `MaxConnections`;
- one source's share of the server's workers, which leaves at least one worker to the others.

`scws` is unchanged.

Consumers in otfabric:

- **bacnetctl** sets no client `Authorizer`, `Admit` or `Revoked`, uses `scws.Dialer`, and calls no `Close` from a callback.
- **bacnet-interop `own/go-bacnet`** sets none of these.

Neither needs a code change.

### Breaking

- **`WithSourceWorkers` is capped at all workers but one.** Up to v0.24.0 a value of the number of workers or more let one source's requests run on every worker, as in v0.23.0; a source whose hooks or decisions were slow then delayed every other source's requests up to their deadline. Now one source runs on at most `workers-1` workers (at least one), so a worker always stays for the other sources; with a single worker (`WithWorkers(1, queue)`) the share is 1 and that worker serves the sources in turn. Who notices: an application that set `WithSourceWorkers` to the number of workers so that one source could run that many requests at once. Migration: add a worker (`WithWorkers(n+1, queue)`, `WithSourceWorkers(n)`); see [docs/upgrading.md](docs/upgrading.md#v0240-to-v0250).
- **The client waits for a decision of the `Authorizer` until its deadline, and 100 ms, at most.** Up to v0.24.0 the client waited for each decision until it returned, so a decision that did not return held every indication behind it. Now:
  - A decision that has not returned 100 ms after its context's deadline (the APDU timeout from the indication's arrival) refuses its indication with `ErrDecisionTimeout`, which wraps `ErrLateDecision`. It is counted in `Client.DecisionsOverrun` and `Abandoned`, and reported as a `callback` diagnostic.
  - Until it returns, the client asks the `Authorizer` nothing more and refuses each indication with `ErrDecisionBusy`, counted in `Client.DecisionsSkipped`.
  - A confirmed request refused either way is answered with an Abort out-of-resources.

  Who notices: an `Authorizer` that takes longer than the APDU timeout.
- **A BACnet/SC node's connection is opened and verified within the connect wait timeout.** Up to v0.24.0 the connector waited for the Dialer, the Conn's methods and `VerifyOptions.Revoked` until they returned. Now:
  - They run on goroutines of their own. The node waits for the opening and verification together, and for each read of the Connect-Accept, for `ConnectWait` and 100 ms at most.
  - One that has not returned by then refuses the connection and is counted in `Abandoned` until it returns. While it runs, the connector opens no connection (`ErrConnectorBusy`).
  - A connection the Dialer returns after the node stopped waiting is aborted (`Node.LateConnections`).
  - A refused connection's `Close` or `Abort` is waited for within `ConnectWait`.

  Who notices: a Dialer or Conn that does not watch its context, and a slow `Revoked`.
- **The hub waits for `VerifyOptions.Revoked` after the handshake for `ConnectWait` and 100 ms at most.** Up to v0.24.0 it waited until `Revoked` returned, or until `Close`. Now one that has not returned by then refuses the connection (`FactRefused` with `ErrPeerCertificate`), frees its slot, and is counted in `Abandoned` until it returns. The wait for `Admit` also ends 100 ms after its context's deadline, no longer exactly at it. Who notices: a slow `Revoked`.
- **The hub aborts the connections over `MaxConnections` on a closer of its own.** Up to v0.24.0 the accept loop read their remote address and aborted them itself. Now the accept loop hands them to a closer, which aborts them one at a time and reports each `FactLimit`. When `RefusedQueue` (64) of them already wait, the next one is left open, counted (`Hub.RefusedUnclosed`) and reported without its remote address. Who notices: an application that reads the remote address of such a `FactLimit`.
- **`Close` called from the application's code abandons that code at once.** This applies to the server, the client, a BACnet/SC node and a hub. Up to v0.24.0 such a `Close` waited for every goroutine but the one it was called on. Now:
  - It does not wait for the application's code in progress, the code that called it included. It abandons it at once, counted in `Abandoned`, and does not deliver the facts and diagnostics still queued.
  - It recognises such code by the library's function that called it on the stack, whichever component that is: a `Close` of another component called there abandons that component's code at once as well.
  - What a hook that called `Close` returns afterwards is not looked at.
  - Nothing more is sent once it abandoned that code: the request or indication whose code called `Close` is not answered.

  Who notices: an application that calls `Close` from a callback and expects the queued facts to be delivered.

### Added

- `client.ErrDecisionTimeout`, `client.ErrDecisionBusy`, `Client.DecisionsOverrun`, `Client.DecisionsSkipped`.
- `sc.ErrConnectorBusy`, `Node.LateConnections`, `sc.RefusedQueue`, `Hub.RefusedUnclosed`.
- `make frames` (part of `make check`): the tests of `Close` called from the application's code, built without inlining and without optimisations.

### Tests

Fail at v0.24.0:

- `server/fairness_internal_test.go`: `TestSourceWorkers` (`WithSourceWorkers` 2, 3, 4 and 64 with 4 workers: one source's burst runs on 2, 3, 3 and 3 of them, and another source's write is acknowledged while the burst's hooks have not returned). At v0.24.0, with 4 and 64, the burst runs on all 4.
- `server/late_hook_internal_test.go`: `TestLateHookAllowAfterClose` (a hook that calls `Close` is counted in `Abandoned` once, and its late result is not looked at).
- `client/close_bound_test.go`: `TestCloseFromCallback` and `TestNoCallbackAfterCloseOnItsGoroutine` (a `Close` from the `Authorizer` or a handler abandons that code at once and counts it in `Abandoned`).
- `client/decision_bound_test.go`: `TestDecisionBoundedByItsDeadline`, `TestDecisionTimeoutAnswersAbort`. At v0.24.0 the client waits for the decision until it returns.
- `sc/establishment_test.go`:
  - `TestConnectorBoundsTheApplicationCode`: the Dialer, the Conn and `Revoked`, each held, refuse the connection at the bound.
  - `TestConnectorBoundsAbort`: an `Abort` that does not return leaves the connector free.
  - `TestHubAcceptLoopRunsNoConnMethod`: the accept loop runs no Conn method.
- `sc/callbacks_test.go`:
  - `TestHubRevokedBoundedByConnectWait`: a `Revoked` that does not return after the handshake refuses at `ConnectWait` and 100 ms, frees the slot, and is counted until it returns.
  - `TestNodeConnectorCodeThatDoesNotReturnRefuses`: the Dialer, `RemoteAddr`, `ConnectionState` or the `ReadMessage` of the Connect-Accept panics or calls `runtime.Goexit`. The connection is refused, saying which code ended and how; a connection already opened is closed; and the node connects again. At v0.24.0 these run on the connector's goroutine.

Guard the new code (they pass at v0.24.0, or test code that v0.24.0 does not have):

- `server/fairness_internal_test.go`: `TestSingleWorkerServesSourcesInTurn`: with one worker the share is 1, and another source's write waits for three hooks of 100 ms at most, not behind the 8 queued.
- `client/decision_bound_test.go`: `TestDecisionReturningAtItsDeadlineIsNotOverrun`: a decision that returns as its context ends is refused as late, not counted as overrun. It fails without the 100 ms grace.
- `server/close_bound_internal_test.go`, `client/close_bound_test.go`: `TestNothingSentOnceAbandoned`: the hook or `Authorizer` abandons as a `Close` from it does, and holds that moment, before the server or client is marked closed. Its request or indication is not answered. It fails without the check in the send path.
- `sc/close_bounded_test.go`:
  - `TestCloseDuringEstablishment`: `Close` while the node's Dialer or `Revoked`, or the hub's `Revoked`, runs. The connection is closed unused, with nothing refused or admitted.
  - `TestNothingDoneAfterAbandonment/hub`: once `Close` abandoned the hub's code, nothing more is called on its connections.
- `sc/establishment_test.go`: `TestHubCloserLeavesTheRefusedOnceAbandoned`: with the closer held, the connections still waiting are left open and counted in `RefusedUnclosed`.
- `internal/group`: the group without goroutine identifiers (`TestGroupCallInline`, `TestGroupCallWithin`), and `TestPending` (a call the wait gave up on before it started never runs).
- `internal/guard`: `TestOnCallback`, `TestFramesNotInlined`.
- `internal/imports`: `TestStackReadOnlyInGuard`.

Made deterministic:

- `TestCloseAbandonsApplicationCode`, `TestLateHookAllowAfterClose`: they wait for the server's other goroutines (`synctest.Wait`) before they count what was sent or abandoned.
- `TestDecisionBoundedByItsDeadline`: it counts the facts per source; the facts of different sources are delivered in no set order.
- `TestFairQueueIdleTakesAtOnce`: it pushes past the share only once both goroutines have taken their work. Before, the push could come after they had, when the source held no work and the push was within its share; this failed about once in 10,000 runs, at v0.24.0 too.

---

## v0.24.0

**Date:** 2026-12-05
**Previous release:** v0.23.0

Requires **Go 1.26+**. Interop pins unchanged. A minor release for the server's request workers and link goroutine. One source whose hooks or decisions were slow could hold every worker or the link goroutine, so that another source's requests waited for them or were refused. Now:

- one source's requests run on an eighth of the workers at most;
- the workers and the link goroutine serve the sources in turn;
- one source holds at most an eighth of the workers' queue once half of it is taken;
- the server waits for a hook or a decision until the request's deadline at most.

`scws` is unchanged.

Consumers in otfabric (every go.mod of the organisation that requires go-bacnet):

- **bacnetctl** `server run` uses the default 4 workers, and hooks that only queue a record and return. One client address's requests now run one at a time, each for as long as its handler takes; the client sees no other change. Its other commands use no server.
- **bacnet-interop `own/go-bacnet`** uses the default workers and hooks that only write an operation line. The matrix clients send one request at a time from one address, so nothing changes for them.
- Neither reads `Server.Abandoned`. Neither needs a code change.

### Breaking

- **One source's requests run on an eighth of the workers at most** (one of the default 4; `WithSourceWorkers`). Up to v0.23.0 a source whose requests found the workers idle took them all. Then another source's requests waited for those hooks or decisions, up to their deadline, and were refused once it passed. Now a worker takes a source's request only while fewer than `max(1, workers/8)` of that source's requests run; the source's other requests wait in the queue while the other workers serve other sources. Who notices: a client that sends several requests at once from one address (the datagram sender's IPv4 address, whatever the port, or its IPv6 /64), for example a router or the nodes behind one NAT address. Its requests now run one after the other at the default 4 workers. To restore the v0.23.0 behaviour, set `WithSourceWorkers` to the number of workers ([docs/upgrading.md](docs/upgrading.md)).
- **One source holds at most an eighth of the workers' queue once half of it is taken, and the workers serve the sources in turn.** Up to v0.23.0 the workers took the requests in the order they arrived. A source that sent requests faster than its hooks or decisions returned filled the queue, and another source's requests waited behind all of it or got Abort out-of-resources. Now the workers take the requests of the source with the fewest running first, the sources in turn. Once half of `WithWorkers`' queue is taken, one source's requests take at most an eighth of it (8 of the default 64, at least one), so that one source fills half of the queue at most. Its next request is refused as at a full queue: Abort out-of-resources for a confirmed request, an unconfirmed one dropped, each a `queue_drop` diagnostic and a `FactLimit` with `ErrWorkersBusy`. Who notices: a deployment that queues more than 32 requests from one address (half of the default queue) while the workers are busy, or more than 8 while other sources fill the rest. A larger `WithWorkers` queue raises the share.
- **A hook or a decision that has not returned by the request's deadline refuses its request.** Up to v0.23.0 a worker, or the link goroutine, waited for a hook, the `Authorizer` or the route decision until it returned, whatever its context said. Now:
  - A hook runs on a goroutine of its own. The worker waits for it until the request's deadline, plus 100 ms for it to return once its context ended. An unconfirmed request's hook gets the APDU timeout from its call, which is now also its context's deadline.
  - A decision is waited for until its own deadline and 100 ms.
  - A hook that has not returned by then refuses its request with services/service-request-denied. Reinitialize, TextMessage and PrivateTransfer are not answered, as for a late result.
  - A decision that has not returned by then refuses with an error that matches `ErrLateDecision`.
  - What either allows once it returns is not applied. The call is reported as a `callback` diagnostic.

  Who notices: a hook or decision that returns after the request's deadline. Its requests were refused late before; now they are refused at the deadline.
- **While such a call has not returned, the requests of its source are refused without calling the application's code.** The server calls no hook and asks no decision for that source: its requests are refused the same way (services/service-request-denied, or `ErrLateDecision`) and reported once a second as one `callback` diagnostic. Other sources' requests are served. At most 64 such calls are left running; past that, no hook or decision is called until one returns. Who notices: a source whose hook or decision once overran. Its requests are refused until that call returns.
- **`Server.Abandoned` counts the hooks and decisions left running at their deadline.** Up to v0.23.0 it counted only the application's code that `Close` left behind. Now it also counts, until they return, the calls the server stopped waiting for at the request's deadline. Who notices: an application that reads `Abandoned` before `Close`.
- **The link goroutine takes the sources' work in turn.** Up to v0.23.0 it ran the link-layer work in the order the datagrams arrived: BBMD functions, the `Authorizer` of BVLC functions and network layer messages, and route decisions. A source whose decisions were slow delayed every other source's by its whole share. Now it takes one datagram of each source that has work queued, in turn. The work of one source keeps its order; that of different sources no longer does.

### Added

- `server.WithSourceWorkers(n)`: how many workers run one source's requests at a time (default `max(1, workers/8)`).

### Tests

- `server/fairness_internal_test.go`:
  - `TestWorkersServeEachSource` (a hook and an `Authorizer` of 1 s for one source at about 13 requests a second: another source's ReadProperty is answered within 1.5 s).
  - `TestOneSourceRunsItsShareOfTheWorkers` (a hook and an `Authorizer` of 1.6 s for every request, with one source's bursts of 4 every 1.65 s: another source's write is acknowledged within 2 s).
  - `TestOtherSourcesRunBesideABurst` (three other sources, each acknowledged within its deadline).
  - `TestSourceWorkers`.
  - `TestLinkGoroutineServesEachSource` (8 registrations whose decision takes 1 s, APDU timeout 3 s: another source's registration is answered within 2 s).
  - `TestHookBoundedByTheRequestDeadline`, `TestUnconfirmedHookBounded`, `TestDecisionBoundedByItsDeadline`, `TestOverrunsBounded`, `TestHookRefusals`.
- `server/fair_internal_test.go`: the queue's turns, its shares and its idle takers.

---

## v0.23.0

**Date:** 2026-12-05
**Previous release:** v0.22.0

Requires **Go 1.26+**. Interop pins unchanged. A minor release from the policy 1.9 work (otfabric/engineering, CONC-R01 and CONC-R02): the application's observation callbacks no longer run on the goroutines that read from the network or keep time. The server's, the client's and BACnet/SC's observers, diagnostic functions and log handlers, a BBMD's `Observe`, and the client's EventNotification and Who-Am-I handlers and `Authorizer` run on goroutines of their own, fed by bounded, ordered queues that drop and count what does not fit. The server keeps time (COV, DeviceCommunicationControl and reassembly expiry, event time delays) on a goroutine that runs none of the application's code, and waits for each object's `Poll`, and each `EvaluateEvents` of an application's object type, up to a bound. A hub's `Admit` is bounded by the connect wait, and a `VerifyOptions.Revoked` that does not return normally refuses the connection. The items under Breaking change on which goroutine and when the application's code runs; read them and [docs/upgrading.md](docs/upgrading.md) before upgrading.

`scws` is unchanged (scws/v0.6.0 requires go-bacnet v0.20.0 and works with this release).

Consumers in otfabric (every go.mod of the organisation that requires go-bacnet): bacnetctl (v0.22.0) reads, in `OpenNode` (internal/bac/sc.go), the hub connection its node's observer recorded from `FactAdmitted` once `WaitConnected` returned; with this release that fact may be delivered after `WaitConnected` returns, so its upgrade reads `Node.Connection()` instead. Its other callbacks (server hooks and logger, client observer for `FactSendRefused`, which is still delivered before the refused call returns, and the hub's observer, which appends to a queue) need no change, and it does not set `bbmd.Config.Now`. bacnet-interop's go-bacnet adapter (`own/go-bacnet`, v0.18.0) configures a BBMD without `Now` and no observer, handler or `Authorizer`, and needs no change. The probes in sast-triage are not built against releases.

### Breaking

- **`bbmd.Config.Now` is removed.** A BBMD keeps time with `time.Now`. Up to v0.22.0 `Now` was the application's code, called on the server's link goroutine for every registration and forwarded broadcast. Who notices: an application that set it, which no longer compiles; drop the field.
- **The server's observer, diagnostic function and logger handler, and a BBMD's `Observe`, run on the server's delivery goroutine**. Up to v0.22.0 they ran on the goroutine that detected the fact or condition: the receive loop for a malformed datagram, the link goroutine for a BBMD's facts and link-layer refusals, a worker or housekeeping. Now that goroutine queues them without waiting, and one delivery goroutine calls them one at a time, in the order queued. The queue holds the new `server.ObservationQueue` (256) entries; what does not fit is dropped and counted (`Server.ObservationsDropped`), and the next fact or diagnostic says how many were dropped just before it (`Fact.LostBefore`, `Diagnostic.LostBefore`, log attribute `lost_before`, `bbmd.Fact.LostBefore`). `Close` delivers what is queued within `WithCloseTimeout`, and drops and counts the rest. `FactPassword` has places of its own beyond those (the new `server.PasswordFactQueue`, 32), which no other fact or diagnostic takes, at most 4 of them for one source (an IPv4 address or an IPv6 /64 of the datagram's sender). A password check whose fact does not fit fails whatever the password, so that an application counting the facts (SECURITY.md, "A lockout after password failures") never misses a check that answered the requester, and a source that floods its checks makes only its own fail. Who notices: an application that expects a fact or diagnostic to have been delivered when the server's answer leaves, or that reads state its observer records from the request's hook.
- **The client's EventNotification and Who-Am-I handlers, observer, diagnostic function, logger handler and `Authorizer` run off the receive loop.** Up to v0.22.0 the receive loop called them, so one that waited held every answer the client was waiting for. Now the handlers (EventNotification without an event dispatcher, Who-Am-I) and the observations (`FactDecided`, diagnostics, log records) each go to an ordered queue of 256 that drops and counts (`Client.ObservationsDropped`, `LostBefore` on `Diagnostic`, `Fact`, `EventNotificationDelivery` and `WhoAmIDelivery`). The `Authorizer` decides indications from a queue of 64 in arrival order; one that does not fit is refused without asking it (the new `ErrDecisionQueueFull`: Abort out-of-resources for a confirmed request, dropped otherwise, reported as a `FactDecided`), its deadline runs from the indication's arrival, and `Close` discards the indications still waiting (`Abandoned().Discarded`). `FactSendRefused` is still delivered before the refused call returns. Who notices: an application whose handler or `Authorizer` relied on running before the next datagram was read.
- **A BACnet/SC node's and hub's `Observer` runs on a goroutine of its own**. Up to v0.22.0 the connector, the accept loop, each connection's reader, heartbeat, idle timer and writer, and `Send` called it. Now they queue the fact (256) without waiting; what does not fit is dropped and counted (`Node.ObservationsDropped`, `Hub.ObservationsDropped`, `Fact.LostBefore`). `Close` delivers what was queued within its bound and counts the rest as discarded. Who notices: an application that reads, once `WaitConnected` returns, the connection its observer recorded from `FactAdmitted`: the fact may come later; the new `Node.Connection` returns the connection at once.
- **`sc.HubConfig.Admit` is bounded by the connect wait.** Up to v0.22.0 the hub waited for `Admit` without a bound while the connection held one of `MaxConnections`. Now an `Admit` that has not returned within `ConnectWait` (default 10 s) refuses the connection (`ErrRefused` wrapping `context.DeadlineExceeded`), frees its place, and is counted in `Abandoned` until it returns. `Admit` gets the peer's claimed VMAC, Device UUID and capabilities, so an `Admit` that looks them up has latency the peer can influence; the bound caps it. Who notices: an `Admit` that takes longer than the connect wait.
- **An object's `Poll` is waited for up to `server.PollBound` (1 s).** Up to v0.22.0 housekeeping called every object's `Poll` in turn on its own goroutine and waited for each without a bound. Now each `Poll` runs on a goroutine of housekeeping's, and one that has not returned within a second is left to run: the other objects get their tick, and its object gets none until its `Poll` returned (`Server.PollsOverrun`, `Server.PollsSkipped`). So a `Poll` left past the bound can run at the same time as the next objects' `Poll`. Who notices: an application whose `Poll` (or a Schedule's `BeforeWrite` hook) takes longer than a second, which now gets fewer ticks for that object, and one whose `Poll` methods share state without a lock.
- **`EvaluateEvents` of an object of the application's own type runs apart from the library's objects, bounded by `server.EvaluationBound` (1 s).** Up to v0.22.0 the event goroutine called every object's `EvaluateEvents` in turn and waited for each without a bound. Now that of a type that is not one of package `object`'s (one that embeds such a type included) runs on a goroutine of its own, one object at a time in the order they were marked, waited for up to a second; one that has not returned by then is left to run and its object is not evaluated until it returned (`Server.EvaluationsOverrun`, `Server.EvaluationsSkipped`), and a pass lasts at most a second, leaving the objects it had no time for to the next (`Server.EvaluationsDeferred`). The transitions it returns are reported by the event goroutine as before. Who notices: an application whose `EvaluateEvents` takes longer than a second, and one whose `EvaluateEvents` shares state with package `object`'s objects without a lock, since the two now run at the same time.
- **A `VerifyOptions.Revoked` that panics or calls `runtime.Goexit` refuses the connection.** Up to v0.22.0 the hub and the node went on as if it had returned false. Now the hub aborts the connection with `FactRefused`, and the node refuses the hub connection and reconnects; the call is reported and counted.

### Added

- `server.ObservationQueue`, `Server.ObservationsDropped`, `server.PasswordFactQueue`, `server.PollBound`, `Server.PollsOverrun`, `Server.PollsSkipped`, `Server.TicksSkipped`, `server.EvaluationBound`, `Server.EvaluationsOverrun`, `Server.EvaluationsSkipped`, `Server.EvaluationsDeferred`, `server.Fact.LostBefore`, `server.Diagnostic.LostBefore`, `bbmd.Fact.LostBefore`.
- `client.ErrDecisionQueueFull`, `Client.ObservationsDropped`, `LostBefore` on `client.Diagnostic`, `client.Fact`, `client.EventNotificationDelivery` and `client.WhoAmIDelivery`.
- `sc.Node.Connection`, `Node.ObservationsDropped`, `Hub.ObservationsDropped`, `sc.Fact.LostBefore`.

### Fixed

- **Expiry and event time delays no longer wait for the objects' `Poll`, and a `Poll` that blocks delays only its own object.** Up to v0.22.0 one housekeeping goroutine ran every object's `Poll` and then ended expired COV subscriptions, DeviceCommunicationControl periods and stale reassemblies and ticked event detection. With many objects (objects created through CreateObject included) whose `Poll` took 1 ms, they ended seconds late (10000 such objects: about 10 s), and one `Poll` that did not return stopped every object's tick and kept a subscription's and a reassembly's place among the limits indefinitely. Now a timekeeping goroutine that runs none of the application's code ends them and ticks event detection once a second, and hands the tick to housekeeping. Housekeeping runs each `Poll` on a goroutine of its own and waits for it up to the new `PollBound` (1 s); at the bound it goes on with the next object, counts the call (`Server.PollsOverrun`, and a `callback` diagnostic), and gives that object no tick until its `Poll` returned (`Server.PollsSkipped`). A tick that finds the previous pass still running is skipped for `Poll` and counted (`Server.TicksSkipped`), with one `callback` diagnostic per run of skipped ticks.
- **Event detection of the library's objects no longer waits for the application's `EvaluateEvents`.** Up to v0.22.0 the event goroutine ran every object's `EvaluateEvents` in turn: with 10000 objects created through CreateObject whose `EvaluateEvents` took 1 ms, the application's own alarm (time delay 1 s) left normal about 13 s late, and one that did not return stopped event detection for every object. Now the library's objects are evaluated on the event goroutine and the application's types apart, bounded (see Breaking).
- **The `Authorizer` of the server and of the client gets its own copy of `Request.Payload` and `Indication.Payload`.** A decision that changes or keeps the payload changes nothing the library decodes or answers.
- **The BACnet/SC callbacks get their own copies of certificates.** `Admit`, `VerifyOptions.Revoked`, the `Observer` and `Hub.Connections` get certificates that share no memory with the ones the node or hub verified.

### Tests

- `server/observations_internal_test.go`: `TestObserverDoesNotHoldTheReceiveLoop`, `TestDiagnosticFunctionDoesNotHoldTheReceiveLoop`, `TestLogHandlerDoesNotHoldTheReceiveLoop`, `TestObserverDoesNotHoldTheLinkGoroutine`, `TestObserverDoesNotHoldAWorker`, `TestBBMDObserveDoesNotHoldTheLinkGoroutine` (C1): with the observer, the diagnostic function, the log handler or a BBMD's `Observe` held, the server goes on answering; `TestObservationsDroppedWhenTheQueueIsFull`, `TestLostBeforeInDiagnosticsAndLog`, `TestBBMDFactsShareTheDeliveryQueue`, `TestBBMDAloneHasADeliveryGoroutine`; `TestCloseDeliversWhatIsQueued`, `TestCloseBoundsTheDelivery` (C11); `TestNoDeliveryGoroutineWithoutObservers` (C12).
- `server/password_fact_internal_test.go`: `TestPasswordCheckWithAFullQueue` (with the queue full of `FactLimit`, a correct password passes), `TestPasswordCheckWithoutItsFactFails` (a source over its share fails its own check; another source's correct password passes); `internal/lane` `TestLaneReservedPlaces`; `e2e.TestPasswordLockoutRecipe` waits for each fact.
- `server/tick_internal_test.go`: `TestTimeKeptWithManyPolledObjects`: 10000 objects created through CreateObject whose `Poll` takes 1 ms: a subscription, a reassembly and an alarm's time delay end at the first second after their time, and the skipped ticks are counted; `TestTimeKeptWithABlockedPoll`: the same among 200 slow objects, one of which does not return, counted as overrun; `TestBlockedPollDelaysOnlyItsObject`: while one object's `Poll` does not return, the others get their tick every second, and that object gets it again once it returned; `TestPollThatEndsAtItsBound`, `TestPassEndsWhenCloseBegins`, `TestObjectRemovedDuringAPass`, `TestNoPollOnceTheServerStopsStarting`, `TestStopTimerEmptiesAFiredTimer`. `server/expiry_internal_test.go`: `TestExpiredSubscriptionFreedWhilePollHeld`, `TestStaleReassembliesFreedWhilePollHeld`, `TestExpiryOnTimeWithSlowObjects`.
- `server/evaluation_internal_test.go`: `TestAlarmOnTimeWithManyEvaluatedObjects` (10000 objects created through CreateObject whose `EvaluateEvents` takes 1 ms: the application's alarm leaves normal by the first second after its time delay), `TestBlockedEvaluationDelaysOnlyItsObject`. Both fail at v0.22.0. `TestApplicationTransitionsReported`.
- `server/authorize_payload_internal_test.go`, `client/callback_queue_test.go`: `TestAuthorizerPayloadIsACopy`.
- `client.TestForeignDeviceIgnoresLocalOriginalBroadcast` waits for the diagnostic, which the delivery goroutine now delivers after the packet was handled.
- `client/callback_queue_test.go`: `TestNoApplicationCodeOnTheReceiveLoop` (C1), `TestHandlerQueueDropsAndCounts`, `TestObservationQueueDropsAndCounts`, `TestAuthorizerQueueBound`, `TestDecisionDeadlineRunsFromArrival` (C7), `TestCloseDiscardsUndecidedIndications`, `TestCloseDrainsTheHandlerQueueWithinTheBound` (C11).
- `sc/callbacks_test.go`: `TestNodeObserverDoesNotHoldTheConnection`, `TestHubObserverDoesNotHoldAccepting` (C1), `TestObserverDropsAndCounts`, `TestObserverWithoutDelivery`, `TestCloseDeliversObservedFacts`, `TestHubAdmitBoundedByConnectWait`, `TestHubRevokedThatDoesNotReturnRefuses`, `TestNodeRevokedThatDoesNotReturnRefuses` (C10), `TestCallbacksGetTheirOwnCertificate`, `TestCopyCertificate`, `TestConnectionWhileTheObserverIsHeld`.
- `bbmd/lane_test.go`: `TestObserveQueuedOnTheContextLane`, `TestLostBeforeFromTheContextLane`, `TestObserveWithoutALaneOnTheCaller`.
- `internal/lane`: the bounded ordered queue (`TestLaneDeliversInOrderAndCountsWhatItDrops`, `TestLaneCloseDeliversWhatIsQueued`, `TestLaneDiscard`, `TestLaneContext`); `internal/goid`, `internal/guard`: `TestGroupAbandon`, `TestGroupCallWithin`, `TestGroupWaitForTail`, `TestCallWithin`.
- The tests that hold the application's code fail at v0.22.0, where that code runs on the goroutine the test shows is not held; TESTING.md has the rows.

---

## v0.22.0

**Date:** 2026-12-05
**Previous release:** v0.21.1

Requires **Go 1.26+**. Interop pins unchanged. A minor release from the policy 1.8 work (otfabric/engineering, CONC-R01 and CONC-R02): `Close` of `server.Server`, `client.Client`, `sc.Node` and `sc.Hub` no longer waits without a bound for the application's code that does not return, counts what it leaves running, and starts none of the application's code once it has. `client.Client.Close` may now be called from the client's callbacks. The items under Breaking change what `Close` waits for; read them and [docs/upgrading.md](docs/upgrading.md) before upgrading.

This release **closes** BAC-1, BAC-8 and the bounded part of BAC-10 of the policy 1.8 assessment of go-bacnet, and the `Device.Rename` and panic-value parts of BAC-13. The assessment's other findings stay open. `scws` is unchanged (scws/v0.6.0 requires go-bacnet v0.20.0 and works with this release).

Consumers in otfabric (every go.mod of the organisation that requires go-bacnet): bacnetctl (v0.20.0) runs a server whose hooks append to a queue without waiting, a client with an observer and a logger, and BACnet/SC nodes and hubs whose observers append to the same kind of queue; none of its callbacks waits, and it defines no `Property` functions, so it needs no code change. bacnet-interop's go-bacnet adapter (`own/go-bacnet`, v0.18.0) runs a server whose hooks write one line to standard output, and needs no change either. The probes in sast-triage are not built against releases.

### Breaking

- **`server.Server.Close` waits for the application's code up to a bound** (BAC-1). Up to v0.21.1 `Close` cancelled the server's context and then waited without a bound for every hook, object, `Poller`, `EventReporter`, `Authorizer`, route decision, BBMD, observer, diagnostic function and logger handler that was running: one that ignored its context kept `Close` from returning. Now `Close` waits for them up to the new `WithCloseTimeout` (default `DefaultCloseTimeout`, 5 s). Code still running then is abandoned: `Close` returns, the new `Server.Abandoned` counts it until it returns, no goroutine of the server waits for it, and none of the application's code is started afterwards (counted as discarded). What the abandoned code allows once it returns is not applied, and nothing is sent. Who notices: an application whose hooks or objects take longer than 5 s to return once `Close` cancelled their context, and that relied on `Close` returning only after they had.
- **The application's `Property` functions and objects are not called once the context of the read or write has ended.** `object.Base` no longer calls a property's `Get`, `Set`, `GetContext` or `SetContext` with a context that has ended (the request's APDU timeout, the server's `Close`): the read or write fails with the context's error. The server calls no hook or object for the next property of a ReadPropertyMultiple, the next write of a WritePropertyMultiple, the next object read of a COV notification, a Schedule's write or a Trend Log's source once that context has ended. Up to v0.21.1 they were called, and their answer was not sent. Who notices: an application that calls `ReadProperty` or `WriteProperty` of a `Base` itself with a context that has ended.
- **`client.Client.Close` waits for the application's callbacks up to a bound, and may be called from them** (BAC-8). Up to v0.21.1 `Close` waited without a bound for every running callback and had the event dispatcher deliver its whole queue first; a `Close` called from a callback never returned. Now `Close` waits up to the new `WithCloseTimeout` (default `DefaultCloseTimeout`, 5 s); the dispatcher delivers what it has queued within that bound. A callback still running then is abandoned, what is still queued is discarded, both counted by the new `Client.Abandoned`, and no callback is started afterwards. A `Close` from a callback waits for every goroutine of the client but its own and returns; nothing more is started on that callback's goroutine. Who notices: an application whose callbacks take longer than 5 s at `Close`, or that relied on `Close` delivering the whole dispatcher queue.
- **`sc.Node.Close` and `sc.Hub.Close` stop waiting for the application's code after `DisconnectWait` plus the new `CloseTimeout`** (BAC-10). Up to v0.21.1 `Close` waited without a bound for an `Observer`, `Admit`, `Dialer` or `VerifyOptions.Revoked` that did not return. Now `Close` returns at that bound; `Node.Abandoned` and `Hub.Abandoned` count the code it left running until that code returns, and the observations not delivered afterwards. No other goroutine of the node or hub is left. A connection the `Dialer` returns after `Close` began is closed without being verified. Who notices: an application whose callbacks take longer than that at `Close`.

### Added

- `server.WithCloseTimeout`, `server.DefaultCloseTimeout`, `server.Abandonment`, `Server.Abandoned`.
- `client.WithCloseTimeout`, `client.DefaultCloseTimeout`, `client.Abandonment`, `Client.Abandoned`.
- `sc.NodeConfig.CloseTimeout`, `sc.HubConfig.CloseTimeout`, `sc.DefaultCloseTimeout`, `sc.Abandonment`, `Node.Abandoned`, `Hub.Abandoned`.

### Fixed

- **A notifier of `Device.Observe` may rename the object it is told about** (BAC-13). Up to v0.21.1 `Device.Rename` called the notifiers with its rename lock held, so a notifier that called `Rename` waited for itself. The change is now dispatched after the lock is released.
- **A panic value is described without calling its methods** (BAC-13). Up to v0.21.1 the `callback` diagnostic formatted the value the application's code panicked with by `fmt.Sprint`, which calls its `Error` or `String` method on the server's goroutine that reports it. Now a string, and the text of an error made by `errors.New`, `fmt.Errorf` or the runtime, are reported as they are, and any other value by its type ("panic value of type …").

### Tests

- `server/close_bound_internal_test.go`: `TestCloseAbandonsApplicationCode` (C11): a hook, a property `Get` (in a ReadPropertyMultiple) and `Set` (in a WritePropertyMultiple), the `Authorizer`, the observer and the diagnostic function on a worker, a `Poller` on housekeeping, `EvaluateEvents` on the event goroutine and an object read for a COV notification, none of which returns: `Close` returns after the close timeout, `Abandoned` counts the code until it returns, nothing is sent or applied afterwards, the next property or write is not called, and no goroutine is left; `TestNoApplicationCodeAfterAbandonment`; `TestWithCloseTimeoutMustBePositive`; `TestPanicValueDescribedWithoutApplicationCode` (C10).
- `server/object`: `TestPropertyFunctionsNotCalledOnceTheContextEnded`, `TestScheduleWriteNotMadeOnceTheContextEnded`, `TestTrendLogSourceNotReadOnceTheContextEnded`; `TestRenameFromANotifier` (C2).
- `client/close_bound_test.go`: `TestCloseFromCallback` (L10, C4: each callback kind), `TestNoCallbackAfterCloseOnItsGoroutine`, `TestCloseAbandonsCallbackThatDoesNotReturn` (C11, each callback kind), `TestCloseDrainsTheDispatcherWithinTheBound`, `TestWithCloseTimeoutMustBePositive`, `TestNothingStartedOnceCloseBegan`. `TestCallbackCallsClose`, which pinned the old hang, is removed.
- `sc/close_bounded_test.go`: `TestNodeCloseAbandonsTheObserver`, `TestNodeCloseAbandonsTheDialer`, `TestNodeCloseAbandonsRevoked`, `TestHubCloseAbandonsAdmit`, `TestHubCloseAbandonsTheObserver`, `TestHubCloseAbandonsRevoked` (C11), `TestNothingDoneAfterAbandonment`, `TestCloseTimeoutConfig`.
- `internal/goid`, `internal/guard`: the bounded wait, the accounting of abandoned and discarded calls (`TestGroupWaitForCountsAnAbandonedCallOnce`: a Call whose wait ends at the bound is counted once, not again as a goroutine left in the application's code), and `Describe`.
- `TestChaosServer`: the requesters retransmit when their APDU timeout passes, as `TestQueuedRequestDeadlineFromArrival` expects of a requester. A request that waited out its APDU timeout in the queue is dropped unanswered, and on a loaded machine the test failed waiting for an answer that only a retransmission brings.
- Each C11 test fails at v0.21.1, where `Close` does not return while the code it waits for does not; TESTING.md has the rows.

---

## v0.21.1

**Date:** 2026-12-04
**Previous release:** v0.21.0

Requires **Go 1.26+**. Interop pins unchanged. No API change. A patch release that **closes** [GHSA-p6f8-9gwr-jf42](https://github.com/otfabric/go-bacnet/security-advisories/GHSA-p6f8-9gwr-jf42): v0.21.0 moved the BBMD, the `Authorizer` of BVLC functions and network layer messages and the route decision off the receive loop onto a link goroutine with a queue of 64 datagrams, but one sender could still fill that queue alone while a decision waited, and so delay or drop the link-layer work of every other peer. Now one source holds at most an eighth of the queue.

### Fixed

- **One source holds at most 8 places of the link goroutine's queue** (GHSA-p6f8-9gwr-jf42). Up to v0.21.0 one sender could take all 64 places while a link-layer decision waited, and the BVLC functions, broadcasts for the BBMD, I-Am-Router-To-Network messages and routes of every other peer were refused (`ErrLinkBusy`) until the queue drained. Now the work of one source, the datagrams of one IPv4 address whatever their port (an IPv4 address mapped into IPv6 counts as the IPv4 address), holds at most 8 places, queued or running, so that it takes 8 sources to fill the queue. A source's next such work is refused as at a full queue (a BVLC function that has a NAK is answered with it, the rest is dropped), while the work of other sources is still queued. Such a refusal is counted on the receive loop, not reported there: the housekeeping goroutine reports the count once a second as one `queue_drop` diagnostic ("link-layer work dropped: its source holds its share of the link goroutine's queue", with `dropped`, `total`, `share` and `last_source`), and it is not a `FactLimit`, so that a flooding sender costs the receive loop no observer or logger call per datagram. A refusal at the full queue is reported as before. The source is the datagram's UDP source address, which a sender that forges addresses chooses: the share binds the senders that do not forge it, and the queue's bound of 64 caps the others (SECURITY.md, LIMITATIONS.md). Who notices: a deployment that queues more than 8 such datagrams from one address while a decision waits, for example a peer BBMD that forwards the broadcasts of a busy network, or the nodes behind one NAT address; see [docs/upgrading.md](docs/upgrading.md). Without a BBMD, an `Authorizer` or a route decision nothing changes.

### Tests

- `server/linkshare_internal_test.go`: with the link goroutine held, one source, from several ports, takes 8 places and its next registration is answered with its NAK at once, counted and reported by housekeeping as one `queue_drop` diagnostic, not as a `FactLimit` (`TestLinkShareBoundsOneSource`); another source is still queued and answered, and the first source's places are given back as its work runs (`TestLinkShareLeavesOtherSourcesServed`); 7 sources over their share, an I-Am-Router-To-Network and a route included, leave the eighth's share free, and only 8 sources fill the queue (`TestLinkShareEightSourcesFillTheQueue`). Each fails at v0.21.0.
- `server/linkshare_source_internal_test.go`: the source of an address: an IPv4 address whatever the port, an IPv4 address mapped into IPv6 as that address, an IPv6 address by its /64 (`TestLinkShareSourceOf`); work without a valid address takes no share (`TestLinkShareWithoutSource`).
- TESTING.md: the C5 row names the share tests.

---

## v0.21.0

**Date:** 2026-12-04
**Previous release:** v0.20.0

Requires **Go 1.26+**. Interop pins unchanged. A minor release from the policy 1.8 work (otfabric/engineering, CONC-R01 and CONC-R02). It carries the fixes prepared as v0.20.1, which was not released on its own: `sc.Node.Close` and `sc.Hub.Close` now do what they say (return when every goroutine of the node or hub has ended) also when the application's code calls them, and a hook's context ends "at the APDU timeout and at Close" as `server.Hooks` says, so a result after that is no longer applied. On top of these, the application's `Property.Get` and `Set` functions no longer run under their object's lock, and the link-layer decisions no longer run on the receive loop. The items under Breaking change when that code runs; read them and [docs/upgrading.md](docs/upgrading.md) before upgrading. The items under Fixed say who notices.

This release **closes** BAC-7 and BAC-5 and the patch part of BAC-10 of the policy 1.8 assessment of go-bacnet: the reentrant `Close` of the node and the hub, on the existing goroutine-identifier mechanism of `server.Server`, which stays transitional, and their library goroutines joined. It **does not close** BAC-10's bounded `Close`, nor BAC-1 and BAC-8: `Server.Close`, `Client.Close`, `Node.Close` and `Hub.Close` still wait without a bound for application code that does not return, and `Client.Close` must still not be called on a callback's own goroutine. These follow in a minor release.

Released with [`scws/v0.5.0`](scws/RELEASE.md#v050), which **closes** BAC-9: `scws.Listener` bounds and accounts for the connections in their opening (TLS handshake and upgrade request), and its `Close` no longer leaves their goroutines unaccounted. That module's release has `### Breaking` notes; go-bacnet's API and behaviour are unchanged by it.

It **closes** BAC-3 for the decisions: the BBMD, the `Authorizer` of BVLC functions and network layer messages, and the route decision run on a link goroutine with a bounded queue of their own, no longer on the receive loop. The observer, the diagnostic function and the logger still run on the receive loop for what it notices (a malformed datagram, a repeated request); that part of BAC-3 stays open.

It **closes** BAC-2 for `Property.Get` and `Set`: they run without the object's lock, a write that meets a `Set` of the same object is refused at once instead of waiting, and `GetContext` and `SetContext` give them the request's context. `object.Base`'s `Update` and `View` still run their function under the object's lock, on the goroutine of the application that calls them, as documented. The other findings of the assessment stay open.

### Breaking

- **The application's `Property.Get` and `Set` run without the object's lock** (BAC-2). Up to v0.20.0 a `Get` ran with the object's lock held for reading and a `Set` with it held for writing, so a `Set` ran one at a time with every other write of the object and with `Update`, and neither could call its own object, nor `Server.Close`. Now both run after the lock is released. A `Get` runs alongside writes of its object, and a `Set` alongside its object's reads and the library's writes of it: each must guard what it reads and changes itself. One `Set` of an object runs at a time: a write to a property with a `Set` that meets a `Set` of the same object still running is refused at once with the new `object.ErrBusy`, which a peer receives as an Error PDU device/busy, where it used to wait. Both may now call any object, their own included, and `Server.Close`. The properties of the library's own objects are unchanged. Who notices: a `Get` or `Set` that relied on the object's lock to exclude other access to its state, and a peer that writes two such properties of one object at the same time. See [docs/upgrading.md](docs/upgrading.md).
- **The BBMD, the `Authorizer` of BVLC functions and network layer messages, and the route decision run on a link goroutine** (BAC-3). Up to v0.20.0 they ran on the receive loop, which every peer shares: while one of them waited, no datagram was read. Now the receive loop queues that work for one link goroutine, which runs it in the order the datagrams arrived, and goes on: a request that revealed a route is served while the route is decided, and the route is recorded once it is allowed. With the link goroutine held and its queue of 64 datagrams full, the next such work is refused at once: a BVLC function that has a NAK is answered with it, and a broadcast for the BBMD, an I-Am-Router-To-Network or a route is dropped, each a `queue_drop` diagnostic and a `FactLimit` with the new `server.ErrLinkBusy`. Who notices: a decision or a `bbmd.Config.Observe` that relied on running on the receive loop, for example on its order against unicast requests, and a deployment that sends more than 64 such datagrams while a decision waits. Without a BBMD, an `Authorizer` or a route decision nothing changes. See [docs/upgrading.md](docs/upgrading.md).

### Added

- `object.Property.GetContext` and `SetContext`: `Get` and `Set` with the context of the read or write, which ends at the request's APDU timeout and when the server closes. When set, they are used instead of `Get` and `Set`.
- `object.ErrBusy` (device, busy).
- `server.ErrLinkBusy`, the error of a `FactLimit` for link-layer work refused at a full queue.

### Fixed

- **`sc.Node.Close` and `sc.Hub.Close` return when called from the application's code** (BAC-10). Up to v0.20.0 a `Close` from the `Observer` on the node's hub connector, for example on a refusal, waited for the connector, which waited for the observer: neither returned, and neither did a server or client using the node as its transport. `Hub.Close` from `Admit` or from the observer waited for its own serve goroutine the same way. Now `Close` waits for every goroutine of the node or hub but the one it was called on, which ends once the code that called `Close` returns. Called on the hub connector, or on a hub connection's serve goroutine, `Close` closes that connection at once, without a Disconnect-Request, since the goroutine that would disconnect it waits for the call. Who notices: code that closed a node or hub from a callback and had it hang.
- **`sc.Node.Close` and `sc.Hub.Close` join every goroutine of the node or hub** (BAC-10). The reader, heartbeat and writer of a hub connection, and the hub's per-connection reader, idle timer and writer, were not counted: `Close` returned while a reader still ran the observer. They are counted now, and none is left once `Close` returns. Who notices: an application whose observer blocks on a connection's reader; `Close` now waits for it, which it already did for the connector and the serve goroutines.
- **A client's diagnostic function may close the subscription whose event was dropped** (BAC-7). Up to v0.20.0 a dropped COV notification and an event dispatcher overflow were reported while the subscription's or the dispatcher's lock was held. A diagnostic function that called `Subscription.Close`, or that waited for `Client.Close` running on another goroutine, waited for that lock, which the receive loop held while it waited for the diagnostic function: the client stopped receiving for good, and `Client.Close` never returned. Both are now reported after the lock is released. A `Subscription.Close` on the receive loop still ends at the APDU timeout, since the loop cannot read the cancellation's answer meanwhile.
- **A hook that allows too late changes nothing** (BAC-5). Up to v0.20.0 a write, list change, file write or delete that `BeforeWrite` or `BeforeDelete` allowed after its request's APDU timeout, or after `Close` began, was applied. The device object outlives the server, so such a write persisted after `Close` returned. Now, after each hook, the server refuses when the request's context has ended or the server is closed: nothing is applied, the request is answered with services/service-request-denied (nothing is sent after `Close`), and a `transaction` diagnostic "late result of a hook discarded" names the hook. `Reinitialize`, `TextMessage` and `PrivateTransfer` act themselves: their late result is not acknowledged (no answer is sent), and the diagnostic marks the outcome uncertain. A Schedule's write whose `BeforeWrite` returns after `Close` is not made. Who notices: a hook that took longer than the APDU timeout (3 s by default, `WithTransactionOptions`) and saw its write applied.
- **A queued request's deadline counts from its arrival** (BAC-5). The APDU timeout of a confirmed request started when a worker took it from the queue, so a request could run long after its requester gave up. Now it counts from when the request was complete, so a hook gets what is left of it, and a request that waited in the queue for its whole APDU timeout is dropped unanswered, reported as a `queue_drop` diagnostic; its retransmission is served as a new request. Who notices: a server whose workers are all busy for longer than the APDU timeout.

### Tests

- `sc/close_reentry_test.go`: `Close` from the observer on the hub connector and on a reader, from the `Dialer`, from `Admit`, from the observer on a serve goroutine and on the accept loop (C4); `Close` from two goroutines (L2); `Close` joins the reader while an observer holds it, and no goroutine of package `sc` is left afterwards (L3); nothing is started once `Close` began. `sc` now fails its run when a test leaves a goroutine behind (`internal/leak`).
- `client/diagnostic_reentry_test.go`: the diagnostic function of a COV drop closes the subscription (C2), and the diagnostic function of a COV drop or a dispatcher overflow waits for `Client.Close` on another goroutine to reach the transport (C4). Without the fix each deadlocks.
- `server/late_hook_internal_test.go`: every hook that allows after its deadline and after `Close`, for WriteProperty, AddListElement, AtomicWriteFile, DeleteObject, ReinitializeDevice, ConfirmedTextMessage and ConfirmedPrivateTransfer, and a Schedule's write (C7); the deadline of a queued request counts from its arrival, and a request whose APDU timeout passed in the queue is dropped (a queued variant of `TestSlowHookHoldsOnlyItsWorker`). `TestUnsetPathAllocations` keeps its budget: the deadline is set with `context.WithDeadline` where `context.WithTimeout` was.
- `internal/goid`: the server's goroutine-identifier share moved there as `goid.Group`, now shared by `server`, `sc.Node` and `sc.Hub`, with tests of its own. A connection admitted just before `Close` began still starts its reader and gets its Disconnect-Request, as before (`TestHubRefusals`).
- `server/object/provider_test.go`: a held `Get` leaves its object's other properties readable and writable and its `Update` running (C1); two `Set` functions that write each other's objects, run at the same time, both return, their inner writes refused with `ErrBusy` (C2, C3); a `Set` that panics or calls `runtime.Goexit` leaves the object writable (C10); a refused write does not wait for the object's lock; `GetContext` and `SetContext` receive the request's context. `TestCloseFromApplicationCode` (`server`) calls `Close` from a `Get` and a `Set` (C4).
- `server/link_internal_test.go`: while the `Authorizer` of a BVLC function or a network layer message, or the route decision, is held, a client's ReadProperty is answered, and once it returns what it allowed is done (C1); with the link goroutine held and its queue full, the next BVLC function is answered with its NAK at once and a broadcast, a network layer message and a route are dropped and reported, while the request that revealed the route is answered (C5); without any of them there is no link goroutine (C12, with `TestUnsetPathAllocations`).
- TESTING.md: `sc.Node` and `sc.Hub` rows of the lifecycle matrix, and a table of the callback regression rows (C1 to C12) covered so far.

---

## v0.20.0

**Date:** 2026-12-02
**Previous release:** v0.19.0

Requires **Go 1.26+**. BACnet/SC verifies a peer's operational certificate as ANSI/ASHRAE 135-2024, AB.7.4 (printed pp. 1488-1489), asks: well formed, valid at the current time, not revoked when that is known, and directly signed by one of the locally configured issuer certificates, meaning its signature validates with that certificate's public key. By default nothing else is checked of either certificate. Go's chain validation, the verification of v0.19.0, becomes opt-in hardening (`sc.StrictX509Validation`). The issuer certificates must now be given as certificates, since an `x509.CertPool` cannot list them. A configuration with only a `RootCAs` pool is refused, with a message that says what to set. The node and the hub function send the Hello header option as 135-2024, AB.2.3.1.2 (printed p. 1467), asks: in every Connect-Request and every Connect-Accept. A legacy compatibility mode omits it for peers that predate it. The advertised protocol revision does not change.

### Breaking

- **A `RootCAs` pool alone is a configuration error.** `sc.NewNode`, `sc.NewHub` and `sc.TLSConfigWith` return `sc.ErrTLSConfig` for a `tls.Config` with `RootCAs` and no `sc.VerifyOptions.Issuers`, unless `sc.StrictX509Validation` is selected. `sc.TLSConfig` is deprecated and always fails, because a `tls.Config` cannot carry the issuer certificates. Migrate in one of two ways:

  ```go
  // The AB.7.4 verification (default): the issuer certificates themselves.
  cas, err := x509.ParseCertificates(caDER) // or each PEM block's Bytes
  cfg := sc.NodeConfig{ /* ... */
  	TLS:    &tls.Config{Certificates: []tls.Certificate{operational}},
  	Verify: sc.VerifyOptions{Issuers: cas},
  }
  ```

  ```go
  // Keep the v0.19.0 verification against the pool, as hardening.
  cfg := sc.NodeConfig{ /* ... */
  	TLS:    &tls.Config{Certificates: []tls.Certificate{operational}, RootCAs: pool},
  	Verify: sc.VerifyOptions{Mode: sc.StrictX509Validation},
  }
  ```

  `sc.HubConfig.Verify` works the same way. With a custom transport, call `sc.TLSConfigWith(base, opts)` in place of `sc.TLSConfig(base)`.
- **The default accepts peers that v0.19.0 refused**: a peer whose issuer certificate is expired or not yet valid, is not marked as a CA, lacks the certificate-signing key usage, or has name constraints that exclude the peer, and a self-signed peer certificate that is itself configured as an issuer certificate. `StrictX509Validation` keeps refusing all of these.
- **Both modes refuse** a peer certificate signed with MD5 or SHA-1, which `crypto/x509`'s `CheckSignature` would accept for SHA-1, and abort the handshake with bad_certificate. This is TLS 1.3, which AB.7.4 requires: RFC 8446, 4.4.2.4 requires it for MD5 and recommends it for SHA-1. v0.19.0 refused both too. Only the signature the verification validates is restricted: an issuer certificate self-signed with SHA-1, or signed with MD5, serves as an issuer in both modes, since its own signature is never validated.
- **The Hello header option is sent by default.** The node includes it in every Connect-Request, and the hub function in every Connect-Accept, whatever the Connect-Request held (in v0.19.0 the node sent it only with `SendHello`, and the hub only in answer to a node's Hello). It is a destination option with 'Must Understand' clear and capabilities 0: identity relay is not implemented, so it is never advertised. Those capabilities never change, so the reconnection AB.2.3.1.2 asks for after a change of capabilities never arises. This affects peers that predate the Hello option (protocol revision 29), such as bacnet-stack 1.7.0. For those, restore the v0.18.0 wire behaviour with the legacy compatibility mode, which omits the option and changes nothing else. It is a documented deviation from AB.2.3.1.2 (LIMITATIONS.md), and neither side ever falls back to it on its own:

  ```go
  node := sc.NodeConfig{ /* ... */ LegacyHello: true} // the hub function predates revision 29
  hub := sc.HubConfig{ /* ... */ LegacyHello: true}   // the nodes predate revision 29
  ```
- `sc.VerifyState(cs, roots, now)` is now `StrictX509Validation` against `roots`. A nil `roots` returns `sc.ErrTLSConfig` (was `sc.ErrPeerCertificate`).

### Added

- `sc.VerifyOptions{Issuers []*x509.Certificate; Mode sc.ValidationMode; Revoked func(peer, issuer *x509.Certificate) bool}`:
  - `Issuers` is the only source of trust. Several are allowed, for rotation, and they are copied. Peer-sent intermediates are never used, and neither are the system roots.
  - `Mode` is `sc.BACnetSCValidation` (default) or `sc.StrictX509Validation`.
  - `Revoked` is the application's revocation information (AB.7.4 (c)). A certificate it reports revoked is refused, and so is one for which it panics.
- `sc.TLSConfigWith(base, opts)` and `sc.VerifyStateWith(cs, roots, now, opts)`.
- `sc.NodeConfig.Verify` and `sc.HubConfig.Verify`: the options of the handshake and of the check after it, the same in both.
- `sc.ValidationMode` with `String`.
- `sc.NodeConfig.LegacyHello` and `sc.HubConfig.LegacyHello`: the legacy compatibility mode for peers that predate the Hello option.

### Deprecated

- `sc.NodeConfig.SendHello` has no effect: the node sends the Hello option unless `LegacyHello` is set.

### Changed

- The default verification (`sc.BACnetSCValidation`), on both sides of every handshake (`VerifyConnection`, so resumed sessions too, though session resumption stays disabled):
  - the peer certificate parsed, and is valid at now;
  - its signature algorithm is ECDSA or RSA (PKCS #1 v1.5 or PSS) with SHA-256/384/512, or Ed25519;
  - `issuer.CheckSignature(peer.SignatureAlgorithm, peer.RawTBSCertificate, peer.Signature)` succeeds for one configured issuer certificate;
  - `Revoked`, when set, does not report it revoked.

  `StrictX509Validation` runs all of these and then `x509.Certificate.Verify` against the issuer certificates, requiring a chain of exactly two, so it never accepts what the default refuses. The application's `VerifyPeerCertificate` and `VerifyConnection` run after the library's verification and can only refuse more. The `VerifiedChains` they see is empty.

### Documentation

- SECURITY.md (BACnet/SC: both modes, the issuer certificates, revocation, identity left to the application), LIMITATIONS.md:
  - what "well formed" means;
  - the signature algorithm decision;
  - revocation only through the application;
  - what strict mode adds;
  - the pool limitation;
  - AB.7.4 and AB.2.3.1.2, the two clauses checked against the 135-2024 text;
  - MD5 and SHA-1 refused as RFC 8446, 4.4.2.4 has it, no longer listed as a check beyond AB.7.4;
  - the Hello option sent as AB.2.3.1.2 has it, and the legacy compatibility mode as a deviation.
- INTEROP.md: bacnet-stack 1.7.0 predates the Hello option and runs against go-bacnet in the legacy compatibility mode; the default Hello behaviour has own-stack and wire-level conformance tests only, no independent peer yet.
- ERRORS.md, API.md (Peer capabilities: the Hello option, the legacy compatibility mode), INTEROP.md (135-2024 makes the Subject Alternative Name no criterion of a datalink connection), docs/adr/0001 (amended), `sc.ConnInfo.PeerCertificate`, the `sc` package comment; docs/api regenerated.

### Tests

- `TestCertificateMatrix`, the release gate: a `sc.Node` and a `sc.Hub` over mutual TLS 1.3, with the node verifying the hub and the hub verifying the node, in both modes (64 runs, deterministic in a synctest bubble). Results as default/strict:

  | Case | Default/strict |
  |---|---|
  | valid direct | A/A |
  | expired issuer | A/R |
  | issuer without CA flag | A/R |
  | issuer without certSign | A/R |
  | issuer name constraints excluding the peer | A/R |
  | expired operational certificate | R/R |
  | operational certificate not yet valid | R/R |
  | revoked (known) | R/R |
  | unknown issuer | R/R |
  | invalid signature | R/R |
  | only indirectly signed | R/R |
  | missing peer certificate | R/R |
  | issuer self-signed with SHA-1, peer ECDSA-SHA256 | A/A |
  | issuer signed with MD5, peer ECDSA-SHA256 | A/A |
  | operational certificate signed with SHA-1 | R/R |
  | application hook refuses | R/R |

  Strict mode accepts the SHA-1 and MD5 issuers because Go's chain validation does not check the signature of the certificate the chain ends at. Go cannot sign with MD5, nor is there an ECDSA algorithm with MD5, so the MD5 issuer is an ECDSA CA certificate signed with MD5WithRSA by an RSA key, built by the test, not self-signed.

- `TestVerifyStateWith`:
  - a SHA-1 and an MD5 signature;
  - a panicking revocation hook;
  - two issuers;
  - an issuer valid only in the future, or not overlapping the peer certificate;
  - a self-signed issuer;
  - the pool-only strict path and `sc.VerifyState`.
- `TestVerifyStateWithErrors`, `TestTLSConfigWithRejects` (each configuration error and its message), `TestTLSConfigWithOptions` (`GetConfigForClient` gets the same options; `TLSConfigWith` and the node copy `Issuers`). `sc` stays at 100% statement coverage.
- Hello, between go-bacnet's own node and hub and at the wire level:
  - `TestHelloNodeAndHub`: default node and hub (Hello both ways, capabilities 0 recorded on both sides), legacy node with default hub, default node with legacy hub, legacy with legacy.
  - `TestNodeHelloCapabilities` and `TestHubHelloCapabilities`:
    - the exact octets of the option sent (`0x22 0x00 0x01 0x00` after control octet `0x02`);
    - a peer without Hello (none assumed), and received capabilities `0xFE` and `0xFF` with the reserved bits ignored;
    - a malformed option;
    - a Hello in a Heartbeat-Request, handled by the generic header option rules;
    - the hub's Hello in every Connect-Accept, none in the legacy mode.
  - `TestNodeLegacyHello`: no option in legacy mode, deprecated `SendHello` set or not.
  - `TestHelloNoFallback`: after a closed connection and a HEADER_NOT_UNDERSTOOD refusal naming the Hello option, the next Connect-Request still carries it.
- BACnet/SC interop against bacnet-stack 1.7.0 (bacnet-interop v0.17.0, `make interop-sc-pinned`) passes, both directions, with `Issuers` configured and go-bacnet in the legacy compatibility mode, because bacnet-stack 1.7.0 predates the Hello option (protocol revision 29). The default Hello behaviour has no independent peer yet: no Hello interoperability is claimed. The suite in `scws/interop` builds against the working tree with the tag `scws_tree`, which sets `Verify.Issuers` and `LegacyHello`, and against the published release without it, until `scws` requires v0.20.0.

---

## v0.19.0

**Date:** 2026-12-01
**Previous release:** v0.18.0

Requires **Go 1.26+**. The BACnet/SC node can send the Hello header option (AB.2.3.1.2, Addendum 135-2020cp), and the hub function answers one with its own. API changes are additive. With the default configuration the node and the hub behave on the wire as in v0.18.0.

### Added

- `sc.NodeConfig.SendHello`: the node includes the Hello option in its Connect-Request. The option announces no capability: identity relay is never advertised. It is **off by default**, for compatibility with hub functions that predate protocol revision 29 (Addendum 135-2020cp). The hub's answer is recorded in `sc.ConnInfo.PeerCapabilities`, as in v0.18.0.

### Changed

- `sc.Hub` includes the Hello option, announcing no capability, in its Connect-Accept when the node's Connect-Request carried a well-formed Hello option. A node that sends none, or a malformed one, gets a Connect-Accept without options, as before.

### Documentation

- API.md (Peer capabilities), LIMITATIONS.md (Hello is sent only on request; it has been tested only between go-bacnet's own node and hub), INTEROP.md, the `sc` package comment; docs/api regenerated.

### Tests

- `TestNodeSendHello` (the Connect-Request carries the Hello option, with and without the hub's answer), `TestHelloNodeAndHub` (a go-bacnet node with and without `SendHello` against a go-bacnet hub, both directions recorded), `TestHubHelloCapabilities` (the hub answers a well-formed Hello option, and only that, with its own).
- `FuzzCapabilities` in `make fuzz`, and Connect-Request and Connect-Accept messages carrying the Hello option among the seeds of `FuzzParseBVLCSC`. `sc` and `internal/bvlcsc` stay at 100% statement coverage.
- BACnet/SC interop against bacnet-stack 1.7.0 (bacnet-interop v0.17.0) passes with the default configuration, unchanged. No independent-implementation scenario for `SendHello`.

---

## v0.18.0

**Date:** 2026-12-01
**Previous release:** v0.17.0

Requires **Go 1.26+**. `sc.TLSConfig` now enforces the TLS V1.3 cipher suite application profile of AB.7.4 (Addendum 135-2020cd) and the configuration a server selects per connection; the node and the hub record a peer's Hello header option (Addendum 135-2020cp). API changes are additive; a configuration that already met AB.7.4 behaves as in v0.17.0.

### Added

- `sc.ConnInfo.PeerCapabilities` (`sc.Capabilities{Hello, IdentityRelay}`): the capabilities in the Hello header option (AB.2.3.1.2, Addendum 135-2020cp) of the peer's Connect-Request (hub, recorded before `HubConfig.Admit` is asked) or Connect-Accept (node), kept for the connection's lifetime and carried in every fact and in `Hub.Connections()`. A peer without the option (written before the addendum) has `Hello` false: unknown capabilities. A malformed option is a `FactMalformed` and leaves them unknown; the connection proceeds and no NAK is sent. The reserved capability bits are ignored. The node and the hub still send no Hello option, and identity relay is never advertised.

### Changed

- `sc.TLSConfig` refuses a `CurvePreferences` that leaves out `tls.CurveP256` (`sc.ErrTLSConfig`): the profile of AB.7.4 (135-2020cd, p. 2) requires key exchange with secp256r1. Its cipher suite TLS_AES_128_GCM_SHA256 and its signature ecdsa_secp256r1_sha256 are always enabled by `crypto/tls` in TLS 1.3.
- `sc.TLSConfig` passes the configuration that `base.GetConfigForClient` returns through `sc.TLSConfig` as well, so that a server cannot select a configuration without TLS 1.3, mutual authentication or the AB.7.4 verification for one connection; a configuration it refuses fails that handshake. Before, the hub's check of every connection after the handshake (`sc.VerifyState`) was the only guard there.

### Documentation

- API.md "Peer capabilities"; SECURITY.md (network membership is not authentication of the originating device, clause 17.3 of 135-2020cp; the 'identity relay' bit is a claim); OBSERVABILITY.md; LIMITATIONS.md (only the Hello option is read; none is sent; no Identity, Hint or Token option).
- SECURITY.md (the cipher suite profile; P-256 ECDSA operational certificates for profile-only peers), LIMITATIONS.md (what Go's chain validation checks beyond AB.7.4 (a), (b) and (d): the CA certificate's validity period and name constraints, SHA-1 and MD5 signatures, RSA keys below 1024 bits, unhandled critical extensions), docs/adr/0001 (two rows of the configuration table); docs/api regenerated.

### Tests

- `TestNodeHelloCapabilities` and `TestHubHelloCapabilities` (an older peer without the option, identity relay, reserved bits, malformed; no option sent), the Hello codec at 100% (`ParseHello` refusals, `Option`, a Connect-Request carrying it), `FuzzParseHello` in `make fuzz`. Against bacnet-stack 1.7.0 (bacnet-interop v0.17.0), which sends no Hello option, a local run of the `scws` interop harness on this tree recorded unknown capabilities at the node and at the hub and no header option in either direction; the committed assertion follows in the `scws` release.
- `TestTLSConfigProfile` (two peers offering only secp256r1 negotiate it over TLS 1.3), `TestTLSConfigForClient` (a weaker per-connection configuration is enforced; a refused one or the callback's error fails the handshake), a CA outside its validity period in `TestVerifyState`; `sc` stays at 100% statement coverage.

---

## v0.17.0

**Date:** 2026-12-01
**Previous release:** v0.16.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). The BACnet/SC hub function: `sc.Hub` accepts nodes and forwards among them. All API changes are additive; the node, the client and the server behave as in v0.16.0. Its WebSocket listener is in the module `scws` ([`scws/v0.2.0`](scws/RELEASE.md), tagged after this release). Not yet run against an independent BACnet/SC implementation.

### Added

- `sc.NewHub(sc.HubConfig)`: a hub function (AB.5.3). It accepts hub connections through an `sc.Listener`, checks each one's TLS state and subprotocol as the node does, waits `ConnectWait` for its Connect-Request and answers with a Connect-Accept carrying the hosting device's VMAC and Device UUID. The duplicate rules of AB.6.2.3: a Device UUID already connected replaces its stale connection (`sc.ErrReplaced`), a VMAC of another device's connection gets NAK NODE_DUPLICATE_VMAC, a reserved VMAC NAK PARAMETER_OUT_OF_RANGE. Forwarding with the sender's VMAC as the originating VMAC, whatever the sender claimed: unicast to the node with the destination VMAC (destination removed; discarded when there is none), broadcast to every other node (destination kept), never back to the sender. Heartbeat-Request and Disconnect-Request answered; Address-Resolution, Proprietary-Message and a destination option that must be understood answered with their NAKs. `Addr`, `VMAC`, `Connections`, `Close` (a Disconnect-Request to every node).
- The hub's admission decision (policy 1.7, SEC-R02): `HubConfig.Admit func(ctx, sc.ConnInfo) error`, asked once per connection with the verified certificate and the claimed VMAC and Device UUID, before the duplicate rules. An error, a panic, `runtime.Goexit` or a late answer refuses (`sc.ErrRefused`).
- Bounds: `MaxConnections` (`sc.DefaultMaxConnections`, 1024; one more is closed at once, `sc.ErrTooManyConnections`), a send queue per connection whose overflow drops the forwarded message (`ErrQueueFull`), `WriteTimeout`, `MaxBVLCLength`, and `IdleTimeout` (`sc.DefaultIdleTimeout`, 600 s; `ErrHeartbeat`).
- Security-relevant facts (OBS-R02) to `sc.HubConfig.Observer`: `sc.FactDecided` (new, the answer of `Admit`), and `FactAdmitted`, `FactRefused`, `FactClosed`, `FactNAKReceived`, `FactNAKSent`, `FactMalformed`, `FactLimit` as for the node, with `sc.ConnInfo` (accepted connection ID, remote address, the node's verified certificate, its claimed VMAC and Device UUID).
- `sc.Listener`, `sc.Acceptor` and `sc.ListenRequest`: the accepting side of the transport interface, implemented by `scws.Listener` from `scws/v0.2.0`.

### Documentation

- API.md "Hub function" and "Admission decision", SECURITY.md (what the hub authenticates, what a node can claim, its bounds), ERRORS.md, OBSERVABILITY.md (hub row), LIMITATIONS.md (hub function; no direct connections or Network Port object; idle timeout instead of per-node heartbeat tracking), TESTING.md, INTEROP.md, README.md, PROTOCOL.md, ARCHITECTURE.md, docs/SERVER_SUPPORT.md, docs/CLIENT_SUPPORT.md and docs/CLIENT_PROFILE.md; docs/api regenerated.

### Tests

- `sc` at 100% statement coverage: the hub against scripted nodes over in-memory TLS 1.3 pipes and against `sc.Node`s, in `testing/synctest` bubbles: forwarding (origin replaced, unicast, broadcast, unknown destination, never back), the duplicate rules, the admission decision (refusal, panic, late answer), TLS and subprotocol refusals, the idle timeout, connection and queue limits, `Close`. `FuzzHubHandle` in `make fuzz`; `TestHubAllocations` (one buffer per forwarded message, and the receiver list for a broadcast).

---

## v0.16.0

**Date:** 2026-12-01
**Previous release:** v0.15.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). The first BACnet/SC datalink: a node with its hub connector, usable as the transport of the client and the server. All API changes are additive; the BACnet/IP client and server behave as in v0.15.0. Its WebSocket transport is the new nested module `github.com/otfabric/go-bacnet/scws` (its own [RELEASE.md](scws/RELEASE.md), tagged `scws/v0.1.0` after this release); this module keeps no dependency ([docs/adr/0001](docs/adr/0001-bacnet-sc-transport-and-security.md)). Not yet run against an independent BACnet/SC implementation.

### Added

- Package `sc`, a BACnet/SC node (ANSI/ASHRAE 135-2024 Annex AB, written from Addendum 135-2016bj, its errata of 2020-07-06 and Addendum 135-2020cp). `sc.NewNode(sc.NodeConfig)` keeps one hub connection, to the primary hub function when it can and to the failover one while it cannot, retrying the primary meanwhile (AB.5.2); the connect wait, disconnect wait and heartbeat timers and the reconnect timeout doubling up to `sc.MaxReconnect` (AB.6); local and remote disconnection; a new Random-48 VMAC after a NODE_DUPLICATE_VMAC NAK. The application supplies the Device UUID; the node owns the VMAC.
- `*sc.Node` implements `bip.Transport`: `client.WithTransport(node)` and `server.WithTransport(node)` run the client and the server over BACnet/SC. Original-Unicast-NPDU and Original-Broadcast-NPDU go out as Encapsulated-NPDUs; received NPDUs come back as Annex J frames from the originating VMAC, carried in a `bip.Endpoint` (`sc.VMAC.Endpoint`, `sc.VMACOf`). Bounded send and receive queues, a write timeout, `sc.ErrNotConnected`, `sc.ErrQueueFull`, `sc.ErrTooLong`, `sc.ErrUnsupportedFunction`.
- `sc.TLSConfig(*tls.Config)`: a BACnet/SC configuration from the application's credentials, enforcing AB.7.4 (TLS 1.3 only, mutual authentication, the peer's certificate signed directly by a configured CA, no host name check); the application's own `VerifyPeerCertificate` and `VerifyConnection` run after it and cannot weaken it. `sc.VerifyState` checks a connection state; the node checks every connection again, and its subprotocol, before any BVLC message.
- Answers as AB.3 asks: BVLC-Result NAKs for messages the codec refuses, HEADER_NOT_UNDERSTOOD for a destination option that must be understood, OPTIONAL_FUNCTIONALITY_NOT_SUPPORTED for Address-Resolution, BVLC_PROPRIETARY_FUNCTION_UNKNOWN for a Proprietary-Message, Advertisements, Heartbeat-ACKs, Disconnect-ACKs; a unicast from the hub for another VMAC is dropped (AB.5.4).
- Security-relevant facts (policy 1.7, OBS-R02) to `sc.NodeConfig.Observer`: `sc.FactAdmitted`, `FactRefused`, `FactClosed`, `FactVMAC`, `FactNAKReceived`, `FactNAKSent`, `FactMalformed`, `FactLimit`, each with `sc.ConnInfo` (connection ID, URI, the verified hub certificate, the hub's claimed VMAC and Device UUID). The node's one decision point (SEC-R02) is the application's check of the hub certificate in its `tls.Config`.
- `sc.Dialer` and `sc.Conn`: the WebSocket transport interface the node uses, implemented by `scws.Dialer`.

### Fixed

- `internal/bvlcsc`: a BVLC-Result NAK may name a BVLC function the codec does not know: it is the NAK BVLC_FUNCTION_UNKNOWN answers such a message with (AB.3.1.5). The codec refused to encode or parse one; an ACK for an unknown function is still refused.

### Documentation

- LIMITATIONS.md "BACnet/SC" (no hub function, direct connections or Network Port object; no header option understood; not yet checked against the 135-2024 text itself or against an independent implementation), SECURITY.md "BACnet/SC", API.md "BACnet/SC", ERRORS.md "BACnet/SC errors", OBSERVABILITY.md, ARCHITECTURE.md, TESTING.md, INTEROP.md, README.md, docs/CLIENT_SUPPORT.md, docs/CLIENT_PROFILE.md and docs/SERVER_SUPPORT.md; docs/api regenerated.

### Tests

- `sc` at 100% statement coverage in `testing/synctest` bubbles against scripted hub functions over in-memory TLS 1.3 pipes (`internal/sctest`): connection, VMAC collision, refusals, heartbeat, both disconnections, failover and the primary's return, reconnect back-off, every message a hub may send, TLS refusals (other CA, expired, self-signed, no client certificate, TLS 1.2, a transport that ignores the configuration), queue limits and allocation budgets (one buffer per message each way). `TestNodeAsDatalink`: the client discovers and reads the server over two nodes of one hub. `FuzzNodeHandle` in `make fuzz`. Import boundaries for `sc` and `internal/sctest`.
- CI: a job for the `scws` module (`make test-scws`); `sc` in the coverage list. The release workflow takes a `module` input (`go-bacnet` or `scws`).

---

## v0.15.0

**Date:** 2026-11-30
**Previous release:** v0.14.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). No public API change and no behaviour change: the first piece of BACnet/SC, internal and unused. go-bacnet does not implement BACnet/SC (LIMITATIONS.md).

### Added

- `internal/bvlcsc`: the BVLC-SC message codec of ANSI/ASHRAE 135-2024 Annex AB.2, written from Addendum 135-2016bj (Annex YY) and its errata of 2020-07-06. All thirteen BVLC functions, the control flags, the originating and destination VMACs, destination and data header option lists (Secure Path and Proprietary checked against their formats; other types, such as those of Addendum 135-2020cp, carried uninterpreted), and the payloads of BVLC-Result, Advertisement, Connect-Request, Connect-Accept and Proprietary-Message. A message the codec refuses carries the error class and code of the BVLC-Result NAK that AB.3.1.5 names for it, and the header decoded before the failure. Not exported, and used by nothing: there is no WebSocket or TLS transport, connection state machine, hub function, hub connector or node switch.

### Tests

- The encoding examples of AB.2.17 byte for byte (figures YY-5 to YY-7, the last two as the errata correct them; the uncorrected form is refused), a round trip of every function, every refusal with its NAK code, allocation budgets (one slice per option list, a hostile option list refused at `DecodeLimits.MaxElements` before it is allocated), and `FuzzParseBVLCSC` (an accepted message encodes back to the same octets).
- `TestDissectorAcceptsBVLCSC` (`make dissector`): one message of each function and the AB.2.17 example dissected by Wireshark's BACnet/SC dissector, without malformed frames or expert warnings and with every field as encoded.

---

## v0.14.0

**Date:** 2026-11-30
**Previous release:** v0.13.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). Two decision points that v0.13.0 listed as missing (policy 1.7, SEC-R02), both opt-in: unset, the client and the server behave as in v0.13.0. All API changes are additive.

### Added

- `client.WithAllowedConfirmedServices(choices ...uint8)` and `client.WithAllowedUnconfirmedServices(choices ...uint8)`: per-service allow-lists of what the client sends, beside the operation classes. A request for a service the list of its kind does not name fails with `client.ErrServiceNotAllowed` (wraps `bacnet.ErrUnsupported`) before an invoke ID is taken or anything is sent, on every path: typed helpers, `InvokeConfirmed`, `InvokeUnconfirmed`, Who-Is, Who-Has, COV renewals and cancellations. An empty list sends nothing of that kind; no option means no table. A listed service still needs its operation class.
- `client.FactSendRefused` with `client.Fact.Outbound` (`client.OutboundRequest`: confirmed or not, service, destination, address, broadcast): each refusal of the allow-lists, reported to `client.WithObserver` on the goroutine of the call before it returns.
- `server.WithRouteDecision(server.Authorizer)`: a decision before the router table records a router for a network, whether learnt from the SNET/SADR of a received NPDU or from an I-Am-Router-To-Network. It is asked with a `server.Request` of the new kind `server.RequestRoute` and its new field `Network`; `Requester.Endpoint` is the router and `Requester.Source` the claimed SNET/SADR (zero for an announced network). A refusal, a panic, a `runtime.Goexit` or an allow after the APDU timeout or `Close` leaves the table as it was (`ErrDecisionFailed`, `ErrLateDecision`); each decision is a `FactDecided`. The NPDU is processed either way: a request from a refused network is still answered through the router it came from. The `Authorizer` is never asked about routes.
- `(*server.Server).ForgetRoute(network)`: the application removes a route from the router table, so that an allowed route is decided again.

### Documentation

- SECURITY.md "A lockout after password failures": the application recipe from `FactPassword` and the `Authorizer`, and why the library has no lockout option (the only keys are a forgeable address or none, so a library default would be evaded or would let anyone lock the operator out). Run by `e2e.TestPasswordLockoutRecipe`.
- LIMITATIONS.md, API.md, ERRORS.md, OBSERVABILITY.md, docs/CLIENT_SUPPORT.md and docs/SERVER_SUPPORT.md describe the allow-lists and the route decision; docs/api regenerated.

### Tests

- The client's allow-lists: every confirmed choice 0..255 through `InvokeConfirmed`, `WriteProperty` and every unconfirmed helper refused with nothing sent, no invoke ID taken and one fact each; each listed service sent; the class gate still applies; a later option replaces the list; a failing observer changes nothing; no allocation on the allowed and unset paths.
- The route decision: refuse-all over SNET/SADR and I-Am-Router-To-Network routes with the request still answered; allow, re-hearing and another router; the answered route and its recheck; panic, `runtime.Goexit`, a late allow and an allow after `Close` refuse; unset records every route and never asks the `Authorizer`; a nil decision is invalid; no allocation when unset.
- e2e over the in-memory network (`internal/virtual`): the allow-list against the server, the route decision with a router forwarding from network 7, and the password lockout recipe.

### CI

- Release workflow: `go-package-release.yml` v3.9.0 (refuses draft release notes).

---

## v0.13.0

**Date:** 2026-11-30
**Previous release:** v0.12.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). A minor release for engineering policy 1.7 (SEC-R02 decision points, OBS-R02 security-relevant facts): the server, the BBMD and the client get an application decision point over every request a peer sends them and typed facts of what they admit and refuse, and application code that ends its goroutine no longer stops a server or client. All API changes are additive; the items under Changed say who notices a behaviour change.

### Added

- `server.WithAuthorizer(server.Authorizer)`: the application's decision point for every request the server acts on, called after the server's own checks (service enabled, DeviceCommunicationControl, password) and before any effect. A `server.Request` names the class (`RequestConfirmed`, `RequestUnconfirmed`, `RequestBVLC`, `RequestNetwork`), the service choice, invoke ID, BVLC function or network message, the `Requester`, whether it was a broadcast, and the undecoded payload. A refusal is answered as BACnet prescribes for the service: the error selects a Reject, an Abort or an Error class/code (default services/service-request-denied), and WritePropertyMultiple, CreateObject, AddListElement, RemoveListElement, SubscribeCOVPropertyMultiple and ConfirmedPrivateTransfer answer their service-specific error forms; an unconfirmed request or network message is dropped; a BVLC request is answered with its BVLC-Result NAK. The decision runs with the APDU timeout as its deadline; one that panics, calls `runtime.Goexit` (`ErrDecisionFailed`) or allows after its deadline or Close (`ErrLateDecision`) refuses.
- `server.WithObserver(func(server.Fact))`: typed security-relevant facts keyed by `Request.ID`: `FactDecided` (every decision), `FactPassword` (a DeviceCommunicationControl or ReinitializeDevice password that did not match, `ErrPasswordFailure`), `FactMalformed` (input refused at the BVLC, NPDU or APDU stage) and `FactLimit` (`ErrWorkersBusy`, `ErrSegmentLimit`, `ErrCOVLimit`). An observer that panics or calls `runtime.Goexit` changes nothing the server does. Unset, the request path allocates as in v0.12.0 (tested with `testing.AllocsPerRun`).
- `server.RequestIDOf(ctx)`: a hook or object joins its call to the decision and facts of the same request.
- `(*server.Server).CancelSubscriptions(match)` and `(*server.Server).EnableCommunication()`: the application ends what an earlier decision granted (COV subscriptions of a requester, a DeviceCommunicationControl disable) without a peer's request.
- `bbmd.Config.Observe` with `bbmd.Fact` (`FactRegistered`, `FactRegistrationRefused`, `FactDeleted`, `FactExpired`, `FactDistributeRefused`) and the reasons `ErrRegistrationsRejected`, `ErrPeerRegistration`, `ErrTableFull`, `ErrNotRegistered`, `ErrConfirmedBroadcast`; `(*bbmd.BBMD).DeleteForeignDevice(ep)` removes an FDT entry.
- `client.WithAuthorizer(client.Authorizer)` and `client.WithObserver`: the client asks the application about every indication it acts on unasked (confirmed and unconfirmed notifications, I-Am, I-Have, Who-Am-I, router-table network messages) before it answers, records or delivers it. A refused confirmed notification is answered with a Reject, Abort or Error as the error selects (default services/service-request-denied); the rest are dropped.

### Changed

- A ConfirmedPrivateTransfer whose `PrivateTransfer` hook returns an error is answered with a ConfirmedPrivateTransfer-Error (clause 21: the error, vendor ID and service number), as `apdu.ErrorDetail` documents it. Up to v0.12.0 it was a plain Error. Who notices: a peer that parsed only the plain form; `apdu.DecodeError` reads both.
- Application code the server runs (hooks, objects, the diagnostic function) that calls `runtime.Goexit` no longer ends a request worker, the receive loop or housekeeping: it runs on a goroutine of its own, a confirmed request it was serving is answered with Abort(other), and a `callback` diagnostic reports it. Up to v0.12.0 each such call removed one goroutine, contrary to API.md.
- The client runs its handlers and its diagnostic function on a goroutine of their own: one that panics or calls `runtime.Goexit` is reported and the client goes on. Up to v0.12.0 a handler's Goexit stopped the receive loop and a diagnostic function's panic ended the process.
- DeviceCommunicationControl and ReinitializeDevice passwords are compared as SHA-256 digests in constant time.

### Documentation

- API.md "Decision points" and "Facts"; SECURITY.md access control; OBSERVABILITY.md "Security-relevant facts"; LIMITATIONS.md "Decision points and facts" (the identity kinds and which are claimed, no password lockout, exemptions); ERRORS.md server refusals and the ConfirmedPrivateTransfer-Error; docs/api regenerated.
- Policy pin 1.7 (`.otfabric/policy.yaml`, docs workflow otfabric-policy v1.7.0, AGENTS.md).

### Tests

- Refuse-all sweeps: every confirmed service choice 0..255, every unconfirmed choice, every BVLC function a BBMD answers and I-Am-Router-To-Network are refused in the prescribed form with no effect; the same for every client indication.
- Panic, `runtime.Goexit` and a late allow (deadline, Close) in every decision point refuse; a failing observer changes nothing; nil decision points and observers are invalid options.
- `runtime.Goexit` in a hook, an object and the diagnostic function keeps the server answering; a handler's Goexit and a diagnostic function's panic keep the client answering.
- Facts of malformed input at each stage, of every limit, of passwords and of every BBMD admission; decision and hook IDs join.
- `testing.AllocsPerRun` budgets on the unset path (confirmed request, unconfirmed request, router announcement, facts).
- e2e over loopback UDP: a server Authorizer refusing writes by requester, and a client Authorizer refusing I-Am.
- `internal/guard`: return, panic, `panic(nil)` and `runtime.Goexit`.

---

## v0.12.0

**Date:** 2026-11-19
**Previous release:** v0.11.2

### Added

- `(*client.Client).InvokeUnconfirmed(ctx, target, serviceChoice, payload)` sends one unconfirmed request to a `client.Target`, with the device's network and station address in the NPDU (DNET/DADR) when it is behind a router, as a confirmed request has. The typed unconfirmed helpers (`TimeSynchronization`, `UTCTimeSynchronization`, `WriteGroup`, `UnconfirmedTextMessage`, `UnconfirmedPrivateTransfer`) take a B/IP endpoint and reach only a device on the local network or a broadcast; a gateway synchronising the clock of an MS/TP device behind a router could not address it.
- `client.WithWhoAmIHandler` / `(*client.Client).SetWhoAmIHandler`: a Who-Am-I a device sends reaches a handler with its vendor, model name, serial number and source address (`WhoAmIDelivery`), so a commissioning tool can answer it with a You-Are: `WhoAmIDelivery.Target()` addresses the device through its router, or at its own address when a BBMD forwarded the Who-Am-I. The client sent Who-Am-I and You-Are but dropped a received Who-Am-I.
- `bacnet.EncodeExceptionSchedule` and `bacnet.DecodeExceptionSchedule`: the codec of a Schedule's Exception_Schedule (SEQUENCE OF BACnetSpecialEvent, clause 12.24.8), in the wire form ReadProperty returns and in grouped form. The encoder refuses an eventPriority outside 1..16 (ErrMalformed); the decoder returns the priority as sent. The server's Schedule object uses it and still answers an out-of-range priority, also one above 255, with value-out-of-range; until now it lived unexported in `server/object`, and a client had no exported way to read or write an exception schedule as typed values.
- `server.RequesterOf(ctx)`: a hook (`BeforeWrite`, `BeforeDelete`, `Reinitialize`, `PrivateTransfer`, `TextMessage`, `WriteGroup`) and an object learn who sent the request they are called for: its originating B/IP endpoint, the endpoint the datagram came from (a router or BBMD) and the NPDU source of a remote station. Up to v0.11.2 an application could not tell which client wrote a property.
- `object.Value.SetReliability`: the CharacterString, Integer and Positive Integer Value objects take a Reliability from the application, as `Point.SetReliability` does, and set the fault flag of Status_Flags (in COV notifications too) while it is not no-fault-detected. Up to v0.11.2 their Reliability was always no-fault-detected, so an application could not mark such a value as unreliable.

---

## v0.11.2

**Date:** 2026-11-18
**Previous release:** v0.11.1

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). A patch release: a foreign device stays registered when a renewal's Result is lost, until TTL after its last accepted registration was sent, and it registers again when its BBMD answers a broadcast with a NAK. No API change; the items under Changed say who notices.

### Changed

- A foreign device stays registered when a renewal's Result is lost. The registration now lasts from an accepted Register-Foreign-Device until TTL after that request was sent, which the BBMD's FDT entry outlives (TTL plus a 30 s grace period from receipt, J.5.2.3); each accepted renewal extends it, and a NAK ends it at once. Up to v0.11.1 a renewal without a Result ended the registration after the APDU timeout, and broadcasts failed with `ErrNotRegistered` until a retry was accepted, although the BBMD still forwarded for the device. Who notices: code that reads `ForeignDeviceRegistered()` or waits with `WaitForeignDeviceRegistered` right after a lost renewal; both now report the registration as valid until it expires. A `foreign_device` diagnostic "foreign-device registration expired; broadcasts unavailable" marks the end, and a renewal that fails while the registration holds reads "foreign-device renewal failed; registration still valid", with `valid_for` (#33).
- A Distribute-Broadcast-To-Network-NAK from the BBMD (it could not forward a broadcast, J.4.5) makes a foreign device register again at once, no sooner than 2 s after its last attempt. Up to v0.11.1 the NAK was dropped with "BVLC-Result with no pending registration", went to a BVLC table operation pending with the BBMD, or, during a registration attempt, failed that attempt as if the registration had been refused.

---

## v0.11.1

**Date:** 2026-11-18
**Previous release:** v0.11.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). A patch release: a foreign device whose registration failed retries within seconds instead of after a full TTL, which matters since v0.11.0 refuses broadcasts until the registration is accepted. No API change.

### Fixed

- A foreign device retries a failed registration after 2, 4, 8, 16, then every 30 s (a timeout, a lost Result or a send error), or every 60 s after a NAK, each delay with equal jitter, and starts the sequence again once a registration is accepted. Up to v0.11.0 it waited one full TTL; with v0.11.0, which refuses a broadcast before the registration is accepted (`ErrNotRegistered`), one lost first registration meant up to a TTL (60 s by default) without discovery. Renewal of an accepted registration (TTL/2) is unchanged. The `foreign_device` diagnostic of a failure now reads "foreign-device registration failed; broadcasts unavailable", with the fields `failure` (`timeout`, `nak` or `send`), `attempts` and `retry_in`, and a recovery after failures is reported as "foreign-device registration recovered" (#31).

---

## v0.11.0

**Date:** 2026-11-18
**Previous release:** v0.10.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). A minor release with two contributions from @MatthewReed303: a foreign device keeps to its BBMD for broadcasts in both directions, as Annex J.2.12 and interpretation IC 135-2024-8 require, and the object types and property identifiers assigned through 135-2024 have names that parse back to their values. The two items under Breaking change what a foreign device sends and receives; read them before upgrading.

### Breaking

- A foreign device (`client.WithForeignDevice`) no longer sends an Original-Broadcast-NPDU on its local subnet. Its broadcasts (Who-Is, Who-Has, Who-Is-Router-To-Network, the unconfirmed services sent as a broadcast) go to its BBMD as Distribute-Broadcast-To-Network (J.2.10), and before the BBMD accepts the registration, or after it lapsed, they fail with `bacnet.ErrNotRegistered` and nothing is sent. Until v0.10.0 such a broadcast went to the local broadcast address while the registration was pending or lapsed, for example a `Discover` right after `client.New`. A device in foreign mode "shall neither execute nor initiate Original-Broadcast-NPDU BVLCs on its local IP subnet" (J.2.12; ASHRAE interpretation IC 135-2024-8). Who notices: code that broadcasts from a foreign device before the registration is accepted. Restore: call `WaitForeignDeviceRegistered(ctx)` first, or retry on `ErrNotRegistered`.
- A foreign device drops an Original-Broadcast-NPDU it receives from its local subnet (a `foreign_device` diagnostic), for the same reason. Forwarded-NPDU from its BBMD, which carries the broadcasts of its BACnet/IP network, and Original-Unicast-NPDU are processed as before. Who notices: code that relied on `Discover` or `Devices` of a foreign device listing devices heard only on the local subnet. Restore: a foreign device sees its network only through the BBMD; to discover the local subnet as well, run a second client without `WithForeignDevice` on another local port.

### Added

- `client.(*Client).WaitForeignDeviceRegistered(ctx)`: returns once the BBMD has accepted the registration, `ctx.Err()` when ctx ends first, `ErrClosed` after `Close`, and `ErrInvalidConfig` when the client is not a foreign device.
- `bacnet.ErrNotRegistered`.
- `ObjectType.String` and `PropertyIdentifier.String` name every value assigned through ANSI/ASHRAE 135-2024: 33 more
  object types (loop, program, channel, lighting-output, date-pattern-value, lift, staging, audit-reporter, color …)
  and 429 more properties, among them the BACnet/SC properties (4194304–4194327). The values up to object type 59 and
  property 491 agree by number with Apache PLC4X's BACnet model and bacnet-stack; the later ones are spelled as the
  addenda that assigned them (135-2016bd, bi, bj, bt; 135-2020bv, bx, ca, cc, cj, cp). Values from 135-2024cu
  (4194350 and later) still print as their number. Who notices: code that compares `String()` output with
  "ObjectType(n)" or "PropertyIdentifier(n)" for these values.
- `bacnet.ParseObjectType` and `bacnet.ParsePropertyIdentifier`: a standard name to its value. `ParseObjectType` also
  takes the joined spellings datepattern-value, datetimepattern-value and timepattern-value.

---

## v0.10.0

**Date:** 2026-11-16
**Previous release:** v0.9.1

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). A minor release from the policy 1.6 review of the library: the server bounds of v0.9.1 become options with the same defaults, the text fields of service messages carry their character set, and two codecs whose decoder and encoder disagreed become inverse. The items under Breaking change what a decoder returns or refuses, or what an encoder writes; read them before upgrading.

### Breaking

- `service.DecodeAuthRequest` returns as `Parameters` the elements inside the constructed context tag [0] that `EncodeAuthRequest` writes (the outline of AuthRequest-Request that Wireshark 4.6 dissects), and refuses a payload that is not one [0] with `ErrMalformed`, or `ErrTrailingData` for anything after it. Until v0.9.1 it returned the elements of the payload with the [0] itself, so a decoded request did not encode to its own octets. Who notices: code that calls `DecodeAuthRequest` itself; neither the client nor the server decodes the service, and no peer stack implements it. Restore: parse the payload with `bacnet.ParseSequence` to get its elements as sent.
- `service.DecodeReadRangeACK`: a context-tagged item of itemData, primitive or constructed, is returned in `ItemData` as a `bacnet.ValueConstructed` value whose one element is the item with its tag, so the ACK encodes to the octets it came from (clause 15.8). Until v0.9.1 a primitive item was a `ValueContext` value holding that element, which did not encode, and a constructed item was a `ValueConstructed` value holding its content without its tag. Application-tagged items, the number of values and the typed records (`LogRecords`, `LogMultipleRecords`, `EventLogRecords`) are unchanged. Who notices: a caller of `Client.ReadRange` or the pager that reads `ItemData` of a property whose items are context-tagged, such as a Recipient_List; the pager's `MaxBytes` estimate counts a constructed item 8 octets more. Restore: read `v.Elements[0]` of such a value: its `TagNumber` is the item's tag, and for a constructed item `v.Elements[0].Value.Elements` is what `v.Elements` held before.
- The encoders of the text fields listed under Added write the character set of their new field. A message decoded from a peer and encoded again keeps its character set; until v0.9.1 it was written as UTF-8 with the octets of the other set. A message built without the new fields encodes as before. Who notices: code that decodes and re-encodes such messages from a peer that sends another set than UTF-8. Restore: set the `…Encoding` field to zero (UTF-8) before encoding.

### Added

- `object.FileConfig.MaxRecordOctets`: the bound on the octets of a record file's records together. Zero keeps the v0.9.1 bound (1 MiB, or what `Records` holds when that is more); a negative value, or one below what `Records` holds, makes `NewFile` fail.
- `server.WithRecipientLimits(server.RecipientLimits{…})`: the server's confirmed requests waiting per destination (default 8), the device address cache of event recipients (256), the router table (64), and the time before another node that shows up for a network with an answered route makes the server ask again (5 minutes). The defaults are the fixed values of v0.9.1; a zero field keeps its default, a negative one is `ErrInvalidConfig`.
- `service`: the character set of each text field, in a field beside it: `TextMessage.MessageEncoding`, `LifeSafetyOperationRequest.RequestingSourceEncoding`, `AuditNotification.SourceCommentEncoding` and `TargetCommentEncoding`, and `ModelNameEncoding` and `SerialNumberEncoding` of `WhoAmI` and `YouAre`. The decoders fill them and the text keeps the octets as sent; `bacnet.CharacterString{Encoding: …, Value: …}.Text()` converts it. Zero is UTF-8.

### Documentation

- LIMITATIONS.md: the character sets of text fields and the AuthRequest parameters; a COV notification without values and an Add/RemoveListElement with an empty list are listed as still accepted; the section on fixed server bounds is gone. SECURITY.md, API.md, ARCHITECTURE.md, OBSERVABILITY.md and docs/SERVER_SUPPORT.md name the new options; API.md says what `ItemData` holds. TESTING.md: the client rows L9 and L10, and the two fuzzing exceptions left. PLAN.md and the support documents name v0.10.0; docs/api is regenerated.

### Tests

- `service`: `codec_inverse_test.go` (AuthRequest, ReadRange-ACK items of every tag form, and `TestEmptyListsAccepted`, which pins that a COV notification without values and an empty list of elements decode while their encoders refuse them) and `charset_test.go` (each text field in five character sets). `FuzzDecodeAcknowledgements`, `FuzzDecodeRequests` and `TestCodecTables` hold AuthRequest and ReadRange-ACK to a stable round trip; two exceptions are left, marked `stricter`: COVNotification and ListElementRequest.
- `server`: `TestRecipientLimitsDefaults`, `TestRecipientLimitsPendingPerDestination`, `TestRecipientLimitsAddresses`, `TestRecipientLimitsRoutes`, `TestRecipientLimitsRouteRecheck`, `TestListElementEmptyListAccepted` (an empty Add/RemoveListElement reaches `BeforeWrite` and the object, as in v0.9.1). `server/object`: `TestFileMaxRecordOctets`, `TestFileMaxRecordOctetsConfig`.
- `bip`: `TestInterfaceOOBParses` is split by platform (`pktinfo_test.go` for Linux and macOS, `pktinfo_other_test.go` elsewhere), as `pktinfo.go` and `pktinfo_other.go` are, so the package's tests also compile on Windows and the BSDs.
- `client`: `callback_contract_test.go`, rows L9 and L10 of the lifecycle contract in a `testing/synctest` bubble: a synchronous event handler that calls a client method that waits for an answer gets `ErrTimeout` after the APDU timeout (from `WithEventDispatcher` it is answered), and a `Close` that a callback starts returns once the callback has returned.

---

## v0.9.1

**Date:** 2026-11-15
**Previous release:** v0.9.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). A patch release from the policy 1.6 review of the library: no exported identifier is added, removed or changed. It settles what the server does with the application's code it calls and with `Close`, bounds what the server keeps and sends on its own account, and makes several decoders refuse messages that have no single reading. The items under Changed can be seen by an application or a peer; read them before upgrading a server.

### Changed

- Server: the application's code that the server calls (`Hooks`, the methods of application objects, a `BBMD`, the function of `WithDiagnosticFunc`, the logger's handler) has a written contract: which goroutine calls it, what a call that waits holds up, what it may call back, and `Close` ([API.md](API.md#hooks)). Code that does not return normally is stopped at the server: a confirmed request it was serving is answered with Abort (other), anything else is dropped, a diagnostic of the new kind `callback` (logged at Error level) carries the name of the call, what the code ended with and its stack, and the server goes on. `object.Base` releases the object's lock in that case. An application that relied on such code ending the process ends it itself.
- Server: `Close` may be called from that code. It waits for every goroutine of the server except the one it was called on and returns; that goroutine finishes its request without an answer on the network and starts nothing new. `Close` from several goroutines at once returns for each of them.
- Server: after `Close`, `IAm` returns an error that matches `bacnet.ErrClosed`. It still matches `context.Canceled`, which is what it returned until v0.9.0.
- Server: an AcknowledgeAlarm for a transition that is already acknowledged is answered as before and no longer reported to the recipients again; the acknowledgment notification is sent when the request acknowledges a transition.
- Server: a device recipient that is not bound gets one Who-Is, and a network without a known router one Who-Is-Router-To-Network, per answer window (APDU timeout times attempts) instead of one per skipped notification.
- Server: one destination has at most eight of the server's confirmed requests waiting for an answer. Further confirmed COV notifications for it wait their turn; further confirmed event notifications are dropped and reported as an `event` diagnostic.
- Server: the device address cache records an I-Am only for a device that is an event recipient (a Recipient_List names it, or a Who-Is was sent for it). When the cache (256) or the router table (64) is full, the entry heard from longest ago makes room for the new one, reported as a `registry_eviction` diagnostic; until v0.9.0 a full table learnt nothing new. The router that answers the server's own Who-Is-Router-To-Network keeps its route against routes that are only observed; another node showing up for that network makes the server ask again, at most once in five minutes.
- Server: an ACK or Error that names another service than the pending notification of that invoke ID does not complete it (`wrong_service` diagnostic), as in the client.
- Server: during a segmented reply, a negative SegmentACK that names the last acknowledged segment makes the server send the window again at once (at most as often as there are retries per position) instead of at the next segment timeout.
- Server: SubscribeCOVPropertyMultiple answers a COV increment that is negative or not a number with property/value-out-of-range, as SubscribeCOVProperty does.
- Server objects: a record-access `File` is bounded in octets as well as in records: its records hold at most 1 MiB together (or what `FileConfig.Records` holds, when that is more), and a write beyond it is answered with object/file-full. AtomicReadFile asks the file for at most one octet, or one record, more than the reply can carry; the answer to the requester is unchanged. The bound becomes configurable in v0.10.0.
- Server objects: a write of the whole State_Text array of a multi-state point keeps its length: another number of texts than Number_Of_States is property/value-out-of-range. Single texts are written by array index as before.
- Server objects: `Device.Remove` and `Device.Rename` no longer wait for the object while they hold the object table, so they complete while that object is being read or evaluated for events. During a `Rename` a reader can, for a moment, find the object under its new name while Object_Name still returns the old one.
- Server objects: `NotificationClass`, `Schedule` and `TrendLog.Log` keep copies of what they are given (recipients, references, status flags), and `NotificationClass.Routing` and `Schedule.References` return copies; a Schedule passes an array index of its own to `BeforeWrite` and to the object it writes ([API.md](API.md#byte-ownership)).
- `service`: the log-data list of a Trend Log Multiple record numbers its alternatives boolean-value [0] to failure [7] and any-value [8]. `DecodeLogMultipleRecords` returns an item tagged [8] as `LogDatumAnyValue` with its value, whatever its type, and `EncodeLogMultipleRecord` writes `LogDatumAnyValue` as [8]. A caller that received `LogDatumTimeChange` from such a list (which has no time-change) receives `LogDatumAnyValue`.
- `service`: decoders refuse, with `ErrMalformed`, a message that has no single reading: a field that comes twice (AcknowledgeAlarm, GetEnrollmentSummary, CreateObject, SubscribeCOVProperty, SubscribeCOVPropertyMultiple, Add/RemoveListElement, COVNotificationMultiple, the `extended` and `buffer-ready` notification parameters), an array index after the value or twice (ReadPropertyMultiple-ACK, COVNotificationMultiple), a second list of results for one object, positional notification parameters with another context tag than their place has, an AtomicReadFile-ACK with no access alternative or with two, a COVNotificationMultiple timestamp that is not a Date and a Time, and a GetEnrollmentSummary tag the decoder does not know. The server answers such a request with Reject; a client call returns the error. What stays accepted is listed in [LIMITATIONS.md](LIMITATIONS.md#decoders-what-is-refused-and-what-is-still-accepted). The recorded captures in `testdata` and the interop fixture corpus decode as before.

### Documentation

- API.md: the hook contract, `Close`, and an ownership table for decoders, encoders and server objects. SECURITY.md: the File bounds, the per-destination and per-recipient bounds and the address tables. OBSERVABILITY.md: the diagnostics `callback`, `registry_eviction` and `wrong_service` of the server. ERRORS.md: what `ErrTimeout` and `context.DeadlineExceeded` each match, and `ErrClosed` from the server. LIMITATIONS.md: what the decoders still accept, and the bounds that are fixed.
- TESTING.md: the lifecycle contract table (rows L1 to L16 per long-lived type), how tests wait, and what is left to convert. CONTRIBUTING.md names Go 1.26 and the tool versions CI runs; PLAN.md and the support documents name v0.9.1; docs/SERVER_PLAN.md states how the worker pool default was chosen.

### Tests and CI

- `server`: `contract_internal_test.go` (Close from two goroutines, while a hook waits, from application code on each of the server's goroutines; a hook calling the server; code that does not return normally; a slow hook), `recipients_internal_test.go` (acknowledgments, Who-Is and Who-Is-Router-To-Network per window, the address cache and the router table when full, confirmed requests per destination, answers for another service, the segmented reply on a negative SegmentACK, the COV increment), `file_bounds_internal_test.go`. The tests on the virtual transport run in a `testing/synctest` bubble and wait for events (`inBubble`, `idle`, `silent`); `harness.next` waits for the transport to record a packet. `TestChaosServer` also creates, writes and deletes event-reporting objects.
- `server/object`: `lockorder_test.go` (Remove and Rename during event evaluation and during a read of the Device), `file_bounds_test.go`, `state_text_test.go`, `ownership_test.go`. `client`: `TestCloseFromTwoGoroutines`.
- `service`: `field_order_test.go` and `log_multiple_choice_test.go` (one table per decoder); `codec_fuzz_test.go` with `FuzzDecodeAcknowledgements` and `FuzzDecodeRequests`, which run every decoder of a whole message through ownership and round-trip checks, `TestCodecTables` (every exported payload decoder has a line) and `TestDecodersAtElementLimit` (each decoder at and one past the element limit, with an allocation budget).
- The nightly fuzz matrix is discovered with `make fuzz-list` from the packages `make fuzz` uses, so every fuzz target (34 today) runs for 5 minutes each night and a new target needs no workflow change. A nightly job runs the test suite as a 32-bit binary (`GOARCH=386 go test -count=1 ./...`).
- The capture reader used by the tests compares pcap and pcapng lengths in 64 bits before converting them to `int`; a length that does not fit is `ErrFormat` on every platform (`TestLengthFieldBounds`).
- The codec benchmarks keep their results and scale by size (`BenchmarkParseSequence`, `BenchmarkDecodeReadPropertyMultipleACK`).
- The release workflow builds, vets and tests bacnetctl and bacnet-interop `own/go-bacnet` against the release candidate before the tag is created.

---

## v0.9.0

**Date:** 2026-11-14
**Previous release:** v0.8.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0). This release tightens the server's and the client's bounds on what a peer can make them build, keep or send, extends `Hooks.BeforeWrite` to two more write paths, and changes how the BBMD passes on Forwarded-NPDUs. The new server options are additive; the client changes are visible where noted.

### Added

- `server.WithCOVReferenceLimit(n)` (default 4096) bounds the monitored references across all COV subscriptions; beyond it a subscription is refused with resources / no-space-to-add-list-element, as one beyond `WithCOVLimits` is.
- `server.WithSegmentLimits(server.SegmentLimits{…})` bounds segmented requests being reassembled (64 in total, 16 per origin, 4 MiB buffered) and segmented replies being sent (32 in total, 8 per origin); beyond them the request is answered with Abort out-of-resources ([ERRORS.md](ERRORS.md#rejects-and-aborts)).
- `object.WriteGuard`: an optional interface of the `Runtime` bound to a Device; the server's implements it with `Hooks.BeforeWrite`.

### Changed

- Server: a datagram whose immediate peer is not a valid IPv4 endpoint is discarded before BVLC handling, with a `bvlc` diagnostic, with or without a BBMD. Before, a Forwarded-NPDU from such a peer was served and the BVLC NAK paths answered it.
- Server: `Hooks.BeforeWrite` is now called for AtomicWriteFile (a write of the File's File_Size whose value carries the start position and the data) and for every write a Schedule makes to the objects in its List_Of_Object_Property_References, for the referenced object. An application whose hook refuses a property now also refuses it when a Schedule writes it.
- Server: one SubscribeCOVPropertyMultiple holds at most as many references as fit one notification in the server's Max APDU (58 at 1476); beyond it the request gets the error naming the first reference over the cap. A COV notification larger than one APDU is not sent and is reported as a `cov` diagnostic.
- Server: ReadPropertyMultiple and Active_COV_Subscriptions are built against the requester's reply budget and stop with the same Abort as before as soon as it is exceeded; GetEventInformation finds the largest list that fits by binary search and honours the request deadline.
- Server: a segmented reply is sent from its own goroutine, so it no longer holds a request worker, and has an overall deadline after which the requester gets Abort tsm-timeout. `Close` waits for it.
- Server: a confirmed COV notification still pending when its subscription is replaced, cancelled or expires is cancelled, so its invoke ID is released.
- BBMD: a Forwarded-NPDU is passed on (to the local network and the FDT) only when it comes from a BDT peer; from any other node it is delivered locally only. The FDT distribution skips the sender and BDT peers. Register-Foreign-Device from a BDT peer or from the BBMD itself is answered with a NAK. A Forwarded-NPDU carrying a confirmed request is discarded, as an Original-Broadcast-NPDU already was.
- Client: a packet whose immediate peer is not a valid IPv4 endpoint is dropped right after BVLC parsing, with a `bvlc` diagnostic, and the source-path match of a pending request fails closed for it.
- Client: `ReadRangeAll`'s `MaxItems` counts the items kept, not the records the device claims: a page counts as the larger of its ItemCount and the items decoded, and a page beyond the budget is cut (`Partial`, `StoppedReason "MaxItems"`). When a page of typed log records is cut, its flat `ItemData` is nil.
- Client: `ReadPropertyMultipleBatched` returns `ErrProtocolViolation` when a result's properties are not the requested references, in order; a reference to ALL, REQUIRED or OPTIONAL may expand to several. `ReadObjectList` never returns more than `maxItems` entries, and `device.ReadSnapshot` keeps only the requested properties of the requested objects.
- Client: the device and object registries keep a recency list, so expiry and eviction no longer scan every entry on each observation.

### Fixed

- Server: AtomicWriteFile with a stream start position near the 32-bit limit, and a byTime ReadRange of a Trend Log with a very large count, computed their bounds in `int` and could go wrong on 32-bit platforms; both use 64-bit arithmetic.
- Server: the stored segmented-request header no longer keeps the request payload.

### Tests

- `server`: `bounds_internal_test.go` (COV reference bounds and notification size, Active_COV_Subscriptions, ReadPropertyMultiple budget, AtomicWriteFile and Schedule hooks, GetEventInformation, reassembly and reply limits, segmented reply off the worker), `bbmd_peer_test.go` (non-IPv4 peers, two server BBMDs forward once).
- `bbmd`: `peer_test.go` (non-IPv4 peers, Forwarded-NPDU from a non-peer, BDT peers as foreign devices, no loop between peers).
- `server/object`: `bounds32_test.go` (File and Trend Log bounds at the 32-bit limits).
- `client`: `peer_bounds_test.go` (registry maintenance independent of size, non-IPv4 immediate peers, ReadRangeAll budget, RPM result matching, ReadObjectList cap); `TestReadRangeAllPagesUntilLastItem` now counts items. `device`: `snapshot_bounds_test.go`.

---

## v0.8.0

**Date:** 2026-11-08
**Previous release:** v0.7.0

Requires **Go 1.26+**. Interop pin: [`bacnet-interop` v0.14.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.14.0), which adds three independent peers, each as a device and as a client: ulbios/bacnet (commit `227d6227`), legacy BACpypes 0.19.0 and @bacnet-js/client 3.3.2. The go-bacnet client runs against their devices and they run as clients against the go-bacnet server ([INTEROP.md](INTEROP.md)). The legacy BACpypes runs found one client defect, fixed; a second, in foreign-device BVLC-Result routing, showed up as an intermittent failure of go-bacnet's own end-to-end `TestServerBBMDTables` while the BBMD scenarios were wired. Not a conformance claim.

### Changed

- The client's default decode limits are `bacnet.DefaultDecodeLimits` with `MaxAPDUSize` raised to `MaxDatagramSize`, as the server's are, so it receives an APDU longer than the Max APDU it advertises. It still advertises at most 1476 octets (code 5, the largest encodable size, clause 20.1.2.5); `WithDecodeLimits` with a `MaxAPDUSize` keeps a strict bound and advertises it. Legacy BACpypes sends segments of Max APDU octets of service data plus the 5-octet header (1481 octets for a 1476-octet requester); the client dropped them and the read timed out.

### Fixed

- A foreign device that read its BBMD's BDT or FDT while its registration was pending gave the registration's successful-completion BVLC-Result (Annex J.2.1.1) to the read, which returned no entries, and the registration never completed. A read is answered by its ACK (Annex J.2.4, J.2.8), and Register-Foreign-Device-NAK and Distribute-Broadcast-To-Network-NAK never answer a table operation, so these Results now go to the registration ([API.md](API.md#foreign-device--forwarded-npdu)).

### Tests

- `interop`: `ulbios_test.go`, `bacpypes_test.go` and `bacnetjs_test.go` drive the three peer devices (`ULBIOS_IMAGE`, `BACPYPES_IMAGE`, `BACNETJS_IMAGE`; `none` skips); the cross-peer tables of `client_helpers_test.go` include bacnet-js and, for what it serves, ulbios. `TestUlbiosClientAgainstServer`, `TestBACpypesClientAgainstServer` and `TestBacnetJSClientAgainstServer` run the four scenario files with each new client against the server. Recorded peer behaviour is asserted before a test is skipped, so a change in it is noticed.
- `client`: `TestSegmentLongerThanAdvertisedMaxAPDU`, `TestDefaultDecodeLimitsAndAdvertisedMaxAPDU` and `bvlc_fd_result_test.go` on the virtual transport.
- `make interop-pinned` and the interop workflow pass the three new images from the pin.

### Interoperability

Recorded peer behaviour ([docs/COMPATIBILITY.md](docs/COMPATIBILITY.md), [INTEROP.md](INTEROP.md)): ulbios does not answer what it cannot decode (no Reject or Abort encoder) and encodes Unsigned in two octets; legacy BACpypes rejects a value of the wrong datatype with Reject invalid-tag, answers FDT remaining time TTL + 5 and Write-BDT with NAK 0x0010; bacnet-js encodes a GetAlarmSummary ACK with context tags, which go-bacnet refuses, and cannot send a segmented answer.

---

## v0.7.0

**Date:** 2026-11-08
**Previous release:** v0.6.0

Requires **Go 1.26+**. Interop pin unchanged: [`bacnet-interop` v0.12.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.12.0). go-bacnet is now tested against recorded traffic of physical BACnet devices: 234 captures from [kargs.net/captures](https://kargs.net/captures/) and [EmreEkin/ICS-Pcaps](https://github.com/EmreEkin/ICS-Pcaps), committed byte-identical under clean names (two over 50 MB fetched on demand), 38 of them identifying the devices by model and firmware (Trane Tracer SC, UC400 and BSV; Tridium NiagaraAX; Reliable Controls MACH-ProSys, ETHER-Link and MACH2; Delta Controls DSC-1616E, DNT-T103 and DNT-T221; Alerton BCM-Eth and VLC-853; WattStopper LMBC-300; Lithonia SYSC MLX; Contemporary Controls BASRT-B and others). Every suite runs over every committed capture in `make test`, and 20 golden cases compare 1,072 datagrams field by field with Wireshark ([testdata/captures](testdata/captures/README.md)). They found three defects, all fixed. No live device was tested; nothing here is a conformance claim.

### Fixed

- `service.DecodeReadRangeACK` decoded every Log_Buffer as BACnetLogRecord. It refused a Trend Log Multiple's BACnetLogMultipleRecords and an Event Log's BACnetEventLogRecords ("not context boolean"), so `client.ReadRange` and `ReadRangeAll` failed on both, and the client aborted a segmented answer. Recorded: a PolarSoft device's Trend Log Multiple and an Automated Logic device's Event Log.
- The server acknowledged ReinitializeDevice START_BACKUP to ABORT_RESTORE without a `Hooks.Reinitialize`, though it has no backup or restore procedure. Without a hook those states now get services/service-request-denied, as a recorded WattStopper LMBC-300 answers (the recorded PolarSoft server and a Lithonia device refuse them with a Reject; a Delta DAC-T305, which supports backup, acknowledges). COLDSTART, WARMSTART and ACTIVATE_CHANGES are still acknowledged, and a hook still decides every state.

- `service.EncodeEventNotification` dropped the `parameters [2]` list of an extended [9] notification when it was empty; it is not OPTIONAL (clause 13.3). Recorded: an Automated Logic (vendor 24) notification in `CEN_9_11.pcap`.

### Added

- `service.ReadRangeACK.LogMultipleRecords` (`service.LogMultipleRecord`, `LogMultipleValue`) and `EventLogRecords` (`service.EventLogRecord`), chosen by the object type of the answer; `LogDataChoice`; `DecodeLogMultipleRecords`, `DecodeEventLogRecords`, `EncodeLogMultipleRecord`, `EncodeEventLogRecord`. `EncodeReadRangeACK` encodes both, and `client.ReadRangeAll` collects them (`ReadRangePageResult.LogMultipleRecords`, `EventLogRecords`).
- `bacnet.ObjectTypeEventLog` (25).
- `testdata/captures`: the captures (`kargs/`, `icspcaps/`, and `*-non-ip/` for MS/TP, ARCNET and Ethernet), [README.md](testdata/captures/README.md) (sources, names, evidence classes, devices, differences, every file with its original name), [manifest.json](testdata/captures/manifest.json) (original name, URL, SHA256, class and its basis, devices, go-bacnet and Wireshark counts), SHA256SUMS, CACHED, the golden cases next to their captures and the machine-readable coverage report `report/`.
- `make captures-fetch` downloads the two captures over 50 MB into a git-ignored cache; `make captures-extended` runs the corpus suites over them too; `make captures-generate` and `make captures-report` rebuild the corpus and the report.

### Tests

- `internal/capture` reads pcap and pcapng (Ethernet, VLAN, Linux cooked, raw IPv4; IPv4 reassembly), decodes BVLC, NPDU, APDU and the services, reassembles segmented messages and correlates confirmed transactions by requester, responder and invoke ID. Every golden datagram decodes as Wireshark 4.6.9 decodes it, field by field, and encodes again to the recorded octets at every layer; go-bacnet refuses exactly what Wireshark marks malformed, apart from classified differences.
- `TestCorpus`, `TestCorpusReplay` and `TestCorpusServerParity` run over every committed capture: 286,597 datagrams decoded and re-encoded, 124,363 transactions replayed by the client (799 segmented), 10,163 server answers equal to the devices' and 4,006 classified differences.
- `client`: `TestCaptureReplay` runs the client against 254 recorded answers of the golden cases (12 segmented). The client's requests carry the recorded service octets, its SegmentACKs the recorded sequence numbers and windows, and it returns the recorded values and errors. `TestCaptureReplayDisrupted` replays segmented answers with segments duplicated, lost or swapped.
- `server`: `TestCaptureServerParity` gives the server the recorded requests whose answer does not depend on the device's objects; 150 answers equal the devices', the other 66 are classified. `TestCaptureBVLLResultParity` checks the recorded BVLC-Result NAK codes. `TestCaptureMutatedRequests` sends about 20,000 malformed variants of the recorded requests.
- `TestReinitializeDeviceWithoutHook`; the recorded Trend Log Multiple and Event Log answers as unit tests that decode and encode byte for byte; `FuzzDecodeLogMultipleRecords`.
- The BVLC, NPDU and APDU fuzz targets, `FuzzServerReceive`, `FuzzClientReceive` and ten service decoder fuzz targets are seeded with the recorded octets.

### Interoperability

Recorded differences, classified in [testdata/captures/README.md](testdata/captures/README.md#differences-that-remain) and [docs/COMPATIBILITY.md](docs/COMPATIBILITY.md): a Lithonia SYSC MLX answers a ReadPropertyMultiple with an empty property list, and a request with the reserved max-APDU code 6, which go-bacnet refuses; older devices answer a password failure with class services, go-bacnet with class security; a plugfest router and a WattStopper WebLink forward malformed NPDUs or APDUs, which go-bacnet refuses.

---

## v0.6.0

**Date:** 2026-11-06
**Previous release:** v0.5.0

Requires **Go 1.26+**. Interop pin: [`bacnet-interop` v0.12.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.12.0). A BACnet/IP server, verified against the go-bacnet client and against three independent clients in bacnet-interop client-mode images: the bacnet-stack command-line tools, BACnet4J and BACpypes3. [docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md) lists each capability and its evidence.

### Added

- Package `server` serves one `object.Device` on a BACnet/IP endpoint. It answers ReadProperty, ReadPropertyMultiple, WriteProperty, WritePropertyMultiple, ReadRange, Who-Is and Who-Has, Add/RemoveListElement, CreateObject and DeleteObject, AtomicReadFile and AtomicWriteFile. It also answers SubscribeCOV, SubscribeCOVProperty and SubscribeCOVPropertyMultiple, AcknowledgeAlarm, GetAlarmSummary, GetEventInformation and GetEnrollmentSummary (all filters), DeviceCommunicationControl and ReinitializeDevice. Time synchronization, private transfer, text message and WriteGroup are served through `Hooks`.
- The server sends segmented replies and reassembles segmented requests. A request repeated while it executes is dropped; after the response, the same invoke ID is a new request (clause 5.4.5). Handlers run on a bounded worker pool, and a full queue is answered with Abort out-of-resources.
- Confirmed event notifications to a remote-station recipient go through the router learnt from received SNET and I-Am-Router-To-Network; the server sends Who-Is-Router-To-Network while none is known.
- Package `server/object` provides the Device object; analog, binary and multi-state inputs, outputs and values; Notification Class, Trend Log and File; Calendar, Schedule, CharacterString Value, Integer Value, Positive Integer Value and Structured View. Analog, binary, and multi-state input and value points support intrinsic reporting: out-of-range, change-of-state, change-of-reliability, and Fault_Values for multi-state points.
- AtomicWriteFile past the end of a file extends it: a stream file is zero-filled up to the start position, records are appended after the last one, within the file's maximum size.
- Package `bbmd` is an optional BBMD for a server. It keeps the BDT and FDT, registers foreign devices and forwards broadcasts.
- `service.DecodeReadPropertyMultiple` (the request), `service.EncodeCOVNotification`, `service.RecipientProcess`, `service.ErrUndefinedEnumeration` (wraps `ErrMalformed`; returned for a DeviceCommunicationControl or ReinitializeDevice enumeration outside the defined values), and the request decoders the server uses.
- Object type constants for Structured View (29), CharacterString Value (40), Integer Value (45) and Positive Integer Value (48); property identifier constants and names used by the server's objects; error codes inconsistent-configuration (129) and inconsistent-object-type (130); BVLC-Result code constants in `bvlc`.

### Changed

- The `Transport` interface, `InboundPacket`, `OutboundPacket` and the UDP transport move to package `bip` (`bip.Transport`, `bip.ListenUDP`). `client.Transport`, `client.InboundPacket` and `client.OutboundPacket` are type aliases of the `bip` types, so existing code compiles unchanged.
- **Breaking:** `service.GetEnrollmentSummaryRequest.EnrollmentFilter` is a `*service.RecipientProcess` (BACnetRecipientProcess, clause 13.11.1) instead of the unused `*service.EnrollmentFilter`. The client now encodes it.
- `service.DecodeDeviceCommunicationControl` and `DecodeReinitializeDevice` wrap `ErrUndefinedEnumeration` for an out-of-range enumeration. `errors.Is(err, bacnet.ErrMalformed)` still holds.
- The client's segmentation and B/IP framing moved to `internal/segment` and `internal/link`, shared with the server. Behaviour is unchanged apart from the fix below.

### Fixed

- After 256 received segments the client's SegmentACK named sequence number 0 instead of 255.
- The server accepts an APDU longer than its Max_APDU_Length_Accepted, up to the datagram limit, unless `WithDecodeLimits` sets `MaxAPDUSize`. BACpypes3 0.0.110 sends segments 6 octets longer than the device's Max APDU, which the server dropped.
- The first segment of a segmented message is acknowledged at once, whatever the window (clause 5.4.4 and 5.4.5). Before, the server answered a segmented request, and a client with `WithSegmentWindow` above 1 a segmented ComplexACK, only when the window filled, so a peer that waits for the SegmentACK of segment 0 (BACpypes3) timed out. Later windows count from segment 0.
- A segmented request from the client sends segment 0 alone and waits for its SegmentACK, which carries the actual window, before sending more (clause 5.4.4). Before, it sent a whole proposed window first.
- A change-of-state event notification whose new state is boolean-value (BACnetPropertyStates choice [0], clause 21) decoded as an enumerated value; it now decodes as a Boolean, and a content octet other than 0 or 1 is `ErrMalformed`.

### Tests

- `e2e/server*_test.go`: the go-bacnet client against the server over loopback UDP, including every built-in object type read with ReadPropertyMultiple ALL, device management and hook services, COV-property subscriptions, and the BBMD tables.
- `make dissector` also dissects every datagram the server sends in those tests (`TestDissectorAcceptsServerReplies`).
- `TestBACnetStackClientAgainstServer`, `TestBACnet4JClientAgainstServer` and `TestBACpypes3ClientAgainstServer` run each stack's client mode with `server-baseline-v1`, `server-services-v1`, `server-bbmd-v1` and (BACnet4J, BACpypes3) `server-extended-v1` against the server ([INTEROP.md](INTEROP.md#independent-clients-against-the-server)).
- Interop pin moved to bacnet-interop v0.12.0 (container contract 1.1, client mode).
- `examples/server`: a device with a setpoint, a drifting input and a fan, which prints every write.
- `TestChaosServer` covers concurrent requesters, retransmissions, junk and object changes under `-race`. It runs in `make chaos`.
- `FuzzServerReceive` and `FuzzHandleBVLC` run in `make fuzz` and nightly. `FuzzDecodeReadPropertyMultiple` is added to the nightly run.
- `server` and `bbmd` check for leaked goroutines in `TestMain`.

---

## v0.5.0

**Date:** 2026-11-04
**Previous release:** v0.4.1

Requires **Go 1.26+**. Interop pin: [`bacnet-interop` v0.11.3](https://github.com/otfabric/bacnet-interop/releases/tag/v0.11.3).

### Fixed

- Decoded values that do not fit their Go field are refused with `ErrMalformed` instead of keeping their low bits. Before, a VT session identifier of 256 became 0, a file start position of 2^31 became -2^31, a record count of 2^32+1 became 1, a message or write priority of 256 became 0, and an extended vendor identifier of 65536 became 0. ERRORS.md lists the fields.
- `device.ReadSnapshot` no longer keeps the low 32 bits of an oversized Protocol_Revision or Max_APDU_Length_Accepted. It also refuses a Vendor_Identifier above Unsigned16. Each case is reported in `PartialErrors`.
- `ReadFileStream` and `ReadFileRecords` return `ErrProtocolViolation` when the device reports a position or count whose next position wraps the signed 32-bit range.
- `WriteFileStream` with start -1 (end of file) wrote the second chunk at offset `n-1`. Later chunks now follow the position the device reported in its ACK. A write that would end past octet 2^31-1 is refused before anything is sent.
- Segmented requests: a Segment-ACK NAK that names a segment never sent ended the transfer, and the device's answer was then taken as success. Such a NAK now aborts with `ErrProtocolViolation`. A device that alternated ACK 0 and NAK 255 kept a request without a deadline running forever. NAKs that rewind behind acknowledged segments are now ignored, so the segment timer ends the request.
- `ReadObjectList` no longer lets the reported Object_List length size its allocation or run its index loop past 2^32-1.

### Changed

- Go 1.26 floor (`go fix` applied). CI tests on Go 1.26 and 1.27, with shared workflows v3.3.1.
- IP_PKTINFO ancillary data is encoded without `unsafe`.
- `internal/fixtures` reads the corpus through `os.Root`.

### Tests

- `e2e/hostile_test.go` adds a hostile device on loopback UDP.
- `client/chaos_segack_test.go` adds chaos on the segmented request path.
- `FuzzClientReceive` fuzzes the client receive path. It runs in `make fuzz` and nightly.
- Range tables for the service decoders and the device snapshot.
- SAST: gosec and opengrep at low/low report 0 open findings (89 before).

---

## v0.4.1

**Date:** 2026-10-31
**Previous release:** v0.4.0

### Changed

- Policy 1.2: build output in `bin/` and `release/`, a per-package coverage floor, and more tests and CI. No change in behaviour.

---

## v0.4.0

**Date:** 2026-10-10  
**Previous release:** [v0.3.0](https://github.com/otfabric/go-bacnet/releases/tag/v0.3.0)

### Summary

Review release. The client and the codecs were audited against the standard,
against five peer stacks and against Wireshark's dissector; the defects found
are fixed, the client reports invalid configuration instead of adjusting it,
remote errors carry their standard names, and logging is available through
`log/slog`. The `bacnetctl` command moved to its own repository,
[otfabric/bacnetctl](https://github.com/otfabric/bacnetctl); this module is a
library only again. Requires **Go 1.23+**.

Tested against bacnet-stack 1.6.1, BACpypes3 0.0.110, BACnet4J 6.1.1,
Worldiety `3cb2aa80` and System.IO.BACnet 4.0.0 (206 peer scenarios), and
against Wireshark 4.2–4.6 for the request layouts.

**Interop pin → [`bacnet-interop` v0.10.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.10.0)**
(`interop/bacnet-interop-pin.json`, seven images by digest, two of them new:
`sysiobacnet` and `bacnet-stack-router`). This version needs that release:
five codec vectors of the fixture corpus were corrected together with the
encoders they were derived from, so `internal/fixtures` fails against the
v0.9.0 corpus.

**This release changes behaviour and some exported identifiers.** Read
"Changed" and "Removed" before upgrading. Still not validated against
physical devices ([field validation](docs/FIELD_VALIDATION.md)).

### Fixed

Client:

- **Closing the client while a subscription request was in flight** could
  panic with "close of closed channel": `Close` and the failing subscribe both
  ended the half-made subscription.
- **A request overtaken by `Close`** could fail with the transport's error
  ("use of closed network connection") instead of `ErrClosed`.
- **Invoke-ID allocation** reserved nothing: two concurrent requests could be
  given the same invoke ID when few were free, and more requests than the
  configured maximum could be in flight. Allocation now reserves the ID.
- **Data race** between a request being sent and `Close` (the "sent" flag).
- **Receive loop** spun at full speed while the socket kept failing (interface
  down). It now backs off (5 ms doubling to 500 ms) and reports a `transport`
  diagnostic.
- **ReadProperty of the Device wildcard** (`device,4194303`) failed with
  `ErrProtocolViolation` because the reply names the real device instance.
- **`ReadRangeAll`** stopped after the first page whenever a page returned all
  the items it asked for (the device clears MORE_ITEMS then), and `MaxItems`
  counted decoded elements instead of records. Found by the new peer tests,
  on all three peers that serve ReadRange.
- **`ReadPropertyMultipleBatched`** split by object only, so one object with
  many properties was never split; retried after Abort reason 5
  (security-error) instead of 1 (buffer-overflow) and 11 (apdu-too-long); and
  returned results per batch instead of per input specification.
- **A `Target` with only an endpoint** sent the request and then discarded the
  answer as coming from the wrong source, ending in a timeout. The address of
  a directly reachable device is now derived from the endpoint.
- **Broadcasts went to 255.255.255.255 only.** Devices listen for the
  broadcast address of their subnet, and many do not receive the limited
  broadcast: of the five peer stacks, a broadcast Who-Is reached two. A
  broadcast is now sent to the directed broadcast address of every local
  subnet (or of the `WithInterface` interface) and to 255.255.255.255.
  The operating system sends 255.255.255.255 on one interface only, that of
  the default route: on a host with several interfaces a device that hears
  only this form was not reached on the others. On Linux and macOS the
  limited broadcast is now sent on each interface in turn (found by the peer
  tests in CI, whose runner has a Docker bridge next to its uplink).
  Found by running the CLI against the peers; the peer tests had only used
  unicast Who-Is.
- **A plain Error in answer to WritePropertyMultiple** (System.IO.BACnet
  sends one instead of a WritePropertyMultiple-Error) was reported as a
  malformed frame. It is now an `*ErrorResponse` with the device's class and
  code.
- **An Error PDU naming another service than the request** (BACnet4J answers
  a refused SubscribeCOVPropertyMultiple with error-choice 127) was dropped,
  so the caller got a timeout, or outcome-unknown for a write. Invoke ID and
  source identify the transaction; the Error now completes the request.
- **Unsolicited confirmed requests** were ignored, leaving the sender to
  retry. They are answered with Reject (unrecognized-service), Abort
  (segmentation-not-supported) for segmented ones, and Reject for a
  notification that does not decode.

Codecs (each with a regression test; layouts marked ✓ were also checked
against Wireshark's dissector):

- **NPDU Hop Count** was written and read directly after DADR. It belongs
  after SADR, which matters whenever both a destination and a source network
  address are present, e.g. an I-Am from a routed device answering a global
  Who-Is: such frames were misparsed. ✓
- **Router-Busy-To-Network and Router-Available-To-Network were swapped**
  (`npdu.NetMsgRouterBusyToNetwork` is X'04', `…Available…` X'05'): a router
  announcing congestion was treated as available again, and the reverse. ✓
- **An empty list or array could not be read.** A property whose value is an
  empty list (Device_Address_Binding or Active_COV_Subscriptions of a device
  without any, for example) arrives as an empty value (`3E 3F`), which
  ReadProperty refused as malformed; in a ReadPropertyMultiple reply it
  discarded every other result too. It now decodes as a constructed value
  without elements. Reproduced on bacnet-stack, BACnet4J, BACpypes3 and
  System.IO.BACnet; found by the fifth peer's test suite.
- **Audit services did not interoperate.** The audit notification request was
  encoded and expected as three loose fields instead of
  `notifications [0] SEQUENCE OF BACnetAuditNotification`, so notifications
  from bacnet-stack and BACpypes3 produced no events; AuditLogQuery lacked the
  required query parameters and BACpypes3 could not decode it. Both are
  rewritten to Clause 21: the client now decodes the notifications and log
  records of two independent upstream encoders, and BACpypes3 decodes the
  query field by field. ✓
- **ReadRange ACK**: a peer-controlled item count sized an allocation for
  Log_Buffer records (up to hundreds of gigabytes requested from a 36-octet
  datagram). The count is now bounded by the data present.
- **Error PDUs with a structured body** (CreateObject, AddListElement,
  RemoveListElement, ConfirmedPrivateTransfer, VT-Close,
  SubscribeCOVPropertyMultiple) were reported as `ErrMalformed`; they now
  yield `*ErrorResponse` with the device's class and code.
- **COV notifications carrying a priority** (`BACnetPropertyValue.priority`)
  were rejected as malformed and dropped.
- **SubscribeCOVPropertyMultiple** request ✓, **GetEnrollmentSummary**
  priority filter ✓, **COVNotificationMultiple** time-of-change, **HostNPort**,
  out-of-range / floating-limit **notification parameters**: tags did not
  follow the standard's ASN.1.
- **The BACnet `Error` was encoded with context tags** (`09 02 19 20`) by
  `EncodeBACnetError` and therefore by the ReadPropertyMultiple-ACK and
  WritePropertyMultiple-Error encoders. It is two application ENUMERATEDs
  (`91 02 91 20`). Only code that plays the server side (simulators, tests)
  was affected; decoding always accepted the standard form and still accepts
  the old one.
- **CalendarEntry** date and weekNDay, **Date_List**, **Daily/WeeklySchedule**
  could not decode real wire data.
- **`AppendTag`** silently emitted an empty context tag for a typed value.
- **Life-safety enumerations**: `LifeSafetyMode`, `LifeSafetyState` and
  `LockStatus` had wrong values (see "Changed").
- **Tag decoder**: non-canonical application Booleans, out-of-range BitString
  unused-bit counts and invalid extended tag numbers were accepted; a length
  check could overflow on 32-bit platforms.
- Identifiers, array indexes and counts wider than 32 bits were truncated
  instead of rejected; `EncodeWriteProperty` accepted priorities outside
  1..16; several decoded values aliased the receive buffer.
- **GetEnrollmentSummary ACK** entries without the optional notification
  class, and **You-Are** with the optional MAC address or without a device
  identifier, were rejected.

### Added

- `client.WithLogger(*slog.Logger)`: leveled logging of client diagnostics
  ([OBSERVABILITY.md](OBSERVABILITY.md)). The client stays silent without it.
- `bacnet.ErrInvalidConfig`; `client.New` validates options.
- `bacnet.ErrorClassName`, `ErrorCodeName`, `RejectReasonName`,
  `AbortReasonName` and constants for the standard values; remote error
  messages now read `class=object(1) code=unknown-object(31)`.
- `bacnet.AnyDevice`, `WildcardInstance`, `ObjectIdentifier.Matches`.
- `DiscoveryOptions.Window` / `WhoHasOptions.Window`: `Discover` and
  `DiscoverObjects` return a nil error after the window.
- `DeviceObservation.Target()` and `.DeviceID()`.
- `ReadObjectList` falls back to reading the list element by element when the
  device cannot return it in one reply.
- `client.ErrNoRoute` (wraps `ErrUnsupported`) from `ResolveTarget`;
  `Client.AllRoutes()`.
- `Client.SubscribeCOVMultiple`: a managed SubscribeCOVPropertyMultiple
  subscription (renewed at half the lifetime, cancelled by `Close`) with
  `COVMultipleOptions.MaxNotificationDelay`. `SubscriptionEvent.Multiple`
  carries the whole COVNotificationMultiple, with its timestamp and each
  value's time of change. `SubscribeCOVPropertyMultipleRequest.Cancellation`
  encodes the cancellation (no issue-confirmed-notifications, no lifetime).
  Before, a COVNotificationMultiple reached the caller only as per-object
  notifications of a single-object subscription that happened to have the
  same process identifier, without any time.
- `service.VTDataACK`, `DecodeVTDataACK`, `EncodeVTDataACK`.
- `bacnet.PropertyAll`, `PropertyRequired`, `PropertyOptional` (the special
  identifiers of ReadPropertyMultiple).
- `CharacterString.Text()` for UCS-2, UCS-4 and ISO 8859-1 strings and
  `CharacterEncoding…` constants.
- `apdu.DecodeError` / `ErrorDetail` (first-failed-element number of
  structured errors); `service.PropertyValue.Priority`;
  `SubscribeCOVPropertyMultipleRequest.MaxNotificationDelay`;
  `COVNotificationMultipleValue.TimeOfChange`; `YouAre.MAC`;
  `AcknowledgmentFilter…` constants; `bacnet.ContextUnsigned32`,
  `ContextReal`, `ContextDate`, `AppendContextReal`; `HostNPort.None`.
- `*service.WritePropertyMultipleError` unwraps to an `*ErrorResponse`.
- Chaos tests for the client (`make chaos`, and at normal load in every
  `go test -race`): concurrent requests, subscriptions and `Close` against
  in-process devices that misbehave at random. The client's unit tests now
  run in parallel. Both found the two `Close` races under "Fixed"; a test
  that changed the shared service-policy table under running requests (a data
  race in CI) no longer does.
- `make interop-pinned` (pulls the pinned peer images and runs everything)
  and `make dissector` (Wireshark oracle for every request the client emits).
- Peer tests for the Device wildcard, endpoint-only targets, object lists,
  batched ReadPropertyMultiple, priority writes and relinquish, device
  snapshot, unknown-object and write-access-denied errors, unanswered
  requests (timeout, retransmission count, outcome-unknown, context
  deadline), ReadRange paging, GetEventInformation, AcknowledgeAlarm,
  SubscribeCOVProperty, COV renewal past the lifetime, chunked file read and
  write, and DCC "disable" being refused.
- [ARCHITECTURE.md](ARCHITECTURE.md) (was `docs/PACKAGE_DESIGN.md`, now with
  the client runtime), [OBSERVABILITY.md](OBSERVABILITY.md), compiled
  examples in `client/example_test.go`.

### Changed

- **`client.New` fails on invalid options** instead of ignoring them:
  `WithSegmentWindow` outside 1..127, negative `WithTransactionOptions`
  values, `WithPort` outside 0..65535, and `WithDeviceManagementEnabled` /
  `WithNetworkManagementEnabled` with a wrong confirmation string (previously
  the option silently stayed off). Errors wrap `ErrInvalidConfig`; the ones
  that already existed still also wrap `ErrMalformed`.
- **`client.New` closes an injected transport when it fails.**
- **`ReadPropertyMultipleBatched`** returns exactly one result per input
  specification and rejects a specification without properties.
- **`ResolveTarget`** returns `ErrNoRoute` (still `errors.Is`
  `ErrUnsupported`).
- **A `Target` without a valid endpoint** fails with `ErrMalformed` before
  sending.
- **Error texts** of `ErrorResponse`, `RejectError`, `AbortError` and
  `WritePropertyMultipleError` include names. Do not parse them.
- **Broadcast destinations** (see "Fixed"): a device that receives both the
  directed and the limited broadcast answers a Who-Is twice.
- **`npdu.NetMsgRouterBusyToNetwork` / `NetMsgRouterAvailableToNetwork`**
  exchanged values.
- **Diagnostics**: receive failures are reported with kind `transport`
  (previously `malformed`).
- **Life-safety enumerations follow the standard.** `LifeSafetyMode`: `Armed`
  4→5, `Disarmed` 5→6, `Prearmed` 6→7; added `Unmanned`, `Slow`, `Fast`,
  `Disconnected`, `Enabled`, `Disabled`, `AutomaticReleaseDisabled`,
  `Default`. `LifeSafetyState`: `Duress` … `TestSupervisory` are each one
  lower (14..23). `LockStatus`: `LockStatusFault` is now `LockStatusLockFault`,
  `Unused` 5→3, `Unknown` 3→4.
- **`Client.VTData` returns `(service.VTDataACK, error)`** instead of
  `error`: the acknowledgement tells whether the device took all of the data,
  and how much if not, which the caller needs in order to resend the rest. A
  SimpleACK in reply to VT-Data is now `ErrProtocolViolation`.
- **`DecodeSubscribeCOVPropertyMultiple`** reports a request without
  issue-confirmed-notifications and lifetime as `Cancellation`.
- **Wire bytes changed** for `EncodeSubscribeCOVPropertyMultiple`,
  `EncodeGetEnrollmentSummary` (priority filter), `EncodeHostNPort`,
  `EncodeCOVNotificationMultiple` (time-of-change), out-of-range and
  floating-limit `EncodeNotificationParameters`, `EncodeYouAre` (a zero
  device is omitted), `EncodeBACnetError` / `EncodeReadPropertyMultipleACK` /
  `EncodeWritePropertyMultipleError`, and `npdu.Append` with both addresses.
  `DecodeSubscribeCOVPropertyMultiple` rejects the pre-standard layout.
- **Stricter decoding**: see the tag-decoder, NPDU (SNET 65535 rejected) and
  32-bit items under "Fixed". `npdu.Append` ignores `Control` bits other than
  expecting-reply and rejects remote network 0 / 65535.
- `DecodeCalendarEntry` and `DecodeHostNPort` errors wrap `ErrMalformed`.

- **Audit API (package `service`)**: `AuditNotification` carries the 17
  fields of the standard (`SourceDevice` and `TargetDevice` are
  `AuditRecipient`); `AuditLogQueryRequest` has `ByTarget` / `BySource`,
  `StartAtSequenceNumber` and `RequestedCount` and needs exactly one of the
  two queries; `AuditLogQueryACK.Records` is `[]AuditLogRecordResult`. One
  request carrying several notifications yields one `AuditStreamEvent` each.
  Client method signatures are unchanged.

### Removed

- `service.EncodeAuditNotification` / `DecodeAuditNotification` (use
  `EncodeAuditNotificationRequest` / `DecodeAuditNotificationRequest`),
  `AuditNotification.TimeStamp` and `.Remaining`, `AuditLogQueryRequest.Query`.
- **`cmd/bacnetctl`** and its release binaries. Use
  [otfabric/bacnetctl](https://github.com/otfabric/bacnetctl).
- `LifeSafetyMode` constants that are not in the standard (`Quiet`,
  `FaultSealed`, `FaultUnsealed`, `FaultImmediate`, `FaultDelayed`,
  `PullActive`, `Manual`, `Interlocked`, `Blocked`, `Tamper`, `TestActive…`,
  `TestHold…`), `LifeSafetyStateHoldupAlarm`, `LockStatusLockedOut`.

### Deprecated

- `ErrTransactionCapacity`, `ErrResponseSourceMismatch`, `ErrDeliveryDropped`:
  never returned by any code path.
- `ReadRangePageOptions.StopOnError`: had no effect.

### Known limitations

- AuthRequest has no implementation in any stable peer stack; its encoding is
  an opaque `[0]` wrapper checked against nothing but Wireshark's outline.
  All five peers refuse the service.
- VT: the requests are decoded by BACpypes3's own classes, and its VT-Open
  and VT-Data ACKs by the client; no stack executes a VT session and the
  client does not handle VT-Data sent to it.
- SubscribeCOVPropertyMultiple: no peer stack executes the subscription.
  BACpypes3 decodes subscribe, renewal and cancellation; BACnet4J encodes the
  notifications. Subscribe → change → notify has not been seen against one
  device.
- The audit *service frames* are confirmed by Wireshark and by adapter-declared
  frames around the stacks' own data-type codecs; no stable stack has the
  services themselves.
- Proprietary network-layer message types (≥ 0x80) carry no vendor ID field.
- The dissector oracle checks requests only.

---

## v0.3.0

**Date:** 2026-08-03  
**Previous release:** [v0.2.5](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.5)  
**Tag:** [`v0.3.0`](https://github.com/otfabric/go-bacnet/releases/tag/v0.3.0) @ `c4da6d9`

### Summary

Client-completeness release: confirmed-service policy registry, BVLC BDT/FDT
management, multi-route state, adaptive RPM/WPM/file/ReadRange helpers, optional
event dispatcher and `device` snapshot, Schedule/Calendar/HostNPort constructed
types, property-aware decoding, and expanded NotificationParameters. Pin moves
to [`bacnet-interop` v0.9.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.9.0)
@ `180006f`. Requires **Go 1.23+**.

Still **production-candidate** until
[field validation](docs/FIELD_VALIDATION.md) is complete.

### Added

- **ConfirmedServicePolicy** / **ConfirmedServiceCapabilities** registry —
  retransmit safety, outcome-unknown after send, `OperationClass` opt-in, and
  success-response form separated from segmentation capabilities
- **`WithNetworkManagementEnabled`** — opt-in for BVLC Write-BDT
  (`ErrNetworkManagementDisabled` without confirm)
- Typed **BVLC BDT/FDT** codecs (`bvlc.BDTEntry` / `FDTEntry`, `IPv4Mask`) and
  client APIs: `ReadBroadcastDistributionTable`,
  `WriteBroadcastDistributionTable`, `ReadForeignDeviceTable`,
  `DeleteForeignDeviceTableEntry` (`*BVLCOperationError` on non-zero Result)
- Multi-route cache with **transaction-stable** next-hop selection; Busy /
  Available / Reject update route state for later transactions only
- Adaptive helpers: `ReadPropertyMultipleBatched`,
  `WritePropertyMultipleBatched` (Completed/Failed/Unknown),
  `ReadFileStream` / `ReadFileRecords` / `WriteFileStream`, `ReadRangeAll`,
  `ReadObjectList` / `ReadPropertyList` / `WritePriority` / `RelinquishPriority`
- Optional **`WithEventDispatcher`** (bounded workers, overflow policy, panic
  recovery); confirmed EventNotifications still SimpleACK'd before enqueue
- Optional **`device.ReadSnapshot`** via `PropertyReader` (client does not
  import `device`)
- Constructed types: DateRange / DateTime / TimeStamp, CalendarEntry,
  WeeklySchedule / ExceptionSchedule, HostNPort
- `DecodePropertyValue` with `ApplicationValue` fallback; access / life-safety
  enums; expanded object-type and property-identifier constants; ID name maps
- NotificationParameters: change-of-life-safety, extended, complex-event-type
- NPDU network-message constants and codecs for Reject-Message-To-Network,
  I-Could-Be-Router-To-Network, Network-Number-Is validation
- `internal/faulty` transport for fault-injection tests; `bacnet.ErrBusy`
- Interop: BDT/FDT / Write-BDT / Delete-FDT scenarios
  (`interop/bvlc_mgmt_test.go`) against bacnet-stack, BACpypes3, BACnet4J

### Changed

- Pin → [`bacnet-interop` v0.9.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.9.0)
  (`interop/bacnet-interop-pin.json`) — digests from the published release
- Typed confirmed helpers look up the policy registry for retransmission and
  outcome-unknown wrapping (broader coverage than the prior hard-coded set)
- `InvokeConfirmed` / `ConfirmedInvokeOptions`: additive `Retransmit` and
  `SideEffecting` fields; default remains non-retransmitting; outcome-unknown
  wraps only when `SideEffecting` is true
- Retransmit send failures emit diagnostics instead of being silently ignored
- Docs: CLIENT_SUPPORT / INTEROP / API / PLAN reflect closed client-completeness
  backlog and BBMD peer limits (Write-BDT NAK on stack/BACpypes3; BACnet4J live)

### Breaking (v0.x)

- `npdu.NetMsgRouterNetworkNumberIs` renamed to `npdu.NetMsgNetworkNumberIs`
  (same wire value `0x13`)

### Evidence

| Gate | Result | Link |
|---|---|---|
| Shared CI (lint, Go matrix, race, coverage, PR fuzz) | green | [30777818976](https://github.com/otfabric/go-bacnet/actions/runs/30777818976) |
| Pinned interop `v0.9.0` | green | [30777818818](https://github.com/otfabric/go-bacnet/actions/runs/30777818818) (job *Pinned release peers*) |
| bacnet-interop main compat | green | same run (job *bacnet-interop main compat*) |
| Pin | [`bacnet-interop` v0.9.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.9.0) @ `180006f` | `interop/bacnet-interop-pin.json` |
| GitHub Release | published | [v0.3.0](https://github.com/otfabric/go-bacnet/releases/tag/v0.3.0) |

Live BBMD / FDT scenarios on the pinned digests:

| Scenario | Peers | Test / evidence |
|---|---|---|
| Read-BDT | bacnet-stack + BACpypes3 + BACnet4J | `Test*ReadBDT` |
| Read-FDT (after FD) | bacnet-stack + BACpypes3 + BACnet4J | `Test*ReadFDT*` |
| Write-BDT | BACnet4J OK; stack/BACpypes3 NAK asserted | `Test*WriteBDT*` |
| Delete-FDT | bacnet-stack + BACpypes3 + BACnet4J | `Test*DeleteFDT*` |

Prior application-service and FDR scenarios from `v0.2.5` remain on the new
digests.

### Notes / known skips

- Worldiety BBMD / native multi-homed BIP router unavailable at pin (routed
  tests use `bip-router`; see bacnet-interop `PEER_SUPPORT.md`)
- Audit / AuthRequest / VT remain codec/unit — no peer servers at pin
- Field validation still pending ([FIELD_VALIDATION.md](docs/FIELD_VALIDATION.md))
- Library coverage gate held at ≥90%

---

## v0.2.5

**Date:** 2026-08-03  
**Previous release:** [v0.2.4](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.4)  
**Tag:** [`v0.2.5`](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.5) @ `867048a`

### Summary

Interop pin and documentation update. **No new client APIs.** Pin moves to
[`bacnet-interop` v0.8.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.8.0)
@ `34f42dc` (native router/BBMD audit; bacnet-stack peer-as-BBMD confirmed).
Requires **Go 1.23+**.

### Changed

- Pin → [`bacnet-interop` v0.8.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.8.0)
  (`interop/bacnet-interop-pin.json`) — digests from the published release
- Interop: `TestBacnetStackForeignDeviceWhoIsReadProperty` (peer-as-BBMD / FDR)
- Docs: lean client-support baseline; INTEROP BBMD matrix; CLIENT_SUPPORT
  Register-Foreign-Device multi-peer evidence; PLAN client-completeness backlog

### Evidence

| Gate | Result | Link |
|---|---|---|
| Shared CI (lint, Go matrix, race, coverage, PR fuzz) | green | [30773312858](https://github.com/otfabric/go-bacnet/actions/runs/30773312858) |
| Pinned interop `v0.8.0` | green | [30773312737](https://github.com/otfabric/go-bacnet/actions/runs/30773312737) |
| Pin | [`bacnet-interop` v0.8.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.8.0) @ `34f42dc` | `interop/bacnet-interop-pin.json` |

---

## v0.2.4

**Date:** 2026-08-03  
**Previous release:** [v0.2.3](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.3)  
**Tag:** [`v0.2.4`](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.4) @ `daef989`

### Summary

Evidence and wire-correctness patch after
[`v0.2.3`](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.3).
**No new client APIs.** Pin moves to
[`bacnet-interop` v0.7.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.7.0)
@ `224f51b`. Requires **Go 1.23+**.

Container-interoperability validated; [field validation](docs/FIELD_VALIDATION.md)
pending.

### Fixed

- Who-Am-I / You-Are: application-tagged SEQUENCE (ASHRAE unnamed fields),
  matching bacnet-stack `whoami` / `youare` (was incorrect context tags)
- LifeSafetyOperation `requestingSource`: context-primitive CharacterString
  (was constructed wrapper); matches BACnet4J + bacnet-stack
- TextMessage: `messageClass` CHOICE + context-primitive `messageText` (was
  numeric-only class + constructed text); enables BACnet4J / BACpypes3 receipt

### Changed

- Pin → [`bacnet-interop` v0.7.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.7.0)
  (`interop/bacnet-interop-pin.json`)
- Interop harness retains peer `{"event":"operation",…}` JSONL after ready
  (and tees to an evidence file for Docker Desktop re-exec)

### Evidence

| Gate | Result | Link |
|---|---|---|
| Shared CI (lint, Go matrix, race, coverage, PR fuzz) | green | [30771576116](https://github.com/otfabric/go-bacnet/actions/runs/30771576116) |
| Pinned interop `v0.7.0` | green | [30771575928](https://github.com/otfabric/go-bacnet/actions/runs/30771575928) |
| bacnet-interop main compat | green | same interop run |
| Pin | [`bacnet-interop` v0.7.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.7.0) | `interop/bacnet-interop-pin.json` |
| GitHub Release | published | [v0.2.4](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.4) |

Live scenarios on the pinned digests:

| Scenario | Peers | Test / evidence |
|---|---|---|
| GetAlarmSummary (AV Out_Of_Range) | BACnet4J + bacnet-stack | `TestGetAlarmSummaryOutOfRange` |
| GetEnrollmentSummary (EE-1) | BACnet4J | `TestBACnet4JGetEnrollmentSummary` |
| SubscribeCOVPropertyMultiple / COVNotificationMultiple | — | codec/unit only |
| Messaging semantic receipt (v6 `operation` JSONL) | BACnet4J + BACpypes3 + bacnet-stack | `TestMessagingSemanticReceipt` |
| Who-Am-I / You-Are (v7) | bacnet-stack | `TestBacnetStackWhoAmIYouAre` |
| LifeSafetyOperation LSP-1 (v8) | BACnet4J + bacnet-stack | `TestLifeSafetyOperation` |
| Audit notification / AuditLogQuery / AuthRequest / VT | — | codec/unit only |

Prior File / Create-Delete / NC list live scenarios from `v0.2.3` remain on the
new digests.

### Notes / known skips

- Worldiety segmented WPM/RPM: continuation ServiceChoice deviation (see
  bacnet-interop `PEER_SUPPORT.md`)
- Open: native router/BBMD peer audit (bacnet-interop `BLOCKERS.md`)
- Library coverage gate held at ≥90%

---

## v0.2.3

**Date:** 2026-08-02  
**Previous release:** [v0.2.2](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.2)  
**Tag:** [`v0.2.3`](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.3) @ `86ffd31`

### Summary

Correctness and evidence patch after
[`v0.2.2`](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.2).
**No new services.** Wire fixes for file / CreateObject / AtomicWriteFile ACK,
plus live-multi-peer File, Create/Delete, and NC list evidence. Pin moves to
[`bacnet-interop` v0.6.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.6.0)
@ `f4ea3de`. Requires **Go 1.23+**.

Still **production-candidate** until the
[field validation](docs/FIELD_VALIDATION.md) is complete.

### Fixed

- `EncodeAtomicReadFile` / `EncodeAtomicWriteFile`: application ObjectIdentifier
  plus access CHOICE `[0]` stream / `[1]` record (was context file `[0]` and
  CHOICE `[1]`/`[2]`)
- `EncodeAtomicWriteFileACK` / `DecodeAtomicWriteFileACK`: context-primitive
  Signed `[0]`/`[1]` (was constructed SEQUENCE)
- `EncodeCreateObject` / `DecodeCreateObject`: objectSpecifier `[0]` CHOICE plus
  listOfInitialValues `[1]` (was bare CHOICE + list `[2]`)
- Request decoders reject the pre-v0.2.3 forms; record write includes
  `recordCount`
- Codec goldens + malformed old-form fixtures via bacnet-interop `v0.6.0`

### Changed

- Pin → [`bacnet-interop` v0.6.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.6.0)
  (`interop/bacnet-interop-pin.json`)

### Evidence

Green on tag SHA `86ffd31`:

| Gate | Result | Link |
|---|---|---|
| Shared CI (lint, Go matrix, race, coverage, PR fuzz) | green | [30766339592](https://github.com/otfabric/go-bacnet/actions/runs/30766339592) |
| Pinned interop `v0.6.0` | green | [30766339454](https://github.com/otfabric/go-bacnet/actions/runs/30766339454) (job *Pinned release peers*) |
| bacnet-interop main compat | green | same run (job *bacnet-interop main compat*) |
| Pin | [`bacnet-interop` v0.6.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.6.0) | `interop/bacnet-interop-pin.json` |
| GitHub Release | published | [v0.2.3](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.3) |

Live-multi-peer scenarios on the pinned digests:

| Scenario | Peers | Test |
|---|---|---|
| AtomicReadFile stream/record | BACnet4J + bacnet-stack | `TestAtomicReadFileStream` / `Record` |
| AtomicWriteFile stream + readback | BACnet4J + bacnet-stack | `TestAtomicWriteFileStreamReadback` |
| CreateObject / DeleteObject | BACnet4J + bacnet-stack | `TestCreateDeleteObject` |
| AddListElement / RemoveListElement (NC Recipient_List) | BACnet4J + bacnet-stack | `TestAddRemoveListElementRecipientList` |
| GetAlarmSummary (AV Out_Of_Range) | BACnet4J | `TestBACnet4JGetAlarmSummary` |

### Notes / known skips

- Worldiety segmented WPM/RPM: `upstream-deviation` (B6; see bacnet-interop `PEER_SUPPORT.md`)
- Batch A–C live scenarios and the `v0.7.0` pin landed in **v0.2.4**
- Library coverage gate held at ≥90%

---

## v0.2.2

**Date:** 2026-08-02  
**Previous release:** [v0.2.1](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.1)  
**Tag:** [`v0.2.2`](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.2) @ `a277aea`

### Summary

Service-breadth minor: Worldiety as a fourth digest-pinned peer oracle, plus
codecs/APIs for alarm/enrollment/COV-multiple, file, list/lifecycle, messaging,
audit/identity, and life-safety/VT. Pin moves to
[`bacnet-interop` v0.5.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.5.0).
Requires **Go 1.23+**.

Still **production-candidate** until the
[field validation](docs/FIELD_VALIDATION.md) is complete.

### Added

- Worldiety as a fourth digest-pinned peer oracle (`interop/worldiety_test.go`):
  Who-Is/Who-Has, RP/RPM/WP/WPM, ReadRange (unsegmented)
- GetAlarmSummary / GetEnrollmentSummary / SubscribeCOVPropertyMultiple
- Confirmed/Unconfirmed COVNotificationMultiple receive (+ encode helper)
- OpenEventStream / TransitionOf; OpenAuditStream
- AtomicReadFile / AtomicWriteFile (+ FileChunkBounds)
- AddListElement / RemoveListElement / CreateObject / DeleteObject
- Confirmed/Unconfirmed PrivateTransfer and TextMessage; TimeSynchronization /
  UTCTimeSynchronization; WriteGroup
- AuditLogQuery / AuthRequest / Who-Am-I / You-Are; audit notification receive
- LifeSafetyOperation; VT-Open / VT-Close / VT-Data
- Additional NotificationParameters typed CHOICEs (command-failure, floating-limit,
  buffer-ready, unsigned-range)
- Request decoders for the new confirmed/unconfirmed services
- Codec goldens for the new services via `bacnet-interop/fixtures/codec`

### Changed

- CI pinned interop lane pulls and runs Worldiety digests from `v0.5.0`
- Interop pin file includes `worldiety` image digest
- Portable loopback interface selection for coverage-stable `WithInterface` tests
  (Linux `lo` / Darwin `lo0`)

### Evidence

Green on tag SHA `a277aea`:

| Gate | Result | Link |
|---|---|---|
| Shared CI (lint, Go matrix, race, coverage, PR fuzz) | green | [30757758929](https://github.com/otfabric/go-bacnet/actions/runs/30757758929) |
| Pinned interop `v0.5.0` (+ Worldiety) | green | [30757758742](https://github.com/otfabric/go-bacnet/actions/runs/30757758742) (job *Pinned release peers*) |
| bacnet-interop main compat | green | same run (job *bacnet-interop main compat*) |
| Pin | [`bacnet-interop` v0.5.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.5.0) | `interop/bacnet-interop-pin.json` |
| GitHub Release | published | [v0.2.2](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.2) |

### Notes / known skips

- Worldiety segmented WPM/RPM skipped (peer segment service-choice — B6)
- At tag time: BACnet4J AtomicReadFile / Create-Delete still skipped (B8/B9) —
  closed in [`v0.2.3`](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.3)
- Broader live multi-peer coverage for COV-multiple, messaging diagnostics,
  audit, life-safety/VT, and topology/bbmd v2 modes remains partial
  (see `bacnet-interop/BLOCKERS.md`)
- Library coverage gate held at ≥90%

---

## v0.2.1

**Date:** 2026-08-02  
**Previous release:** [v0.2.0](https://github.com/otfabric/go-bacnet/releases/tag/v0.2.0)

### Summary

Correctness and decoder-strictness patch on the `v0.2.0` supervisory-client
surface: service-choice correlation, segmented confirmed-request overhead and
SegmentACK direction, bounded segmentation control sends, broader
outcome-unknown wrapping, EventNotification receive-path safety, and fail-closed
decoders for WPM / ReadRange / events / DCC / ReinitializeDevice. Pin moves to
[`bacnet-interop` v0.4.2](https://github.com/otfabric/bacnet-interop/releases/tag/v0.4.2).
Requires **Go 1.23+**.

Still **production-candidate** until the
[field validation](docs/FIELD_VALIDATION.md) is complete.

### Fixed

- Service-choice correlation no longer treats choice `0` (AcknowledgeAlarm) as
  “unknown”; SimpleACK / ComplexACK / Error and every ComplexACK segment compare
  unconditionally
- Segmented confirmed-request first-segment overhead corrected (`6`, not `7`)
- Outbound segmented-request SegmentACK delivery requires `Server=true`
- Segmentation control sends (SegmentACK / Abort) use a bounded timeout
- Side-effecting services wrap Close and ambiguous transport failures after
  transmission has been attempted as `*OutcomeUnknownError`
- EventNotification handler: receive-path deadlock warning; panics recovered
- Documentation: segmented PDUs carry service choice on every segment (not an
  ASHRAE “omit after segment 0” peer quirk)
- Decoder strictness: WPM / ReadRange / EventNotification / DCC /
  ReinitializeDevice reject duplicate fields and unsigned overflows; ResultFlags
  shape checked; Log_Buffer requires successful LogRecord split; known
  NotificationParameters CHOICEs fail closed on malformed contents (unknown /
  unimplemented CHOICEs stay opaque)

### Added

- Fuzz targets for WPM, ReadRange(+ACK), LogRecords, Who-Has/I-Have,
  EventNotification, NotificationParameters, GetEventInformationACK,
  AcknowledgeAlarm, DCC, ReinitializeDevice
- Negative codec fixtures in `bacnet-interop` for WPM/ReadRange/DCC/Reinit
  duplicates and overflow

### Changed

- Pin → [`bacnet-interop` v0.4.2](https://github.com/otfabric/bacnet-interop/releases/tag/v0.4.2)
  (`interop/bacnet-interop-pin.json`)
- `make fuzz` discovers `Fuzz*` targets via `go test -list` and runs each with an
  anchored `-fuzz='^Name$'` so substring matches cannot skip or double-run

### Evidence

Pre-tag green on `main` @ `614c4d9` (re-verify / attach on the exact tag SHA when
cutting):

| Gate | Result | Link |
|---|---|---|
| Shared CI (lint, Go matrix, race, coverage, PR fuzz) | green on `614c4d9` | [30725263974](https://github.com/otfabric/go-bacnet/actions/runs/30725263974) |
| Pinned interop `v0.4.2` | green | [30725263801](https://github.com/otfabric/go-bacnet/actions/runs/30725263801) (job *Pinned release peers*) |
| bacnet-interop main compat | green | same run (job *bacnet-interop main compat*) |
| Pin | [`bacnet-interop` v0.4.2](https://github.com/otfabric/bacnet-interop/releases/tag/v0.4.2) | `interop/bacnet-interop-pin.json` |

### Notes

- No public API break intended; behaviour and decoder strictness only.
- BACnet4J still rejects segmented confirmed-request *receive* (reject reason 9);
  see [docs/COMPATIBILITY.md](docs/COMPATIBILITY.md).

---

## v0.2.0

**Date:** 2026-08-02  
**Previous release:** [v0.1.1](https://github.com/otfabric/go-bacnet/releases/tag/v0.1.1)

### Summary

Supervisory-client breadth release: WritePropertyMultiple, ReadRange (including
typed Trend Log records), Who-Has / I-Have, EventNotification receive with typed
common NotificationParameters, AcknowledgeAlarm, GetEventInformation, opt-in
DeviceCommunicationControl / ReinitializeDevice, and windowed segmented
confirmed-request send. Pin moves to
[`bacnet-interop` v0.4.1](https://github.com/otfabric/bacnet-interop/releases/tag/v0.4.1)
(BACpypes3 **0.0.106**). Requires **Go 1.23+**.

Still **production-candidate** until the
[field validation](docs/FIELD_VALIDATION.md) is complete.

### Added

- **WritePropertyMultiple** service codecs + `Client.WritePropertyMultiple`
  (SimpleACK success; `*service.WritePropertyMultipleError` for first-failed
  write; exact-APDU retransmit disabled; outcome-unknown after send)
- **Segmented confirmed-request send** (proposed window 16, `WithSegmentWindow`):
  SegmentACK/NAK handling with windowed in-flight send, segment timeout → client
  Abort, peer Segmentation evidence gate, MaxSegments preflight; enables large
  WPM when the peer can receive segments. Segmented ComplexACK receive defaults
  to actual window 1 so peers that wait for SegmentACK before the next segment
  (BACpypes3 / BACnet4J) do not stall
- Confirmed-request / ComplexACK codecs: segmented PDUs carry service choice on
  every segment (constant across reassembly; BACpypes3/BACnet4J agree)
- **ReadRange** codecs + `Client.ReadRange` (byPosition / bySequenceNumber /
  byTime / all; resultFlags helpers; retransmit enabled)
- Typed **BACnetLogRecord** split: `service.LogRecord` /
  `ReadRangeACK.LogRecords` when property is `Log_Buffer`
- **Who-Has / I-Have** codecs + `SendWhoHas` / `DiscoverObjects` / `Objects()`
  with a bounded object-observation registry (shared retention options)
- **EventNotification** receive (Confirmed/Unconfirmed) + handler API;
  typed **NotificationParameters** for change-of-state / bitstring / value /
  out-of-range (opaque `NotificationParams` retained); **AcknowledgeAlarm**;
  **GetEventInformation**
- **DeviceCommunicationControl** / **ReinitializeDevice** (opt-in via
  `WithDeviceManagementEnabled`; outcome-unknown after send)
- Runnable examples: `examples/read-range`, `examples/write-multiple`,
  `examples/who-has`, `examples/events`
- Context helpers: `AppendContextSigned`, `AppendContextBitString`,
  `AppendContextCharacterString`, `AppendContextTime` (+ matching `Context*`)
- Constants: `ObjectTypeTrendLog`, `PropertyLogBuffer`
- Interop tests: three-peer WPM + Who-Has; BACpypes3 segmented WPM send;
  bacnet-stack/BACnet4J ReadRange; BACpypes3/BACnet4J EventNotification receive;
  three-peer ReinitializeDevice warmstart; bacnet-stack DCC enable;
  BACpypes3/BACnet4J segmented RPM ComplexACK receive
- Hermetic codec fixtures for the new services (via bacnet-interop)

### Fixed

- Routed interop harness: bind `bip-router` by static address→network (not
  Docker `eth0`/`eth1` order), which was dropping DNET forwards when iface
  order swapped after `create` + `network connect`

### Changed

- Pin → [`bacnet-interop` v0.4.1](https://github.com/otfabric/bacnet-interop/releases/tag/v0.4.1)
  (BACpypes3 **0.0.106**; bacnet-stack 1.6.0; BACnet4J 6.1.0; digest-pinned GHCR images)
- `DecodeReadRangeACK` populates `LogRecords` for Log_Buffer; otherwise trusts
  wire `itemCount` when complex item tag streams do not 1:1 match flat items

### Evidence

| Gate | Result | Link |
|---|---|---|
| Shared CI (lint, Go matrix, race, coverage, PR fuzz) | green on `8bee3e6` | [30722438815](https://github.com/otfabric/go-bacnet/actions/runs/30722438815) |
| Pinned interop `v0.4.1` | green | [30722438676](https://github.com/otfabric/go-bacnet/actions/runs/30722438676) (job *Pinned release peers*) |
| bacnet-interop main compat | green | same run (job *bacnet-interop main compat*) |
| Pin | [`bacnet-interop` v0.4.1](https://github.com/otfabric/bacnet-interop/releases/tag/v0.4.1) | `interop/bacnet-interop-pin.json` |

### Notes

- No public API break intended; additive services and options only.
- BACnet4J rejects segmented confirmed-request *receive* (reject reason 9);
  segmented WPM send evidence uses BACpypes3. See
  [docs/COMPATIBILITY.md](docs/COMPATIBILITY.md).

---

## v0.1.1

**Date:** 2026-08-01  
**Previous release:** [v0.1.0](https://github.com/otfabric/go-bacnet/releases/tag/v0.1.0)

### Summary

Hardening and evidence release for release-grade **production-candidate**
status. Bounded device-observation retention, IPv4-only B/IP endpoint
validation, strict APDU/NPDU framing, hermetic CI coverage, PR and nightly
fuzz, and pin to [`bacnet-interop` v0.2.1](https://github.com/otfabric/bacnet-interop/releases/tag/v0.2.1)
(28 fixtures including service-layer negatives). Requires **Go 1.23+**.

Still not **production-usable** until the
[field validation](docs/FIELD_VALIDATION.md) is complete.

### Added

- `WithRegistryOptions` / bounded observation registry (TTL, global cap,
  per-instance path cap) with eviction diagnostics
- Window-scoped `Discover` results (`Devices()` remains the full snapshot)
- Strict APDU/NPDU framing rejections (reserved bits, undefined MaxAPDU,
  MoreFollows without SEG, invalid windows, global-broadcast DADR, router
  network lists)
- `npdu.DecodeNetworkList`
- CI **library coverage gate** (`make coverage`, hermetic pinned fixtures)
- CI **PR fuzz** and scheduled **nightly fuzz** (`fuzz-nightly.yml`)
- APDU/NPDU fuzz targets
- [docs/COMPATIBILITY.md](docs/COMPATIBILITY.md) — positioning and evidence matrix

### Changed

- Horizon 1 `bip.Endpoint.IsValid` requires IPv4
- Inbound Distribute-Broadcast-To-Network ignored (client is not a BBMD)
- Diagnostic callbacks documented as synchronous
- Confirmed COV ACK-before-admission documented and tested
- Fixture expected-error helper supports multi-stage (APDU → service) failures
- Pin file → bacnet-interop `v0.2.1` digests
- PLAN / README: provisional PC until this tag; competitive positioning noted

### Evidence (Batch 4D)

| Gate | Result | Link |
|---|---|---|
| Shared CI (lint, Go 1.23–1.26, **race**) | green on `6256fd2` | [CI run](https://github.com/otfabric/go-bacnet/actions/runs/30705297706) |
| Library coverage gate (≥90%) | green | same run, job *Library coverage gate* |
| PR fuzz (15s/target) | green | same run, job *PR fuzz* |
| Pinned interop `v0.2.1` (run 1) | green | [30705297526](https://github.com/otfabric/go-bacnet/actions/runs/30705297526) |
| Pinned interop `v0.2.1` (run 2) | green | [30707779897](https://github.com/otfabric/go-bacnet/actions/runs/30707779897) |
| bacnet-interop main compat | green | both interop runs |
| Nightly fuzz (5m/target, manual) | green | [30707778922](https://github.com/otfabric/go-bacnet/actions/runs/30707778922) |
| Local `make test-race` + `make coverage` | 90.2% ≥ 90% | operator workstation, 2026-08-01 |

### Notes

- No public API break intended; additive options and stricter malformed
  rejection only.
- Segmented confirmed-request *send*, WPM, server/BBMD-server remain out of
  scope for this tag (added in later releases).

---

## v0.1.0

**Date:** 2026-08-01  
**Previous release:** none (first tagged release)

### Summary

First tagged release of a pure-Go BACnet/IP supervisory client and protocol
foundation. Provides BVLC/NPDU/APDU/service codecs, a UDP client runtime for
discovery and confirmed services, COV subscriptions, routed addressing, optional
foreign-device registration, and the `bacnetctl` CLI. Requires **Go 1.23+**.

Interoperability has been exercised against bacnet-stack, BACpypes3, and
BACnet4J peers (plus a bip-router topology aid) via digest-pinned images from
[`bacnet-interop`](https://github.com/otfabric/bacnet-interop) `v0.2.0`. This
is software-oracle evidence, not a claim of vendor or BTL certification.

### Added

#### Codecs and leaf types

- **BVLC** — Original-Unicast / Original-Broadcast / Forwarded-NPDU, BVLC-Result,
  Register-Foreign-Device encode/decode with length limits
- **NPDU** — local and routed (`DNET`/`DADR`, `SNET`/`SADR`) framing
- **APDU** — confirmed/unconfirmed request, SimpleACK, ComplexACK (including
  segmented receive), Error, Reject, Abort, SegmentACK
- **Service payloads** — Who-Is / I-Am, ReadProperty / ReadPropertyACK,
  ReadPropertyMultiple ACK (including per-property errors), WriteProperty
  (priority and NULL relinquish), SubscribeCOV / SubscribeCOVProperty,
  COV notification
- **Root types** — `Address` / `MAC`, object and property identifiers,
  application `Value` helpers, BACnet error class/code, decode limits

#### Client runtime

- **UDP BACnet/IP transport** on default port **47808** (`0xBAC0`), with
  injectable transport for tests
- **Who-Is / I-Am discovery** and a device observation registry (max APDU,
  segmentation, vendor)
- **ReadProperty**, **ReadPropertyMultiple**, **WriteProperty**
- **Confirmed-request transactions** — invoke IDs, timeouts, optional
  exact-APDU retransmission; abort / reject / error handling
- **Segmented ComplexACK reassembly** and SegmentACK exchange (segmented
  confirmed *request* send is not included)
- **Routed targets** — router cache, Who-Is-Router-To-Network, DNET/DADR path
  matching on responses
- **BBMD Forwarded-NPDU receive** and optional **foreign-device registration**
  (TTL renew / BVLC-Result correlation)
- **COV** — SubscribeCOV and SubscribeCOVProperty; confirmed and unconfirmed
  notifications; renew / cancel; subscription event channel with gap signalling
- **`bacnetctl`** — decode, discover, read, write, and version helpers

#### Documentation and evidence

- [PROTOCOL.md](PROTOCOL.md) — short BACnet primer mapped to this library
- [API.md](API.md), [ERRORS.md](ERRORS.md), [INTEROP.md](INTEROP.md),
  [SECURITY.md](SECURITY.md)
- Fixture corpus consumer for [`bacnet-interop`](https://github.com/otfabric/bacnet-interop)
  goldens (`BACNET_INTEROP_ROOT`)
- `-tags=interop` peer scenarios against pinned adapter digests
  (`interop/bacnet-interop-pin.json`)

### Not in this release

- Native MS/TP, BACnet/IPv6, BACnet/SC
- Full BBMD server / BDT management / multi-BBMD failover
- Full BACnet server or device object model
- Alarms, schedules, trends, WritePropertyMultiple
- Segmented confirmed-request *send*
- BTL certification or vendor hardware claims

### Notes

- Public APIs may still evolve in later v0.x tags; treat this as the first
  usable tagged baseline, not a stability freeze.
- Library unit coverage gate is **90%** (CLI and Docker interop packages
  excluded from the percentage).

---
