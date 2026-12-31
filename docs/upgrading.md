# Upgrading go-bacnet

What an application changes when it moves to a release with `### Breaking`
notes in [RELEASE.md](../RELEASE.md). Releases without such notes need no
change.

## v0.27.0 to v0.28.0

### The client's `InvokeConfirmed`

- DeviceCommunicationControl and ReinitializeDevice through the raw call
  need `WithDeviceManagementEnabled(DeviceManagementConfirm)`, as the typed
  helpers do.
- It repeats an unanswered request only when the service's
  `ConfirmedServicePolicy` says `RetransmitSafe` and `SideEffecting` is not
  set. Any other is sent once, also with `RetransmitEnabled`: that is the
  zero value, so the library cannot tell it from a policy left out. To
  repeat such a request, for instance one of a service outside the registry
  that you know to be safe, call again. Names and numbers of
  `RetransmitEnabled` and `RetransmitDisabled` are unchanged.
- Such a request now waits one APDU timeout, not one for each repetition
  (3 s instead of 12 s with the defaults). Raise it with
  `WithTransactionOptions` for a slow device. The segments of a
  long request or answer have their own timeout.

### More failures of writes are `OutcomeUnknownError`

- `WriteBroadcastDistributionTable` and `DeleteForeignDeviceTableEntry` that
  fail after sending, and every state-changing request that gets a positive
  answer it cannot use or an Abort. Test for the cause with `errors.Is` and
  `errors.As`, not `==` or a type assertion, and read the value or table back
  before you repeat the operation.
- Code that took an `*bacnet.AbortError` of a write for a refusal: test for
  `*bacnet.OutcomeUnknownError` first.
- Give the two table writes a context of more than four APDU timeouts: after
  a write or registration that the BBMD did not answer, the next one waits.
  Other table calls get `ErrBusy` meanwhile, as they do during any table call.

### `DeleteForeignDeviceTableEntry` needs the opt-in

- Create the client with
  `WithNetworkManagementEnabled(NetworkManagementConfirm)`, as for
  `WriteBroadcastDistributionTable`. Without it the call returns
  `client.ErrNetworkManagementDisabled` and nothing is sent.

### BACnet/SC limits and waits

- A hub function no longer forwards a message to a node whose declared
  Max-BVLC-Length it exceeds. Declare what the node accepts
  (`NodeConfig.MaxBVLCLength`).
- `sc.Node.Send` returns `sc.ErrTooLong` for a message longer than the hub
  declared. Test for it with `errors.Is`.
- After a lost failover hub connection a node waits the reconnect timeout
  (`NodeConfig.Reconnect`) before it dials again.

### `Device.Remove` and `Device.Detach` end COV subscriptions

The COV subscriptions on an object end when it leaves the Device, as with DeleteObject. An object added later under the same identifier starts without any.

- Change an object in place where that is possible (`Device.Rename`, the object's setters) instead of removing and adding it.
- Subscribers get no notification that their subscription ended. Those that renew subscribe again by that; tell those with a subscription without lifetime in another way.

### With `WithRouteDecision`, device recipients need an allowed route

A device recipient on a remote network is reached through the router the table has for that network, no longer through the node its I-Am came from.

- Allow the router of every network with a device recipient.
- A confirmed notification without an allowed route is skipped and not sent later; the diagnostic is `event`, "event recipient network has no known router". An unconfirmed one is broadcast locally.
- With more than 64 remote networks, raise `RecipientLimits.Routes` (`WithRecipientLimits`).

### The BBMD holds back repeated broadcasts from foreign devices

What a peer BBMD forwards reaches the foreign devices by one way, and at most
8 equal copies in the 10 seconds from the first ([Broadcast suppression](SERVER_SUPPORT.md#broadcast-suppression)).

- Nothing to change where no sender behind another BBMD repeats the same
  broadcast more often than that. Give one that does a longer interval.
- A registration from a broadcast address that reaches the BBMD or a peer is
  refused. Register from the unicast address of the device.

## v0.26.0 to v0.27.0

### Calls into an application's own BBMD are bounded

This concerns only applications that pass their own `server.BBMD` to
`WithBBMD`. `bbmd.BBMD` needs no change.

The context of `HandleBVLC` now ends at the APDU timeout and when the call
returns; up to v0.26.0 it ended at `Close`. The server goes on 100 ms after
the timeout: the message is then dropped, or answered with its NAK, and the
call's `send` returns an error that matches `context.DeadlineExceeded`.
Until the call returns, `HandleBVLC` is not called for the same source.

A BBMD that asks another service or writes to storage answers from memory,
or does that work on a goroutine of its own. Such a goroutine takes a
context of its own, not the call's:

```go
// Before: the context lasted until Close.
go func() { b.store(ctx, from); _ = send(ctx, ack) }()

// After: the call's context ends when HandleBVLC returns.
go func() {
	ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	defer cancel()
	b.store(ctx, from)
	_ = send(ctx, ack)
}()
```

`HandleBVLC` may now run for one source while an earlier call for another
has not returned: guard the BBMD's state with a lock, and do not hold that
lock while waiting.

`LocalBroadcast` is called after the server sent the broadcast on the local
network, not before, and is bounded in the same way.

## v0.25.0 to v0.26.0

### Facts and diagnostics have a queue and a goroutine each

The server's observer (with a BBMD's `Observe`) and the client's observer
of `FactDecided` run on a delivery goroutine of their own, apart from the
diagnostic function and the logger's handler. The two may run at the same
time, and a fact and a diagnostic about the same event arrive in no set
order.

- Guard state that the observer and the diagnostic function share:

```go
var mu sync.Mutex
srv, err := server.New(dev,
	server.WithObserver(func(f server.Fact) { mu.Lock(); defer mu.Unlock(); audit.fact(f) }),
	server.WithDiagnosticFunc(func(d server.Diagnostic) { mu.Lock(); defer mu.Unlock(); audit.diagnostic(d) }),
)
```

  With one lock for both, a function that blocks while it holds the lock
  stops the other again: hold it only to append to a buffer.
- `LostBefore` counts what its own queue dropped. Watch `FactsDropped()` for
  facts; `ObservationsDropped()` remains the sum.

### Calls into the application's objects are bounded by the request's deadline

A method of an object of the application's own type, and a `Property`'s
`Get`, `Set`, `GetContext` or `SetContext`, that has not returned 100 ms
after the request's deadline fails the request with
device/operational-problem. Until it returns, the same source's requests
about that object are answered with device/busy.

A function that reads a slow device answers from what it already holds, or
watches its context:

```go
// Before: waits for the device for as long as it takes.
Get: func() bacnet.ApplicationValue { return plc.Read(addr) },

// After: a goroutine of the application polls the device.
Get: func() bacnet.ApplicationValue { return cache.Last(addr) },
```

A `Set` that returns late has done what it did although the requester got an
error. Use `SetContext`, and do not start the write once the context has
ended. `Server.ObjectCallsOverrun()` and `Server.ObjectCallsSkipped()` show
when it happens. GetAlarmSummary, GetEnrollmentSummary and
GetEventInformation fail while an object does not give its status, rather
than answer without it.

A COV notification waits for an object that did not answer: the server reads
it again once the call returned, and at growing intervals, at most a minute
apart, while it goes on taking too long. SubscribeCOVProperty fails when the
object's Status_Flags cannot be read in time.

An application that itself calls the methods of such an object (not through
the server) sees no change.

### The functions of `Device.Observe` run on goroutines of their own

`Device.Observe`'s function no longer runs before `SetPresentValue`, `Add`,
`Remove` or a write returns, and what it reads of the object may be newer
than the change it is told about. Up to `object.ChangeQueue` (256) changes
wait for each function; watch `Device.ChangesDropped()`. Code that relied
on the function having run when the call returned waits for it:

```go
seen := make(chan object.Change, 1)
cancel := dev.Observe(func(c object.Change) { select { case seen <- c: default: } })
defer cancel()
err := av.SetPresentValue(bacnet.RealValue(22))
<-seen
```

### `Close` does not wait for a transport's `Close` past its bound

`Server.Close` and `Client.Close` return an error that matches
`context.DeadlineExceeded` when the transport's `Close` did not return
within the close timeout (5 s), and `sc.Hub.Close` when its `Acceptor`'s did
not within `DisconnectWait` plus `CloseTimeout`. The transport goes on
closing by itself.

A BACnet/SC node given as the transport waits up to 15 s by default for a
hub that does not answer its Disconnect-Request. To wait for it, raise the
bound:

```go
srv, err := server.New(dev, server.WithTransport(node),
	server.WithCloseTimeout(sc.DefaultDisconnectWait+sc.DefaultCloseTimeout))
```

### The context of a `Poll` ends at `PollBound`

A `Poller`'s context, and that of the `BeforeWrite` hook of a Schedule's
write, now ends after one second, whether or not the `Poll` has returned: a
goroutine it started may use the context until then. A write the hook allows later is not made,
and is not repeated.

## v0.24.0 to v0.25.0

### `WithSourceWorkers` is capped at all workers but one

One source's requests run on at most `workers-1` workers, and on at least
one. In v0.24.0, `WithSourceWorkers(n)` with `n` at or above the number of
workers let one source take every worker, as in v0.23.0. Now at least one
worker always stays for the other sources, so a source whose hooks or
decisions are slow cannot delay every other source's requests to their
deadline. There is no option to take every worker any more.

With a single worker (`WithWorkers(1, queue)`) the share is 1, and that worker
serves the sources in turn: another source's request waits for the request
that runs and one more of each source whose turn came first, not behind one
source's whole queue.

An application that set `WithSourceWorkers` to the number of workers so that
one source, such as a gateway, could run that many requests at once adds one
worker:

```go
srv, err := server.New(dev,
	server.WithWorkers(17, 64),
	server.WithSourceWorkers(16), // 16 for the gateway, 1 left for the others
)
```

### The client's `Authorizer` is bounded by the indication's deadline

The client waits for a decision for 100 ms past its context's deadline at
most. That deadline is the APDU timeout from the indication's arrival. A
decision that has not returned by then refuses its indication
(`ErrDecisionTimeout`). Until it returns, every indication is refused
without asking (`ErrDecisionBusy`).

An `Authorizer` that consults a slow source should answer from what it
already holds, or watch `ctx` and return when it ends; its refusal is then
`ErrLateDecision`. `Client.DecisionsOverrun` and `Client.DecisionsSkipped`
count the decisions that did not return and the indications refused
meanwhile.

### BACnet/SC: the Dialer, the Conn and `Revoked` are bounded by `ConnectWait`

A node opens and verifies a hub connection within `ConnectWait`, plus 100 ms
for code that watches its context. The hub verifies a connection after the
handshake within the same bound. Code that has not returned by then refuses
the connection, and is counted in `Abandoned` until it returns. While such
code of the node still runs, the node opens no connection
(`ErrConnectorBusy`).

A Dialer or Conn should watch the context it is given. `VerifyOptions.Revoked`
should answer from what the application already knows, not by fetching.

### `Close` from a callback abandons the callbacks at once

`Close` called from the application's code that a server, client, node or hub
runs abandons that code at once and returns. It no longer waits for the
other goroutines, and the facts and diagnostics still queued are not
delivered.

An application that needs them delivered calls `Close` from a goroutine of
its own:

```go
cfg.Observer = func(f sc.Fact) {
	if f.Kind == sc.FactClosed {
		go node.Close() // not from the callback: Close waits within its bound
	}
}
```

## v0.23.0 to v0.24.0

### One source's requests run on an eighth of the workers at most

A worker takes a source's request only while fewer than
`max(1, workers/8)` of that source's requests run: one of the default 4
workers. A source is the datagram sender's IPv4 address, whatever the port,
or its IPv6 /64. The source's other requests wait in the queue.

A client that sends several requests at once from one address now has them
run one after the other. This includes a router, or the nodes behind one
NAT address. To let one source use more workers, raise the share with
`WithSourceWorkers`:

```go
srv, err := server.New(dev,
	server.WithWorkers(16, 64),
	server.WithSourceWorkers(4), // one source runs on 4 of the 16 workers at most
)
```

From v0.25.0, `WithSourceWorkers` is capped at all workers but one. In
v0.24.0 a value of the number of workers let one source take every worker,
as in v0.23.0; see [v0.24.0 to v0.25.0](#v0240-to-v0250).

### Hooks and decisions are bounded by the request's deadline

A hook, the `Authorizer` or a route decision that has not returned by the
request's deadline, plus 100 ms, refuses its request:

- a hook with services/service-request-denied;
- a decision with an error that matches `ErrLateDecision`.

Until that call returns, the requests of its source are refused without
calling the application's code. `Server.Abandoned` counts such calls until
they return.

Code that watches its context and returns once it ends needs no change.
Code that takes longer than the request's deadline either needs a longer
APDU timeout (`WithTransactionOptions`, which also sets the Device's
APDU_Timeout) or must return earlier.

## v0.22.0 to v0.23.0

### `bbmd.Config.Now` is removed

Drop the field; a BBMD keeps time with `time.Now`.

### The observation callbacks run on a goroutine of their own

The server's observer, diagnostic function and logger handler, a BBMD's
`Observe`, the client's observer, diagnostic function, logger handler,
EventNotification and Who-Am-I handlers and `Authorizer`, and the
BACnet/SC node's and hub's `Observer` are called from bounded queues, one
call at a time, in order, after the library's goroutine went on.

- Code that reads, once a call returned, state its observer records may
  find it not yet recorded. For a BACnet/SC node's hub connection, read
  `Node.Connection()` once `WaitConnected` returned instead of the
  `FactAdmitted` the observer receives. A client's `FactSendRefused` is
  still delivered before the refused call returns.
- What does not fit a queue is dropped and counted: watch
  `ObservationsDropped()` and the `LostBefore` of the next fact or
  diagnostic. A server password check whose `FactPassword` was dropped
  fails, so a lockout built on the facts misses no check.
- A client `Authorizer` that takes long now delays only the indications
  queued behind it, up to 64; the next is refused with
  `ErrDecisionQueueFull`.

### `HubConfig.Admit` is bounded by `ConnectWait`

An `Admit` that needs longer than `ConnectWait` (10 s by default) refuses
the connection: raise `ConnectWait`, or answer from data the application
holds already.

### `EvaluateEvents` of the application's types runs apart, bounded

An `EvaluateEvents` of an object of the application's own type runs on a
goroutine of its own, at the same time as the library's objects'
detection, and is waited for up to `server.EvaluationBound` (1 s). Keep it
short, and guard state it shares with other objects with a lock.
`EvaluationsOverrun()`, `EvaluationsSkipped()` and `EvaluationsDeferred()`
show when it takes too long.

### An object's `Poll` is waited for up to `server.PollBound`

A `Poll` (or a Schedule's `BeforeWrite`) that takes longer than a second
is left to run; its object gets no tick until it returned, and other
objects' `Poll` may run meanwhile. Keep `Poll` short, and guard state that
several objects' `Poll` share with a lock. `PollsOverrun()`,
`PollsSkipped()` and `TicksSkipped()` show when it happens.

## v0.21.1 to v0.22.0

### `Close` waits for the application's code up to a bound

`server.Server.Close`, `client.Client.Close`, `sc.Node.Close` and
`sc.Hub.Close` no longer wait without a bound for the application's code
that does not return. Each waits up to its close timeout (5 s by default;
for the node and hub, after their `DisconnectWait`), then returns and
counts what it left running in `Abandoned()`.

- Code that needs longer at `Close` sets a longer bound:
  `server.WithCloseTimeout(30*time.Second)`,
  `client.WithCloseTimeout(30*time.Second)`,
  `sc.NodeConfig{…, CloseTimeout: 30 * time.Second}`.
- After `Close`, `Abandoned().Running` other than zero says that some of
  the application's code still runs; it ends when that code returns, and
  the server, client, node or hub no longer depends on it. What it allows
  then is not applied, and nothing is sent for it.
- A client whose shutdown must deliver a long event dispatcher queue sets
  a close timeout that covers it; what is still queued at the bound is
  discarded and counted (`Abandoned().Discarded`).
- Code that started `Client.Close` on another goroutine to avoid a hang
  in a callback may call it directly now.

### `object.Base` does not call `Property` functions with an ended context

A property's `Get`, `Set`, `GetContext` and `SetContext` are not called
when the context of the read or write has already ended; the read or
write fails with the context's error. An application that reads or writes
its own objects passes a context that is still live, such as
`context.Background()`.

## scws v0.5.0 to v0.6.0

The `scws` module's release has notes of its own:
[scws/RELEASE.md](../scws/RELEASE.md#v060). A hub whose nodes connect
through one address (a NAT, a proxy), more than 8 of them at the same
moment, sets `scws.Listener.MaxHandshakesPerSource`; one that read
`scws.Stats.Opening` to see goroutines held in a TLS callback reads
`scws.Stats.Overdue` as well.

## v0.20.0 to v0.21.0

### The application's `Property.Get` and `Set` run without the object's lock

A `Property` defined with `object.Base.Define` that has a `Get` or `Set`
function no longer runs it under the object's lock.

- A `Get` that reads state its object's other code also changes guards that
  state itself (a mutex of its own, an atomic value), since a write of the
  object may run at the same time.
- A `Set` runs alongside reads of its object and the library's writes of it
  (properties without a `Set`). One `Set` of an object runs at a time: a
  write to another property with a `Set` of the same object, while one
  runs, gets `object.ErrBusy`, which a peer receives as an Error PDU
  device/busy and may retry. An application that writes such properties
  itself, through `WriteProperty`, handles `ErrBusy` the same way.
- A `Get` or `Set` may now call its own object (`ReadProperty`,
  `WriteProperty`, `Update`, `View`), any other object and `Server.Close`.
  The function given to `Update` or `View` still runs under the object's
  lock and still must not.
- To end with the request, use `GetContext` and `SetContext` instead: they
  get the context of the read or write, which ends at the request's APDU
  timeout and when the server closes.

The properties of the library's own objects keep running under the lock;
nothing changes for an application that uses them only.

### The link-layer decisions run on a link goroutine

With `WithBBMD`, `WithAuthorizer` or `WithRouteDecision`, the BBMD's
`HandleBVLC`, the `Authorizer` of a BVLC function (`RequestBVLC`) or an
I-Am-Router-To-Network (`RequestNetwork`) and the route decision
(`RequestRoute`) run on one link goroutine, not on the receive loop.

- They run in the order their datagrams arrived, but no longer before the
  datagrams that arrived after them on the receive loop: a unicast request
  may be served before an earlier broadcast that the BBMD delivers, and a
  route is recorded after the request that revealed it was served.
- A decision that waits holds only the link-layer work behind it. With the
  link goroutine held and 64 datagrams' work queued, the next is refused
  at once: a BVLC function that has a NAK is answered with it, a broadcast
  for the BBMD, an I-Am-Router-To-Network or a route is dropped. Each is a
  `queue_drop` diagnostic and a `FactLimit` whose error is
  `server.ErrLinkBusy`; an observer that switches on the errors of
  `FactLimit` adds that case.
- `bbmd.Config.Observe` is called on the link goroutine.
- From v0.21.1 one source, the datagrams of one IPv4 address whatever
  their port, holds at most 8 of the 64 places, queued or running. Its
  next such work is refused the same way while other sources' work is
  still queued; the refusal is counted and reported once a second as one
  `queue_drop` diagnostic, not as a `FactLimit`. A peer BBMD that forwards
  the broadcasts of a whole network comes from one address: while a
  decision waits, its ninth queued broadcast is dropped where v0.21.0
  queued up to 64.

### `scws` v0.5.0

The `scws` module's release has notes of its own:
[scws/RELEASE.md](../scws/RELEASE.md#v050).
