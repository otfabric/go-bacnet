# Upgrading go-bacnet

What an application changes when it moves to a release with `### Breaking`
notes in [RELEASE.md](../RELEASE.md). Releases without such notes need no
change.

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
