# go-bacnet/scws Releases

## v0.1.0

**Date:** 2026-12-01
**Previous release:** none

Requires **Go 1.26+**, [go-bacnet v0.16.0](../RELEASE.md#v0160) and `github.com/coder/websocket` v1.8.15. The first release of the module.

### Added

- `scws.Dialer`, the secure WebSocket transport of BACnet/SC (AB.7) for `sc.Node`: TLS with the configuration `sc.TLSConfig` built, the WebSocket handshake offering one subprotocol (a server that selects another is refused with `sc.ErrSubprotocol`), binary messages only (`scws.ErrTextMessage`, status 1003), a read limit of the node's Max-BVLC-Length (status 1009), no proxy, redirect, HTTP/2 or compression. `Dial` does not outlast its context; the closing handshake is bounded by `Dialer.CloseTimeout` (`DefaultCloseTimeout`, 5 s).

### Tests

- Real TLS 1.3 and WebSocket on loopback: an exchange, text and oversized messages, refused subprotocols, a hub certificate from another CA, TLS 1.2, a redirect, a dial bounded by its context against a server that never answers, a bounded closing handshake, and an `sc.Node` connected through it to a scripted hub function. 100% statement coverage, `-race`.

---
