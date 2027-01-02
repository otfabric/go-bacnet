# Client support

Authoritative declaration of BACnet client capabilities in `go-bacnet` and how
well each is validated. Per-peer results live in [INTEROP.md](../INTEROP.md).
Behavioural contracts live in [API.md](../API.md) and [ERRORS.md](../ERRORS.md).
Server capabilities are in [SERVER_SUPPORT.md](SERVER_SUPPORT.md). The UDP
transport the client uses lives in package `bip` from v0.6.0
(`client.Transport` is an alias); the client's behaviour is unchanged.

**Library version:** v0.10.0 (previous release [v0.9.1](https://github.com/otfabric/go-bacnet/releases/tag/v0.9.1))  
**Interop pin:** bacnet-interop v0.18.0 (nine peer stacks; see [INTEROP.md](../INTEROP.md))  
**Last pinned run:** 2026-12-31, bacnet-interop v0.18.0: 279 tests pass, 0 fail, 14 skip (with subtests 828 / 0 / 128; [results](../interop/results/pinned-v0.18.0.json))

| Client support | Meaning |
|---|---|
| Implemented | Exported client and/or codec path exists |
| Partial | Implemented for common cases; gaps noted |
| Not implemented | Not provided by this library |

| Interop evidence | Meaning |
|---|---|
| Multi-peer | Live test against two or more independent stacks |
| Single-peer | Live test against one stack |
| Codec evidence | A peer stack's own decoder or encoder agrees with the client's bytes; no stack executes the service |
| Codec/unit | Unit, codec, or fixture evidence only |
| Dissector | No peer serves it; the request layout is checked against Wireshark (`make dissector`) |
| Not yet exercised | Implemented but no dedicated interop scenario yet |

---

## BACnet/IP and BVLC

| Capability | Client support | Interop evidence | Notes |
|---|---|---|---|
| Original-Unicast-NPDU | Implemented | Multi-peer | Default BACnet/IP path |
| Original-Broadcast-NPDU | Implemented | Multi-peer | Discovery and broadcasts; not by a foreign device, which neither sends nor processes one (J.2.12, IC 135-2024-8) |
| Forwarded-NPDU receive | Implemented | Multi-peer | BBMD forwarded frames |
| Register-Foreign-Device | Implemented | Multi-peer | FD against bacnet-stack, BACpypes3, BACnet4J, legacy BACpypes, the cB-Sigma simulator (and its Register-FD NAK) |
| Distribute-Broadcast-To-Network | Implemented | Multi-peer | Every broadcast of a foreign device; none before its registration is accepted (`ErrNotRegistered`). A foreign device neither sends nor processes a local Original-Broadcast-NPDU (J.2.12, IC 135-2024-8) |
| BVLC Result | Implemented | Multi-peer | FD registration + BDT/FDT management |
| Read-Broadcast-Distribution-Table | Implemented | Multi-peer | bacnet-stack / BACpypes3 / BACnet4J / legacy BACpypes |
| Write-Broadcast-Distribution-Table | Implemented | Single-peer | Legacy: 135-2024 has a BBMD refuse it (J.4.4.2) and configures the table through the Network Port object. Opt-in network management; BACnet4J write OK; the NAK of stack/BACpypes3/legacy BACpypes, which is no defect of theirs, asserted |
| BBMD_Broadcast_Distribution_Table of a Network Port object | Implemented | Multi-peer | `ReadNetworkPortBDT`, `WriteNetworkPortBDT` (opt-in network management): bacnet-stack and BACpypes3, table read, written and read back. bacnet-stack uses it before it is activated; BACpypes3 does not set Changes_Pending. The activation is tested against the go-bacnet server only |
| Read-Foreign-Device-Table | Implemented | Multi-peer | After FD registration |
| Delete-Foreign-Device-Table-Entry | Implemented | Multi-peer | Register → delete → absence; legacy BACpypes also NAKs an absent entry (0x0050) |
| BBMD server | Not implemented | — | Out of scope |
| BACnet/IPv6 | Not implemented | — | |
| BACnet/SC node (hub connector) | Partial | Single-peer | `sc.Node` as the client's transport (`client.WithTransport`), over the module `scws`: primary and failover hub, heartbeat, disconnect, VMAC collision. Against bacnet-stack 1.8.0's hub function: connect, Who-Is/I-Am and ReadProperty of its device, heartbeat, disconnect, failover, reconnection after a hub restart, certificate refusals ([INTEROP.md](../INTEROP.md#bacnetsc)); VMAC collision only against scripted hubs. No direct connections, no Network Port object ([LIMITATIONS.md](../LIMITATIONS.md#bacnetsc)) |

## NPDU and network-layer services

| Capability | Client support | Interop evidence | Notes |
|---|---|---|---|
| Local and remote station addressing | Implemented | Multi-peer | Routed addressing via DNET/DADR |
| Global broadcast | Implemented | Multi-peer | |
| Who-Is-Router-To-Network | Implemented | Multi-peer | Topology aid + peer endpoints |
| I-Am-Router-To-Network receive | Implemented | Multi-peer | |
| Reject / Router-Busy / Router-Available | Implemented | Codec/unit | Updates bounded route state; unit-tested selection |
| Other network-layer messages | Partial | Codec/unit | Typed codecs + raw preserve; client is not a router |

## APDU and transaction layer

| Capability | Client support | Interop evidence | Notes |
|---|---|---|---|
| Confirmed requests | Implemented | Multi-peer | |
| Unconfirmed requests | Implemented | Multi-peer | |
| SimpleACK / ComplexACK | Implemented | Multi-peer | |
| Error / Reject / Abort | Implemented | Multi-peer | |
| Segmented confirmed-request send | Implemented | Multi-peer | BACpypes3, legacy BACpypes (client windows 1, 2, 4, 16 against device windows 1, 2, 4; a 3000-octet AtomicWriteFile) cB-Sigma (both roles) and bacnet-js live; BACnet4J rejects. Segment 0 goes alone; the rest follow in the actual window of its SegmentACK (clause 5.4.4) |
| Segmented ComplexACK receive | Implemented | Multi-peer | Window 1 by default (`WithSegmentWindow`); segment 0 is acknowledged at once, asserted at windows 1, 2, 4 and 16 against cB-Sigma, BACpypes3 and legacy BACpypes (also against legacy BACpypes device windows 1, 2, 4 and 8); a segment lost inside a window is NAKed and recovered (cB-Sigma simulator); Worldiety continuation deviation. Legacy BACpypes sends segments 5 octets longer than the client's Max APDU (1481 for 1476): the default decode limits receive them (the client advertises at most 1476 and accepts APDUs up to the datagram bound); `DecodeLimits.MaxAPDUSize` 1476 drops them and the answer times out |
| Timeout and cancellation | Implemented | Multi-peer | An unused port, BACnet4J muted with DeviceCommunicationControl, and ulbios, which answers nothing it cannot decode (ulbios image from bacnet-interop 0.14.0); see API.md |
| Outcome-unknown after send | Implemented | Multi-peer | Unanswered write; policy registry covers all side-effecting services. ulbios leaves WriteProperty of NULL or CharacterString, WritePropertyMultiple, SubscribeCOV, DeviceCommunicationControl and ReinitializeDevice unanswered: each ends outcome-unknown |
| Rejecting unserved confirmed requests | Implemented | Codec/unit | Reject / Abort to requests a client does not serve |
| Event dispatcher (async) | Implemented | Codec/unit | Opt-in `WithEventDispatcher`; sync handler default |

## Object and property services

| Capability | Client support | Interop evidence | Notes |
|---|---|---|---|
| ReadProperty | Implemented | Multi-peer | |
| ReadPropertyMultiple | Implemented | Multi-peer | |
| WriteProperty | Implemented | Multi-peer | Priority + NULL relinquish |
| WritePropertyMultiple | Implemented | Multi-peer | First-failed Error model |
| ReadRange | Implemented | Multi-peer | By position, sequence number and time on bacnet-stack, BACnet4J, the cB-Sigma simulator and bacnet-js (adapter selection); typed LogRecord. Trend Log Multiple (LogMultipleRecords) and Event Log (EventLogRecords) answers: recorded traffic of a PolarSoft and an Automated Logic device only ([testdata/captures](../testdata/captures/README.md)) |
| ReadProperty of the Device wildcard | Implemented | Multi-peer | bacnet-stack, BACnet4J, bacnet-js (adapter); not implemented by BACpypes3 / Worldiety adapter |
| ReadRangeAll pager | Implemented | Multi-peer | By position and by sequence number to LAST_ITEM; MaxItems/MaxBytes/MaxPages |
| ReadPropertyMultipleBatched | Implemented | Multi-peer | Split by property and merge; shrink after Abort on bacnet-stack |
| ReadObjectList / ReadPropertyList | Implemented | Multi-peer | Element-by-element fallback on bacnet-stack (47 entries, 50-octet APDU). The fallback needs the device's Abort: ulbios sends none for a list too long, and the read times out |
| WritePriority / RelinquishPriority | Implemented | Multi-peer | BACpypes3, BACnet4J, System.IO.BACnet, cB-Sigma (device role), bacnet-js (adapter), legacy BACpypes; WritePriority also ulbios (its NULL decoder refuses every relinquish) |
| WritePropertyMultipleBatched | Implemented | Codec/unit | Batch Completed/Failed/Unknown |
| AddListElement / RemoveListElement | Implemented | Multi-peer | Notification Class list |
| CreateObject / DeleteObject | Implemented | Multi-peer | |

## Discovery

| Capability | Client support | Interop evidence | Notes |
|---|---|---|---|
| Who-Is / I-Am | Implemented | Multi-peer | |
| Who-Has / I-Have | Implemented | Multi-peer | |
| Who-Am-I / You-Are | Implemented | Codec evidence | bacnet-stack decodes both. A received Who-Am-I reaches `WithWhoAmIHandler` with its source address; `WhoAmIDelivery.Target()` answers through the router or, after a BBMD forwarded it, at the device (unit-tested: local, routed, BBMD-forwarded) |

## COV and event / alarm

| Capability | Client support | Interop evidence | Notes |
|---|---|---|---|
| SubscribeCOV | Implemented | Multi-peer | Subscribe / notify / cancel / renew |
| SubscribeCOVProperty | Implemented | Multi-peer | BACnet4J, System.IO.BACnet, bacnet-js (adapter; COV increment honoured), legacy BACpypes (which accepts a property the object does not have) |
| SubscribeCOVPropertyMultiple | Implemented | Codec evidence | `SubscribeCOVMultiple` is the managed subscription: subscribe, renewal and cancellation decoded by BACpypes3, the request and cancellation parsed by BACnet4J. No stack executes the subscription |
| COVNotification / ConfirmedCOVNotification | Implemented | Multi-peer | |
| Unsubscribed COV notification, device restart notification (Clauses 13.1.1, 19.3) | Implemented | Codec/unit | An UnconfirmedCOVNotification with process identifier 0 reaches `WithUnsubscribedCOVHandler`; `Restart()` marks a device's restart notification. No independent stack's restart notification recorded |
| COVNotificationMultiple | Implemented | Codec evidence | BACnet4J's encoder, confirmed and unconfirmed. Delivered whole (`SubscriptionEvent.Multiple`) with timestamp and time-of-change |
| EventNotification receive | Implemented | Multi-peer | Practical NotificationParameters typed (incl. life-safety/extended) |
| AcknowledgeAlarm | Implemented | Multi-peer | |
| GetAlarmSummary | Implemented | Multi-peer | bacnet-js's ACK with an alarm is refused: its encoder uses context tags where clause 13.10.2 has application tags (docs/COMPATIBILITY.md) |
| GetEnrollmentSummary | Implemented | Multi-peer | BACnet4J executes it; BACpypes3 decodes every filter (adapter handler). The enrollment filter (`EnrollmentFilter`, BACnetRecipientProcess) is encoded since the server gained its decoder; it is covered by unit round trips, the go-bacnet server and the Wireshark dissector, not by the peer scenarios |
| GetEventInformation | Implemented | Multi-peer | |

## Files

| Capability | Client support | Interop evidence | Notes |
|---|---|---|---|
| AtomicReadFile stream / record | Implemented | Multi-peer | |
| AtomicWriteFile stream / record | Implemented | Multi-peer | |
| ReadFileStream | Implemented | Multi-peer | Chunked read to end of file |
| ReadFileRecords | Implemented | Multi-peer | System.IO.BACnet and bacnet-js record files |
| WriteFileStream | Implemented | Multi-peer | Chunked write + readback; per-chunk outcome-unknown unit-tested |

## Device management and advanced services

| Capability | Client support | Interop evidence | Notes |
|---|---|---|---|
| DeviceCommunicationControl | Implemented | Multi-peer | Explicit opt-in. BACnet4J and legacy BACpypes go silent on disable; bacnet-stack refuses it; BACpypes3 acknowledges without enforcing it |
| ReinitializeDevice | Implemented | Multi-peer | Explicit opt-in |
| PrivateTransfer | Implemented | Multi-peer | Confirmed path peer-dependent |
| TextMessage | Implemented | Multi-peer | |
| TimeSynchronization / UTCTimeSynchronization | Implemented | Multi-peer | To a device behind a router: `InvokeUnconfirmed` with the encoded request (unit-tested DNET/DADR; Wireshark decodes the DNET; internal e2e to the go-bacnet server) |
| WriteGroup | Implemented | Multi-peer | bacnet-stack and legacy BACpypes at the pin; not BACnet4J, nor BACpypes3 0.2.2 (upstream defect; 0.0.110 received it) |
| AuditLogQuery | Implemented | Codec evidence | BACpypes3 decodes the query; records from bacnet-stack and BACpypes3 encoders decoded |
| Audit notifications (receive) | Implemented | Codec evidence | bacnet-stack and BACpypes3 encoders |
| AuthRequest | Partial | Codec/unit | Opaque parameters inside context tag [0]; no stable stack implements the service: all five peers refuse it (three Reject unrecognized-service, Worldiety Reject other, BACpypes3 does not answer) |
| LifeSafetyOperation | Implemented | Multi-peer | |
| VT-Open / VT-Close / VT-Data | Partial | Codec evidence | BACpypes3 decodes the requests and encodes the VT-Open and VT-Data ACKs, which the client decodes; no session anywhere; inbound VT-Data is not handled |
| device.ReadSnapshot | Implemented | Multi-peer | All five peers, and bacnet-js |
| Per-service allow-lists of what the client sends | Implemented | Unit and internal e2e | `WithAllowedConfirmedServices`, `WithAllowedUnconfirmedServices`: refused locally, nothing on the wire, so no peer evidence applies |

## Explicitly out of scope

| Capability | Client support | Notes |
|---|---|---|
| Native MS/TP | Not implemented | |
| Full BACnet server / device model | Not implemented | |
| Full schedule object database | Not implemented | Weekly/Exception/Calendar/HostNPort codecs + property decode helpers exist (`EncodeExceptionSchedule` / `DecodeExceptionSchedule` exported) |
| BTL certification | Not implemented | Descriptive profile only |

See also [CLIENT_PROFILE.md](CLIENT_PROFILE.md) and [STANDARD_BASELINE.md](STANDARD_BASELINE.md).
