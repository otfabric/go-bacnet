# Observability

`go-bacnet` is silent by default. It never writes to `log.Default`,
`slog.Default`, stdout or stderr. Two opt-in hooks expose what the client sees
on the network beyond the results of your own calls.

| Hook | Use it for |
|---|---|
| `client.WithLogger(*slog.Logger)` | Operational logging |
| `client.WithDiagnosticFunc(func(client.Diagnostic))` | Counters, tests, custom routing of diagnostics |

Both may be set; each diagnostic then goes to both. There is no metrics
interface: count diagnostics by `Kind` in a `WithDiagnosticFunc` callback if
you need counters.

## What is reported

A diagnostic is something the client noticed that no caller is waiting for: a
frame it dropped, a route that changed, a registration that failed, a
notification it could not queue. Errors of your own requests are *returned*,
not logged.

```go
type Diagnostic struct {
    Kind    string         // stable, bounded set (below)
    Message string
    Fields  map[string]any // small, per-kind; may be nil
    LostBefore uint64      // dropped just before this one (Callback rules)
}
```

| Kind | Log level | Reported when |
|---|---|---|
| `transport` | Warn | The socket failed to receive; the client retries with backoff (5 ms doubling to 500 ms) |
| `foreign_device` | Warn | Registration with the BBMD failed or was refused (with `failure`, `attempts`, `retry_in`, and `valid_for` while the registration still holds), expired, or recovered after failures; a Distribute-Broadcast-To-Network-NAK made the client register again; a BVLC-Result or Forwarded-NPDU came from a peer that is not the BBMD; a local Original-Broadcast-NPDU was dropped (a foreign device does not execute one, IC 135-2024-8) |
| `queue_drop` | Warn | A COV notification was dropped because the subscription's event buffer was full; an EventNotification, Who-Am-I or unsubscribed COV handler call was dropped because the handler queue was full or the client closed ("… handler call dropped"; field `dropped_total`); an indication was refused without asking the `Authorizer` because 64 were waiting for a decision ("indication refused: too many waiting for a decision"; fields `id`, `kind`, `service`, `message`) |
| `registry_eviction` | Warn | A device or object observation was evicted (TTL, per-instance path limit, global limit) |
| `duplicate_device_instance` | Warn | The same device instance announced itself from a second address |
| `router` | Info | I-Am-Router-To-Network, Router-Busy/Available, Reject-Message-To-Network and other network-layer messages |
| `malformed` | Debug | A datagram failed BVLC, NPDU, APDU or service decoding and was dropped |
| `unknown_invoke_id` | Debug | A response matched no pending transaction (late answer, or not for this client) |
| `wrong_source` | Debug | A response carried a pending invoke ID but came from another address than the request went to |
| `wrong_service` | Debug | A response carried a pending invoke ID with a different service choice |
| `unexpected_apdu` | Debug | A PDU the client does not handle; a confirmed request it rejected or aborted; a failed SegmentACK/Abort/Reject send; an event, Who-Am-I or unsubscribed COV handler panic; event-dispatcher overflow |
| `bvlc` | Debug | An ignored BVLC function, an unsolicited BVLC management response, a non-IPv4 endpoint |
| `cov` | Debug | The SimpleACK for a confirmed COV notification could not be sent |
| `event` | Debug | The SimpleACK for a confirmed event or audit notification could not be sent |
| `transaction` | Debug | A retransmission could not be sent |
| `callback` | Error | The `Authorizer`, the observer (`WithObserver`) or the diagnostic function did not return normally (logged through the logger). Fields: `callback`, `value` (the panic value or `runtime.Goexit`), `stack` |

`Kind` values are stable within a major version and safe to use as a metric
label. `Message` and `Fields` are for humans and may change; do not parse
them. Do not use `Fields` values as metric labels: they include addresses and
instance numbers.

## Logging

```go
logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
c, err := client.New(client.WithLogger(logger.With("component", "bacnet")))
```

Each entry has the diagnostic's message, a `kind` attribute and the
diagnostic's fields as attributes. Levels follow the table: at `Info` you see
lost functionality and route changes; `Debug` adds every dropped frame, which
on a busy or hostile network is one entry per offending datagram. A nil logger
disables logging.

Entries below the handler's level are not built. The diagnostic itself is
created before the level is known, so a client without any hook still pays a
small allocation per *diagnosed* frame, never per normally processed frame.

## What is never logged

Diagnostics carry addresses, device instances, invoke IDs, service choices,
network numbers and error texts. They never carry property values, written
values, file data, the passwords of DeviceCommunicationControl and
ReinitializeDevice, or raw frames. There is no raw-frame hook; capture traffic
with a packet capture on UDP port 47808, which Wireshark dissects.

Error texts in a diagnostic can quote a decode failure such as an unexpected
tag number. They do not include the offending octets.

## Callback rules

The client runs none of the application's code on its receive loop or its
timers. `WithDiagnosticFunc` callbacks and `slog` handlers are queued without
waiting, in one queue of 256 entries, and delivered **on a goroutine of
their own, one at a time, in the order they were reported**. The
observer's `FactDecided` facts have a queue of 256 and a goroutine of their
own, with the same rules, so that no diagnostic delays a fact or takes its
place:

- a slow callback delays only what is queued behind it in its own queue, never a response the client is waiting for;
- what does not fit, or is reported once the client is closed, is dropped and counted: `Client.FactsDropped()` for the facts, `Client.ObservationsDropped()` for facts and diagnostics together, and the next one delivered carries the number dropped just before it (`Diagnostic.LostBefore`, `Fact.LostBefore`, a `lost_before` attribute on the log entry);
- the callback may call any method of the `Client`, one that waits for an answer included; `Client.Close` may be called from it: it waits for every goroutine of the client but the callback's own, up to `WithCloseTimeout`, and the entries still queued are delivered within that bound, the rest discarded and counted (`Client.Abandoned`).

Each call runs on a goroutine of its own, so a callback that panics or
calls `runtime.Goexit` ends neither the client's goroutine nor the process:
the diagnostic function's failure is logged as a `callback` diagnostic, the
logger handler's is dropped.

`WithEventNotificationHandler`, the Who-Am-I handler and the unsubscribed
COV handler share a second queue of 256 with the same rules
(`EventNotificationDelivery.LostBefore`, `WhoAmIDelivery.LostBefore`,
`UnsubscribedCOVDelivery.LostBefore`, and a `queue_drop` diagnostic for each call
dropped); the handler of `WithEventDispatcher` runs on its workers. A
failure of a handler is an `unexpected_apdu` diagnostic. For event handling
that takes time use `WithEventDispatcher` (bounded worker pool) or
`OpenEventStream` (bounded channel); see [API.md](API.md#event-delivery).

The client's `Authorizer` decides off the receive loop, from a queue of 64
indications; one that does not fit is refused without asking
(`ErrDecisionQueueFull`), reported as a `FactDecided` and a `queue_drop`
diagnostic ("indication refused: too many waiting for a decision").

## Signals that are results, not diagnostics

| Signal | Where |
|---|---|
| Dropped COV notifications | `SubscriptionEvent.Gap` on the next delivered event; state `Degraded` |
| Dropped EventNotifications in a stream | `EventStreamEvent.Gap` |
| Failed COV renewal | `SubscriptionEvent{State: SubscriptionDegraded, Err: …}` |
| Foreign-device registration state | `Client.ForeignDeviceRegistered()` |
| Known devices, objects and routes | `Client.Devices()`, `Objects()`, `Routes(network)` |

## Server

The server (package `server`) follows the same rules: silent by default,
`server.WithLogger` and `server.WithDiagnosticFunc(func(server.Diagnostic))`
with the same `Diagnostic` shape and the same `Kind` vocabulary. A request is
always answered on the network (ACK, Error, Reject or Abort) or dropped;
diagnostics report what no answer shows.

| Kind | Log level | Reported when |
|---|---|---|
| `transport` | Warn | The socket failed to receive (the server retries with backoff, 10 ms doubling to 1 s) or a send failed |
| `queue_drop` | Warn | A confirmed request was answered with Abort out-of-resources, or an unconfirmed one dropped, because every worker was busy and the queue full, or its source held its share of the queue (an eighth, once half of it is taken); a BVLC function answered with its NAK, or a broadcast for the BBMD, a network layer message or a route not acted on, because the link goroutine was busy and its queue full ("… dropped: link goroutine busy"); such link-layer work refused because its source held its share of that queue (8 places), counted on the receive loop and reported once a second by the expiry goroutine as one diagnostic ("link-layer work dropped: its source holds its share of the link goroutine's queue"; fields `dropped` since the last report, `total` since `New`, `share` and `last_source`, the source of the latest refusal as a prefix such as `192.0.2.7/32`), not as a `FactLimit`; a confirmed request was dropped unanswered because it waited in the queue for its whole APDU timeout ("confirmed request dropped: its APDU timeout passed in the queue") |
| `malformed` | Debug | A datagram failed BVLC, NPDU or APDU decoding and was dropped |
| `bvlc` | Debug | A datagram from a non-IPv4 node was discarded |
| `transaction` | Debug | A repeated request was dropped while executing; a segmented reply ended without completing (timeout, requester Abort, send failure); a hook returned after its request's deadline or after `Close`, and its result was discarded ("late result of a hook discarded"; fields `callback`, `reason` (`closed` or the context's error), `uncertain` (true when the hook's own action, a reinitialization, text message or private transfer, may have happened) and `request_id`) |
| `cov` | Debug | A COV notification could not be encoded, was larger than the maximum APDU and not sent, or a confirmed one failed |
| `event` | Debug | An event was not reported (no Notification Class; recipient not bound, with or without a new Who-Is; a forwarded I-Am of a recipient that no device confirmed, or that was not checked because too many wait; no router known for a remote-station recipient of a confirmed notification; confirmed notification to a broadcast recipient) or a confirmed notification failed, which includes one dropped because its destination already has eight (`WithRecipientLimits`) confirmed requests of the server waiting for an answer |
| `unknown_invoke_id` | Debug | An answer matched no pending request of the server (late or repeated, or not for this server) and was dropped |
| `wrong_source` | Debug | An answer with the invoke ID of a pending request came from another station than the request went to and was dropped |
| `wrong_service` | Debug | An ACK or Error for another service than the pending request of that invoke ID was dropped |
| `registry_eviction` | Warn | The address of an event recipient, or the route to a network, was dropped for a newer one because the table was full |
| `callback` | Error | Application code that the server called (a hook, an object, a BBMD, the `Authorizer`, the observer, the diagnostic function) did not return normally, or ended one of the server's goroutines with `runtime.Goexit`, which the server then replaced ("server goroutine replaced"); or a `Poll` did not return within `PollBound`, or an `EvaluateEvents` of an application's type within `EvaluationBound` ("Poller.Poll did not return within its bound: the object gets no call until it does", or the same with `EventReporter.EvaluateEvents`; fields `callback`, `object` and `overrun`, the totals counted by `PollsOverrun` and `EvaluationsOverrun`), or a tick of the objects' `Poll` was skipped because the previous pass had not ended ("objects' tick skipped: the previous Poll pass has not ended", field `skipped`, the total counted by `TicksSkipped`; once per run of skipped ticks); or a hook, the `Authorizer` or the route decision did not return by the request's deadline ("BeforeWrite did not return by the request's deadline: the server asks none of the application's code for its source until it does", fields `callback`, `overrun`, the total since `New`, `source`, the source as a prefix such as `192.0.2.7/32`, and `request_id`), or a call into an object did not return by the request's deadline (callback `object`, fields `object`, `source` and `overrun`, the total counted by `ObjectCallsOverrun`), or a BBMD's `HandleBVLC` or `LocalBroadcast` did not return by its deadline (callbacks `BBMD.HandleBVLC`, with the fields `function` and `source`, and `BBMD.LocalBroadcast`; `overrun` counts each), or BVLC messages were refused, or the server's own broadcasts not forwarded, while such a call had not returned (once a second, with the fields `skipped`, `total` and `last_source` below), or requests were refused without the application's code meanwhile, reported once a second by the expiry goroutine ("requests refused without the application's code: an earlier call for their source did not return by its deadline", fields `skipped` since the last report, `total` and `last_source`). Fields: `callback` (which call), `value` (what the code ended with: the panic value or `runtime.Goexit`), `stack` (the stack it ended on), and where known `service`, `from`, `object`, `to`, `kind` or `fact` |

The server's diagnostics do not follow the callback rules above. The
goroutine that notices the condition (the receive loop, the link goroutine,
a worker, housekeeping, expiry, the COV and event engines) queues it
without waiting, and the diagnostic function and the logger's handler run
on the server's **delivery goroutine of the diagnostics**, one diagnostic
at a time, in the order they were reported. A slow or blocked function or
handler delays only the diagnostics behind it: the server goes on
answering, and the facts for the observer (`WithObserver`) and a BBMD's
`Observe`, which have a queue and a goroutine of their own, are delivered
meanwhile. The queue holds `server.ObservationQueue` (256) diagnostics; one
that does not fit is dropped and counted (`Server.ObservationsDropped`),
and the next one delivered carries the number dropped just before it:
`Diagnostic.LostBefore` and the log attribute `lost_before` (present only
when not zero). The objects clients create go to `Hooks.AfterCreate` from a
third queue of the same size (`Server.CreationsDropped`,
`Creation.LostBefore`; [API.md](API.md#hooks)). `Close` delivers what is queued within
`WithCloseTimeout`; what is left then is dropped and counted in
`ObservationsDropped`, the call running then is abandoned and counted in
`Abandoned`, and anything reported after `Close` is dropped and counted.
The function may call `Server.Close` ([API.md](API.md#hooks)); nothing more
is delivered then. A function or a handler that does not return normally is
stopped by the server, which goes on; the function's failure is logged as a
`callback` diagnostic, the handler's is dropped. Fields carry addresses, invoke IDs, service choices, object
identifiers and error texts, never property values, file data or passwords.
The `value` and `stack` of a `callback` diagnostic come from the
application's own code and hold what that code put in them.

## Security-relevant facts

Diagnostics are for people; the facts below are typed values for an
application that builds audit records, monitoring or detection (OBS-R02,
OBS-R03). Each is opt-in, and with none configured the request path
allocates nothing more (`server.TestUnsetPathAllocations`, measured with
go1.27.4 at the same counts as v0.12.0).

| Where | Option | Facts | Key | Goroutine |
|---|---|---|---|---|
| server | `server.WithObserver(func(server.Fact))` | `FactDecided` (a decision of the `Authorizer` or of `WithRouteDecision`, with its error), `FactPassword` (a DeviceCommunicationControl or ReinitializeDevice password check, `ErrPasswordFailure` or nil), `FactMalformed` (a BVLC, NPDU or APDU header that did not decode), `FactLimit` (`ErrWorkersBusy`, `ErrLinkBusy`, `ErrSegmentLimit`, `ErrCOVLimit`) | `Request.ID`, and `Request.Requester` | the server's delivery goroutine of the facts (queued by the goroutine that detected it) |
| client | `client.WithObserver(func(client.Fact))` | `FactDecided` (a decision of the client's `Authorizer`), `FactSendRefused` (a request the allow-lists `WithAllowedConfirmedServices` and `WithAllowedUnconfirmedServices` refused, `ErrServiceNotAllowed`; nothing was sent) | `Indication.ID`, and its addresses; `Outbound` (service and destination) | the client's delivery goroutine of the facts (queued by the goroutine that detected it); for `FactSendRefused` a goroutine of its own, which the refused call waits for |
| sc | `sc.NodeConfig.Observer` | `FactAdmitted` (Connect-Accept received), `FactRefused` (a connection that ended before it, with why: transport, TLS state, subprotocol, NAK, connect wait), `FactClosed` (an admitted connection that ended, nil for a local disconnection), `FactVMAC` (a new VMAC after NODE_DUPLICATE_VMAC), `FactNAKReceived`, `FactNAKSent` (`*sc.NAKError`), `FactMalformed` (a BVLC-SC message that did not decode, an invalid originating VMAC, or a malformed Hello option in the Connect-Accept, which does not end the connection), `FactLimit` (`ErrQueueFull`, `ErrTooLong`) | `sc.ConnInfo.ID` in `Fact.Conn` (one per WebSocket connection, never reused while the node runs), the hub's verified certificate `sc.ConnInfo.PeerCertificate`, its claimed VMAC and Device UUID, and the capabilities of its Hello option (`PeerCapabilities`) | a goroutine of the node of its own, in order; the hub connector, the connection's reader, heartbeat and writer, and the caller of `Send` queue each fact without waiting (256 at most, of which `FactLimit`, `FactMalformed`, `FactNAKSent` and `FactNAKReceived` take 192 at most: a fact that does not fit is dropped, counted by `Node.ObservationsDropped`, and the next one carries `Fact.LostBefore`) |
| sc (hub) | `sc.HubConfig.Observer` | `FactDecided` (the answer of `HubConfig.Admit`, nil or `ErrRefused`), `FactAdmitted` (Connect-Accept queued), `FactRefused` (a connection that ended before it, with why: TLS state, subprotocol, connect wait, `ErrRefused`, a NAK for a duplicate or reserved VMAC), `FactClosed` (an admitted connection that ended: `ErrDisconnected`, `ErrHeartbeat` after the idle timeout, `ErrReplaced`, nil for the hub's own `Close`), `FactNAKReceived`, `FactNAKSent`, `FactMalformed` (with a malformed Hello option in the Connect-Request, which does not end the connection), `FactLimit` (`ErrTooManyConnections`, `ErrTooManyPerCertificate` (without `PeerCertificate` when the connection was refused before its verification), `ErrQueueFull` for a forwarded message dropped, `ErrTooLong` for a message longer than the Max-BVLC-Length of one or more receiving nodes: once per message, `Conn` is the connection it came from, the error's text names one of the nodes. It is no evidence that the sender misbehaves, since a node may declare any limit: do not block by it) | `sc.ConnInfo.ID` (one per accepted connection, never reused while the hub runs), the node's verified certificate, its claimed VMAC and Device UUID, the capabilities of its Hello option, and its remote address | a goroutine of the hub of its own, in order; the accept loop and the connection's goroutines queue each fact without waiting (as for the node; `Hub.ObservationsDropped`) |
| bbmd | `bbmd.Config.Observe` | `FactRegistered`, `FactRegistrationRefused` (with the reason), `FactDeleted` (by a peer's Delete-Foreign-Device-Table-Entry, `DeleteForeignDevice`, or `Configure` with a table that has the device as a BBMD), `FactExpired`, `FactDistributeRefused` (with the reason), and with `bbmd.Config.CheckRegistrations` `FactLoopSuspected`: a registration may lead back to a BBMD. It is a heuristic suspicion from answers nobody authenticates, no confirmed loop; alert an operator on it and end no registration automatically ([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md#suspected-loops)). None reported does not mean none there | the foreign device's address (`Entry`) and the sender (`From`) | the server's delivery goroutine of the facts (queued by the link goroutine, a worker or housekeeping), or the caller of `FDT` or `DeleteForeignDevice` |

- **Keys.** `server.Request.ID` is a number the server gives each request
  it asks about or executes, never twice while that `Server` runs; it
  joins the decision, the password check and the hooks and objects of the
  request (`server.RequestIDOf(ctx)`). A fact about input that is not yet
  a request (`FactMalformed`, a `FactLimit` before execution) has ID 0 and
  the addresses known. The invoke ID is the requester's and is reused, so
  it is no key. BACnet/IP has no connection or session: the addresses are
  the relationship there is, and none is authenticated (`Via` and
  `Immediate` are the datagram's source; `Endpoint`, `Source`, `Origin`
  and `Address` are claimed). `client.Indication.ID` is the client's
  number, never reused while the client runs. Do not use an ID or an
  address as a metric label.
- **Stages.** `FactDecided` is reported when the decision is made, before
  the request is carried out or answered: it is not "executed" and not
  "answered". `FactPassword` and `FactLimit` are reported when the server
  refuses or checks, before the answer is sent; a fact never says that the
  peer received the answer. A bbmd fact is queued after the table
  changed and before the BVLC-Result is sent. A client
  `FactSendRefused` is reported before the call returns, and nothing was
  sent. The library reports no
  fact of an answer written to the network: a failed send is a
  `transport` diagnostic.
- **Delivery.** Queued. The goroutine that detects a fact queues it
  without waiting, and a delivery goroutine of its own calls the observer
  one fact at a time, in the order they were queued: the server's (with a
  BBMD's `Observe`), the client's for `FactDecided`, and each BACnet/SC
  node's and hub's. Diagnostics and log entries are queued and delivered
  apart. No observer runs on a goroutine
  that reads, accepts, decides or keeps time, and a fact may arrive after
  the request it is about was answered. Each queue is bounded (256): a
  fact that does not fit is dropped and counted (`ObservationsDropped` of
  the `Server`, `Client`, `Node` and `Hub`), and the next one delivered
  says how many were dropped just before it (`LostBefore`). The facts of
  `bbmd.BBMD.FDT` and `DeleteForeignDevice`, and the client's
  `FactSendRefused` (on a goroutine of its own), are passed before the call
  returns; `FactSendRefused` is not delivered once `Close` has begun, and
  counts in `FactsDropped`.
- **Admission, saturation, delivery and shutdown** (OBS-R03).
  - *Admission.* A place in a facts' queue is taken by a fact only. In the
    server, `FactPassword` has `PasswordFactQueue` (32) places that no other
    fact takes, 4 for one source. In a BACnet/SC node or hub the facts that
    repeat with the messages of a peer (`FactLimit`, `FactMalformed`,
    `FactNAKSent`, `FactNAKReceived`) take 192 of the 256 places, so
    `FactDecided`, `FactAdmitted`, `FactRefused`, `FactClosed` and `FactVMAC`
    always have 64 left.
  - *Saturation.* The newest fact is dropped, never one that waits, and
    counted: `FactsDropped` (`Server`, `Client`), which counts facts only,
    `ObservationsDropped` (`Node`, `Hub`), and `LostBefore` in the next one.
    Any peer can cause facts, so a consumer that falls behind loses some:
    watch the counter.
  - *Delivery.* At most once, in order, one at a time. A diagnostic function
    or log handler that does not return delays no fact, and the observer no
    diagnostic.
  - *Shutdown.* `Close` delivers the facts queued before it, within its
    bound, also when the other consumer does not return; what is left is
    dropped and counted. A `Close` called from the application's code
    delivers nothing more.
- **The password check requires its fact.** This is deliberate: a check
  whose `FactPassword` cannot be queued fails whatever the password, so no
  check passes that the audit record misses. An observer that does not
  return therefore makes the server refuse DeviceCommunicationControl and
  ReinitializeDevice once those places are taken, until it returns, and one
  that is slow while they are taken; the checks of 8 source addresses, which
  over UDP can be forged, take them all. Other services go on. Diagnostics and their consumers have no part in it.
- **It changes nothing else.** The observer's return, a panic or
  `runtime.Goexit` in it (a `callback` diagnostic) and a change to its
  argument leave what the library does next as it was. A `Fact` holds no
  payload.
- **Configured means active.** The observers are explicit options or
  fields; a nil `server.WithObserver`, `client.WithObserver`,
  `server.WithAuthorizer` or `client.WithAuthorizer` is a configuration
  error, not a silent no-op. There are no optional interfaces found by type
  assertion.
- **The BACnet/SC node and hub function** have no logger and no
  diagnostics: their facts are all they report. A panic or
  `runtime.Goexit` in an observer is stopped and dropped. A nil `Observer`
  reports nothing, and a message then allocates one buffer each way in the
  node (`sc.TestAllocations`) and one buffer per forwarded message in the
  hub, plus the list of receivers for a broadcast (`sc.TestHubAllocations`). Facts carry the
  hub's certificate as a copy, never a key or a payload. A fact names the
  stage it saw: `FactNAKSent` is reported when the NAK is queued, not when
  it is written.
