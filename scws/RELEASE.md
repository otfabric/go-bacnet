# go-bacnet/scws Releases

## v0.5.0

**Date:** 2026-12-04
**Previous release:** v0.4.0

Requires **Go 1.26+**, [go-bacnet v0.20.0](../RELEASE.md#v0200) and `github.com/coder/websocket` v1.8.15, unchanged. `scws.Listener` bounds and accounts for the connections in their opening, from the TCP accept to the end of the goroutine that ran the TLS handshake (the TLS configuration's callbacks included) and the upgrade request. Its `Close` no longer returns while such goroutines run unaccounted. This release closes finding BAC-9 of the policy 1.8 assessment of go-bacnet (CONC-R01, CONC-R02).

### Breaking

- **Connections beyond `MaxHandshakes` in their opening are closed at once.** Up to v0.4.0 every accepted TCP connection was served. Now at most `Listener.MaxHandshakes` (default `DefaultMaxHandshakes`, 64) are in their opening, and one more is closed before its TLS handshake and counted. A hub that expects more nodes to connect at the same moment sets a larger bound:

  ```go
  Listener: scws.Listener{Address: ":4443", MaxHandshakes: 256},
  ```

- **`Close` waits for the openings, up to `CloseTimeout`.** Up to v0.4.0 `Close` (and so `sc.Hub.Close`) returned at once and left the goroutines of connections in their opening running. Now it closes their connections and waits for those goroutines, up to `Listener.CloseTimeout` (default 5 s, the bound of a closing handshake). One still in a TLS callback, such as `GetCertificate` or `GetConfigForClient`, after that is abandoned and counted. It ends when the callback returns, and its connection is never served.

### Added

- `Listener.MaxHandshakes` and `DefaultMaxHandshakes`.
- `Listener.Stats` and the type `Stats`: `Opening`, `Refused`, `Abandoned` and `AbandonedTotal`, safe to read at any time. Each acceptor of the `Listener` counts into it.

### Tests

- `scws/opening_test.go` (`internal/leak` checks each test):
  - C5: with `MaxHandshakes` openings held in `GetCertificate`, one more connection is closed at once and counted.
  - C6: openings that end at the handshake timeout give their place back, and the next connection is served.
  - C11: `sc.Hub.Close` with openings held in `GetCertificate` returns after `CloseTimeout` with both counted as abandoned; no connection is accepted after it. Once released, the openings end, nothing is admitted, and no goroutine is left.
- 100% statement coverage, `-race`.

---

## v0.4.0

**Date:** 2026-12-02
**Previous release:** v0.3.0

Requires **Go 1.26+**, [go-bacnet v0.20.0](../RELEASE.md#v0200) (was v0.18.0) and `github.com/coder/websocket` v1.8.15. The API of package `scws` does not change, but what it carries does: through go-bacnet v0.20.0, an `sc.Node` dialing through `scws.Dialer` and an `sc.Hub` on `scws.Listener` now behave as follows.

- They verify the peer's certificate as ANSI/ASHRAE 135-2024, AB.7.4 asks, against the issuer certificates in `sc.NodeConfig.Verify` and `sc.HubConfig.Verify`.
- They send the Hello header option in every Connect-Request and Connect-Accept (AB.2.3.1.2).

See that release's notes, Breaking included.

### Breaking

- **A `RootCAs` pool alone no longer configures a node or a hub.** Set the issuer certificates:

  ```go
  node, err := sc.NewNode(sc.NodeConfig{ /* ... */
  	TLS:    &tls.Config{Certificates: []tls.Certificate{operational}},
  	Verify: sc.VerifyOptions{Issuers: issuers}, // x509.ParseCertificates of the site's CA certificates
  	Dialer: scws.Dialer{},
  })
  ```

  Alternatively, select `sc.StrictX509Validation` to keep verifying against the pool.
- **The Hello option is sent by default.** For a peer that predates it (protocol revision 29), set `LegacyHello: true` in `sc.NodeConfig` or `sc.HubConfig`.

### Changed

- README: the examples set `Verify.Issuers` in place of `RootCAs`, `sc.TLSConfigWith` replaces `sc.TLSConfig`, and `LegacyHello` is mentioned. The package comment and tests use `sc.TLSConfigWith`.

### Tests

- The tests configure `Verify.Issuers` (`sc.TLSConfigWith`, `sc.VerifyStateWith`). 100% statement coverage, `-race`.
- The BACnet/SC interop suite (`scws/interop`, bacnet-interop v0.17.0) passes both directions against bacnet-stack 1.7.0. That release predates the Hello option (protocol revision 29), so go-bacnet's node and hub run in the legacy compatibility mode towards it.
- The suite sets `Verify.Issuers` and `LegacyHello` directly. The build-tag split for the working tree is gone (`make interop-sc` no longer adds a tag).
- The regression scenario between go-bacnet's own peers (`sc.regression.node-to-own-hub`) uses the default and asserts that each side recorded the other's Hello (capabilities 0).
- `scws/interop/results/pinned-v0.17.0.json` regenerated.

---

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
