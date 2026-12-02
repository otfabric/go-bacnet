# ADR 0001: BACnet/SC — layering, WebSocket adapter module, TLS API and identity

Status: Accepted (maintainer decision of 2026-11-30; recorded 2026-12-01)

## Context

BACnet/SC (Annex AB of ANSI/ASHRAE 135-2024) carries BVLC-SC messages over
TLS-secured WebSocket connections (RFC 6455, AB.7) between nodes and a hub
function. go-bacnet v0.15.0 has the BVLC-SC message codec (`internal/bvlcsc`,
AB.2) and nothing above it.

Three constraints shape the rest:

- **No dependencies outside the standard library** in this module (AGENTS.md,
  hard rule 4). The standard library has no WebSocket.
- **The maintainer chose the WebSocket library** (decision of 2026-11-30,
  option C): `github.com/coder/websocket` (ISC licence), as go-ocpp does
  (go-ocpp `docs/adr/0002-websocket-transport.md`), in a separate transport
  adapter, keeping the core module free of the dependency if feasible.
- **The maintainer chose the certificate API** (option A): the application
  passes a `*tls.Config`; a BACnet/SC helper clones it, validates it and
  enforces Annex AB, and nothing the caller sets can weaken that.

The normative text. Annex AB was introduced as Annex YY by Addendum
135-2016bj, corrected by the bj errata of 2020-07-06 and extended by Addendum
135-2020cp (header options 2 to 5, AB.7.4 note on Subject Alternative Names).
These public texts are what this decision and the implementation cite. The
read-only copy of 135-2024 that ASHRAE offers needs an ASHRAE account
(`previewstandards.ashrae.org`, 2026-12-01); until it is read, nothing in this
repository claims conformance to 135-2024 Annex AB, only to the cited
addenda.

### Reuse of go-ocpp's WebSocket code

go-ocpp wraps coder/websocket in `internal/transport` (`transport.go`,
`websocket.go` at `5423871`). It cannot be imported (internal), it carries
text messages only and refuses binary ones (BACnet/SC is binary only, AB.7.3),
and it negotiates permessage-deflate, which BACnet/SC does not use. What
carries over is its handling of coder/websocket's edges, which the adapter
ports with attribution rather than rediscovers:

- a closing handshake bounded by closing the underlying connection
  (`wsConn.bounded`);
- a dial that does not outlast its context (`bound`, `released`);
- the hijacked connection kept on the accepting side, so that `Abort` reaches
  it (`hijackWriter`);
- an HTTP error answer that ends the connection (`closingWriter`).

A module shared by go-ocpp and go-bacnet would be a new repository with a
release cycle of its own for about 300 lines; it is not worth it for two
users with different message types. Revisit if a third library needs a
WebSocket.

## Decision

### 1. Layers and packages

| Layer (top to bottom) | Where | Dependencies |
|---|---|---|
| BACnet application and network layer | `client`, `server` (unchanged) | standard library |
| BACnet/SC connection management: node, hub connector, hub function, later the node switch and direct connections; identity; connection lifecycle; TLS policy | `sc` (new, public) | standard library |
| BVLC-SC codec | `internal/bvlcsc` (exists) | standard library |
| WebSocket transport interface: one binary message in, one out, close, abort, the negotiated subprotocol and the TLS state | `sc` (`Dialer`, `Listener`, `Conn`) | standard library |
| WebSocket + TLS adapter | `scws`, a **nested module** `github.com/otfabric/go-bacnet/scws` | coder/websocket, `crypto/tls`, the core module |

The core module keeps hard rule 4. Only an application that imports `scws`
gets coder/websocket. The precedent for a nested library module is
go-ieee20305 `tlsccm` (tags `tlsccm/vX.Y.Z`); otfabric/engineering ADR-0009
covers nested modules for CLIs.

`sc` tests run over a TLS connection on `net.Pipe` with a length-prefixed
framing (`internal/sctest`), so that the TLS enforcement and every state
machine are tested in the core module without a WebSocket. `scws` has its own
tests and the interop suite against independent stacks (it needs both
modules).

### 2. The WebSocket library

`github.com/coder/websocket` v1.8.15 (ISC), used only by `scws`. Binary
messages only (opcode 0x2, AB.7.3); a text message closes the connection
with status 1003. No compression. The subprotocol is `hub.bsc.bacnet.org` or
`dc.bsc.bacnet.org` (AB.7.1), offered by the initiating peer and the only one
the accepting peer selects; `sc` checks the negotiated subprotocol of every
connection again, whatever the adapter did. ALPN offers `http/1.1` only:
WebSockets over HTTP/2 (RFC 8441) are not part of AB.7, and RFC 6455 needs
HTTP/1.1. The read limit is the local Max-BVLC-Length.

### 3. TLS: a `*tls.Config` and a helper that enforces Annex AB

`sc.TLSConfig(base *tls.Config) (*tls.Config, error)` (since v0.20.0
`sc.TLSConfigWith(base, opts)`; `TLSConfig` is deprecated) returns a clone of
`base` that both peers of a BACnet/SC connection use (AB.7.4). It fails when
`base` lacks what AB.7.4.1.1 requires: an operational certificate
(`Certificates`, `GetCertificate` or `GetClientCertificate`) and the CA
certificate store (`RootCAs`; `ClientCAs`, when set, must equal it). It sets,
whatever `base` holds:

| Field | Value | Why |
|---|---|---|
| `MinVersion` | TLS 1.3 | AB.7.4 requires TLS 1.3; other versions are a local matter, and the maintainer chose TLS 1.3 only. A `MaxVersion` below 1.3 is an error |
| `ClientAuth` | `RequireAnyClientCert`, verified by `sc` | mutual authentication (AB.7.4) |
| `InsecureSkipVerify` | true, verified by `sc` | AB.7.4 forbids the HTTPS host name check by default; the verification below replaces Go's, it is never absent |
| `VerifyConnection` | AB.7.4 (a), (b), (d), then the caller's | see below |
| `SessionTicketsDisabled`, `ClientSessionCache` | true, nil | every connection presents and verifies a certificate |
| `NextProtos` | `http/1.1` | see 2 |
| `CurvePreferences` | kept; one without `CurveP256` is an error | the cipher suite application profile of AB.7.4 (Addendum 135-2020cd, p. 2) requires key exchange with secp256r1; its cipher suite (TLS_AES_128_GCM_SHA256) and signature (ecdsa_secp256r1_sha256) are always enabled by `crypto/tls` in TLS 1.3 (added in v0.18.0) |
| `GetConfigForClient` | wrapped: the configuration it returns goes through `TLSConfig` too | a server cannot select a weaker configuration per connection (added in v0.18.0) |

The verification, on both sides, of the peer's certificate (`PeerCertificates[0]`):
(a) it parsed (the TLS stack did); (b) it is valid at the current time;
(d) it is signed directly by a certificate of the CA store: chains are built
from the CA store alone, without the intermediates the peer sent, and only a
chain of two (peer, CA) counts. Go's chain validation also checks the CA's own
validity period and constraints, which is documented. Amended in v0.20.0:
135-2024 AB.7.4 (printed p. 1488) defines "directly signed" as a signature that
validates with the issuer certificate's public key and excludes further checks
of either certificate by default. The issuer certificates are now given as
certificates (`sc.VerifyOptions.Issuers`; an `x509.CertPool` cannot list them).
The default, `sc.BACnetSCValidation`, verifies (a), (b), (c) through the
application's `Revoked`, and (d) as that signature alone, refusing MD5 and
SHA-1; `sc.StrictX509Validation` adds the chain validation above as hardening
and is the only mode that accepts `RootCAs` alone. A pool without issuer
certificates is a configuration error otherwise. No host name, Subject,
Subject Alternative Name or extended key usage is checked (AB.7.4; cp: "regardless
of the presence or content of any Subject Alternative Name"). (c), revocation,
"if such information is available": the caller's `VerifyConnection` and
`VerifyPeerCertificate` run after `sc`'s and can refuse, never accept, which is
also how an installation enables additional checks.

`sc` does not trust that the adapter used this configuration: after every
handshake, the node and the hub verify the connection's `tls.ConnectionState`
again (TLS 1.3, a peer certificate, the same chain rule against their own CA
store) and close a connection that fails. A convenience credentials type may
be added later as an additional API; it would produce a `*tls.Config` for this
helper.

### 4. Identity

- **Device UUID**: the application supplies it, generated before first
  deployment and stored persistently (AB.1.5.3). The library never generates
  or stores one; a zero UUID is a configuration error.
- **VMAC**: the library generates a Random-48 VMAC (H.7.X: the low four bits
  of the first octet `0010`, the other 44 bits random, from `crypto/rand`)
  when a node starts, and a new one on a BVLC-Result NAK
  NODE_DUPLICATE_VMAC to its Connect-Request (AB.6.2.2), before it reconnects.
  The current VMAC is readable and its change is reported as a fact. A
  configured EUI-48 VMAC is not offered.
- **Device instance**: from the application's device model, as for
  BACnet/IP; the datalink does not use it.
- **Network Port object** (AB.1.8, clause 12.56): not supported in this
  stage. The configuration is a local matter of the application; LIMITATIONS.md
  says so.

### 5. Use by the existing client and server

A node implements `bip.Transport`, the data link interface `client` and
`server` already take (`WithTransport`). A VMAC and a B/IP MAC are both six
octets: the node presents the VMAC `v` as the endpoint whose four address
octets and two port octets are `v`, so that the BACnetAddress MAC the network
layer uses is the VMAC (AB.1.7). Inbound Encapsulated-NPDUs become
Original-Unicast-NPDU or Original-Broadcast-NPDU frames (by the destination
VMAC); outbound frames of those two functions become Encapsulated-NPDUs to the
VMAC or to the Local Broadcast VMAC. Any other Annex J function is refused
with an error. Data options are neither passed up nor sent ('data_attributes'
is not supported by the network layer of `client` and `server`).

### 6. Security decisions and facts (policy 1.7, SEC-R02 and OBS-R02)

- **Decision point**: connection admission, supplemental. The hub function
  (accepting peer) and, later, the node switch ask an application callback
  after TLS, the AB.7.4 verification and the Annex AB checks of the
  Connect-Request, with the verified peer certificate and the claimed VMAC and
  Device UUID (each labelled as verified or claimed). A refusal is the
  specification's: the WebSocket connection is closed without Connect-Accept.
  The grant is the connection, until it closes.
- **Facts**: typed, opt-in, synchronous, keyed by a connection identifier:
  connection admitted, refused and closed with the reason; TLS verification
  failures; the decisions; VMAC collisions and VMAC changes; BVLC-Result NAKs
  sent and received; malformed input; limits reached.

### 7. Order of delivery and releases

1. The node with its hub connector (primary and failover hub, reconnect,
   heartbeat, disconnect, VMAC collision, BVLC-Result NAKs), the TLS helper
   and `scws` (dialer).
2. The hub function and the `scws` listener.
3. Direct connections and the node switch (AB.4), later; LIMITATIONS.md says
   so until then.

The core module is released first; `scws` requires that release and is tagged
`scws/vX.Y.Z` by `release.yml` with the shared workflow's `module-dir` input
(otfabric/.github v3.9.0).

## Consequences

- The core module stays dependency-free; `govulncheck` and the release check
  cover `scws` separately, and CI runs its tests in a job of its own.
- The TLS policy is in the core module and is enforced twice, in the TLS
  handshake and after it, so that a different transport adapter cannot weaken
  it.
- The adapter can be replaced (another WebSocket library, an in-house one)
  without a change to `sc`.
- `scws` has a release cycle of its own; a change to `sc`'s transport
  interface needs both released, core first.
- A VMAC as a `bip.Endpoint` is an address that prints like an IPv4 address
  and port; the `sc` documentation says so and offers conversions.

## Alternatives considered

- **coder/websocket in the core module.** Breaks hard rule 4 for every user
  of BACnet/IP. Rejected.
- **An in-house RFC 6455 implementation** (as go-openadr carries). Not the
  maintainer's choice (option C), and duplicates a maintained library.
- **A separate repository for the adapter.** Possible later; a nested module
  keeps the adapter's tests and the core in one change while the transport
  interface settles.
- **A credentials struct as the only TLS API.** The maintainer chose the
  `*tls.Config` (option A), so that applications keep their key storage
  (hardware tokens, `GetCertificate`).
