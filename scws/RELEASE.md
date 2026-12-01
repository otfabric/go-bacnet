# go-bacnet/scws Releases

## v0.3.0

**Date:** 2026-12-01
**Previous release:** v0.2.0

Requires **Go 1.26+**, [go-bacnet v0.18.0](../RELEASE.md#v0180) (was v0.17.0) and `github.com/coder/websocket` v1.8.15. No change to the API or the behaviour of package `scws`. The module gains the package `scws/interop`, which holds only a package comment: its BACnet/SC interop suite builds with `-tags=interop` alone, and it exports nothing. With go-bacnet v0.18.0, an `sc.Node` dialing through `scws.Dialer` and an `sc.Hub` on `scws.Listener` enforce the TLS V1.3 cipher suite application profile of AB.7.4 in `sc.TLSConfig` and record a peer's Hello header option as `sc.ConnInfo.PeerCapabilities`; see that release's notes.

### Tests

- The BACnet/SC interop suite (`scws/interop`, bacnet-interop v0.17.0, bacnet-stack 1.7.0) asserts in `sc.node-to-peer-hub.connect` and `sc.peer-device-to-consumer-hub.connect` that the peer, which sends no Hello option, has unknown capabilities at the node and at the hub (the fact and `Hub.Connections()`), with no malformed message. `scws/interop/results/pinned-v0.17.0.json` regenerated: 21 independent scenarios pass, 1 not covered (`sc.direct-connect`), the regression scenario passes.

---

## v0.2.0

**Date:** 2026-12-01
**Previous release:** v0.1.0

Requires **Go 1.26+**, [go-bacnet v0.17.0](../RELEASE.md#v0170) and `github.com/coder/websocket` v1.8.15. Adds the accepting side, for `sc.Hub`; the `Dialer` is unchanged.

### Added

- `scws.Listener`, an `sc.Listener`: TLS on a TCP address with the configuration the hub built, without ALPN (a client's protocol list is accepted whatever it holds: libwebsockets clients offer the single entry `h2;http/1.1`, which a listener negotiating `http/1.1` would refuse in the handshake), then the WebSocket upgrade on any path. An upgrade that does not offer the subprotocol is answered with HTTP 400 (AB.7.1), anything else that is not an upgrade with an error status, and every answer but a 101 closes the TCP connection. The TLS handshake and the upgrade request are bounded by `HandshakeTimeout` (`scws.DefaultHandshakeTimeout`, 10 s); at most `AcceptQueue` connections (`scws.DefaultAcceptQueue`, 16) wait for the hub, one more is closed with status 1013; binary messages only, a read limit of the hub's Max-BVLC-Length, no compression, a closing handshake bounded by `CloseTimeout`. `Close` stops accepting and aborts the connections still waiting; `Accept` then returns `scws.ErrListenerClosed`.

### Tests

- On loopback: an `sc.Hub` on a `Listener` with two `sc.Node`s on `Dialer`s, and the go-bacnet client and server over them (`TestHubOverWebSocket`); clients offering unknown ALPN protocols; the 400 without the subprotocol, a request that is not an upgrade, the 1013 of a full accept queue, the handshake timeout, `Close` with connections waiting. 100% statement coverage, `-race`.

---

## v0.1.0

**Date:** 2026-12-01
**Previous release:** none

Requires **Go 1.26+**, [go-bacnet v0.16.0](../RELEASE.md#v0160) and `github.com/coder/websocket` v1.8.15. The first release of the module.

### Added

- `scws.Dialer`, the secure WebSocket transport of BACnet/SC (AB.7) for `sc.Node`: TLS with the configuration `sc.TLSConfig` built, the WebSocket handshake offering one subprotocol (a server that selects another is refused with `sc.ErrSubprotocol`), binary messages only (`scws.ErrTextMessage`, status 1003), a read limit of the node's Max-BVLC-Length (status 1009), no proxy, redirect, HTTP/2 or compression. `Dial` does not outlast its context; the closing handshake is bounded by `Dialer.CloseTimeout` (`DefaultCloseTimeout`, 5 s).

### Tests

- Real TLS 1.3 and WebSocket on loopback: an exchange, text and oversized messages, refused subprotocols, a hub certificate from another CA, TLS 1.2, a redirect, a dial bounded by its context against a server that never answers, a bounded closing handshake, and an `sc.Node` connected through it to a scripted hub function. 100% statement coverage, `-race`.

---
