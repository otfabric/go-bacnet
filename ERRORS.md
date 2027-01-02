# Error reference

`go-bacnet` uses normal Go errors: sentinels for stable local categories, typed
values for remote PDUs and structured detail. Prefer `errors.Is` / `errors.As`.
Do not parse error strings.

## Local / runtime sentinels

Defined in package `bacnet`:

| Sentinel | Meaning |
|----------|---------|
| `ErrClosed` | Client closed; pending work aborted. Also what `server.Server.IAm` returns after `Close` (that error matches `context.Canceled` too, which it was before v0.9.1) |
| `ErrTimeout` | Confirmed-request APDU timeout (no definitive remote PDU) |
| `ErrMalformed` | Encoding structurally invalid |
| `ErrUnsupported` | Valid but not supported by this implementation |
| `ErrProtocolViolation` | Unexpected PDU type or illegal peer behaviour |
| `ErrAPDUTooLarge` | Request exceeds remote max APDU without permitted segmentation |
| `ErrTrailingData` | Decode left unexpected trailing octets |
| `ErrLimitExceeded` | Decode / reassembly hit configured `DecodeLimits` |
| `ErrInvalidConfig` | `client.New`, `server.New` or `bbmd.New` was given an option value it cannot run with |
| `ErrBusy` | A BVLC management exchange is already in flight on this client |
| `ErrNotRegistered` | A broadcast by a foreign device whose registration with its BBMD has not been accepted (yet, or any more); nothing is sent. `WaitForeignDeviceRegistered` waits for it |
| `ErrDeviceManagementDisabled` | DeviceCommunicationControl / ReinitializeDevice without `WithDeviceManagementEnabled` |

Package `client` adds `ErrNoRoute` (no known router to a remote network),
`ErrNetworkManagementDisabled` (Write-BDT, Delete-FDT or `WriteNetworkPortBDT` without
`WithNetworkManagementEnabled`; nothing was sent), `ErrMissingServicePolicy` and
`ErrServiceNotAllowed` (a service `WithAllowedConfirmedServices` or
`WithAllowedUnconfirmedServices` does not list; nothing was sent); all four
wrap `bacnet.ErrUnsupported`.

`ErrTransactionCapacity`, `ErrResponseSourceMismatch` and `ErrDeliveryDropped`
are still exported but deprecated: no code path returns them. A request that
finds every invoke ID in use waits for one until its context ends; a response
from an unexpected source is dropped and reported as a diagnostic, and the
request runs into its timeout; dropped notifications are signalled by the
`Gap` field of the next event.

`ErrMalformed` also marks invalid *arguments* to a call (an empty RPM
specification list, a priority outside 1..16, a `Target` without an endpoint):
nothing is sent in that case.

## Configuration errors

`client.New` validates its options and fails with an error wrapping
`ErrInvalidConfig` that names the option, instead of running with a silently
changed setup:

```go
c, err := client.New(client.WithSegmentWindow(0))
// err: bacnet: invalid configuration: segment window 0 outside 1..127
errors.Is(err, bacnet.ErrInvalidConfig) // true
```

Several rejected options are reported together (`errors.Join`). An address
that cannot be bound (port 47808 already in use, unknown interface) is
returned as the operating-system error, not as `ErrInvalidConfig`.

## Typed local errors

### `*APDUTooLargeError`

Wraps `ErrAPDUTooLarge`. Fields: `EncodedSize`, `RemoteMax`,
`SegmentationSupported`.

```go
var tooLarge *bacnet.APDUTooLargeError
if errors.As(err, &tooLarge) {
    // inspect sizes / segmentation
}
if errors.Is(err, bacnet.ErrAPDUTooLarge) {
    // category check
}
```

### `*OutcomeUnknownError`

Returned when a request **may have executed** remotely but no definitive
response was observed. After transmission has been attempted, timeout, context
cancellation, `Close`, an ambiguous transport failure, a SegmentACK for a
segment that was not sent, a segmented answer that could not be
reassembled, or an acknowledgement before the last segment was sent wraps as
`*OutcomeUnknownError` (`InvokeConfirmed` with `SideEffecting` wraps in the
same cases for any service choice). So does, in the typed helpers, a positive
answer that cannot be used: the wrong kind of acknowledgement, or a payload
that does not decode (`ErrProtocolViolation` or `ErrMalformed` as the cause).
This holds for:

every service that changes the device, i.e. every entry of the
confirmed-service policy registry with `OutcomeUnknownAfterSend`
(`client.ConfirmedServicePolicyFor`): WriteProperty, WritePropertyMultiple,
SubscribeCOV / SubscribeCOVProperty / SubscribeCOVPropertyMultiple (including
cancellation and renewal), AcknowledgeAlarm, AtomicWriteFile, CreateObject,
DeleteObject, Add/RemoveListElement, ConfirmedPrivateTransfer,
ConfirmedTextMessage, LifeSafetyOperation, VT services, AuthRequest,
DeviceCommunicationControl and ReinitializeDevice; and for the writes to a
BBMD's tables, `WriteBroadcastDistributionTable` (`Operation` `Write-BDT`) and
`DeleteForeignDeviceTableEntry` (`Delete-FDT`). Reads return the plain
cause (`ErrTimeout`, `ctx.Err()`, `ErrClosed`). So does a state-changing
request of which nothing was sent, for instance because the context had ended
before the call.

```go
var unknown *bacnet.OutcomeUnknownError
if errors.As(err, &unknown) {
    // Operation name in unknown.Operation; Cause is the underlying wait error
}
```

`Unwrap` returns `Cause`. Application retries after this error are at-least-once
and may double-apply a write or leave an orphaned remote subscription.

### `*client.BVLCOperationError`

Returned by the BVLC management calls (`ReadBroadcastDistributionTable`,
`WriteBroadcastDistributionTable`, `ReadForeignDeviceTable`,
`DeleteForeignDeviceTableEntry`) when the BBMD answers with a non-zero
BVLC-Result. Fields: `Operation` (`Read-BDT`, `Write-BDT`, `Read-FDT`,
`Delete-FDT`) and `Code` (the BVLC-Result code). Unwraps to
`ErrProtocolViolation`.

```go
var bvlcErr *client.BVLCOperationError
if errors.As(err, &bvlcErr) {
    // bvlcErr.Operation, bvlcErr.Code
}
```

### `*client.BVLCResultError`

A non-zero BVLC-Result to a Register-Foreign-Device request (`Code` holds the
result code; unwraps to `ErrProtocolViolation`). Registration runs in the
background (`client.WithForeignDevice`), so this error is not returned from a
call: it is reported as a diagnostic (`client.WithLogger`, `client.WithDiagnosticFunc`) and
`ForeignDeviceRegistered` reports false until a later attempt succeeds.

## Remote typed errors

These represent peer PDUs, not local validation failures:

| Type | PDU |
|------|-----|
| `*ErrorResponse` | Error (invoke ID, service, class, code) |
| `*service.WritePropertyMultipleError` | WritePropertyMultiple-Error (class/code + first-failed object/property) |
| `*RejectError` | Reject (invoke ID, reason) |
| `*AbortError` | Abort (invoke ID, server flag, reason) |

An Error or a Reject is a **definite** answer: the device received the request
and did not carry it out. (A WritePropertyMultiple-Error names the first
element that failed; the ones before it were written.) It is never wrapped in
`OutcomeUnknownError`.

An Abort is an answer, but no proof that nothing was done. A device also sends
one when it carried out the request and then cannot return the answer, and
BACpypes3 0.2.2 sends one after it applied the first writes of a
WritePropertyMultiple ([INTEROP.md](INTEROP.md)). No abort reason says that
nothing was done. So the Abort of a state-changing request is an
`OutcomeUnknownError` whose cause is the `*AbortError`, which `errors.As`
finds: read the value back before you repeat the request. Only an Abort that
arrives before the last segment of the request was sent is returned as it is:
the device had nothing to carry out yet. The Abort of a read is a plain
`*AbortError`.

An `*AbortError` with `Server` false usually comes from the client itself,
which ended the transaction; some devices send their Aborts without the server
flag too, and the two look the same. While it receives a segmented response the
reason is tsm-timeout (a segment is overdue), or a limit on the reply. The
device had then begun its ComplexACK, so it had carried out the request, and
only its answer is incomplete: do not read this error as a refusal.

```go
var remote *bacnet.ErrorResponse
if errors.As(err, &remote) {
    switch {
    case remote.Class == bacnet.ErrorClassObject && remote.Code == bacnet.ErrorCodeUnknownObject:
        // no such object on the device
    case remote.Code == bacnet.ErrorCodeWriteAccessDenied:
        // read-only property
    }
}
```

Classes, codes and reasons are the standard enumerations. `bacnet` exports
constants for the common ones (`ErrorClass…`, `ErrorCode…`, `RejectReason…`,
`AbortReason…`) and `ErrorClassName`, `ErrorCodeName`, `RejectReasonName`,
`AbortReasonName` for all of them; the `Error()` texts use the names, e.g.
`bacnet: error invoke=7 service=12 class=object(1) code=unknown-object(31)`.

The services with a structured Error (CreateObject, AddListElement,
RemoveListElement, ConfirmedPrivateTransfer, VT-Close,
SubscribeCOVPropertyMultiple) are reported as `*ErrorResponse` with the class
and code of the embedded error.

A WritePropertyMultiple failure is a `*service.WritePropertyMultipleError`
naming the first write that failed; the writes encoded before it may already
have been applied. It unwraps to an `*ErrorResponse` with the same class and
code (invoke ID zero), so code that handles remote errors generically with
`errors.As(err, &remote)` sees it too.

An Abort with reason `segmentation-not-supported`, `buffer-overflow` or
`apdu-too-long` means the *answer* did not fit: ask for less. `ReadObjectList`
and `ReadPropertyMultipleBatched` do that automatically.

Wire status must stay distinct from `ErrMalformed`, `ErrTimeout`, and
`ErrClosed`.

## Context error preservation

Cancellation and deadlines are preserved for `errors.Is`:

- Queue wait / invoke-ID allocation returns `ctx.Err()` directly when cancelled.
- Confirmed-request wait returns `ctx.Err()` on cancel; for side-effecting
  services after send it is wrapped as `*OutcomeUnknownError{Cause: ctx.Err()}`.
- `Discover` with `DiscoveryOptions.Window` returns `nil` when the window has
  elapsed. Without a window it collects until the context ends and returns
  `ctx.Err()`; the observations gathered are returned in both cases.

```go
if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
    // still works when wrapped by OutcomeUnknownError
}
```

### `ErrTimeout` and `context.DeadlineExceeded`

The APDU timeout and the context deadline are two outcomes with two errors.
When the library's own timer ends the wait (APDU timeout × attempts, or a
BVLC management exchange without an answer),
`errors.Is(err, bacnet.ErrTimeout)` is true and
`errors.Is(err, context.DeadlineExceeded)` is false. When the deadline of
the caller's context ends it first, it is the other way round. Both hold
inside an `*OutcomeUnknownError` too. A caller for whom both mean "no answer
in time" tests both:

```go
if errors.Is(err, bacnet.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
    // no answer in time
}
```

This differs from the organisation's lifecycle convention, in which a
library's timeout error also matches `context.DeadlineExceeded`
(otfabric/engineering `standards/lifecycle.md`, "Timeouts and
cancellation"). What `ErrTimeout` matches is part of the behaviour callers
rely on, so it does not change in a patch release.

## RPM partial results

`ReadPropertyMultiple` top-level `error` is whole-transaction failure only.
Property-level BACnet errors appear in `service.PropertyResult.Err` on an
otherwise successful ACK. See [API.md](API.md#rpm-result-model).

## Decode limits

Peer-advertised sizes never override application `DecodeLimits`. Exceeding
limits yields `ErrLimitExceeded` (or a wrap thereof), not unbounded allocation.

## Out-of-range values

A field whose Go type is narrower than its wire encoding is range-checked
when it is decoded; a value that does not fit yields `ErrMalformed`, never its
low bits. This covers 8-bit fields (VT session identifiers, VT data flag,
message and write priorities, acknowledgment filter), 16-bit fields (vendor
identifiers, network numbers, object types, audit counts) and 32-bit fields
(file start positions and counts, ReadRange indexes and counts).
An enumerated request parameter outside the values the standard defines
(DeviceCommunicationControl enable-disable, ReinitializeDevice
reinitialized-state) yields `service.ErrUndefinedEnumeration`, which wraps
`ErrMalformed`; the server answers it with Reject undefined-enumeration.
`device.ReadSnapshot` records an out-of-range Vendor_Identifier (above
Unsigned16), Protocol_Revision or Max_APDU_Length_Accepted (above 32 bits) in
`PartialErrors` and leaves the field zero.

The file helpers (`ReadFileStream`, `ReadFileRecords`, `WriteFileStream`)
return `ErrProtocolViolation` when the device reports a position or count
whose next position would leave the signed 32-bit range, and
`WriteFileStream` returns `ErrLimitExceeded` before sending anything when the
data would end past octet 2^31-1. The two reading helpers return
`ErrLimitExceeded`, with the first `MaxTotal` octets or records, for a file
longer than `MaxTotal`.

`ReadPropertyMultipleBatched` (and so `ReadObjectList`'s element-by-element
fallback) returns `ErrProtocolViolation` when a result's properties are not
the requested references, in order: extra, missing, reordered or other
properties. A reference to ALL, REQUIRED or OPTIONAL may expand to several
results.

## Server errors

The server never returns Go errors to the network. Each request is answered
with a BACnet Error, Reject or Abort PDU (clause 18), or not at all.

### Configuration

`server.New` and `bbmd.New` validate their options like `client.New`: an
error wrapping `bacnet.ErrInvalidConfig` (`server.ErrInvalidConfig` and
`bbmd.ErrInvalidConfig` are the same value) names every rejected option. A
nil Device is a configuration error. A UDP socket that cannot be opened is
returned as the operating-system error.

### Errors from objects and hooks

Objects, `Hooks` and `object.Factory` functions return BACnet errors made
with `object.Err(class, code)`; the server sends them as the Error PDU of the
request. `object.AsError` maps anything else to device/operational-problem,
so an application failure reaches the network only as a well-formed Error.

An object's method, or a `Property`'s `Get` or `Set`, that has not returned
100 ms after the request's deadline is answered with
device/operational-problem as well (clause 18). For a write that answer
leaves the outcome open: the application's code may still carry it out.

`Server.Close`, `Client.Close` and `sc.Hub.Close` return an error that
matches `context.DeadlineExceeded` when the transport's (the acceptor's)
`Close` did not return within the close timeout, and one that says how it
ended when it panicked.

Package `server/object` exports the errors its objects return:

| Variable | Class / code |
|---|---|
| `ErrUnknownProperty` | property / unknown-property |
| `ErrWriteAccessDenied` | property / write-access-denied |
| `ErrReadAccessDenied` | property / read-access-denied |
| `ErrInvalidDataType` | property / invalid-data-type |
| `ErrValueOutOfRange` | property / value-out-of-range |
| `ErrNotAnArray` | property / property-is-not-an-array |
| `ErrInvalidArrayIndex` | property / invalid-array-index |
| `ErrDuplicateName` | property / duplicate-name |
| `ErrUnknownObject` | object / unknown-object |
| `ErrObjectExists` | object / object-identifier-already-exists |
| `ErrNotDeletable` | object / object-deletion-not-permitted |
| `ErrNotCreatable` | object / dynamic-creation-not-supported |
| `ErrUnsupportedType` | object / unsupported-object-type |
| `ErrNoSpaceForObject` | resources / no-space-for-object |
| `ErrBusy` | device / busy: a write to a property with the application's `Set` while another `Set` of the same object runs; the server also answers it for an object whose earlier call for the same source has not returned past its deadline |
| `ErrPropertyIsNotAList` | services / property-is-not-a-list |
| `ErrListElementNotFound` | services / list-element-not-found |
| `ErrNoSpaceForListElement` | resources / no-space-to-add-list-element |
| `ErrNoSpaceToWriteProperty` | resources / no-space-to-write-property |
| `ErrInconsistentObjectType` | services / inconsistent-object-type |
| `ErrInvalidFileAccessMethod` | services / invalid-file-access-method |
| `ErrInvalidFileStartPosition` | services / invalid-file-start-position |
| `ErrFileAccessDenied` | object / file-access-denied |
| `ErrFileFull` | object / file-full |
| `ErrInvalidTimeStamp` | services / invalid-time-stamp |
| `ErrInvalidEventState` | services / invalid-event-state |
| `ErrNoAlarmConfigured` | object / no-alarm-configured |

`*object.ListError` carries the 1-based element at which an
AddListElement or RemoveListElement failed; the server sends it as a
ChangeList-Error. A failed CreateObject initial value is sent as a
CreateObject-Error naming the element, and a failed
SubscribeCOVPropertyMultiple as an error naming the first failed
subscription. A subscription beyond `WithCOVLimits` or
`WithCOVReferenceLimit` gets resources / no-space-to-add-list-element; one
SubscribeCOVPropertyMultiple with more references than fit one notification
gets the error naming the first reference over that cap. An error of the
`PrivateTransfer` hook is sent as a ConfirmedPrivateTransfer-Error with the
request's vendor and service number (clause 21); before v0.13.0 it was a
bare Error.

### Server refusals

A confirmed request the `Authorizer` (`server.WithAuthorizer`) refuses is
answered as the returned error selects, found with `errors.As`:

| Returned error | Answer |
|---|---|
| `*bacnet.RejectError` | Reject with its `Reason` |
| `*bacnet.AbortError` | Abort (server) with its `Reason`, for example abort-reason security-error |
| `*bacnet.ErrorResponse`, as `object.Err(class, code)` makes it | Error with its class and code |
| any other error, `server.ErrDecisionFailed` and `server.ErrLateDecision` included | Error services / service-request-denied |

The Error takes the form of the service (clause 21): a
WritePropertyMultiple-Error naming the request's first write, a
CreateObject-Error or ChangeList-Error with first-failed-element-number 0,
a SubscribeCOVPropertyMultiple-Error naming the first subscription and a
ConfirmedPrivateTransfer-Error with the request's vendor and service
number. A request of those four services that does not decode is answered
with the Reject it would have had without a decision. The error's text is
never sent. An unconfirmed request, a network layer message and a
broadcast BVLC function that is refused is dropped; a refused BVLC
function with a result code gets its NAK.

`server.ErrDecisionFailed` (the decision panicked or called
`runtime.Goexit`), `server.ErrLateDecision` (it allowed after its context
ended or after `Close`), and the `Fact.Err` values `server.ErrWorkersBusy`,
`server.ErrLinkBusy` (the link goroutine and its queue full), `ErrSegmentLimit`, `ErrCOVLimit` and `ErrPasswordFailure` are sentinels
for `errors.Is`; they reach the application in a `server.Fact`, never the
network as text. `bbmd.ErrRegistrationsRejected`, `ErrPeerRegistration`,
`ErrTableFull`, `ErrTooManyPerAddress`, `ErrNotRegistered` and `ErrConfirmedBroadcast` are the
reasons of a `bbmd.Fact`. `ErrPeerRegistration` covers a BDT peer, the BBMD
itself, and a broadcast address that reaches one of them. A registration
refused because its address is multicast or unspecified, or its port 0, has
an error that matches none of them.

The client's `Authorizer` (`client.WithAuthorizer`) selects the answer to a
refused confirmed notification the same way, as a bare Error by default;
`client.ErrDecisionFailed` and `client.ErrLateDecision` (it allowed after
its context ended or after `Close`, or the indication's time ran out while
it waited for a decision) are its sentinels. `client.ErrDecisionQueueFull`
is the refusal of an indication that arrived while 64 were waiting for a
decision, without asking the `Authorizer`: a confirmed notification is
answered with Abort out-of-resources, any other indication dropped.
`client.ErrDecisionTimeout` (it wraps `client.ErrLateDecision`) is the
refusal of an indication whose decision had not returned 100 ms after its
deadline, and `client.ErrDecisionBusy` that of an indication refused without
asking while such a decision still runs; both are answered as for a full
queue.

### Rejects and Aborts

| Condition | Answer |
|---|---|
| Malformed request | Reject invalid-tag (too-many-arguments for trailing data, buffer-overflow for a decode limit) |
| Enumeration outside the defined values | Reject undefined-enumeration |
| Service not served (or hook not installed) | Reject unrecognized-service |
| Worker queue full | Abort out-of-resources |
| First segment of a request beyond `WithSegmentLimits` (reassemblies in total or per origin, buffered octets), or a segmented reply beyond its reply limits | Abort out-of-resources |
| Reply needs segmentation the requester does not accept, or segmentation disabled | Abort segmentation-not-supported |
| Reply or segmented request beyond the segment limits | Abort buffer-overflow |
| Segment of an unknown transaction | Abort invalid-apdu-in-this-state |
| No SegmentACK after the retries, or a segmented reply past its overall deadline | Abort tsm-timeout |

Remaining failures that are not answers (a malformed frame, a dropped
request, a failed send or notification) are diagnostics; see
[OBSERVABILITY.md](OBSERVABILITY.md#server).

## BACnet/SC errors

Package `sc` returns these from `NewNode`, `NewHub`, `Send`, `Recv` and
`WaitConnected`, and reports them in `sc.Fact.Err`. All are sentinels for
`errors.Is`, except `*sc.NAKError`, for `errors.As`.

| Error | Meaning |
|---|---|
| `sc.ErrClosed` | the node is closed; wraps `bacnet.ErrClosed` |
| `sc.ErrNotConnected` | `Send` while the node has no hub connection |
| `sc.ErrQueueFull` | the node's send queue was full (`Send`), or its receive queue (`FactLimit`); a connection's send queue of a hub was full, in messages or octets (`FactLimit`) |
| `sc.ErrTooLong` | an NPDU over `MaxNPDULength`, or whose message is longer than the Max-BVLC-Length the hub declared (`Send`); an NPDU no Annex J frame carries, or a message a hub did not forward to one or more nodes because it is longer than the Max-BVLC-Length they declared (`FactLimit`: `Conn` is the connection the message came from and no evidence of misbehaviour, and the text names one of the nodes that did not get it) |
| `sc.ErrUnsupportedFunction` | `Send` of an Annex J frame other than Original-Unicast-NPDU or Original-Broadcast-NPDU |
| `sc.ErrSubprotocol` | a connection whose WebSocket subprotocol is not the hub one (`FactRefused`) |
| `sc.ErrConnectWait` | no Connect-Accept within the connect wait timeout (`FactRefused`) |
| `sc.ErrConnectorBusy` | a connection the node did not open: the application's code of an earlier one (the Dialer, a Conn method, `VerifyOptions.Revoked`) had not returned within the connect wait timeout and still runs (`FactRefused`) |
| `sc.ErrHeartbeat` | nothing received for two heartbeat timeouts, or by a hub for `HubConfig.IdleTimeout` (`FactClosed`) |
| `sc.ErrDisconnected` | the peer ended the connection with a Disconnect-Request (`FactClosed`) |
| `sc.ErrRefused` | the hub's admission decision refused the connection: its error is wrapped, or it panicked or answered late (`FactDecided`, `FactRefused`) |
| `sc.ErrTooManyConnections` | a connection over `HubConfig.MaxConnections`, closed at once (`FactLimit`) |
| `sc.ErrTooManyPerCertificate` | a connection over `HubConfig.MaxConnectionsPerCertificate`, closed without a Connect-Accept (`FactLimit`) |
| `sc.ErrReplaced` | a hub connection ended because the same Device UUID connected again (`FactClosed`) |
| `sc.ErrTLSConfig` | `sc.TLSConfigWith` (and so `NewNode`, `NewHub`) cannot build a BACnet/SC configuration from the one given: among others, no issuer certificates (`RootCAs` alone needs `sc.StrictX509Validation`); `sc.TLSConfig` always |
| `sc.ErrPeerCertificate` | the peer's certificate is refused (`sc.VerifyOptions`): absent, outside its validity, an MD5 or SHA-1 signature, not signed directly by a configured issuer certificate, reported revoked by `Revoked`; or, with `sc.StrictX509Validation`, refused by Go's chain validation (`FactRefused`) |
| `sc.ErrTLSVersion` | a connection that is not TLS 1.3 (`FactRefused`) |
| `*sc.NAKError` | a BVLC-Result NAK, received (`FactRefused` for a refused Connect-Request, `FactNAKReceived`) or sent (`FactNAKSent`), with the BVLC function it answers, the error class and code (`sc.ErrorClassCommunication`, `sc.ErrorCodeNodeDuplicateVMAC`, …), the header marker and the details |

`NewNode` and `NewHub` return a plain error naming the field for any other
invalid configuration; `NewHub` also returns the listener's error. The
module `scws` adds `scws.ErrTextMessage` (a text message received; the
connection is closed with status 1003) and `scws.ErrListenerClosed`
(`Accept` after `Close`); its other errors wrap those of
`github.com/coder/websocket`, `crypto/tls` and `net`.
