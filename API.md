# API reference

Behavioural contract for the BACnet/IP client and server. Prefer this document over guessing from
sibling OT Fabric libraries. Generated GoDoc remains the source for signatures.

## Package dependency direction

```text
bacnet (root leaf types)
  ↑
  ├── bip          BACnet/IP endpoints, Transport, UDP transport (not root)
  ├── bvlc         BVLC framing
  ├── npdu         network PDU
  ├── apdu         application PDU
  ├── service      service payloads (Who-Is, RP, RPM, WP, COV, …)
  ├── client       supervisory runtime (composes layers + bip)
  ├── server       BACnet/IP server runtime (composes layers + bip)
  │   └── object   Device and standard objects
  ├── bbmd         optional BBMD for a server
  └── sc           BACnet/SC node: a bip.Transport (bip, bvlc; no layer above)
scws               nested module: sc's WebSocket transport (coder/websocket)
```

Rules (enforced by `internal/imports`):

- Root `bacnet` must not import `bip`, `bvlc`, `npdu`, `apdu`, `service`, or `client`.
- Sibling codecs (`bvlc`, `npdu`, `apdu`) may import root only; they must not import each other or `client`.
- `service` may import root and `apdu` helpers as needed; it must not import `bvlc`, `npdu`, `bip`, or `client`.
- `client` is the composition root for BACnet/IP client networking, `server`
  for serving a device; neither imports the other, and `server/object` imports
  only root and `service`.
- `sc` imports root, `bip` and `bvlc` only; it imports no WebSocket library
  (the module `scws` does).

See [ARCHITECTURE.md](ARCHITECTURE.md).

## Framing policy

`apdu.Parse` and `npdu.Parse` are strict: reserved bits, undefined MaxAPDU
codes, MoreFollows without SegmentedMessage, invalid segment windows, global
broadcast with non-zero DADR, and malformed router network lists return
`ErrMalformed` and are not normalized away. There is no separate compatibility
profile.

## Address and MAC

`bacnet.Address` is data-link independent:

| Constructor | Meaning |
|-------------|---------|
| `LocalStation(mac)` | Local unicast |
| `LocalBroadcast()` | Local broadcast |
| `RemoteStation(net, mac)` | Remote unicast |
| `RemoteBroadcast(net)` | Remote broadcast |
| `GlobalBroadcast()` | Global broadcast |

`bacnet.MAC` is immutable and comparable (max 7 octets retained for BACnet/IP).
Use `NewMAC` / `MustMAC`. `Bytes()` returns a copy.

BACnet/IP UDP peers are **`bip.Endpoint`** (`netip.AddrPort`). They are intentionally
**not** in the root package so MS/TP, IPv6, and SC can attach later without
polluting leaf types.

## Application values

`bacnet.ApplicationValue` is the generic decoded value model (Null, Boolean,
Unsigned, Signed, Real, Double, OctetString, CharacterString, BitString,
Enumerated, Date, Time, ObjectIdentifier, constructed/context nesting).

Helpers: `NullValue`, `BoolValue`, `UnsignedValue`, `SignedValue`, `RealValue`,
`DoubleValue`, `EnumValue`, `ObjectIDValue`, plus `AsReal` / `AsUnsigned` /
`AsBool` / `AsObjectID`.

Constructed types have codecs: `EncodeDateRange` / `DecodeDateRange`,
`EncodeDateTime` / `DecodeDateTime`, `EncodeCalendarEntry` /
`DecodeCalendarEntry`, `EncodeDailySchedule` / `DecodeDailySchedule`,
`EncodeWeeklySchedule` / `DecodeWeeklySchedule`, `EncodeExceptionSchedule` /
`DecodeExceptionSchedule` (a Schedule's Exception_Schedule, as ReadProperty
returns it and WriteProperty takes it; the encoder refuses an eventPriority
outside 1..16, the decoder returns the priority a peer sent) and `EncodeHostNPort` / `DecodeHostNPort`.

Unknown enumerations, object types and property identifiers decode without
hard failure when the wire encoding is valid.

## Object types and property identifiers

- `ObjectType.String()` and `PropertyIdentifier.String()` return the clause 21
  name of every value assigned through ANSI/ASHRAE 135-2024 ("analog-input",
  "date-pattern-value", "present-value", "sc-hub-function-binding"), and
  "ObjectType(n)" / "PropertyIdentifier(n)" for a value without one
  (proprietary, or assigned after 135-2024, such as 135-2024cu's 4194350).
  Values from addenda (135-2016bd to 135-2020cp) are spelled as the addendum's
  ASN.1 writes them; `ids_sources_test.go` records the addendum of each.
- `ParseObjectType(name)` and `ParsePropertyIdentifier(name)` are their
  inverse: the value a standard name names, and false for any other text.
  `ParseObjectType` also takes the joined spellings "datepattern-value",
  "datetimepattern-value" and "timepattern-value" (41, 43, 49); `String`
  never returns them.
- The exported constants cover the values this module uses; the other
  standard values have names but no constants (`ids_standard_names.go`).

## Client lifecycle

```go
c, err := client.New(opts...)
if err != nil {
    return err
}
defer c.Close()
```

- One `Client` is one local BACnet/IP data-link endpoint: one UDP socket,
  bound to port 47808 on all interfaces unless `WithPort` / `WithLocalAddr`
  say otherwise. `WithReuseAddr` binds it with SO_REUSEADDR (Unix), so that
  it shares the port with other sockets that set it on other addresses of the
  host, such as a socket on a broadcast address; two that set it on the same
  address and port share the unicasts as the system chooses
  ([SECURITY.md](SECURITY.md#sharing-the-port)).
- `New` performs I/O: it validates the options (`ErrInvalidConfig`), opens
  the socket and starts the receive loop and, with `WithForeignDevice`, the
  registration loop. It does not wait for the registration; see
  `ForeignDeviceRegistered`.
- A `Client` is safe for concurrent use. Requests are multiplexed on the one
  socket by invoke ID (up to 255 in flight); a request that finds none free
  waits until its context ends.
- `Close` is idempotent and safe to call concurrently with requests. Pending
  requests return `ErrClosed` (wrapped in `OutcomeUnknownError` for a write
  that was sent or is being sent), COV subscriptions end with a `Closed` event, the
  `Events` channels of an `EventStream` and an `AuditStream` are closed, the
  socket is closed and all client goroutines have exited when it returns. The
  first call returns the error, if any; every other call waits until the first
  has returned, and returns nil. Only one from a callback, or from the
  transport's `Close`, does not wait for it.
  It does not cancel COV subscriptions on the devices and does not unregister
  the foreign device; both lapse with their lifetime.
- `Close` waits for the application's callbacks that are running up to
  `WithCloseTimeout` (default `DefaultCloseTimeout`, 5 s); the event
  dispatcher delivers what it has queued within that bound. A callback that
  has not returned by then is abandoned and what the dispatcher still has
  queued is discarded; `Abandoned()` counts both, and no callback is started
  afterwards. `Close` may be called from any callback (an event or Who-Am-I
  handler, the dispatcher's handler, the `Authorizer`, the observer, the
  diagnostic function): it then waits for every goroutine of the client but
  the callback's own, which ends once the callback returns.
- `WithTransport` replaces the UDP socket (tests, custom data links). The
  client owns the transport from then on: `Close` closes it, and so does a
  failing `New`. The `Transport` contract is in its GoDoc. `client.Transport`,
  `InboundPacket` and `OutboundPacket` are aliases of the `bip` types since
  v0.6.0, where the UDP transport (`bip.ListenUDP`) now lives.

### Addressing a device

Confirmed calls take a `client.Target`:

| Device | `Address` | `Endpoint` |
|---|---|---|
| Directly reachable over BACnet/IP | leave zero (filled in from the endpoint) or `LocalStation(mac)` | the device's IP and port |
| Behind a BACnet router | `RemoteStation(network, mac)` | the router's IP and port |

`DeviceObservation.Target()` builds the right form from a discovery result
(for one that a BBMD forwarded, with the device or router that the message
names as its original source, which nothing authenticates:
[SECURITY.md](SECURITY.md)),
`ResolveTarget` fills in the router for a remote address from the route cache.
`Target.MaxAPDU` overrides the size limit used for requests; zero uses what
the device announced in its I-Am, or 480 octets if it was never seen.
Responses are accepted only from the path the target describes; anything else
is dropped and the request times out. A `Target` without a valid endpoint
fails with `ErrMalformed` before anything is sent.

The typed unconfirmed helpers (`TimeSynchronization`, `WriteGroup`,
`UnconfirmedTextMessage` …) take a B/IP endpoint and a broadcast flag: they
reach a device on the local network, or every device. `InvokeUnconfirmed`
sends one unconfirmed request to a `Target`, so a device behind a router gets
it with its network and station address in the NPDU (DNET/DADR); the payload
comes from the service's encoder (`service.EncodeTimeSynchronization` …).

### Timeouts and cancellation

| Phase | Ends with |
|---|---|
| Before the call, or waiting for a free invoke ID | `ctx.Err()`; nothing was sent |
| Sending | the transport error; for a confirmed write, wrapped in `OutcomeUnknownError` (an unconfirmed service such as WriteGroup returns it as it is) |
| Waiting for the response | `ErrTimeout` after APDU timeout × attempts, or `ctx.Err()` |
| Receiving a segmented response | `*AbortError` (tsm-timeout) when a segment is overdue; for a write, wrapped in `OutcomeUnknownError` |
| `Close` during any phase | `ErrClosed`; for a write that was sent, wrapped in `OutcomeUnknownError` |

Defaults: APDU timeout 3 s, 3 retransmissions, segment timeout 2 s
(`WithTransactionOptions`). Only services that are safe to repeat are
retransmitted (reads); a write is sent once. The timeouts are per client and
per request: a deadline on one call never affects another. Cancelling a
request releases its invoke ID after a quarantine of one APDU timeout, as a
timeout and a failed send do, so an answer up to one APDU timeout late is not
taken for the answer to a later request (a later one can be, when the ID is
in use again: a SimpleACK names only the service); the socket and other
requests are unaffected. For a write, cancellation or timeout after the
send is reported as `OutcomeUnknownError`, and `errors.Is` still finds
`context.Canceled`, `context.DeadlineExceeded` or `ErrTimeout` inside it.

BVLC management calls (`ReadBroadcastDistributionTable` and the like) use the
APDU timeout once, without retries. A write to a BBMD's tables
(`WriteBroadcastDistributionTable`, `DeleteForeignDeviceTableEntry`) that
fails after it was sent returns `OutcomeUnknownError`. It can also wait before
it is sent, bounded by its context
([BVLC BDT/FDT](#bvlc-bdtfdt-and-routing)). Each foreign-device registration attempt
also waits one APDU timeout; a failed one is retried on its own schedule
([Foreign device](#foreign-device--forwarded-npdu)).

## Discovery

- `SendWhoIs(ctx, dest, broadcast, opts)` — directed or broadcast Who-Is.
- `Discover(ctx, opts)` — broadcast Who-Is, then collect I-Am. With
  `opts.Window` it returns after that time with a nil error; without it, it
  collects until `ctx` ends and returns `ctx.Err()`. Either way it returns the
  devices seen since the call started; `Devices()` returns the full retained
  registry snapshot. Results are in no particular order.
- Devices answer by broadcast to port 47808: a client bound to another port
  only sees answers to a unicast `SendWhoIs`.
- A broadcast is one datagram to the directed broadcast address of each
  local IPv4 subnet (all interfaces that are up, or the one named with
  `WithInterface`) plus one to 255.255.255.255 on each of those interfaces
  (on Linux and macOS; elsewhere once, on the interface of the default
  route). Devices differ in which of
  the two their socket receives; one that receives both answers twice, which
  the registry absorbs.
- A device whose own broadcast address is misconfigured, or that sits behind
  an IP router without a BBMD, is not reached by any broadcast: use
  `SendWhoIs` with its address, or `WithForeignDevice`.
- `WithRegistryOptions(opts RegistryOptions) Option` bounds observation
  retention (`RegistryOptions{MaxObservations, MaxPathsPerInstance,
  ObservationTTL}`: global cap, per-instance path cap, TTL; zero fields take
  the defaults 4096 / 8 / 30m).
- `DiscoveryOptions.Address` may override the NPDU destination:
  - unset → GlobalBroadcast when `broadcast` is true; no DNET when false
  - `RemoteBroadcast(dnet)` with `broadcast=false` and `dest=router` probes a
    remote BACnet network via a known next hop

When foreign-device registration is active, broadcast Who-Is uses
Distribute-Broadcast-To-Network to the configured BBMD.

## Routing

- `WhoIsRouterToNetwork(ctx, network)` — local-broadcast Who-Is-Router-To-Network
  (`network` nil = query all).
- `WhoIsRouterToNetworkAt(ctx, dest, broadcast, network)` — same message to a
  specific hop (use unicast when the router IP is known, e.g. docker topology).
- I-Am-Router-To-Network updates an internal next-hop cache. For one that a
  BBMD forwarded, the next hop is the router that the message names as its
  original source, not the BBMD.
- `ResolveTarget(addr, direct)` — for remote addresses, fills `Target.Endpoint`
  from the cache; if unknown and `direct` is invalid, returns `ErrNoRoute`
  (which wraps `ErrUnsupported`).

Confirmed requests to `RemoteStation` / `RemoteBroadcast` encode DNET/DADR and
send the BVLC frame to `Target.Endpoint` (the next hop).

## Foreign device / Forwarded-NPDU

- `WithForeignDevice(fd ForeignDeviceConfig) Option`, with
  `ForeignDeviceConfig{BBMD bip.Endpoint; TTL time.Duration}`, enables
  registration with one BBMD and starts a renewer loop.
- TTL must be a whole number of seconds and at least 2s (0 → default 60s). Wire
  TTL and renew scheduling use the same normalized duration.
- BVLC-Result correlation is by pending attempt + BBMD peer only: the wire has
  no generation field, so a delayed Result for an earlier attempt to the same
  BBMD is indistinguishable from a Result for the current attempt.
- A BVLC management call to the same BBMD can be in flight with a pending
  registration. A Result the call cannot own goes to the registration
  (Annex J.2.1.1): successful completion while a Read-BDT or Read-FDT waits
  for its ACK, and Register-Foreign-Device-NAK or
  Distribute-Broadcast-To-Network-NAK at any time. A success Result does not
  say whether it answers a registration, a Write-BDT or a Delete-FDT, so the
  client has only one of these three under way with a BBMD, in the order in
  which they came: a renewal waits for the write under way and, when the BBMD
  did not answer that, one APDU timeout longer. The registration still ends at
  its TTL if that comes first.
- The first registration is sent at once and an accepted one is renewed every
  TTL/2. A failed one is retried for as long as the client runs, one attempt
  at a time (Annex J sets no retry policy; this is the library's):
  - after a timeout or a send error, in 2, 4, 8, 16, then every 30 s;
  - after a NAK (BVLC-Result with a non-zero code), every 60 s, as the BBMD
    may accept registrations later;
  - each delay is drawn from [delay/2, delay] (equal jitter), and an accepted
    registration starts the sequence again. `Close` ends the wait at once.
  Each failure is a `foreign_device` diagnostic with the fields `error`,
  `failure` (`timeout`, `nak` or `send`), `attempts` and `retry_in`, and
  `valid_for` when the registration is still valid.
- `ForeignDeviceRegistered()` reports whether the registration is valid. It
  starts with an accepted registration and lasts until TTL after that
  Register-Foreign-Device was sent, which the BBMD's FDT entry outlives (TTL
  plus 30 s from receipt, J.5.2.3); each accepted renewal extends it. A
  renewal whose Result is lost does not end it (the BBMD may have the
  renewal); a NAK ends it at once. Broadcasts are sent while it is valid.
- A Distribute-Broadcast-To-Network-NAK from the BBMD (it could not forward
  a broadcast, J.4.5) makes the client register again at once, no sooner
  than 2 s after the last attempt; the registration holds until that
  attempt decides.
- `WaitForeignDeviceRegistered(ctx)` returns once the BBMD has accepted the
  registration: `ctx.Err()` when ctx ends first, `ErrClosed` after `Close`,
  `ErrInvalidConfig` when the client is not a foreign device.
- A foreign device neither initiates nor executes an Original-Broadcast-NPDU
  on its local subnet (J.2.12; interpretation IC 135-2024-8):
  - when registered, broadcasts (Who-Is, Who-Has, Who-Is-Router-To-Network …)
    are sent as Distribute-Broadcast-To-Network to the BBMD (J.2.10); before
    the registration is accepted, or after it lapsed, a broadcast fails with
    `ErrNotRegistered` and nothing is sent;
  - an Original-Broadcast-NPDU received from the local subnet is dropped
    (diag event `foreign_device`), so `Discover` and `Devices` hold no device
    heard only there. Original-Unicast-NPDU is processed as before.
- Forwarded-NPDU is accepted; when FD mode is active, only the configured BBMD
  may be the immediate peer for Forwarded-NPDU. The broadcasts of the
  foreign device's network reach it this way.

The client is not a BBMD and does not fail over between BBMDs. A server can be a BBMD with package `bbmd` ([BBMD](#bbmd)).

## Confirmed-service policy registry

Every typed confirmed helper looks up `ConfirmedServicePolicy` (safety) and
`ConfirmedServiceCapabilities` (legal segmentation). Policy drives retransmission
defaults, outcome-unknown wrapping, and `OperationClass` opt-in
(`WithDeviceManagementEnabled`, `WithNetworkManagementEnabled`).
`SuccessResponse` is SimpleACK or ComplexACK on success only; Error / Reject /
Abort remain valid terminals, and an Abort of a state-changing request is an
unknown outcome ([ERRORS.md](ERRORS.md)). Raw `InvokeConfirmed` repeats a
request only when its policy says `RetransmitSafe`; the operation class
applies to it as to the typed helpers.

`WithAllowedConfirmedServices(choices ...uint8)` and
`WithAllowedUnconfirmedServices(choices ...uint8)` are the application's
allow-lists of what the client sends (SEC-R02). A request for a service the
list of its kind does not name fails with `ErrServiceNotAllowed` (it wraps
`bacnet.ErrUnsupported`) before an invoke ID is taken or anything is sent,
on every path: the typed helpers, `InvokeConfirmed`, `InvokeUnconfirmed`,
Who-Is, Who-Has and the renewals and cancellations of COV subscriptions.
The refusal is reported to `WithObserver` as a `FactSendRefused` whose
`Outbound` names the service and the destination, on a goroutine of its
own, before the call returns; not once `Close` has begun. Without an option there is no table of that kind; with an empty list
nothing of that kind is sent. A listed service still needs its operation
class. A later call replaces the list. BVLC management requests and network
layer messages are not in the tables.

## Transaction retransmission vs application retry

Exact-APDU **retransmission** is owned by the client transaction manager and is
distinct from any application-level **retry**. Defaults come from the policy
registry (reads typically enabled; writes / COV / device management disabled).

```go
func WithTransactionOptions(apduTimeout time.Duration, retryCount int, segmentTimeout time.Duration) Option
```

`WithTransactionOptions` sets APDU timeout, retransmit count and segment timeout.
A zero timeout keeps its default; `retryCount` 0 disables retransmission; a
negative value makes `New` fail with `ErrInvalidConfig`.
Retries after `OutcomeUnknownError` must treat execution as possibly applied.

## BVLC BDT/FDT and routing

Typed `ReadBroadcastDistributionTable`, `WriteBroadcastDistributionTable`,
`ReadForeignDeviceTable`, and
`DeleteForeignDeviceTableEntry` target a BBMD. The two that change a table
need `WithNetworkManagementEnabled`. Non-zero BVLC-Result →
`*BVLCOperationError`.

`WriteBroadcastDistributionTable` is a legacy operation. 135-2024 configures the
table through the `BBMD_Broadcast_Distribution_Table` property of the BBMD's
Network Port object and has the BBMD refuse the BVLL write (J.4.4, J.4.4.2).
So a `*BVLCOperationError` with `bvlc.ResultWriteBroadcastDistributionTableNAK`
is what a BBMD of the current standard answers, and no fault of it. Use the
call for devices of earlier revisions. Reading the table with
`ReadBroadcastDistributionTable` is not affected.

For the property there are `ReadNetworkPortBDT` and `WriteNetworkPortBDT`, with
`bacnet.BDTEntry`, whose BBMD can be a host name. The write needs
`WithNetworkManagementEnabled` and replaces the whole table. It is then pending:
send ReinitializeDevice with `service.ReinitializedActivateChanges` to have the
device use it (12.56.15, 12.56.38), which applies every pending change of its
ports. Until then `ReadNetworkPortBDT` gives the table written and
`ReadBroadcastDistributionTable` the one in use. bacnet-stack uses a table as
soon as it is written. `WriteNetworkPortBDT` is a WriteProperty: outcome, retries
and timeouts are those of one.

The two that change a table are sent once and one at a time for each BBMD,
because a BVLC-Result does not name the one it accepts (Annex J.2.1.1). Such a
call waits, until its context ends, for a registration of the client with the
same BBMD that is under way, and up to one APDU timeout after a write, delete
or registration that the BBMD did not answer. With the call's own timeout that
is up to three APDU timeouts, and up to four when a registration waited
first. With a registration that is renewed more often than every two APDU
timeouts (a TTL below 12 s with the defaults), one lost Result makes each later
write wait: give it a context longer than four APDU timeouts. Reads do not wait, but every table call fails
with `ErrBusy` while another one is in progress, a waiting one included.

`ResolveTarget` selects a next hop once; Busy / Available / Reject update route
**state** for later transactions only. Side-effecting requests are never
transparently retried on another route.

## Adaptive helpers

- `ReadPropertyMultipleBatched` splits a read into as many transactions as
  the device's Max APDU requires (by property, also inside one object) and
  returns one result per input specification, in input order. When the device
  aborts because the *reply* did not fit, the batch is halved and retried.
  On error the results gathered so far are returned with it. Each result
  must carry the requested references, in order (a reference to ALL,
  REQUIRED or OPTIONAL may expand to several); extra, missing or other
  properties are an `ErrProtocolViolation`.
- `ReadObjectList` reads the whole Object_List and, when the device cannot
  return it in one reply, falls back to reading it element by element
  (ReadPropertyMultiple, or ReadProperty where that is unsupported). It never
  returns more than `maxItems` entries.
- `WritePropertyMultipleBatched` sends explicit batches and reports each as
  Completed, Failed or Unknown; it stops at the first batch that did not
  complete and never repeats one.
- `WritePriority` / `RelinquishPriority` command and release one slot of the
  priority array of Present_Value.
- `ReadFileStream` / `ReadFileRecords` / `WriteFileStream` move a file in
  chunks (`WriteFileStream` reports the outcome per chunk). With a negative
  start position (end of file) each `WriteFileStream` chunk after the first
  goes to the position the device's ACK reported plus the chunk length. A
  file longer than `MaxTotal` ends in `ErrLimitExceeded`, returned with the
  first `MaxTotal` octets or records, also when the device answers with more
  than it was asked for.
- `ReadRangeAll` pages byPosition or bySequenceNumber until the device
  reports LAST_ITEM or a limit (`MaxItems` in items kept, `MaxBytes`,
  `MaxPages`) is reached; `Partial` and `StoppedReason` say which. A page
  without items that says more follow ends it as `Partial` too. A page
  counts as the larger of the device's ItemCount and the items decoded, and
  a page beyond `MaxItems` is cut to it. An item is one record or one
  top-level element, however many values it holds, so set `MaxBytes` (off by
  default) as well when the device is not trusted with the client's memory.
- `device.ReadSnapshot` reads a device's identity and objects through a
  `PropertyReader` (the client does not import `device`). It keeps only the
  requested properties of the requested objects, at most `MaxProperties`
  per object.

`ReadProperty` accepts the Device wildcard `bacnet.AnyDevice()` (instance
4194303): a device answers it with its own identifier, which is how to
identify a device known only by address. Not every stack implements it.

## Event delivery

No application code runs on the client's receive loop: it queues each
callback without waiting and reads on. Without a dispatcher the
`WithEventNotificationHandler`, `WithWhoAmIHandler` and
`WithUnsubscribedCOVHandler` calls share one queue of 256, delivered one at
a time in arrival order; a call that does not fit, or that arrives once the
client is closed, is dropped, counted (`Client.ObservationsDropped`) and
reported (`queue_drop`), and the next delivery's `LostBefore` says how many were dropped just before it.
`WithEventDispatcher` adds a bounded worker queue (`Workers`, `BufferSize`,
`Overflow` DropNewest/DropOldest) with panic recovery; Confirmed notifications
are still SimpleACK'd before enqueue. `OpenEventStream` remains an independent
bounded consumer, and ends with the client. At `Close` the handler queue and the dispatcher's workers
deliver what is queued until the close timeout, and the rest is discarded and
counted (`Client.Abandoned`).

The contract of the client's callbacks:

| Callback | Goroutine | Calls it may make | `Close` |
|---|---|---|---|
| `EventNotificationHandler`, `WhoAmIHandler`, `UnsubscribedCOVHandler` (no dispatcher) | a goroutine of their own, from a queue of 256 they share; one at a time, in arrival order; what does not fit is dropped and counted (`ObservationsDropped`, `LostBefore`) | any method, `Close` included | queued calls are delivered within the close timeout, the rest discarded and counted; a running one is abandoned past the bound |
| `EventDispatcherConfig.Handler` | one of `Workers` goroutines; up to `Workers` at once | any method, `Close` included | queued deliveries are delivered within the close timeout, the rest discarded and counted; a running one is abandoned past the bound |
| `Authorizer` | a goroutine of its own, from a queue of 64 indications; one at a time, in arrival order; its context ends at the APDU timeout counted from the indication's arrival, and at `Close`; a late allow is refused, an indication whose time ran out in the queue is refused without asking, one that does not fit is refused (`ErrDecisionQueueFull`) | any method, `Close` included | the waiting indications are discarded and counted; a running decision is abandoned past the bound |
| observer (`FactDecided`) | a goroutine of its own, from a queue of 256 that holds facts only; one at a time, in order; what does not fit is dropped and counted (`FactsDropped`, `Fact.LostBefore`) | any method, `Close` included | as the diagnostic function |
| diagnostic function, logger handler | a goroutine of their own, from a queue of 256 they share; one at a time, in order; what does not fit is dropped and counted (`ObservationsDropped`, `LostBefore`) | any method, `Close` included | queued calls are delivered within the close timeout, the rest discarded and counted; a running one is abandoned past the bound; what is reported after `Close` is dropped and counted |
| observer (`FactSendRefused`) | a goroutine of its own while the refused call waits | any method, `Close` included | abandoned past the bound |

## RPM result model

```go
func (c *Client) ReadPropertyMultiple(ctx context.Context, target Target, specs []service.ReadAccessSpecification) ([]service.ReadAccessResult, error)
```

`ReadPropertyMultiple` returns `[]service.ReadAccessResult`.

- Top-level `error` means the whole transaction failed (transport, Abort,
  Reject, malformed ACK, timeout).
- Per-property BACnet errors live in `PropertyResult.Err`; other properties in
  the same ACK may still succeed.
- Always inspect property results even when `err == nil`.

## ReadRange

`ReadRange` returns `service.ReadRangeACK` with `ResultFlags`, `ItemCount`,
`ItemData`, optional `FirstSequence`, and, when the property is
`Log_Buffer`, the typed records of the object's record type:
`LogRecords` (BACnetLogRecord) for a Trend Log or another object,
`LogMultipleRecords` (`service.LogMultipleRecord`, BACnetLogMultipleRecord:
log status, the list of logged values or a time change) for a Trend Log
Multiple, and `EventLogRecords` (`service.EventLogRecord`,
BACnetEventLogRecord: log status, the event notification or a time change)
for an Event Log. `ItemData` holds one value per item of itemData, for
every property: an application-tagged item as that value, a context-tagged
item as a `bacnet.ValueConstructed` value whose one element is the item
with its tag, so the ACK re-encodes to the octets it came from. Inspect `FirstItem` / `LastItem` /
`MoreItems` for paging. Item values are cloned on decode (caller-owned).

## Who-Has / I-Have

`SendWhoHas` / `DiscoverObjects` mirror Who-Is / Discover. I-Have updates a
separate bounded **object** observation registry (`Objects()`), using the same
`WithRegistryOptions` retention policy as device observations. Device and
object registries do not share entries.

## EventNotification / alarms

Inbound Confirmed/Unconfirmed EventNotification is distinct from COV.
`WithEventNotificationHandler` / `SetEventNotificationHandler` delivers decoded
notifications; confirmed indications are SimpleACK'd before the handler runs.
The handler runs on a goroutine of its own, off the receive loop (see Event
delivery): it may call Client methods that wait for responses, and one that
blocks delays only the deliveries queued behind it. Handler panics are
recovered.
`AcknowledgeAlarm` and `GetEventInformation` are typed initiate helpers.
`EventNotification.Parameters` types common NotificationParameters CHOICEs
(change-of-state, change-of-bitstring, change-of-value, out-of-range);
`NotificationParams` retains the opaque constructed CHOICE body for all cases.

## Device management (opt-in)

`DeviceCommunicationControl` and `ReinitializeDevice` require
`WithDeviceManagementEnabled(DeviceManagementConfirm)`. Without the opt-in,
calls return `bacnet.ErrDeviceManagementDisabled`, through `InvokeConfirmed`
too. These services can mute or
reboot a peer; treat post-send failures as outcome-unknown.

## Experimental: `InvokeConfirmed`

Raw confirmed-request escape hatch for arbitrary service choice + payload
(repeated only when the service's policy says `RetransmitSafe`, `SideEffecting` is
not set and `Retransmit` is not `RetransmitDisabled`). Used by interop probes for Reject/Abort. Prefer typed
helpers for production traffic; this surface may change in v0.x. Callers own the
payload through send. See `client.InvokeConfirmed` GoDoc.

## Diagnostics

The client is silent by default. `WithLogger(*slog.Logger)` logs, and
`WithDiagnosticFunc(func(Diagnostic))` reports, what the client notices that
no caller is waiting for: dropped frames, route changes, failed registration,
dropped notifications. Both run on a goroutine of their own, from a
bounded queue they share, apart from the observer's facts: what does not
fit is dropped and counted (`Client.ObservationsDropped`, `Diagnostic.LostBefore`, the log
entry's `lost_before`). Kinds, levels and callback rules are in
[OBSERVABILITY.md](OBSERVABILITY.md).

## Requests from devices

The client answers confirmed requests only for the notifications it consumes
(COV, COV-multiple, event, audit): they are acknowledged with a SimpleACK when
they decode and rejected when they do not. Every other confirmed request is
answered with Reject `unrecognized-service`, a segmented one with Abort
`segmentation-not-supported`, so the sender's transaction ends instead of
retrying. Requests in transit to another BACnet network are ignored.

`WithAuthorizer(client.Authorizer)` decides what the client acts on
unasked (SEC-R02), off the receive loop and before any effect: the confirmed
notifications above (`IndicationConfirmed`; a refusal is answered with the
Reject, Abort or Error the error selects, by default Error
services/service-request-denied), the I-Am, I-Have, unconfirmed COV, event
and audit notifications and Who-Am-I it acts on (`IndicationUnconfirmed`;
a refusal drops it, so an I-Am is not recorded), and the network layer
messages that change its router table (`IndicationNetwork`). Answers to the
client's own requests are matched to them and not asked. The indications
wait for a decision in a queue of 64 and are decided one at a time in arrival
order, while the receive loop reads on; one that does not fit is refused
without asking (`ErrDecisionQueueFull`: a confirmed request is answered with
Abort out-of-resources, any other indication is dropped). A decision that
panics, calls `runtime.Goexit` or allows after its deadline or `Close`
refuses; the deadline is the APDU timeout from the indication's arrival, and
an indication whose time ran out in the queue is refused without asking
(`ErrLateDecision`). `Close` discards the indications still waiting
(`Abandonment.Discarded`). `Indication.Payload` is the Authorizer's own copy.
`Indication.Address` and `Origin` are claimed by the sender or a
BBMD, `Immediate` is the datagram's source; `WithObserver` receives each
decision as a `client.Fact`, queued with the diagnostics.

An unsubscribed COV notification (an UnconfirmedCOVNotification with
'Subscriber Process Identifier' 0, Clause 13.1.1) reaches the handler of
`WithUnsubscribedCOVHandler` / `SetUnsubscribedCOVHandler` with the path it
came on; without a handler it is ignored, as no subscription has process
identifier 0. A device's restart notification is one (Clause 19.3: the Device
object monitored, Time Remaining 0, and System_Status, Time_Of_Device_Restart
and Last_Restart_Reason): `UnsubscribedCOVDelivery.Restart()` reports it, and
is false for any other set of a Device's properties, which Clause 13.1.1
allows too. It is sent to the recipients of the device's
Restart_Notification_Recipients, by default a broadcast on the local
network (Clause 12.11.42), which reaches a client bound to the network's BACnet port. The handler runs as the
Who-Am-I handler does, below.

A Who-Am-I (an unconfirmed request from a device that has no identity yet)
reaches the handler of `WithWhoAmIHandler` / `SetWhoAmIHandler` with the
device's vendor, model name and serial number and the path it came on;
without a handler it is ignored. The handler runs off the receive loop, from
the queue it shares with the event notification handler (see Event
delivery): a panic or `runtime.Goexit` in it is reported as an
`unexpected_apdu` diagnostic and the deliveries go on. `WhoAmIDelivery.Target()` addresses the
device over that path as `DeviceObservation.Target()` does: through the router
for a device on another network, and at the device's own B/IP address for one
whose Who-Am-I a BBMD forwarded. A You-Are for it goes to that Target with
`InvokeUnconfirmed` (`service.EncodeYouAre`), or as a broadcast with `YouAre`.

## COV subscription

`SubscribeCOV` / `SubscribeCOVProperty` / `SubscribeCOVMultiple` return a
`Subscription`:

- `Events() <-chan SubscriptionEvent` — notifications, state changes, errors
- `Close()` — best-effort unsubscribe; stops renewals

`SubscriptionEvent` fields:

| Field | Meaning |
|-------|---------|
| `Sequence` | Monotonic per subscription for successfully queued events |
| `Gap` | Sticky loss indicator: true on the next delivered event after one or more drops |
| `Notification` | Parsed COV notification when present |
| `Multiple` | The whole COVNotificationMultiple when the device sent one: its timestamp, every object and value, each value's time of change |
| `State` | Lifecycle state carried with the event |
| `Err` | Optional error (drops, renew failure, close cause) |

`SubscribeCOVMultiple` subscribes to several properties of several objects
with one SubscribeCOVPropertyMultiple request
(`[]service.COVMultipleSubscription`, per property an optional COV increment
and `Timestamped`); `COVMultipleOptions` adds `MaxNotificationDelay`. Its
notification events carry `Multiple` only. It is renewed and cancelled like
the others; the cancellation is the request without
issue-confirmed-notifications and lifetime. A device without the service
answers Reject `unrecognized-service` and no subscription is returned.
`SubscribeCOVPropertyMultiple` remains as the raw, unmanaged request.

States: Pending → Active → Renewing / Degraded → Expired / Closed.
Lifetime defaults to 60s; renewals run at half lifetime. The event channel soft
capacity is `BufferSize` (default 16) with one reserved slot so `Closed` can
still be admitted when the queue is full. Overflow sets sticky `gapPending`,
marks Degraded **without** overwriting Closed, and surfaces `Gap=true` on the
next successful delivery. Routed COV delivery uses the same path matcher as
confirmed responses (remote address + expected next hop). Confirmed-notification
SimpleACKs use a bounded APDU-timeout context; send failures are reported via
diagnostics. Confirmed COV indications are **acknowledged before local
admission**: a syntactically valid notification with an unknown process ID,
wrong object, or wrong route still receives SimpleACK and is then discarded
locally (limits peer retries; not a trust signal).

Client `Close` closes all subscriptions.

## Byte ownership

| Surface | Ownership |
|---------|-----------|
| Codec `Parse` payloads (`bvlc.Message.Payload`, `npdu.NPDU.APDU`, tag octet/bit strings) | May **alias** input buffers |
| Values retained beyond the packet | Call `ApplicationValue.Clone()` |
| `MAC.Bytes()` | Returns a **copy** |
| Outbound encode `Append*` | Appends owned bytes to caller `dst` |
| Transaction encoded APDU | Client copies before store |
| Results of the `service.Decode…` functions that take a payload | **Owned**: nothing in the result shares memory with the payload, which may be reused at once (`FuzzDecodeAcknowledgements`, `FuzzDecodeRequests`) |
| `service.EncodeNotificationParameters`, `EncodeLogRecord`, `EncodeLogMultipleRecord`, `EncodeEventLogRecord` | The returned elements may **share** slices of the value passed in: encode them (`bacnet.AppendTag`) before changing that value |
| What a server object is configured with (`NotificationClassConfig.Recipients`, `ScheduleConfig.References`, `FileConfig.Data` and `Records`) and what `TrendLog.Log` is given | **Copied**: the caller keeps what it passed and may change it afterwards |
| What a server object returns (`NotificationClass.Routing`, `Schedule.References`, `File.Data` and `Records`, `ReadProperty`) | **Copies**: the caller owns them |
| The `object.Write` a hook or an object receives | Owned by the receiver for the duration of the call; a Schedule passes an array index of its own |
| `object.RangeResult` of a `TrendLog` | The records **share** the log's stored values until they are encoded: do not change them |

Do not retain aliased slices after the datagram buffer is reused.

## Segmentation

- Receiving segmented ComplexACK: transaction-owned reassembly with timeouts,
  MaxSegments, path match before state creation, routed SegmentACK
- Sending segmented confirmed requests: proposed window defaults to 16; actual
  window follows SegmentACK. Receiving segmented ComplexACK defaults to actual
  window 1 (ACK every segment) for peer compatibility. `WithSegmentWindow` sets
  both directions (1..127). Used when the unsegmented APDU exceeds the remote
  max **and** registry evidence shows peer Segmentation is `segmented-both` (0)
  or `segmented-receive` (2). Without that evidence, preflight returns
  `*APDUTooLargeError` with `SegmentationSupported=false`
- Segmented Confirmed-Request and ComplexACK PDUs carry service choice on every
  segment; reassembly validates that the choice stays constant
- Segment timeout / cancel / Close / transport failure / an invalid SegmentACK
  during send, or a segmented answer that cannot be reassembled, may emit a
  client Abort; after any transmission attempt, side-effecting services wrap as
  outcome-unknown
- EventNotification handlers run off the receive loop, from a bounded queue
  (see Event delivery); panics are recovered
- ReadRangeACK with property `Log_Buffer` requires a successful typed split
  into the record type of the object (`LogRecords`, `LogMultipleRecords` or
  `EventLogRecords`); known NotificationParameters CHOICEs reject malformed
  contents (unknown/unimplemented CHOICEs remain opaque)

## Server

Package `server` serves one `object.Device` on one BACnet/IP endpoint.
What it implements and how well that is verified is in
[docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md); its errors are in
[ERRORS.md](ERRORS.md#server-errors). A complete, tested version of the
snippet below is [server/example_test.go](server/example_test.go).

```go
dev, err := object.NewDevice(object.DeviceConfig{Instance: 1234, Name: "dev-1234", VendorID: 999})
av, err := object.NewAnalogValue(object.PointConfig{Instance: 1, Name: "setpoint", Value: 21, Commandable: true})
err = dev.Add(av)
s, err := server.New(dev, server.WithLocalAddr("0.0.0.0:47808"))
defer s.Close()
_ = s.IAm()
_ = av.SetPresentValue(bacnet.RealValue(22)) // COV subscribers are notified
```

### Lifecycle

- `New` validates the options (`ErrInvalidConfig`), opens a UDP socket unless
  `WithTransport` is given, binds the Device to the server and starts the
  receive loop, the workers, housekeeping, the expiry goroutine, the event
  engine and, with an observer or a BBMD, the delivery goroutine of the
  facts, with a diagnostic function or a logger, that of the diagnostics.
  A Device is served by one server at a time.
- `Close` stops receiving, cancels the context of running handlers and
  hooks, ends in-flight transactions, COV subscriptions and pending
  notifications, closes the transport and returns when every server
  goroutine has exited. It is idempotent and may be called from several
  goroutines; each call returns once the server is closed. It sends
  nothing: subscribers see their subscriptions lapse.
- `Close` waits for the application's code that the server runs up to
  `WithCloseTimeout` (default `DefaultCloseTimeout`, 5 s). Code that has not
  returned by then is abandoned: `Close` returns, and `Abandoned()` counts
  it until it returns. No more of the application's code is started after
  that (`Abandoned().Discarded` counts what is not), and what the abandoned
  code allows once it returns is not applied.
- The transport's `Close` is waited for within the same bound. One that has
  not returned by then is abandoned like the application's code, and the
  server's `Close` returns an error that matches
  `context.DeadlineExceeded`. A transport whose `Close` returned a timeout
  of its own matches it too; `Abandoned()` tells whether it still runs.
- `Close` delivers the facts and diagnostics still queued for the delivery
  goroutines within the same bound. What is left then, and what is reported
  after `Close`, is dropped and counted in `ObservationsDropped()`; the
  observer, diagnostic function or handler running then is abandoned and
  counted in `Abandoned()`.
- `Close` may be called from the application's code that the server runs
  (a hook, an object, the diagnostic function): see
  [Hooks](#hooks) for what it then waits for.
- Time is kept on a goroutine that runs none of the application's code:
  every second it ends expired COV subscriptions, DeviceCommunicationControl
  durations and stale reassemblies, marks the event objects for their time
  delays, and hands the tick to housekeeping, which gives each object its
  `Poll` on a goroutine of its own and waits for it up to `PollBound`
  (1 s). A `Poll` that has not returned by then goes on by itself:
  housekeeping goes on with the next object, counts it (`PollsOverrun()`,
  and a `callback` diagnostic), and gives that object no tick until its
  `Poll` returned (`PollsSkipped()`), so a `Poll` that blocks delays only
  its own object. When the previous pass has not ended, the tick is
  skipped for `Poll` (not for expiry or events) and counted in
  `TicksSkipped()`, with one `callback` diagnostic per run of skipped
  ticks. The context of
  the `Poll` ends at `PollBound`, also when the `Poll` returned before: a write of a Schedule or a sample of a
  Trend Log that comes later is not made; the references a Schedule had
  not come to are written by its next `Poll`, and a Trend Log reads the
  sample once more at its next `Poll`; when that is late too, the next is an
  interval later. Up to v0.22.0 expiry and the event tick waited for the whole
  `Poll` pass, and a `Poll` that did not return stopped every object's
  tick.
- `IAm` broadcasts an I-Am; it is not sent while DeviceCommunicationControl
  disables initiation. After `Close` it returns an error that matches
  `bacnet.ErrClosed` (and `context.Canceled`, which it was before v0.9.1).

### Options

| Option | Default | Meaning |
|---|---|---|
| `WithTransport`, `WithLocalAddr`, `WithPort`, `WithInterface` | UDP 47808 | Endpoint; the server owns an injected transport |
| `WithReuseAddr` | off | SO_REUSEADDR on the server's socket (Unix), as the client's `WithReuseAddr` |
| `WithWorkers(workers, queue)` | 4, 64 | Bounded handler pool; a full queue gives Abort out-of-resources. A request that an idle worker may take needs no queue place, nor does the first one waiting behind its source's running requests while a worker is idle; further requests of a source at its running share do |
| `WithSourceWorkers(n)` | workers/8, at least 1 | How many workers run one source's requests at a time; its other requests wait |
| `WithMaxAPDU` | 1476 | Max_APDU_Length_Accepted |
| `WithSegmentation(maxSegments, window)` | 64, 4 | 0 segments disables segmentation |
| `WithTransactionOptions(apduTimeout, retries, segmentTimeout)` | 3 s, 3, 2 s | The server's own confirmed notifications and segmented replies; also the Device's APDU properties |
| `WithPassword` | none | Required by DeviceCommunicationControl and ReinitializeDevice when set |
| `WithCOVLimits(max, maxLifetime)` | 256, none | With a lifetime limit, indefinite subscriptions are refused |
| `WithCOVReferenceLimit(n)` | 4096 | Monitored references across all COV subscriptions; beyond it a subscription is refused like one beyond `WithCOVLimits` |
| `WithSegmentLimits(SegmentLimits{…})` | 64 / 16 / 4 MiB, 32 / 8 | Segmented requests being reassembled (total, per origin, octets) and segmented replies being sent (total, per origin); beyond them Abort out-of-resources. Zero fields keep the default |
| `WithRecipientLimits(RecipientLimits{…})` | 8, 256, 64, 5 min | The server's confirmed requests waiting for an answer per destination, the device address cache of event recipients (and the forwarded I-Ams of theirs whose address is being checked), the router table, and how often a network whose route was replaced is asked again. Zero fields keep the default |
| `WithBBMD` | none | A `bbmd.BBMD` sharing the endpoint |
| `WithHooks` | none | Application part of device-level services |
| `WithCloseTimeout` | 5 s | How long `Close` waits for the application's code before it abandons it (`Abandoned`) |
| `WithDecodeLimits`, `WithLogger`, `WithDiagnosticFunc` | | As for the client |

### Objects

`object.Device` is the Device object and the object table. Object_Name is
unique within the device; Object_List, Protocol_Services_Supported and
Protocol_Object_Types_Supported are computed from what is served;
Database_Revision increases when an object is added, removed or renamed.
`RegisterFactory` enables CreateObject for a type.

Built-in objects: analog, binary and multi-state inputs, outputs and values
(`object.Point`), `NotificationClass`, `TrendLog`, `File`, `Calendar`,
`Schedule`, CharacterString / Integer / Positive Integer Values
(`object.Value`: `NewCharacterStringValue`, `NewIntegerValue`,
`NewPositiveIntegerValue`) and `StructuredView`. Any type that
implements `object.Object` can be added; optional interfaces add behaviour:

| Interface | Gives |
|---|---|
| `COVReporter` | SubscribeCOV and COV_Increment handling |
| `EventReporter` | Intrinsic reporting and the alarm services |
| `RangeReader` | ReadRange |
| `ListModifier` | AddListElement / RemoveListElement |
| `FileAccessor` | AtomicReadFile / AtomicWriteFile |
| `Deletable` | DeleteObject |
| `ChangesActivator` | ReinitializeDevice ACTIVATE_CHANGES and WARMSTART: pending changes of the object's configuration take effect |
| `Poller` | A tick from housekeeping (polled logging, Calendar and Schedule evaluation), waited for up to `PollBound`; one past it is counted (`PollsOverrun`) and its object gets no tick until it returned (`PollsSkipped`); a tick that comes while the previous pass runs is skipped and counted (`TicksSkipped`) |

Intrinsic reporting is configured with `PointConfig.Events`
(`object.EventConfig`): limits for analog points, `AlarmValue` for binary
points, `AlarmValues` and `FaultValues` (states 1..Number_Of_States) for
Multi-state Input and Value objects. A Multi-state Output with `Events` is
refused. `NotificationClassConfig.Priority` is a `*[3]uint8` (to-offnormal,
to-fault, to-normal); 0 is a valid priority, and nil starts all three at
255, as bacnet-stack does.

`Calendar` and `Schedule` follow the server's clock: each housekeeping tick
(about once a second) re-evaluates Calendar Present_Value against the local
date and Schedule Present_Value against the local date and time, and a
Schedule writes a changed value to the properties in
List_Of_Object_Property_References that belong to objects of the same
device, at Priority_For_Writing (`object.ScheduleConfig`). A Schedule's
special events may name a `Calendar` (`bacnet.SpecialEvent.PeriodObject`).

Objects are safe for concurrent use: the application may change values
(for example `Point.SetPresentValue`, `TrendLog.Log`) while the server reads
them. `Point.SetReliability` and `Value.SetReliability` mark a value the
application can no longer vouch for (a lost sensor, a link down): anything
but no-fault-detected sets the fault flag of Status_Flags, which COV
subscribers receive. Errors are BACnet errors made with `object.Err`; anything else is sent
as device/operational-problem.

### Hooks

`Hooks` functions run on a worker with the request's context, except
`AfterCreate`:
`BeforeWrite` and `BeforeDelete` can refuse with a BACnet error (an object
that `BeforeDelete` puts in place of the one to delete is not deleted: the
answer is object/unknown-object);
`AfterCreate` learns of each object CreateObject created (below);
`Reinitialize` performs a ReinitializeDevice (without it COLDSTART,
WARMSTART and ACTIVATE_CHANGES are acknowledged and the backup and restore
states START_BACKUP to ABORT_RESTORE get services/service-request-denied).
After WARMSTART and ACTIVATE_CHANGES, unless the hook refused, the server calls
`ActivateChanges` of every object that implements `object.ChangesActivator`, and
answers with an error when one fails (what was activated before it stays
active);
`TimeSync`, `PrivateTransfer`,
`TextMessage` and `WriteGroup` are the whole service, so without them the
service is not advertised and a confirmed request gets Reject
unrecognized-service.

`server.RequesterOf(ctx)` names who sent the request a hook or an object
is called for: the originating B/IP node (the Forwarded-NPDU's origin for a
broadcast a BBMD forwarded; the router for a station on another network),
the node the datagram came from, and the NPDU source of a station behind a
router. An application that audits writes records it; a context of no
request (a Schedule's write from housekeeping's `Poll` runner) has none.
`TimeSync` takes no context and has no requester.

`Hooks.AfterCreate` gets a `server.Creation` for each object that a client's
CreateObject created: its identifier, the requester, the request's identifier
and how many creations were lost before it.

- It means that the object is in the `Device` with its initial values. A
  request that fails at the factory or at a value is never reported. It does
  not mean that the client received the answer.
- No request waits for it. It runs on a goroutine and from a queue of its own
  (`ObservationQueue`, 256), one call at a time: one that is slow, blocks or
  panics delays no request, no other hook, no fact and no password check.
- So it may run after the answer was sent, and after another request changed
  or deleted the object; `BeforeDelete` can come first.
- **It is best-effort observation and no audit record.** What does not fit the
  queue, or is still queued when `Close` reaches its bound, is dropped and
  counted (`Server.CreationsDropped`, `Creation.LostBefore`). To decide about a
  creation or to record it for certain, use the `object.Factory` or an
  `Authorizer`, which the request waits for; both run before it is complete.

The contract of the application's code that the server calls: `Hooks`, the
methods of an application `object.Object` (and of `Poller`, `FileAccessor`,
`EventReporter`, `ListModifier`, `RangeReader`), observers registered with
`Device.Observe`, a `BBMD` given with `WithBBMD` and its `Observe`, the
observer of `WithObserver`, the function of `WithDiagnosticFunc` and the
handler of the `WithLogger` logger.

| Question | Answer |
|---|---|
| Which goroutine | A request worker for a request (hooks, object reads and writes). `BeforeWrite` also runs on housekeeping's `Poll` goroutine, once a second, for the writes a Schedule makes, as `Poller.Poll` does. `EventReporter.EvaluateEvents` of an application's own type (one that is not a type of package `object`, whether or not it embeds one) runs on the evaluation goroutine's runner, one object at a time, in the order the objects were marked; that of package `object`'s types on the event goroutine. The objects read for a COV notification on that notification's goroutine. A call into an object that runs the application's code (an object of the application's own type, or a `Property` with a `Get`, `Set`, `GetContext` or `SetContext` of the application) runs on a goroutine of its own that the worker or the COV sender waits for up to its bound. The observer and a BBMD's `Observe` run on the delivery goroutine of the facts, the diagnostic function and the logger's handler on that of the diagnostics, one call at a time on each, in the order the server queued them; the goroutine that reported does not wait for them, nor one of the two for the other. A function given to `Device.Observe` runs on a goroutine of its own while changes are queued for it, one change at a time, in order; the goroutine that changed the object does not wait for it. Several of them run at the same time: the code must be safe for concurrent use. |
| Blocking | A hook or object that waits holds its goroutine and nothing else. On a worker that is one of `WithWorkers` workers: with all of them held, requests wait in the queue and then get Abort out-of-resources. The workers take the requests of the source with the fewest running first, the sources in turn, and once half of the queue is taken one source (an IPv4 address whatever the port, or an IPv6 /64) holds at most an eighth of it, so that a source whose hooks or decisions are slow delays another source's requests by no more than the work already running. A worker waits for a hook or a decision until the request's deadline and 100 ms for it to return once its context ended, not longer (an unconfirmed request's hook: the APDU timeout from its call): one that has not returned by then refuses its request (services/service-request-denied, `ErrLateDecision` for a decision), is counted in `Abandoned` until it returns and reported as a `callback` diagnostic, and what it allows once it returns is not applied; until it returns, no hook is called and no decision asked for that source's requests, which are refused the same way, and once 64 such calls are left running no more are made (calls already running on the other workers then can come on top). A call into an object is bounded in the same way, but by object: one that has not returned by then is answered with device/operational-problem (in a ReadPropertyMultiple, for that property; an alarm or event summary fails as a whole rather than leave the object out), is counted in `Abandoned` and `ObjectCallsOverrun`, and until it returns the server does not call that object again for that source, whose requests about it are answered with device/busy (`ObjectCallsSkipped`); once 32 such calls are left running for one source or for one object, or 256 in all, the server makes no more of them (calls already running then can come on top: one for each other worker and COV subscription at most). Requests about other objects, and other sources' requests, go on. A COV notification leaves out an object that did not answer in time; the subscription is evaluated again once the call returned, and while the object goes on taking too long after 1, 2, 4 s and so on, at most a minute apart, so that no change is lost. In a `Poll` (and so a Schedule's write and its `BeforeWrite`) it delays the other objects' `Poll` up to `PollBound` (1 s); housekeeping then goes on without it and gives its object no tick until it returned (`PollsOverrun`, `PollsSkipped`). In an `EvaluateEvents` of an application's type it delays the other such objects' evaluation up to `EvaluationBound` (1 s), never that of package `object`'s types; the server then goes on without it and does not evaluate its object until it returned (`EvaluationsOverrun`, `EvaluationsSkipped`), and a pass of them lasts at most `EvaluationBound`, leaving the rest for the next (`EvaluationsDeferred`). COV and DeviceCommunicationControl expiry, reassembly expiry and the event tick run on the timekeeping goroutine, which runs none of the application's code, and are not delayed. On a delivery goroutine it delays the deliveries of its own queue behind it: the facts' queue (observer, a BBMD's `Observe`) and the diagnostics' (diagnostic function, logger) hold `ObservationQueue` (256) each, and what does not fit is dropped and counted (`FactsDropped`, `ObservationsDropped`, `LostBefore`); an observer that does not return also makes password checks fail ([Facts](#facts)). A function given to `Device.Observe` delays only its own changes: its queue holds `object.ChangeQueue` (256), and what does not fit is dropped and counted (`Device.ChangesDropped`). On the link goroutine (BBMD, the `Authorizer` of a BVLC function or a network layer message, the route decision) it delays the link-layer work behind it, the sources' work taken in turn (of an I-Am-Router-To-Network one network that needs a decision in a turn), a decision up to its deadline, up to a queue of 64 datagrams, after which that work is refused (`ErrLinkBusy`); one source (an IPv4 address, whatever the port) holds at most 8 of those places, queued or running, and its next such work is refused the same way while other sources' work is still queued. The request's context ends at the APDU timeout, counted from when the request arrived (time in the queue counts), and at `Close`: return when it is done. A request that waited in the queue for its whole APDU timeout is dropped unanswered (a `queue_drop` diagnostic); its retransmission is served. |
| The BBMD | An application's own `server.BBMD` (`WithBBMD`) is called on a goroutine of its own, waited for until the APDU timeout, when the call's context ends, and 100 ms. What a `HandleBVLC` that took longer returns or sends is not used: its message is dropped, and a function that has a NAK is answered with it unless the BBMD already answered; until it returns, messages of the same source are refused in the same way (at most 64 such calls are left running). After a `LocalBroadcast` that has not returned, the device's broadcasts reach the local network only. Each is counted in `Abandoned` and reported as a `callback` diagnostic. These calls are counted apart from the hooks and decisions: a stuck hook does not stop a peer BBMD's broadcasts. Work that takes longer goes on a goroutine of the BBMD with a context of its own; the `send` of a call that returned in time keeps working |
| Late result | Once a request's context has ended (the APDU timeout, `Close`), no more of the application's code is called for it: not a hook, not an object's method for the next property of a ReadPropertyMultiple or the next write of a WritePropertyMultiple, not a `Property` function (`Get`, `Set`, `GetContext`, `SetContext`, which then fail with the context's error), not an object read for a COV notification, a Schedule's write or a Trend Log's source. A hook that returns after its request's context ended has its result discarded: a write, list change, file write or delete it allowed is not applied and is answered with services/service-request-denied (nothing is sent after `Close`); a ReinitializeDevice, ConfirmedTextMessage or ConfirmedPrivateTransfer whose hook returned late is not answered, since the requester's request timed out and what the hook did is not known to it. A `transaction` diagnostic reports each ([OBSERVABILITY.md](OBSERVABILITY.md#server)). A Schedule's write whose `BeforeWrite` returns after `PollBound` or after `Close` is not made. A value an object returns after the server stopped waiting is not used, and an object a factory returns then is not added. An `AcknowledgeAlarm` that returns late is still notified to the recipients. A `Set`, or a write method of an application's object, that returns late has done what it did: the requester was answered with an error although the write may have happened. |
| Calling back | The code may call `Server.IAm`, `Device` and `Local`, and any method of the Device and its objects, with one exception: the function given to `object.Base`'s `Update` or `View` runs with its object's lock held. It is a critical section of the caller's, on the caller's goroutine: every read and write of that object waits for it, and with them the event goroutine and a table change that involves the object. It must return at once, must not wait for anything, and must not call that object, nor `Device.Remove` or `Rename` for it. A `Property.Get` or `Set` function of the application runs without the object's lock and may call any object, its own included; a write that meets a `Set` of the same object still running is refused at once with `object.ErrBusy` (device, busy), so two `Set` functions that write each other's objects do not wait for each other. |
| `Close` | Allowed. `Close` recognises that it was called from such code and abandons the application's code in progress at once, the code that called it included; it waits for the server's own goroutines and returns. The facts and diagnostics still queued are dropped and counted, nothing more is sent, and what the code returns afterwards is not looked at. Not from the function given to `object.Base`'s `Update` or `View`: the object's lock is held there, and the goroutines `Close` waits for may need it. Code that does not return within `WithCloseTimeout` of `Close` is abandoned: `Close` returns without it, `Abandoned` counts it until it returns, and no goroutine of the server waits for it. |
| What a panic reports | The `callback` diagnostic describes the value the code panicked with without calling its methods: a string, the text of an error made by `errors.New`, `fmt.Errorf` or the runtime, and otherwise its type ("panic value of type …"). |
| Not returning normally | Code that ends another way than by returning (an index out of range, a nil map, `runtime.Goexit`) is stopped at the server. A confirmed request it was serving is answered with Abort (other); an unconfirmed one, a poll, an event evaluation or a COV notification is dropped. After `runtime.Goexit` the goroutine that called the code still ends, and the server starts a new receive loop, worker, `Poll` runner or event goroutine in its place; the `Authorizer`, the observer of `WithObserver`, the diagnostic function, the logger's handler and a BBMD's `Observe` run on a goroutine of their own, so the server's goroutine does not end at all. A diagnostic of kind `callback`, logged at Error level, carries the name of the call, what the code ended with and its stack ([OBSERVABILITY.md](OBSERVABILITY.md#server)). The server goes on with the next request; `object.Base` has released the object's lock. To end the process instead, do so in the code itself. |

### Decision points

`WithAuthorizer(server.Authorizer)` is the application's decision point
for what the server carries out (SEC-R02). It is asked with a
`server.Request` before any effect and returns nil to allow or an error to
refuse:

| `Request.Kind` | Asked for | On | A refusal |
|---|---|---|---|
| `RequestConfirmed` | every confirmed service the server serves, once the request is complete and before it is decoded | a request worker | the answer the error selects ([ERRORS.md](ERRORS.md#server-refusals)) |
| `RequestUnconfirmed` | every unconfirmed service it serves (Who-Is, Who-Has, I-Am, the time synchronizations, private transfer, text message, WriteGroup) | a request worker | the request is dropped |
| `RequestBVLC` | with a BBMD (`WithBBMD`): Register-Foreign-Device, Delete-Foreign-Device-Table-Entry, Read- and Write-Broadcast-Distribution-Table, Read-Foreign-Device-Table, Distribute-Broadcast-To-Network, and the Original-Broadcast-NPDU and Forwarded-NPDU it would distribute | the link goroutine | the function's BVLC-Result NAK; a broadcast is neither distributed nor delivered |
| `RequestNetwork` | I-Am-Router-To-Network, which fills the router table | the link goroutine | the message is dropped |

It is supplemental: it runs after the checks the standard and the
configuration make (the service is served, DeviceCommunicationControl
lets the request through, the limits admit it) and can only refuse what
they allow. The password of DeviceCommunicationControl and
ReinitializeDevice and `Hooks.BeforeWrite` and `BeforeDelete` still apply
after an allow. Not asked, because the answer is the same whoever asks: a
confirmed service the server does not serve (Reject unrecognized-service),
a segment of a request being reassembled, the BVLC functions without a BBMD
(the server answers each with its NAK), the network layer messages other
than I-Am-Router-To-Network (dropped), and the routes the server learns
from the SNET of a received NPDU (docs/SERVER_SUPPORT.md), which
`WithRouteDecision` decides.

`WithRouteDecision(server.Authorizer)` is a decision point of its own for
the router table, unset by default. It is asked with a `Request` of kind
`RequestRoute` before the table records a router for a network that it
does not reach through that router yet: `Network`, the router as
`Requester.Endpoint`, the datagram's source as `Requester.Via`, and the
SNET/SADR the route was learnt from as `Requester.Source` (claimed; the
zero Address for a network an I-Am-Router-To-Network announced). It runs
on the link goroutine with the APDU timeout as its deadline, while the
receive loop goes on; a refusal, a
panic, a `runtime.Goexit` or an allow after its deadline or `Close` leaves
the table as it was, and the next NPDU that reveals the route asks again.
A route heard again through the router the table has is not asked. A
decision grants one route until a newer one replaces it, the table makes
room or the application removes it with `Server.ForgetRoute(network)`.
The NPDU is processed either way: a request from the network is answered
through the router it came from. The `Authorizer` is never asked
with `RequestRoute`.

The networks of an I-Am-Router-To-Network are decided one by one, each
once, with other sources' work in between. A route heard before the one the
table has through another router does not replace it, unless it answers the
server's own question and that one does not. A device recipient on a remote
network is reached through this table too: without an allowed route a
confirmed event notification to it is skipped and reported, an unconfirmed
one is broadcast locally with its DNET.

A decision that panics or calls `runtime.Goexit` refuses
(`ErrDecisionFailed`), one that allows after its context ended (the APDU
timeout) or after `Close` refuses (`ErrLateDecision`); while it has not
returned nothing is carried out, and it holds the goroutine in the table.
The `Request.Payload` is a copy made for the decision: changing or keeping
it changes nothing the server decodes or answers; `package service` decodes
it. `Request.Requester` says how each address was established: `Via` is
the datagram's source (a network address), `Endpoint` the
Forwarded-NPDU's origin as a BBMD claims it, `Source` the SNET/SADR a
router claims. BACnet/IP authenticates none of them.

A decision grants one request. What a request starts that lasts is decided
when it is asked for or renewed and ends as the standard says; the
application ends one itself with `Server.CancelSubscriptions` (COV
subscriptions of the subscribers it names), `Server.EnableCommunication`
(a DeviceCommunicationControl period) and `bbmd.BBMD.DeleteForeignDevice`
(a registration). The COV subscriptions on an object end when it leaves the
Device: by DeleteObject, a CreateObject that does not complete,
`Device.Remove` or `Device.Detach`. An object added later under the same
identifier has none until it is subscribed to. An object whose
`SetNotifier` panics is not kept by `Device.Add`; nor, with
`CreateContext`, one that took its notifier after the context ended.

### Facts

`WithObserver(func(server.Fact))` receives the security-relevant facts the
server detects (OBS-R02, OBS-R03): `FactDecided` (each decision, before the request
is carried out), `FactPassword` (each password check while `WithPassword`
is set; never the password; it has `PasswordFactQueue` (32) places of
its own in the queue, at most 4 of them for one source, and a check whose
fact does not fit fails whatever the password), `FactMalformed` (a datagram whose BVLC, NPDU
or APDU header did not decode) and `FactLimit` (`ErrWorkersBusy`,
`ErrSegmentLimit`, `ErrCOVLimit`); the decisions of `WithRouteDecision`
are `FactDecided` with a `RequestRoute`. `Fact.Request.ID` joins the decision,
the password check and the hooks of one request: `server.RequestIDOf(ctx)`
returns it in a hook or an object. The goroutine that detects a fact
queues it without waiting; the observer runs on the delivery goroutine of
the facts, in order, so a fact may arrive after its request was answered.
The diagnostic function and the logger have a queue and a goroutine of
their own: they take no place of a fact, delay none, and may run at the
same time as the observer. A fact that does not fit the queue
(`ObservationQueue`) is dropped and counted (`FactsDropped`, and in
`ObservationsDropped` with the diagnostics), and the next one carries
`Fact.LostBefore`.

The password check requires its audit record, deliberately: with an
observer that does not return, DeviceCommunicationControl and
ReinitializeDevice are refused once the places of `FactPassword` are taken
(4 for one source, 32 in all), whatever the password, until the observer
returns. Keep the observer short; hand the fact to a queue of the
application's own when recording it can take long. The
observer changes nothing the server does
([OBSERVABILITY.md](OBSERVABILITY.md#security-relevant-facts)).
With neither an `Authorizer` nor an observer the request path allocates
nothing more (`TestUnsetPathAllocations`).

### Requests and answers

- Every confirmed request runs on a worker; the reply is segmented when it
  does not fit the requester's Max APDU and the requester accepts
  segmentation.
- A repeated request (same requester, invoke ID and content) that arrives
  while the first is still executing is dropped. Once the reply is sent the
  transaction is released (clause 5.4.5): a later request with the same
  requester and invoke ID is a new request and is executed.
- Confirmed requests sent to a broadcast address and requests for another
  network are ignored: the server is not a router. It learns the router of
  a remote network from received SNET and I-Am-Router-To-Network (at most
  64 networks by default, `WithRecipientLimits`; when the table is full the route heard from longest ago
  makes room) to send event notifications to remote stations. The router
  that answers the server's own Who-Is-Router-To-Network keeps the route
  against routes that are merely observed
  ([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md)).

### BBMD

`bbmd.New(bbmd.Config{Self, BDT, MaxForeignDevices, MaxForeignDevicesPerAddress, RejectRegistrations, Observe})`
returns a BBMD to pass to `server.WithBBMD`. `BDT()` and `FDT()` return the
tables; expired foreign devices are dropped after their TTL plus
`bbmd.GracePeriod`. Write-Broadcast-Distribution-Table is refused with a NAK.
`Configure(bdt, acceptRegistrations)` replaces the table while the BBMD runs, and
`Port()` gives it to a Network Port object:

```go
np, err := object.NewNetworkPort(object.NetworkPortConfig{
	Instance: 1, Name: "Port 1", Address: self.Addr, BBMD: b.Port(),
	WritableBBMD: true, // off by default: see SECURITY.md
})
```

With `WritableBBMD` clients change the table and the acceptance of registrations
as 135-2024 has it: write, then ReinitializeDevice with ACTIVATE_CHANGES. The new
table is in memory only. To keep it over a restart, pass a `PortBBMD` of your own
that embeds `Port()` and whose `Configure` stores it first and then calls the one
of `Port()`. `Configure` applies all or nothing: when that call returns an error,
store the former table again and return the error. `NetworkPort.DiscardChanges` drops what is written
and not active. A table that the application gives to `BBMD.Configure` does not
end a pending change.
Register-Foreign-Device is refused with `ErrPeerRegistration` from a BDT
peer, the BBMD itself, or a broadcast address that reaches one of them, as
far as the masks of the BDT tell it. It is also refused from a multicast
address, 0.0.0.0 and port 0, where no single node can be reached. A broadcast that comes by another
peer than it first came by, or for more than the 8th time in the 10 seconds from the first copy, is
not sent to the foreign devices again, so a broadcast that goes round because a
registration leads back to a BBMD comes to an end; SECURITY.md names the exception. An Original-Broadcast-NPDU is
distributed whoever sent it, also with `RejectRegistrations`. To limit it,
refuse it in the `Authorizer` by `Requester.Via`: allow every local subnet,
and restrict registrations too, since a registered sender can use
Distribute-Broadcast-To-Network. `Request.Broadcast` of a `RequestBVLC`
follows from the BVLC function, not from the address the datagram was sent
to ([SECURITY.md](SECURITY.md)).
`Config.Observe` receives the admission facts (`bbmd.Fact`: registered,
registration refused with the reason, deleted, expired, Distribute-Broadcast
refused); under `server.WithBBMD` each is queued for the delivery goroutine
of the server's facts and carries `LostBefore`, and `FDT` and `DeleteForeignDevice`
pass theirs before they return. `DeleteForeignDevice` ends a registration.
With `Config.CheckRegistrations` (off by default, needs `Observe`) the BBMD
also asks each node that registers for its Broadcast Distribution Table and
reports `FactLoopSuspected` when the registration may lead back to a BBMD. That
is a suspicion for an operator to check, and changes nothing: no registration
is ended, and repeated broadcasts are held back the same with and without it
([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md#suspected-loops)).
A BBMD keeps time with `time.Now`.
Which BVLC functions reach the BBMD at all is the server's `Authorizer` to
decide.

## BACnet/SC

Package `sc` is a BACnet/SC node with its hub connector (Annex AB.5.2), and
a `bip.Transport`: pass it to `client.WithTransport` or
`server.WithTransport` and the client or the server runs over BACnet/SC
unchanged. It is also a hub function (AB.5.3, `sc.Hub`, below). What is not implemented is in
[LIMITATIONS.md](LIMITATIONS.md#bacnetsc); the design is
[docs/adr/0001](docs/adr/0001-bacnet-sc-transport-and-security.md).

### Configuration

`sc.NewNode(sc.NodeConfig{...})` validates the configuration, chooses the
node's VMAC and starts the hub connector; it returns at once. Required:

- `DeviceUUID`: the device's UUID (AB.1.5.3), supplied by the application,
  which must keep it across restarts. The zero UUID is refused.
- `PrimaryHubURI` (and optionally `FailoverHubURI`): `wss` URIs (AB.7.2).
- `TLS`: a `*tls.Config` with the operational certificate and key
  (`Certificates`, or `GetClientCertificate`) and the CA certificates
  (`RootCAs`, optional). The node applies `sc.TLSConfigWith` to it, with `Verify`
  ([SECURITY.md](SECURITY.md#bacnetsc)).
- `Verify.Issuers`: the issuer (CA) certificates, the only trust. Required,
  unless `Verify.Mode` is `sc.StrictX509Validation` and `TLS.RootCAs` is
  set. `Verify.Revoked` reports a revoked certificate.
- `Dialer`: an `sc.Dialer`, for example `scws.Dialer{}` from the module
  `github.com/otfabric/go-bacnet/scws`.

The timers default to `DefaultConnectWait`, `DefaultDisconnectWait`,
`DefaultHeartbeat`, `DefaultReconnect` (doubling up to `MaxReconnect`) and
`DefaultWriteTimeout`; the limits to `DefaultMaxBVLCLength`,
`DefaultMaxNPDULength` and `DefaultQueue`. A negative value, a URI that is
not `wss`, a Max-BVLC-Length over 65535 or one that cannot carry the
Max-NPDU-Length is an error.

### Identity and addresses

The node's VMAC is a Random-48 VMAC (`sc.RandomVMAC`, H.7.X). After a
BVLC-Result NAK NODE_DUPLICATE_VMAC from the hub the node chooses another
and reconnects after the reconnect timeout (`FactVMAC`); `VMAC()` returns
the current one. A VMAC is carried to the client and the server as a
`bip.Endpoint` (`VMAC.Endpoint`: the six octets as an IPv4 address and a
port), so that a device's address is its VMAC: `Local()` is the node's,
`InboundPacket.ImmediatePeer` the originating node's (the hub's own node
when the message has no originating VMAC). `sc.VMACOf` converts back.

### Peer capabilities

`sc.ConnInfo.PeerCapabilities` (`sc.Capabilities`) holds what the peer
announced in the Hello header option of its Connect-Request (at the hub,
before `Admit` is asked) or Connect-Accept (at the node) (AB.2.3.1.2,
Addendum 135-2020cp), for the connection's lifetime: it is in every fact
about the connection and in `Hub.Connections()`. `Hello` is false when the
peer sent no Hello option, as a peer written before the addendum does: its
capabilities are unknown. A malformed Hello option (`Must Understand` set,
a length other than one octet) is reported as a `FactMalformed` and leaves
them unknown; the connection proceeds. `IdentityRelay` is the peer's claim
of the 'identity relay' capability; the library acts on nothing in it
([SECURITY.md](SECURITY.md#bacnetsc)).

The node also reports as `FactMalformed`, and connects all the same, a
Connect-Accept whose message ID is not that of its Connect-Request
(AB.3.1.3), and one whose VMAC is X'000000000000' or the broadcast VMAC. In
the second case it discards an NPDU without an originating VMAC (the hub's
own), each with a `FactMalformed`, as it does one with such an originating
VMAC: `Recv` returns nothing from an address that is no node's.

The node includes the Hello option in every Connect-Request and the hub
function in every Connect-Accept, whatever the Connect-Request held
(135-2024, AB.2.3.1.2, printed p. 1467): a destination option, `Must
Understand` clear, capabilities 0, since the library never relays identity
and so never advertises identity relay. A Hello option in any other
message is handled like any other header option.

`NodeConfig.LegacyHello` and `HubConfig.LegacyHello` are the legacy
compatibility mode for a peer that predates the Hello option (protocol
revision 29): the node's Connect-Request, or the hub's Connect-Accept,
carries no Hello option, a deviation from AB.2.3.1.2
([LIMITATIONS.md](LIMITATIONS.md#bacnetsc)). Nothing else differs, the
peer's Hello is still recorded, and neither side falls back to the mode on
its own. `NodeConfig.SendHello` is deprecated and has no effect.

```go
// A hub function that predates protocol revision 29.
cfg := sc.NodeConfig{ /* ... */ LegacyHello: true}
```

### Sending and receiving

`Send` takes the Annex J frames the client and the server write:
Original-Unicast-NPDU to a VMAC endpoint (to all nodes for the broadcast
VMAC or `OutboundPacket.Broadcast`) and Original-Broadcast-NPDU to all
nodes; it sends each as an Encapsulated-NPDU through the hub. Other BVLC
functions are `sc.ErrUnsupportedFunction`. `Send` queues and returns:
`sc.ErrNotConnected` while there is no hub connection, `sc.ErrQueueFull`
when the send queue is full, `sc.ErrTooLong` for an NPDU over
`MaxNPDULength`, or one whose message is longer than the Max-BVLC-Length
the hub declared in its Connect-Accept. `Recv` returns each received NPDU as an
Original-Unicast-NPDU or Original-Broadcast-NPDU frame and waits across
reconnections. After `Close` both return `sc.ErrClosed` (which wraps
`bacnet.ErrClosed`).

### Lifecycle

`Status()` is `HubPrimary`, `HubFailover` or `HubNotConnected`;
`WaitConnected(ctx)` waits for a hub connection, and `Connection()` returns
it (`ConnInfo` with the node's own copy of the certificate); the observer
may receive its `FactAdmitted` after `WaitConnected` returned. While connected to the
failover hub the node retries the primary every reconnect timeout
(doubling) and moves back to it when it answers, then disconnects from the
failover hub (AB.5.2). After a lost hub connection, to the primary or the
failover hub, the node waits the reconnect timeout before it dials again. `Close` sends a Disconnect-Request, waits for the
Disconnect-ACK or the disconnect wait timeout, closes the WebSocket with
status 1000 and returns when every goroutine of the node has ended: the
hub connector and each connection's reader, heartbeat and writer. A
client or server given the node closes it with its own `Close`, within its
own close timeout: set `WithCloseTimeout` above `DisconnectWait` to wait for
a hub that does not answer.

`Close` may be called from the application's code that the node runs on
its own goroutines: the `Observer`, the `Dialer`, the `Conn` and
`VerifyOptions.Revoked`. It then waits for every goroutine of the node but
the one it was called on, and returns; that one ends when the code that
called `Close` returns. Called on the hub connector (the `Dialer`,
`VerifyOptions.Revoked`), which would disconnect, `Close` closes the hub
connection at once, without a Disconnect-Request. Called from the
`Observer`, `Close` disconnects as any `Close` does. `Close` waits for the
application's code that other goroutines of the node run, and delivers the
observations queued before it, up to `DisconnectWait` plus
`NodeConfig.CloseTimeout` (default `DefaultCloseTimeout`, 5 s); code still
running then is abandoned, counted by `Node.Abandoned` until it returns, and
no more of the application's code is started (observations not delivered
are counted as discarded). A connection the `Dialer` returns after `Close`
began is closed unused.

### Observations

`NodeConfig.Observer` and `HubConfig.Observer` receive the security-relevant
facts (`sc.Fact`) in the order they were detected, on one goroutine of the
node or hub that does nothing else. The hub connector, the accept loop, a
connection's reader, heartbeat, idle timer and writer, and the caller of
`Send` queue a fact without waiting for the observer, so an observer that
is slow, or does not return, delays no connection, heartbeat or accept.
The queue holds 256 facts, of which the kinds a connected peer can cause
again and again (`FactLimit`, `FactMalformed`, `FactNAKSent`,
`FactNAKReceived`) take 192 at most, so that the facts about who is
connected find a place; a fact that does not fit is dropped and counted
(`Node.ObservationsDropped()`, `Hub.ObservationsDropped()`), and the next
fact delivered carries the number dropped just before it in
`Fact.LostBefore`. A panic or `runtime.Goexit` in the observer changes
nothing. Each fact carries its own copy of the peer's certificate.

### Transport

`sc.Dialer` opens `sc.Conn`s: one binary WebSocket message per BVLC-SC
message, a read limit of `DialRequest.MaxMessage`, the negotiated
subprotocol and the TLS state. The node checks both itself. `scws.Dialer`
is the implementation; a test or another WebSocket library can provide its
own.

### Hub function

`sc.NewHub(sc.HubConfig{...})` starts a hub function: it validates the
configuration, starts listening through `HubConfig.Listener` (for example
`scws.Listener{Address: ":4443"}`) and accepts connections until `Close`.
Required: `DeviceUUID` (the hosting device's), `TLS` (the hub's
operational certificate and key, and the CA certificates; `sc.TLSConfigWith`
is applied with `HubConfig.Verify` as for a node) and `Listener`. `VMAC` is the hosting device's
VMAC, sent in each Connect-Accept with `DeviceUUID`; zero chooses a
Random-48 one. The hub function itself has no VMAC and delivers nothing:
the hosting device runs an `sc.Node` that connects to it as any other node
does.

For each connection the hub checks the TLS state and the subprotocol
(`hub.bsc.bacnet.org`) as a node does, waits `ConnectWait` for a
Connect-Request, asks `HubConfig.Admit` (below), and then applies the
duplicate rules of AB.6.2.3:

- a Device UUID it already has a connection for: the new connection is
  accepted and the old one disconnected (Disconnect-Request, then closed;
  `FactClosed` with `sc.ErrReplaced`); what the old one sends after that is
  not forwarded;
- a VMAC that another device's connection uses: BVLC-Result NAK
  NODE_DUPLICATE_VMAC, and the connection is closed;
- a reserved VMAC (zero or the broadcast VMAC): NAK
  PARAMETER_OUT_OF_RANGE.

Connected, a message with a destination VMAC is forwarded with the
sender's VMAC as its originating VMAC, whatever the sender put there:
unicast to the node with that VMAC, its destination removed, and discarded
when there is none; broadcast to every other node, its destination kept.
Never back to the sender. Heartbeat-Request and Disconnect-Request are
answered; Address-Resolution (there are no direct connections) and
Proprietary-Message are answered with a NAK, as is a destination option
that must be understood. A connection on which nothing arrives for
`IdleTimeout` (default `DefaultIdleTimeout`, 600 s) is closed with
`sc.ErrHeartbeat`. At most `MaxConnections` (default
`DefaultMaxConnections`) connections exist at once, those still waiting
for their Connect-Request included; one more is closed at once with a
`FactLimit` `sc.ErrTooManyConnections`. Each connection has a send queue of
`SendQueue` messages; a message forwarded to a full queue is dropped
(`FactLimit`, `sc.ErrQueueFull`): a slow node does not hold up the others.
The queue is also bounded in octets, `SendQueueBytes` (default
`DefaultSendQueueBytes`, 256 KiB, the message being written included): a
message that does not fit is dropped in the same way, and the connection
stays. When no other message waits, one is taken whatever its length. Set the
limit to several times `MaxBVLCLength` at least: below that a long message is
taken only by an idle queue. Nodes that stop reading can
so make the hub hold about `MaxConnections` × `SendQueueBytes` octets until
`WriteTimeout` ends their connections: with the defaults about 270 KiB for a
full queue (measured with 64 of them), so about 270 MiB for 1024 connections. The
default holds 128 messages with an NPDU of 1497 octets; only messages with
long header options meet it before `SendQueue`.
A message longer, as forwarded, than the Max-BVLC-Length a node declared is
not sent to that node; the others get it. That is one `FactLimit`
(`sc.ErrTooLong`) for the message, with the connection it came from.

`MaxConnections` is a total, of which one certificate can hold all unless
`MaxConnectionsPerCertificate` is set (default 0, no limit). It bounds the
nodes connected at once with the same certificate. Up to twice that number of
connections may be open with it, a temporary allowance for nodes that connect
again: those being verified, waiting for their Connect-Request or being closed
count too, so `MaxConnections` has to be larger than that. A connection over
either number is closed without a Connect-Accept, with a `FactLimit`
`sc.ErrTooManyPerCertificate` (without `PeerCertificate` when it was refused
before its verification). While fewer than twice the limit are open, a device
that connects again with its Device UUID and certificate replaces its earlier
connection also at the limit. Certificates are the same when the content their
issuer signed is, so a renewed certificate counts apart
([SECURITY.md](SECURITY.md)).

`Connections()` lists the connected nodes (`sc.ConnInfo`: the verified
certificate, the claimed VMAC and Device UUID, the remote address). `Close`
stops accepting, sends each node a Disconnect-Request, waits for its
Disconnect-ACK or the disconnect wait timeout and returns when every
goroutine of the hub has ended: the accept loop and each connection's
serve goroutine, reader, idle timer and writer.

`Close` may be called from the application's code that the hub runs on
its own goroutines: `Admit`, the `Observer`, the `Conn` and
`VerifyOptions.Revoked`. It then waits for every goroutine of the hub but
the one it was called on, and returns; that one ends when the code that
called `Close` returns. Called from `Admit` or `VerifyOptions.Revoked`,
`Close` closes that connection at once, without a Disconnect-Request; an
`Admit` that allows after `Close` began refuses, as any late answer does.
Called from the `Observer`, it disconnects every node as any `Close` does.
`Close` waits for the application's code that other goroutines of the hub
run, and delivers the observations queued before it, up to
`DisconnectWait` plus `HubConfig.CloseTimeout` (default
`DefaultCloseTimeout`, 5 s); code still running then (`Admit`, the
`Observer`, `VerifyOptions.Revoked`) is abandoned, counted by
`Hub.Abandoned` until it returns, and no more of the application's code is
started.

The `Close` of the `sc.Acceptor` is waited for within the same bound, which
starts when `Close` is called: `DisconnectWait` plus `CloseTimeout` (10 s +
5 s with the defaults). An acceptor that has not closed by then is
abandoned, and `Hub.Close` returns an error that matches
`context.DeadlineExceeded`. `scws.Listener` waits up to its own
`CloseTimeout` (5 s) for the connections in their opening, which is within
that bound; what it stopped waiting for is counted in
`scws.Stats.Abandoned`.

`sc.Listener` and `sc.Acceptor` are the accepting side of the transport:
`Listen(sc.ListenRequest)` gets the TLS configuration, the subprotocol and
the read limit, and `Accept` returns `sc.Conn`s. `scws.Listener` is the
implementation.

### Admission decision

`HubConfig.Admit func(ctx, sc.ConnInfo) error` is the hub's decision point
(SEC-R02): asked once per connection, after the TLS state passed and the
Connect-Request arrived, with the verified peer certificate and the
claimed VMAC and Device UUID, before the duplicate rules. Nil admits;
an error refuses: the connection is closed without a Connect-Accept and
`FactRefused` carries `sc.ErrRefused` wrapping the error. A panic or
`runtime.Goexit` in the decision, or an answer after `ctx` ended (the
connect wait timeout, `Close`) also refuses. Each answer is reported as a
`FactDecided`. A nil `Admit` admits every connection that passed TLS.

`ctx` ends at the connect wait timeout (`ConnectWait`, default
`DefaultConnectWait`), and the hub waits for the decision no longer than
that: an `Admit` that has not returned by then refuses the connection
(`sc.ErrRefused` wrapping `context.DeadlineExceeded`), and the call is
counted by `Hub.Abandoned` until it returns; its answer changes nothing. A
refused connection ends with the WebSocket closing handshake (AB.7.5.5), and
its `MaxConnections` slot is free once that has ended: with a peer that does
not answer it, after the transport's close timeout
(`scws.Listener.CloseTimeout`, default 5 s). `Admit`
runs on a goroutine of its own and gets its own copy of the peer's
certificate (as do `VerifyOptions.Revoked`, the `Observer` and the callers
of `Connections()`): a change to it changes nothing the hub holds.

`VerifyOptions.Revoked` that panics or calls `runtime.Goexit` refuses the
connection as a revoked certificate does (`FactRefused`,
`sc.ErrPeerCertificate`): the hub closes it and frees its slot, and the
node reconnects as after any refusal.

