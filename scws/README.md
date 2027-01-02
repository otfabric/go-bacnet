# scws

The secure WebSocket transport of BACnet/SC (ANSI/ASHRAE 135-2024 AB.7) for
package [`sc`](../sc) of [go-bacnet](../README.md), over
[github.com/coder/websocket](https://github.com/coder/websocket) (ISC
license). It is a module of its own so that go-bacnet itself keeps no
dependency outside the standard library
([docs/adr/0001](../docs/adr/0001-bacnet-sc-transport-and-security.md)).

```go
node, err := sc.NewNode(sc.NodeConfig{
	DeviceUUID:     uuid, // the device's, kept across restarts
	PrimaryHubURI:  "wss://hub.example:4443/",
	FailoverHubURI: "wss://hub2.example:4443/",
	TLS: &tls.Config{
		Certificates: []tls.Certificate{operational}, // the device's certificate and key
	},
	// The issuer certificates of the site (AB.7.4), e.g. x509.ParseCertificates.
	Verify: sc.VerifyOptions{Issuers: issuers},
	Dialer: scws.Dialer{},
})
if err != nil {
	return err
}
c, err := client.New(client.WithTransport(node)) // or server.WithTransport(node)
```

What `scws.Dialer` does:

- TLS with the configuration the node built (`sc.TLSConfigWith`: TLS 1.3,
  mutual authentication, the peer certificate verified as 135-2024 AB.7.4
  asks with `NodeConfig.Verify`, ALPN `http/1.1`), then the WebSocket
  handshake offering the one subprotocol the node asks for. A server that selects another is
  refused (`sc.ErrSubprotocol`). No proxy, no redirect, no HTTP/2, no
  compression.
- Binary messages only: a text message ends the connection with status 1003
  (`scws.ErrTextMessage`); one longer than the node's Max-BVLC-Length with
  1009.
- `Dial` does not outlast its context, wherever the TCP, TLS or WebSocket
  handshake is. A closing handshake is bounded by `Dialer.CloseTimeout`
  (default 5 s), after which the TCP connection is closed; `Abort` closes
  it at once.

A hub function (`sc.Hub`) listens with `scws.Listener`:

```go
hub, err := sc.NewHub(sc.HubConfig{
	DeviceUUID: uuid, // the hosting device's
	TLS: &tls.Config{
		Certificates: []tls.Certificate{operational},
	},
	Verify:   sc.VerifyOptions{Issuers: issuers},
	Listener: scws.Listener{Address: ":4443"},
	Admit: func(ctx context.Context, peer sc.ConnInfo) error {
		return nil // the application's admission decision
	},
})
```

What `scws.Listener` does:

- TLS with the configuration the hub built (`sc.TLSConfigWith`, with
  `HubConfig.Verify`), without ALPN:
  whatever protocol list a client offers is accepted rather than refused in
  the handshake (libwebsockets clients, bacnet-stack's among them, offer the
  single entry `h2;http/1.1`). Then the WebSocket upgrade on any path. An upgrade that does
  not offer the hub subprotocol gets HTTP 400; any other request an error
  status; every answer but a 101 closes the TCP connection. No HTTP/2, no
  compression.
- The opening of a connection, its TLS handshake (the TLS configuration's
  callbacks included) and its upgrade request together, is bounded by
  `HandshakeTimeout` (default 10 s) from the TCP accept: a connection
  still in its opening then is closed and gives its place back, whatever
  its goroutine is doing. net/http also takes `HandshakeTimeout` as the
  read and write deadline of the TLS handshake and of reading the upgrade
  request, but a deadline does not end a callback such as a
  `GetCertificate` that does not return; the listener's own timer does not
  depend on it. At most `MaxHandshakes` connections (default 64) are in
  their opening, and at most `MaxHandshakesPerSource` (default an eighth
  of `MaxHandshakes`, 8) of one source: an IPv4 address, or the /64 prefix
  of an IPv6 address, since one IPv6 host commonly has a whole /64 (an
  IPv4 address mapped into IPv6 is the IPv4 address). One more is closed
  at once, before its TLS handshake. A goroutine still in a TLS callback
  when its connection was closed at the timeout holds no place, but it
  keeps its source's share until the callback returns. At most
  `MaxHandshakes` such goroutines hold no place; past that, a connection
  closed at the timeout keeps its place until its goroutine ends, so that
  the goroutines of connections in their opening are at most twice
  `MaxHandshakes` in total, whatever the number of sources. At most `AcceptQueue` connections
  (default 16) wait for the hub; one more is closed with status 1013.
- The request line and header fields of an upgrade request are at most
  `MaxHeaderBytes` (default 16 KiB; net/http, which applies the limit, reads
  up to 4096 octets more). A longer request gets status 431 and ends the
  connection. An upgrade request has a few hundred octets; raise the limit
  where a proxy in front of the listener adds more than that leaves.
- `Close` stops accepting, closes the connections in their opening and
  aborts those still waiting; `Accept` then returns
  `scws.ErrListenerClosed`. It waits up to `CloseTimeout` for the openings
  to end; one still in a TLS callback after that is abandoned: it ends when
  the callback returns, and is never served. `sc.Hub.Close` calls it first
  and then waits for the hub's own goroutines up to the hub's
  `DisconnectWait` plus `CloseTimeout`, so a hub on a `scws.Listener`
  returns from `Close` at most `Listener.CloseTimeout` +
  `HubConfig.DisconnectWait` + `HubConfig.CloseTimeout` after it was called
  (20 s with the defaults: 5 s + 10 s + 5 s).
- `Listener.Stats`, when set, counts the openings, the connections closed
  at the bound and at the share of their source, the openings closed at
  the handshake timeout and their goroutines still in a callback, and the
  openings `Close` abandoned.

The node and the hub verify the TLS state and the subprotocol of every
connection again, whatever a transport did. The Hello header option, which
the node and the hub send by default since go-bacnet v0.20.0, travels in
the BVLC-SC messages and needs nothing of the transport; for a peer that
predates it (protocol revision 29), set `LegacyHello` in `sc.NodeConfig` or
`sc.HubConfig`.

Tests: `make test-scws` in the repository root (vet, staticcheck,
golangci-lint, govulncheck, `go test -race`). The module requires a published
go-bacnet release (`go.mod`, no `replace`), so the tests run against that
release, not against the repository's working tree.

Interop: `scws/interop` (build tag `interop`) runs the node and the hub
function against bacnet-stack 1.7.0's BACnet/SC hub and node
(`make interop-sc-pinned`; INTEROP.md "BACnet/SC"). It builds against the
working tree of both modules through a temporary `go.work`.

Releases: tagged `scws/vX.Y.Z` by the repository's release workflow
(module `scws`), after the go-bacnet release this module requires. Notes in
[RELEASE.md](RELEASE.md).
