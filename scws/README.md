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

The node verifies the TLS state and the subprotocol of every connection
again, whatever a transport did.

Tests: `make test-scws` in the repository root (vet, staticcheck,
golangci-lint, govulncheck, `go test -race`). The module requires a published
go-bacnet release (`go.mod`, no `replace`), so the tests run against that
release, not against the repository's working tree.

Releases: tagged `scws/vX.Y.Z` by the repository's release workflow
(module `scws`), after the go-bacnet release this module requires. Notes in
[RELEASE.md](RELEASE.md).
