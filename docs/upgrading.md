# Upgrading go-bacnet

What an application changes when it moves to a release with `### Breaking`
notes in [RELEASE.md](../RELEASE.md). Releases without such notes need no
change.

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

### `scws` v0.5.0

The `scws` module's release has notes of its own:
[scws/RELEASE.md](../scws/RELEASE.md#v050).
