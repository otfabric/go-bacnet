# Architecture

Package layout, dependency rules and the runtime structure of the client and
the server in `go-bacnet`. The behavioural contract is in [API.md](API.md).

## Layout

```text
go-bacnet/
├── *.go                 root package bacnet — leaf types only
├── bip/                 BACnet/IP endpoints, Transport interface, UDP transport
├── bvlc/                BVLC framing codec
├── npdu/                NPDU codec
├── apdu/                APDU codec
├── service/             service request/ACK codecs
├── client/              supervisory runtime
├── device/              optional device snapshot on top of a PropertyReader
├── server/              BACnet/IP server runtime: dispatch, responder, COV and events
│   └── object/          Device and standard objects served by a server
├── bbmd/                optional BBMD (BDT, FDT, forwarding) for a server
├── sc/                  BACnet/SC node and hub connector (Annex AB): a
│                        bip.Transport for the client and the server;
│                        and the hub function
├── scws/                nested module: sc's WebSocket transport over
│                        github.com/coder/websocket (docs/adr/0001)
├── e2e/                 client ↔ server and client ↔ device end-to-end tests
├── internal/            clock, diag, virtual and fault-injecting transports,
│                        fixture corpus loader, import-boundary test, group
│                        (the goroutines and application calls Close waits for)
│   ├── segment/         segmentation arithmetic shared by client and server
│   ├── link/            B/IP ↔ NPDU steps shared by client and server
│   ├── bvlcsc/          BVLC-SC (BACnet/SC, Annex AB.2) message codec, used by sc
│   └── sctest/          test PKI and in-memory TLS connections for sc
├── interop/             //go:build interop peer assertions
├── examples/            runnable samples
└── docs/                baseline, capabilities, field validation
```

There is no separate `encoding/`, `transaction/`, or `network/` tree in this
module. Transaction state machines live inside `client` and, for the
responding side, inside `server`. What both roles do the same way is shared
through two internal packages:

- `internal/segment`: window sizes (1..127) and the negotiated actual window,
  the reassembly of a segmented message received in order (sequence numbers
  modulo 256, window-full and last-segment acknowledgement points, segment
  and octet limits), and the division of a payload into segments. No I/O,
  clock or locking.
- `internal/link`: the origin of a Forwarded-NPDU, the six-octet B/IP MAC of
  an endpoint and back, and the NPDU and BVLC framing of an outbound APDU.

Role-specific and therefore not shared: the segment timers and what their
expiry does, retransmission of a send window, the answer to an
out-of-order segment (the client re-acknowledges any segment in the half of
the sequence space behind the expected one, the server only the last one
received), the Abort reasons for an exceeded limit, the mapping of a
SegmentACK sequence number onto the send window, and the inbound BVLC
function policy (foreign-device, BBMD and management messages) and
network-message handling.

## Dependency rules

```text
root (leaf types; transport-neutral)
        ↓
 bvlc │ npdu │ apdu     ← sibling codecs; may import root;
        ↓                  must NOT import one another
      service           (root + apdu; payload codecs only)
        ↓
  client │ server     (compose BVLC→NPDU→APDU→service; use bip;
                       must NOT import one another)
        ↓
   applications (for example the bacnetctl CLI, a separate repository)
```

Receive-path composition (runtime, not import edges):

```text
UDP datagram → bvlc.Parse → npdu.Parse → apdu.Parse → service.Decode...
```

| Package | May import | Must not import |
|---------|------------|-----------------|
| `bacnet` | stdlib only (for leaf types) | `bip`, `bvlc`, `npdu`, `apdu`, `service`, `client` |
| `bip` | stdlib | root codecs, `service`, `client`, `server`, `bbmd` |
| `bvlc` | root | `npdu`, `apdu`, `service`, `client` |
| `npdu` | root | `bvlc`, `apdu`, `service`, `client` |
| `apdu` | root | `bvlc`, `npdu`, `service`, `client` |
| `service` | root, `apdu` as needed | `bvlc`, `npdu`, `bip`, `client` |
| `client` | root + siblings + `service`, `bip`, `internal/*` | `server`, `server/object`, `bbmd` |
| `server` | root + siblings + `service`, `bip`, `server/object`, `internal/*` | `client`, `device`, `bbmd` |
| `internal/segment` | stdlib only | every go-bacnet package |
| `internal/link` | root, `bip`, `bvlc`, `npdu` | `apdu`, `service`, `client`, `server`, `server/object`, `bbmd` |
| `internal/bvlcsc` | root | every other go-bacnet package |
| `sc` | root, `bip`, `bvlc`, `internal/bvlcsc`, `internal/guard` | `npdu`, `apdu`, `service`, `client`, `server`, `server/object`, `bbmd`, `device`, `internal/sctest`, any WebSocket library |
| `internal/sctest` (test infrastructure) | stdlib only | root, `sc`, `bip`, `internal/bvlcsc` |
| `internal/capture` (test infrastructure) | root, `bvlc`, `npdu`, `apdu`, `service` | `bip`, `client`, `server`, `server/object`, `bbmd`, `device` |
| `server/object` | root, `service` | `client`, `server`, `bip`, wire codecs, `bbmd` |
| `bbmd` | root, `bip`, `bvlc`, `internal/guard`, `internal/lane` | `client`, `server`, `server/object`, `service`, `apdu`, `npdu` |

Enforced by `go test ./internal/imports/...`.

## Sibling codecs

`bvlc`, `npdu`, and `apdu` are **siblings**, not a deep import stack of each
other. Composition happens in `client` (and optionally in tools that call
parsers in order). Each codec:

- Validates lengths against `bacnet.DecodeLimits`
- May return payloads that **alias** the input buffer
- Stays free of sockets and goroutines

## Client runtime

One `client.Client` is one BACnet/IP data-link endpoint: one UDP socket (or
one injected `Transport`), one invoke-ID space, one set of caches.

```text
                         ┌──────────────────────── Client ────────────────────────┐
 caller goroutines       │                                                        │
   ReadProperty ─────────┼─► encode ─► txManager (invoke ID, timer) ─► Transport ─┼─► UDP
   SubscribeCOV …        │                    ▲                                   │
                         │                    │ result channel                    │
                         │  receive loop (one goroutine)                          │
   UDP ──► Transport ────┼─► bvlc.Parse ─► npdu.Parse ─► apdu.Parse ─► dispatch   │
                         │      │               │                        │        │
                         │   BVLC results   network messages     ┌───────┴──────┐ │
                         │   (FD, BDT/FDT)  (router cache)       │ responses    │ │
                         │                                       │ I-Am/I-Have  │ │
                         │                                       │ COV / events │ │
                         │                                       └──────────────┘ │
                         └────────────────────────────────────────────────────────┘
```

### Goroutines

| Goroutine | Started by | Ends |
|---|---|---|
| Receive loop | `New` | `Close` |
| Foreign-device registration and renewal | `New` with `WithForeignDevice` | `Close` |
| Segment reassembly timer, one per segmented response in flight | first segment | reassembly done, timeout, or `Close` |
| COV renewal, one per subscription | `SubscribeCOV…` | `Subscription.Close` or `Close` |
| Event dispatcher workers | `New` with `WithEventDispatcher` | `Close` |
| Decisions, queue 64: the `Authorizer`, then what the client does with an indication it allowed | `New` | `Close` |
| Handler calls, queue 256: the EventNotification handler (without a dispatcher), the Who-Am-I handler and the unsubscribed COV handler | `New` | `Close` |
| Facts, queue 256: the observer's `FactDecided` | `New`, with an observer | `Close` |
| Diagnostics, queue 256: the diagnostic function, the logger | `New`, with either | `Close` |

`Close` waits for all of them, and for the application's callbacks they run
up to the close timeout (`WithCloseTimeout`); the queued handler calls and
observations are delivered within that bound and the indications waiting
for a decision discarded; a callback still running then is abandoned and
counted, and what is still queued discarded and counted (`Abandoned`).
What does not fit a queue is dropped and counted
(`ObservationsDropped`, `LostBefore`; for decisions `ErrDecisionQueueFull`). A request runs on the goroutine of its caller;
the client starts no goroutine per request.

### A confirmed request

1. The caller's goroutine encodes the service payload, reserves an invoke ID
   (waiting for a free one if all 256 are in use, until its context ends) and
   registers a pending transaction with the path the answer must come from.
2. It sends the APDU, or the segments of it when the request exceeds the
   peer's Max APDU and the peer is known to accept segmented requests, and
   waits on the transaction's result channel, its APDU timer, its context and
   the client's close signal.
3. The receive loop matches an arriving SimpleACK, ComplexACK, Error, Reject
   or Abort by invoke ID, source path and service choice. Frames that do not
   match are dropped and reported as diagnostics; they never complete a
   transaction. A segmented ComplexACK is reassembled by the receive loop,
   which sends the SegmentACKs, before the transaction completes.
4. On an APDU timeout the request is retransmitted if the service is safe to
   repeat and retries remain. An invoke ID released after a request went out is
   quarantined for one APDU
   timeout so a late answer cannot be taken for the answer to a new request.

Retransmission, the outcome-unknown rule for writes and the operation-class
opt-ins are data in one table, the confirmed-service policy registry
(`client/service_policy.go`); the typed helpers do not decide them one by one.

### What runs on the receive loop

Decoding, transaction completion, the SimpleACK for a confirmed notification
(without an `Authorizer`), SegmentACKs, and registry and route-cache updates
run on the receive loop; none of the application's code does. The handlers,
the diagnostic function, the logger and the observer are queued without
waiting and run on goroutines of their own, one at a time per queue, in the
order they were queued. With an `Authorizer` the indications it decides are
queued for it, and what the client does with an allowed one (the SimpleACK,
the registry or route-cache update, the delivery) follows the decision on
that goroutine, in arrival order. A slow callback delays only what is queued
behind it, never the answers the client waits for, and may call the Client.

The client answers confirmed requests only for the notification services it
consumes (COV, COV-multiple, event, audit). Any other confirmed request gets a
Reject (unrecognized-service), a segmented one an Abort
(segmentation-not-supported), and a request in transit to another network is
ignored: the client is neither a server nor a router.

### State and bounds

| State | Bound |
|---|---|
| Pending transactions | 255 (invoke-ID space) |
| Device observations (I-Am) | `RegistryOptions`: 4096 entries, 8 paths per instance, 30 min TTL |
| Object observations (I-Have) | same options |
| Routes | 8 next hops per network, 256 in total, 10 min TTL |
| Reassembly | `DecodeLimits.MaxSegments`, `MaxReassembledAPDU` |
| COV and event queues | per-subscription / per-stream buffer; overflow drops and sets `Gap` |

Nothing a peer sends can grow client memory beyond these bounds.

## Server runtime

One `server.Server` serves one `object.Device` on one BACnet/IP endpoint (a
UDP socket or an injected `bip.Transport`). A process can run a client and a
server on separate ports.

```text
 UDP ──► Transport ──► receive loop: bvlc.Parse ─► npdu.Parse ─► apdu.Parse
                          │            │
                          │         link goroutine (bounded queue): BBMD
                          │         functions, Authorizer of BVLC and network
                          │         layer messages, route decision
                          ├─► responder: duplicates, segment reassembly,
                          │   SegmentACKs, Reject / Abort without a handler
                          │        │ complete request
                          │        ▼
                          │   bounded queue ─► workers ─► handler ─► object.Device
                          │                                   │
                          │                       reply (segmented when needed)
                          ├─► requester: answers to the server's own requests
                          └─► SegmentACK / Abort for a segmented reply in flight

 object changes ─► COV engine (one goroutine per active notification run)
                ─► event engine ─► Notification Class routing ─► notifications

 facts, BBMD facts ─► bounded queue ─► delivery goroutine ─► observer, BBMD Observe
 diagnostics       ─► bounded queue ─► delivery goroutine ─► diagnostic function, logger handler
 created objects   ─► bounded queue ─► delivery goroutine ─► Hooks.AfterCreate
```

### Server goroutines

| Goroutine | Started by | Ends |
|---|---|---|
| Receive loop | `New` | `Close` |
| Link goroutine, queue 64: the BBMD, the `Authorizer` of BVLC functions and network layer messages, the route decision | `New`, with any of them | `Close` |
| Workers (`WithWorkers`, default 4, queue 64) | `New` | `Close` |
| Housekeeping: one `Poll` pass (Trend Log polling and the other objects' `Poll`) per tick the timekeeping goroutine hands it; it runs none of the application's code itself | `New` | `Close` |
| `Poll` runner: the `Poll` calls of a pass, one at a time, each waited for up to `PollBound`, when its context ends; at the bound housekeeping leaves the runner to that call (it ends once the call returns), marks the object busy and starts another runner | housekeeping | `Close`, or the call it was left to returns |
| Timekeeping (expiry), every second: COV and DCC expiry, stale reassemblies, the event tick (time delays), the link share's refusal count, then the tick for housekeeping; a tick that finds the previous `Poll` pass running is skipped and counted (`TicksSkipped`). It runs none of the application's code | `New` | `Close` |
| Delivery of facts, queue `ObservationQueue` (256) and `PasswordFactQueue` (32): the observer, a BBMD's `Observe`, one at a time, in the order queued; what does not fit is dropped and counted | `New`, with either | `Close`, after the queue is delivered or the close timeout passed |
| Delivery of diagnostics, queue `ObservationQueue` (256): the diagnostic function, the logger's handler, in the same way | `New`, with either | the same |
| Object call: one call into an object that runs the application's code, waited for up to the request's deadline and 100 ms; at most 256 run past it | a worker, a COV notification run, the event engine | the call returns |
| BBMD call: one `HandleBVLC` or `LocalBroadcast`, waited for up to the APDU timeout and 100 ms; past it at most 64 `HandleBVLC` run, one per source, and no further `LocalBroadcast` starts | the link goroutine; for `LocalBroadcast` whoever sends a broadcast (a worker, the event engine, the link goroutine, the caller of `IAm`) | the call returns |
| Change delivery, one per function of `Device.Observe`, queue `object.ChangeQueue` (256) | an object change | its queue is empty (it belongs to the Device, not the server) |
| Event engine: detection of package `object`'s types, and the reporting of every transition | `New` | `Close` |
| Event evaluation: `EvaluateEvents` of the application's types, through a runner bounded by `EvaluationBound`, as the `Poll` runner; at most `EvaluationBound` a pass | `New` | `Close` |
| COV notification run, one per subscription with pending changes | an object change | nothing left to send, or `Close` |
| Confirmed event notification, one per confirmed recipient | a transition | answer, timeout, or `Close` |

`Close` cancels the server's context, closes the transport and waits for all
of them, up to the close timeout (`WithCloseTimeout`) for those that run the
application's code; code still running then is abandoned and counted
(`Abandoned`). The transport's `Close` is bounded in the same way. The
delivery goroutines are waited for last, within the same bound: what is still queued then is dropped and counted
(`ObservationsDropped`). Every confirmed request runs on a worker, read-only ones included;
the receive loop only parses, classifies, and answers what needs no handler.
When the queue is full a confirmed request is answered with Abort
(out-of-resources) and an unconfirmed one dropped.

Objects are safe for concurrent use: a `Device` and its objects are read by
workers and written by the application at the same time. Object changes are
reported to the COV and event engines after the object's lock is released,
and queued for the application's functions (`Device.Observe`). The application's `Property.Get` and `Set` functions run without
the object's lock; one `Set` of an object runs at a time, and a write that
meets it is refused with device/busy instead of waiting.

### Server state and bounds

| State | Bound |
|---|---|
| Worker queue | `WithWorkers` queue length |
| Responder transactions | one per (requester, invoke ID); reassembly ends after twice the segment timeout without a segment |
| Reassembly | `WithSegmentation` segments and `DecodeLimits.MaxReassembledAPDU`; `WithSegmentLimits` reassemblies (64, 16 per origin) and buffered octets (4 MiB) |
| Segmented replies | `WithSegmentLimits` replies (32, 8 per origin); each on its own goroutine with an overall deadline, so it never holds a worker |
| Reply construction | The requester's reply budget; ReadPropertyMultiple, Active_COV_Subscriptions and GetEventInformation stop once it is exceeded |
| COV subscriptions | `WithCOVLimits`, default 256 |
| COV monitored references | `WithCOVReferenceLimit`, default 4096 in total; one SubscribeCOVPropertyMultiple at most what fits one notification |
| Device bindings for event recipients (from I-Am) | `WithRecipientLimits`, default 256 |
| Checks of forwarded I-Ams of event recipients | `WithRecipientLimits` addresses, default 256, waiting or asked; 16 asked at once |
| Router table (remote networks of event recipients) | `WithRecipientLimits`, default 64 |
| The server's confirmed requests waiting per destination | `WithRecipientLimits`, default 8 |
| Objects | `DeviceConfig.MaxObjects`, default 65535 |
| BBMD foreign devices | `bbmd.Config.MaxForeignDevices`, default 128; of one address `MaxForeignDevicesPerAddress`, no limit by default |

### BACnet/SC goroutines

| Goroutine | Started by | Runs the application's code | Ends |
|---|---|---|---|
| Node: hub connector | `NewNode` | the `Dialer` (on the connector), `VerifyOptions.Revoked` (on a goroutine of its own while the connector waits) | `Close` |
| Node: per connection reader, heartbeat, writer | an admitted connection | the `Conn`'s methods only | the connection's end |
| Hub: accept loop | `NewHub` | the `Acceptor`'s `Accept` only | `Close` |
| Hub: per connection serve, reader, idle timer, writer | an accepted connection | the `Conn`'s methods; `VerifyOptions.Revoked` and `Admit` on a goroutine of their own while serve waits (`Admit` up to `ConnectWait`) | the connection's end |
| Node or hub: observer delivery, queue 256 | `NewNode`, `NewHub`, with an `Observer` | the `Observer`, one fact at a time, in order | `Close`, once what was queued before it is delivered |

No goroutine but the delivery goroutine runs the `Observer`: the others
queue a fact and go on; a fact that does not fit is dropped and counted
(`ObservationsDropped`, `Fact.LostBefore`). `Close` waits for the others,
then for the delivery of what they queued, and the hub's for its
`Acceptor`'s `Close` meanwhile, all within `DisconnectWait` plus
`CloseTimeout`; code still running then is abandoned and counted
(`Abandoned`), and the facts not delivered are counted as discarded.

## Byte ownership

| Layer | Rule |
|-------|------|
| Parse input | Caller owns the datagram buffer |
| Parsed payload slices | May alias input until the next reuse of that buffer |
| Long-lived `ApplicationValue` | Must `Clone()` |
| Encode `Append*` | Appends to caller-owned `dst`; does not retain `dst` |
| Client outbound APDU | Copied into the transaction table |

See also [API.md](API.md#byte-ownership).

## Why `bip.Endpoint` is not root

Root addresses stay data-link neutral (`Address` + `MAC`). Concrete BACnet/IP
UDP endpoints live in `bip` so future MS/TP and IPv6 modules can attach
without forcing IP types into every leaf API. BACnet/SC (`sc`) implements
`bip.Transport` and carries a VMAC in a `bip.Endpoint` (`sc.VMAC.Endpoint`),
so the client and the server run over it unchanged.
