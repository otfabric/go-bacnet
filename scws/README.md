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
		RootCAs:      caCertificates,                 // the CA certificates of the site
	},
	Dialer: scws.Dialer{},
})
if err != nil {
	return err
}
c, err := client.New(client.WithTransport(node)) // or server.WithTransport(node)
```

What `scws.Dialer` does:

- TLS with the configuration the node built (`sc.TLSConfig`: TLS 1.3,
  mutual authentication, the peer certificate signed directly by a
  configured CA, ALPN `http/1.1`), then the WebSocket handshake offering the
  one subprotocol the node asks for. A server that selects another is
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
		RootCAs:      caCertificates,
	},
	Listener: scws.Listener{Address: ":4443"},
	Admit: func(ctx context.Context, peer sc.ConnInfo) error {
		return nil // the application's admission decision
	},
})
```

What `scws.Listener` does:

- TLS with the configuration the hub built (`sc.TLSConfig`), without ALPN:
  whatever protocol list a client offers is accepted rather than refused in
  the handshake (libwebsockets clients, bacnet-stack's among them, offer the
  single entry `h2;http/1.1`). Then the WebSocket upgrade on any path. An upgrade that does
  not offer the hub subprotocol gets HTTP 400; any other request an error
  status; every answer but a 101 closes the TCP connection. No HTTP/2, no
  compression.
- The TLS handshake and the upgrade request are bounded by
  `HandshakeTimeout` (default 10 s). At most `AcceptQueue` connections
  (default 16) wait for the hub; one more is closed with status 1013.
- `Close` stops accepting and aborts the connections still waiting;
  `Accept` then returns `scws.ErrListenerClosed`.

The node and the hub verify the TLS state and the subprotocol of every
connection again, whatever a transport did.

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
