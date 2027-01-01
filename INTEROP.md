# Interoperability

What `go-bacnet` is tested against, scenario by scenario, and how to run it.
What each peer stack can and cannot do is recorded in
[bacnet-interop PEER_SUPPORT.md](https://github.com/otfabric/bacnet-interop/blob/main/PEER_SUPPORT.md).

All of this is evidence against open-source stacks in containers. None of it
is evidence about a particular vendor's controller; see
[docs/FIELD_VALIDATION.md](docs/FIELD_VALIDATION.md). Recorded traffic of
physical controllers (Trane, Tridium, Reliable Controls, Delta, Alerton,
WattStopper, Lithonia and others) is a separate evidence tier, in
[testdata/captures](testdata/captures/README.md): it runs offline in
`make test`, not against the devices.

## How it works

`go-bacnet` owns the assertions (`interop/`, build tag `interop`). The peer
images, device fixtures and codec vectors come from
[`bacnet-interop`](https://github.com/otfabric/bacnet-interop). CI checks out
the release pinned in `interop/bacnet-interop-pin.json`, pulls its images by
digest and runs every test against them; a second lane builds the adapters
from bacnet-interop `main`.

Each test starts its own peer container, so tests do not depend on one
another. A peer that behaves differently from the others is not skipped: the
difference is asserted, so a change in the peer is noticed.

Three kinds of evidence, in decreasing strength:

| Mark | Meaning |
|---|---|
| ✅ | The peer stack executes the service and the result is asserted |
| A | As ✅, but the adapter around the stack supplies the semantics (object model, handler); the stack supplies encoding and transport |
| D | Codec evidence: the stack's own decoder accepted the client's request and reported the decoded fields, or its own encoder produced a PDU the client decoded. Nothing is executed |
| W | No stack has even a codec; the request layout is checked against Wireshark's dissector |
| ⚠ | The peer deviates from the standard or from the other peers; the deviation is asserted |
| — | The peer does not serve it |

## Running it

```bash
make interop-pinned   # pull the pinned images, run everything, fail on anything missing
make interop          # run against locally built images (bacnet-interop `make build`), skip what is missing
make dissector        # check client requests and server replies against Wireshark (needs tshark, no Docker)
```

The interop targets need Docker and a `bacnet-interop` checkout next to this
repository (or `BACNET_INTEROP_ROOT`). `INTEROP_RUN='TestReadRangeAllPager'`
selects tests; `interop/doc.go` lists the environment variables. On Linux the
tests talk to the peer containers directly; on Docker Desktop each test
re-executes inside a Go container on the peer's network, and a full run takes
eight to nine minutes.

A scenario that needs an adapter feature newer than the image it is given
skips with a message naming the bacnet-interop version it needs
(`requireAdapterVersion`), so an older pin stays green instead of failing.

## Peers

Pin: [`bacnet-interop` v0.18.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.18.0),
all eleven images by digest (`interop/bacnet-interop-pin.json`). Against the
published images nothing fails; the skips are things a stack does not have
and scenarios that need a newer adapter release.

Last full run: `make interop-pinned` on 2026-12-31 against bacnet-interop
v0.18.0 (go-bacnet `7a5c0b0`, darwin/arm64, Docker 29.10.2, 25 minutes):
279 tests pass, 0 fail, 14 skip; with subtests 828 pass, 0 fail, 128 skip.
Each test and the reason of each skip:
[`interop/results/pinned-v0.18.0.json`](interop/results/pinned-v0.18.0.json).
The run before it, against v0.14.0, is kept in
[`interop/results/pinned-v0.14.0.json`](interop/results/pinned-v0.14.0.json).
Of the same 956 tests and subtests, eight that skipped now pass, all with
the BACpypes3 client, and one that passed now skips (its `wg.group1`,
[below](#independent-clients-against-the-server)); no other outcome
changed.

| Peer | Upstream | Language | Role |
|---|---|---|---|
| bacnet-stack | 1.8.0 | C | Device (+ BBMD) |
| BACpypes3 | 0.2.2 | Python | Device (+ BBMD) |
| BACnet4J | 6.1.3 | Java | Device (+ BBMD) |
| Worldiety | `3cb2aa80` | Go | Native transport and APDU layer; adapter object model |
| System.IO.BACnet | 4.0.0 | C# | Device; the stack behind YABE |
| cB-Sigma (`cbsigma`) | bacnet `v0.2.0` device role, bacnet-sim `v0.1.0` | Go | Device; a simulator with fault switches ([below](#cb-sigma)) |
| bacnet-js (`bacnet-js`) | `@bacnet-js/client` 3.3.2 | TypeScript (Node.js) | Device (adapter object model) and client ([below](#bacnet-js)) |
| ulbios (`ulbios`) | ulbios/bacnet `227d6227` (no tags upstream) | Go | Device and client; Who-Is, ReadProperty and WriteProperty only ([below](#ulbios)) |
| Legacy BACpypes (`bacpypes`) | PyPI `bacpypes` 0.19.0 | Python | Device (+ BBMD) and client ([below](#legacy-bacpypes)) |
| bacnet-stack-router | bacnet-stack 1.8.0 `apps/router` | C | Native BACnet/IP router |
| bip-router | — | Python | Topology aid written for the tests; not evidence about a stack |

BACnet/SC has a peer and a pin of its own: bacnet-interop v0.18.0's
`bacnet-stack-sc` (bacnet-stack 1.8.0, C, hub function and node;
[below](#bacnetsc)).

Columns below: **stack** = bacnet-stack, **BP3** = BACpypes3, **4J** =
BACnet4J, **Wy** = Worldiety, **SIO** = System.IO.BACnet.

## Discovery and addressing

| Scenario | stack | BP3 | 4J | Wy | SIO | Notes |
|---|:---:|:---:|:---:|:---:|:---:|---|
| Who-Is (unicast) → I-Am | ✅ | ✅ | ✅ | ✅ | ✅ | |
| `Discover` by broadcast, then read through `DeviceObservation.Target()` | ✅ | ✅ | ✅ | ✅ | ✅ | The peers differ in which broadcast address they receive: bacnet-stack only the subnet-directed one, BACnet4J only 255.255.255.255. The client sends both |
| Who-Has → I-Have | ✅ | ✅ | ✅ | A | A | |
| `Target` with only an endpoint | ✅ | ✅ | ✅ | ✅ | ✅ | |
| ReadProperty of the Device wildcard (4194303) | ✅ | ⚠ | ✅ | ⚠ | ⚠ | BACpypes3 and the Worldiety adapter answer unknown-object; System.IO.BACnet answers, echoing the wildcard in its ACK |
| Who-Am-I / You-Are | D | — | — | — | — | bacnet-stack decodes both |

## Reading and writing

| Scenario | stack | BP3 | 4J | Wy | SIO | Notes |
|---|:---:|:---:|:---:|:---:|:---:|---|
| ReadProperty | ✅ | ✅ | ✅ | A | ✅ | |
| ReadProperty of an empty list | ✅ | ✅ | ✅ | | ✅ | Empty value `3E 3F`; also inside ReadPropertyMultiple, except on System.IO.BACnet, which cannot encode it there |
| ReadPropertyMultiple, with a per-property error | ✅ | ✅ | ✅ | A | ✅ | |
| ReadPropertyMultipleBatched (split by property, merge) | ✅ | ✅ | ✅ | A | ✅ | |
| ReadPropertyMultipleBatched shrinking after an Abort | ✅ | | | | | bacnet-stack with a 50-octet client APDU |
| ReadObjectList | ✅ | ✅ | ✅ | A | ✅ | |
| ReadObjectList element by element after an Abort | ✅ | | | | | 47-entry list, 50-octet APDU, no segmentation |
| device.ReadSnapshot | ✅ | ✅ | ✅ | A | ✅ | |
| WriteProperty + readback | ✅ | ✅ | ✅ | A | ✅ | |
| WritePriority / RelinquishPriority | — | ✅ | ✅ | ⚠ | ✅ | The bacnet-stack and Worldiety adapters' Analog Value is not commandable (Worldiety takes the write as a plain one and refuses the relinquish); System.IO.BACnet reads a commanded slot back as a string |
| WritePropertyMultiple + readback | ✅ | ✅ | ✅ | A | A | |
| WritePropertyMultiple failing on a later element | ✅ | ⚠ | ✅ | A | ⚠ | Every peer applies the writes before the failure and none after. For an unknown object BACpypes3 sends Abort application-exceeded-reply-time (an upstream defect of 0.2.2); System.IO.BACnet answers a plain Error without the failed element |
| ReadRange by position | ✅ | — | ✅ | A | A | |
| ReadRange by sequence number and by time | ✅ | — | ✅ | A | A | Exact records, flags and first sequence number; the stacks differ for a reference outside the buffer |
| ReadRangeAll paging to LAST_ITEM | ✅ | — | ✅ | A | A | By position and by sequence number |
| AtomicReadFile / AtomicWriteFile, stream | ✅ | — | ✅ | — | A | |
| AtomicReadFile / AtomicWriteFile, record | ✅ | — | ✅ | — | A | |
| ReadFileStream / WriteFileStream (chunked) | ✅ | — | ✅ | — | A | |
| File access with the wrong access method | ✅ | — | ✅ | — | | Refused with Error services/invalid-file-access-method (bacnet-stack 1.6.0 executed it) |
| CreateObject / DeleteObject | ✅ | — | ✅ | — | — | |
| AddListElement / RemoveListElement | ✅ | — | ✅ | — | — | Notification Class recipient list |

## COV, events and alarms

| Scenario | stack | BP3 | 4J | Wy | SIO | Notes |
|---|:---:|:---:|:---:|:---:|:---:|---|
| SubscribeCOV, notification, cancel | ✅ | ✅ | ✅ | — | A | Unconfirmed and confirmed notifications |
| COV renewal past the lifetime | ✅ | ✅ | ✅ | — | A | A notification still arrives after the original lifetime |
| SubscribeCOVProperty | — | — | ✅ | — | A | |
| SubscribeCOVPropertyMultiple (subscribe, renew, cancel) | — | D | D | — | — | BACpypes3 decodes the three requests of a managed subscription and answers SimpleACK; BACnet4J parses the request and the cancellation and then rejects them |
| COVNotificationMultiple (received) | — | — | D | — | — | BACnet4J's own encoder, confirmed and unconfirmed; timestamp and time-of-change delivered as sent; the client's SimpleACK is seen by BACnet4J |
| EventNotification received | — | A | A | — | A | |
| GetAlarmSummary | ✅ | — | ✅ | — | — | |
| GetEventInformation | ✅ | — | ✅ | — | A | |
| AcknowledgeAlarm | ✅ | — | ✅ | — | A | With the reported time stamp; a stale one is refused (Error on BACnet4J, Abort on bacnet-stack) |
| GetEnrollmentSummary | — | A | ✅ | — | — | Every filter decoded by two implementations |
| Audit notifications (received) | D | D | — | — | — | Two independent upstream encoders; the confirmed one completes on the client's SimpleACK |
| AuditLogQuery | D | D | — | — | — | BACpypes3 decodes the query; both answer with records from their own encoders |

## Device management and other services

| Scenario | stack | BP3 | 4J | Wy | SIO | Notes |
|---|:---:|:---:|:---:|:---:|:---:|---|
| DeviceCommunicationControl enable | ✅ | ✅ | ✅ | — | — | Opt-in in the client |
| DeviceCommunicationControl disable | ⚠ | ⚠ | ✅ | — | — | bacnet-stack refuses it; BACpypes3 acknowledges and keeps answering; BACnet4J goes silent |
| DeviceCommunicationControl disable-initiation | ✅ | ✅ | ✅ | — | — | The device keeps answering |
| DeviceCommunicationControl password | | ✅ | ✅ | — | — | |
| ReinitializeDevice warmstart | ✅ | A | A | — | A | Opt-in in the client |
| TimeSynchronization / UTCTimeSynchronization | ✅ | ✅ | ✅ | — | A | |
| TextMessage | — | ✅ | ✅ | — | — | |
| PrivateTransfer | ✅ | ✅ | ✅ | — | — | Confirmed: BACpypes3 and BACnet4J |
| WriteGroup | ✅ | — | — | — | — | BACpypes3 0.2.2 tags the group channel value otherwise than clause 21 and drops a conforming request (an upstream defect; 0.0.110 took it, bacnet-interop v0.14.0). Also received by legacy BACpypes |
| LifeSafetyOperation | ✅ | — | ✅ | — | — | |
| VT-Open / VT-Data / VT-Close | — | D | — | — | — | Requests and the VT-Open and VT-Data ACKs; no session exists |
| AuthRequest | W | W | W | W | W | No stable stack implements it; each peer's refusal is asserted |

## Outcomes

| Scenario | stack | BP3 | 4J | Wy | SIO | Notes |
|---|:---:|:---:|:---:|:---:|:---:|---|
| Error: unknown-property, unknown-object | ✅ | ✅ | ✅ | A | ✅ | |
| Error: write-access-denied on a read-only property | ✅ | ⚠ | ✅ | A | A | BACpypes3 accepts the write |
| Error with a foreign error-choice | | | ✅ | | | BACnet4J sends 127; the client still delivers the Error |
| Plain Error in answer to WritePropertyMultiple | | | | | ✅ | Delivered as `*ErrorResponse` |
| Reject: unrecognized-service | ✅ | — | ✅ | | ✅ | |
| Abort | ✅ | ✅ | | | ✅ | segmentation-not-supported; System.IO.BACnet sends Abort without the server bit |
| No answer: read times out after timeout × attempts, write ends outcome-unknown, a context deadline is honoured | ✅ | | ✅ | | | Against an unused port, and against BACnet4J muted with DeviceCommunicationControl |

## Transport and network

| Scenario | stack | BP3 | 4J | Wy | SIO | Notes |
|---|:---:|:---:|:---:|:---:|:---:|---|
| Segmented ComplexACK receive | — | ✅ | ✅ | ⚠ | ✅ | bacnet-stack cannot segment (Abort); Worldiety omits the service choice on continuation segments |
| Segmented confirmed-request send | — | ✅ | ⚠ | ⚠ | ✅ | BACnet4J rejects segmented requests |
| Routed device through bip-router | ✅ | ✅ | ✅ | — | ✅ | |
| Routed device through bacnet-stack-router | ✅ | ✅ | ⚠ | — | ✅ | Who-Is-Router-To-Network, `ResolveTarget`, routed read, global Who-Is; an I-Am carrying both DNET and SNET/SADR from the bacnet-stack device. BACnet4J serves routed requests but does not hear the routed global Who-Is (a subnet broadcast) |
| Foreign-device registration with the peer as BBMD | ✅ | ✅ | ✅ | — | — | |
| Read-BDT, Read-FDT, Delete-FDT entry | ✅ | ✅ | ✅ | — | — | |
| Write-BDT (legacy) | ✅ NAK | ✅ NAK | ✅ write | — | — | bacnet-stack and BACpypes3 refuse it with a NAK, as 135-2024 asks for (J.4.4.2): no deviation. BACnet4J carries it out, as earlier revisions have it |
| BBMD_Broadcast_Distribution_Table of the Network Port object, read and write | ⚠ | ⚠ | — | — | — | `TestNetworkPortBDT`, without an activation. bacnet-stack sets Changes_Pending and uses the table at once; BACpypes3 keeps the old one in use and leaves Changes_Pending FALSE (12.56.38 asks for pending and not in use). BACnet4J serves no Network Port object here |

An empty cell means the scenario is not run against that peer.

## BACnet/SC

`scws/interop` (build tag `interop`) runs go-bacnet's node and hub function
(package `sc` over the `scws` transport) against bacnet-interop's
`bacnet-stack-sc` image: upstream bacnet-stack 1.8.0 (`2b3179b`)
`apps/sc-hub` and `apps/server`, built unpatched for the BACnet/SC datalink
and linked with libwebsockets v4.3.10, an implementation independent of
go-bacnet. The suite is in the `scws` module because the core module has
no WebSocket ([docs/adr/0001](docs/adr/0001-bacnet-sc-transport-and-security.md));
`make interop-sc` builds it against this working tree of both modules (a
temporary `go.work`), not against the release `scws` requires.

bacnet-stack 1.8.0 sends no Hello header option (protocol revision 29;
observed in both directions, as with 1.7.0), so the go-bacnet node and
hub function run in the legacy compatibility mode against it (`sc.NodeConfig.LegacyHello`,
`sc.HubConfig.LegacyHello`), which omits the option, as
[LIMITATIONS.md](LIMITATIONS.md#bacnetsc) documents. The evidence is
therefore split:

| Behaviour | Evidence |
|---|---|
| bacnet-stack 1.8.0: legacy-mode BACnet/SC interoperability | The independent scenarios below, go-bacnet in the legacy compatibility mode, in both directions (go-bacnet node to the bacnet-stack hub, bacnet-stack device to the go-bacnet hub) |
| Default Hello behaviour (the Hello option in every Connect-Request and Connect-Accept, AB.2.3.1.2) | go-bacnet's own node and hub (`sc.TestHelloNodeAndHub`, `sc.TestHubHelloCapabilities`, `sc.TestNodeHelloCapabilities`, `sc.TestHelloNoFallback`, and the regression scenario `sc.regression.node-to-own-hub` over `scws`) and wire-level conformance tests of the encoded option; no independent peer yet |

No independent implementation has exchanged the Hello option with
go-bacnet: go-bacnet claims no Hello interoperability.

Pin: [`bacnet-interop` v0.18.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.18.0),
the image by digest in `scws/interop/bacnet-interop-sc-pin.json`, apart from
the BACnet/IP pin (the same release). The fixture is bacnet-interop
`fixtures/topology/topology-sc-v1.json`. CI runs it in the job "BACnet/SC
pinned release peer" of `interop.yml`, and in the bacnet-interop `main`
lane against the image built from source.

```bash
make interop-sc-pinned   # pull the pinned image, run every scenario, fail on anything missing
make interop-sc          # against BACNET_STACK_SC_IMAGE (default: the :local build)
```

Each test issues its own throwaway PKI (P-256) and starts its own
containers; they publish their port on 127.0.0.1 and reach a go-bacnet hub
function at `host.docker.internal`, so the suite needs no re-execution
inside Docker. Every go-bacnet connection is recorded message by message
(decoded by `internal/bvlcsc`), and the assertions are on those messages
and on the `sc.Fact`s the node and the hub report.

Last run: `make interop-sc-pinned` on 2026-12-31 (go-bacnet `7a5c0b0`, both modules from the working tree, darwin/arm64,
Docker 29.10.2, 109 s): 21 independent scenarios pass, 0 fail, 1 not covered (`sc.direct-connect`, outcome unsupported); the regression scenario passes. Each scenario with its outcome:
[`scws/interop/results/pinned-v0.18.0.json`](scws/interop/results/pinned-v0.18.0.json)
(interop-result-v1). Every outcome is that of the run against v0.17.0
([results](scws/interop/results/pinned-v0.17.0.json)).

| Scenario | Hub | Nodes | Result | What is asserted |
|---|---|---|:---:|---|
| `sc.node-to-peer-hub.connect` | bacnet-stack | two go-bacnet nodes | ✅ | Connect-Request, Connect-Accept with a valid hub VMAC; the hub's certificate verified (AB.7.4); no Hello option from the peer, so `sc.ConnInfo.PeerCapabilities` is unknown (zero) and no message is malformed (AB.2.3.1.2); go-bacnet in the legacy compatibility mode |
| `sc.node-to-peer-hub.read-peer-device` | bacnet-stack | go-bacnet client, bacnet-stack device | ✅ | Who-Is broadcast, I-Am, ReadProperty Object_Name (`SimpleServer`): Encapsulated-NPDU both ways |
| `sc.node-to-peer-hub.node-to-node` | bacnet-stack | go-bacnet client and server | ✅ | The peer's hub forwards broadcast and unicast between two go-bacnet nodes |
| `sc.node-to-peer-hub.heartbeat` | bacnet-stack | go-bacnet | ✅ | Heartbeat-Request every second, each answered with Heartbeat-ACK (AB.6.3) |
| `sc.node-to-peer-hub.disconnect` | bacnet-stack | go-bacnet | ✅ | `Node.Close`: Disconnect-Request, Disconnect-ACK, closed without error (AB.6.2.2) |
| `sc.node-to-peer-hub.failover` | bacnet-stack (failover) | go-bacnet | ✅ | Primary unreachable: the node connects to the peer as its failover hub and reads the device (AB.5.2) |
| `sc.node-to-peer-hub.recovery` | bacnet-stack | go-bacnet | ✅ | The peer's hub restarts: the connection ends and the node connects again |
| `sc.header-options.none-exchanged` | bacnet-stack | go-bacnet | ✅ | No header option either way, no NAK, no malformed message (go-bacnet, in the legacy compatibility mode, sends none; neither does the peer) |
| `sc.peer-device-to-consumer-hub.connect` | go-bacnet | bacnet-stack device | ✅ | The peer's node connects: TLS 1.3, its certificate verified, Connect-Request, Connect-Accept; no Hello option from the peer, so its capabilities are unknown in the fact and in `Hub.Connections()`; the go-bacnet hub in the legacy compatibility mode |
| `sc.peer-device-to-consumer-hub.read` | go-bacnet | go-bacnet client, bacnet-stack device | ✅ | Discovery and ReadProperty forwarded by the go-bacnet hub function |
| `sc.peer-device-to-consumer-hub.heartbeat` | go-bacnet | bacnet-stack device | ✅ | The peer's Heartbeat-Request (after its 60 s heartbeat timeout) answered with Heartbeat-ACK |
| `sc.peer-device-to-consumer-hub.disconnect` | go-bacnet | bacnet-stack device | ✅ | `Hub.Close`: Disconnect-Request, the peer's Disconnect-ACK (AB.6.2.3) |
| `sc.peer-device-to-consumer-hub.recovery` | go-bacnet | bacnet-stack device | ✅ | A hub function restarted on the same port: the peer's node connects again |
| `sc.tls-negative.peer-hub-refuses-other-ca` | bacnet-stack | go-bacnet | ✅ | A node certificate of another CA: refused, never admitted (AB.7.4 (d)) |
| `sc.tls-negative.peer-hub-refuses-expired` | bacnet-stack | go-bacnet | ✅ | An expired node certificate: refused (AB.7.4 (b)) |
| `sc.tls-negative.peer-hub-refuses-no-certificate` | bacnet-stack | raw TLS client | ✅ | No client certificate: refused (mutual authentication) |
| `sc.tls-negative.consumer-node-refuses-peer-hub-other-ca` | bacnet-stack | go-bacnet | ✅ | A hub certificate of another CA: the node refuses with `sc.ErrPeerCertificate` |
| `sc.tls-negative.consumer-hub-refuses-peer-other-ca` | go-bacnet | bacnet-stack device | ✅ | A device certificate of another CA: never admitted, the device never connects |
| `sc.tls-negative.consumer-hub-refuses-peer-expired` | go-bacnet | bacnet-stack device | ✅ | An expired device certificate: never admitted |
| `sc.tls.peer-hub-tls13` | bacnet-stack | raw TLS client | ✅ | TLS 1.3 negotiated; Connect-Request answered with Connect-Accept |
| `sc.tls.peer-hub-tls12-capability` | bacnet-stack | raw TLS client | ✅ | Capability record: TLS 1.2 negotiated as well (below) |
| `sc.direct-connect` | — | — | — | Not covered: go-bacnet has no direct connections or node switch (AB.4); bacnet-stack 1.7.0 has them |
| `sc.regression.node-to-own-hub` | go-bacnet | go-bacnet client and server | regression | go-bacnet against itself, both sides with the default Hello option, each recording the other's (capabilities 0): a regression test, not interoperability evidence |

### Capability differences

- **TLS versions.** Addendum 135-2020cd, AB.7.4 (printed p. 2), requires
  TLS 1.3 and makes other versions a local matter, listed in the PICS.
  go-bacnet negotiates TLS 1.3 only (`sc.TLSConfigWith`). The bacnet-stack
  1.8.0 hub negotiates TLS 1.2 as well and completes a BACnet/SC
  connection over it (`sc.tls.peer-hub-tls12-capability`); its
  configuration has no TLS version setting (the `BACNET_SC_*` variables of
  `src/bacnet/datalink/dlenv.c`, and `ports/linux/websocket-cli.c` and
  `websocket-srv.c`, which leave the versions to libwebsockets and OpenSSL
  3), so an installation cannot restrict it to TLS 1.3 there. Between the
  two, every connection is TLS 1.3: go-bacnet verifies the version of each.
- **Host name of the hub.** The bacnet-stack node checks that the hub's
  certificate names the host of the hub URI (a Subject Alternative Name);
  AB.7.4 (135-2020cd printed p. 2; 135-2020cp printed p. 18) lists name
  checks among the additional checks performed only when the installation
  enables them, and go-bacnet makes none; 135-2024 (AB.7.4, printed
  p. 1488) adds that the optional Subject Alternative Name of clause 17 is
  no criterion of a datalink connection. The suite issues hub
  certificates with the names the peer connects to.
- **ALPN.** The bacnet-stack client offers the ALPN list as one entry,
  `"h2;http/1.1"`; the `scws` listener negotiates no ALPN and accepts it.
- **Heartbeat timeout.** The peer's is 60 s, not configurable through its
  environment; the hub-side heartbeat scenario waits for it.

Not covered: direct connections and address resolution (go-bacnet has
none), header options other than none (the Hello option go-bacnet sends by
default is tested only between go-bacnet's own node and hub and at the
wire level: bacnet-stack 1.8.0 sends none), the
Network Port object of a BACnet/SC port (go-bacnet has none), Advertisement and
Advertisement-Solicitation (the peer sends neither to a hub connection in
these topologies).

## Dissector oracle

`make dissector` captures every request the client can emit (one or more
per service) from a recording transport and has
Wireshark's `tshark` dissect them. It fails on a frame Wireshark calls
malformed or flags with an expert warning, and, for the requests whose layout
is easy to get wrong, when Wireshark does not find the named fields where the
standard puts them (SubscribeCOVPropertyMultiple, GetEnrollmentSummary
filters including the enrollment filter, AcknowledgeAlarm, LifeSafetyOperation, DeviceCommunicationControl,
AuditLogQuery, Who-Am-I, You-Are, CreateObject).

The same target checks the server's side: `TestDissectorAcceptsServerReplies`
runs the server end-to-end tests (`e2e/server*_test.go`) with
`BACNET_SERVER_FRAMES_DIR` set, which records every datagram the server sends
(ComplexACK, SimpleACK, Error, Reject, segmented replies, I-Am, I-Have,
COV, COV-multiple and event notifications, BVLC results, Read-BDT and
Read-FDT acks), and has tshark dissect them with the same malformed and
expert checks. Server Abort and SegmentACK frames are not in that set.

`TestDissectorAcceptsBVLCSC` checks the internal BVLC-SC codec
(`internal/bvlcsc`, Annex AB.2) against Wireshark's BACnet/SC dissector
(BSCVLC): one message of each of the thirteen BVLC functions and the
encoding example of AB.2.17, written as Upper PDU export records that name
the `bscvlc` dissector, must dissect without a malformed frame or an expert
warning, with the header, the header options and each payload field decoded
as encoded. There is no WebSocket or TLS around them and no BACnet/SC peer.

Limits: it does not check the client's decoding of responses; Wireshark
walks BACnet tags leniently, so a request without listed fields is only
checked for well-formed tags and the right service; and agreement with
Wireshark is not acceptance by a device. Verified with Wireshark 4.2, 4.4 and
4.6. CI runs tshark 4.2 on ubuntu-24.04: Ubuntu 26.04's tshark 4.6.4 reports
a You-Are without the optional device-mac-address as malformed (its dissector
reads past the end of the frame); 4.6.9 accepts it.

## Independent clients against the server

The tests above drive peer devices with the go-bacnet client. The reverse
direction runs a peer stack as a **client** against the go-bacnet server
(bacnet-interop `docs/CLIENT_DRIVER_CONTRACT.md`).
`TestBACnetStackClientAgainstServer`, `TestBACnet4JClientAgainstServer`,
`TestBACpypes3ClientAgainstServer`, `TestBACpypesClientAgainstServer`,
`TestBacnetJSClientAgainstServer` and `TestUlbiosClientAgainstServer` start the server in a Go container, once
per scenario file, with the device fixture the file requires. They then run
the client image in client mode on the same docker network, on Linux and
Docker Desktop alike, because some clients bind to the device by Who-Is.
Each result line becomes a subtest: `pass` passes, `fail` and `infra-error`
fail, and `unsupported` and `known-difference` skip. For a scenario whose
expectation is that a request was sent (an unconfirmed service), the
server's hooks report what arrived and the test checks it. The images are
those of the pin (bacnet-interop v0.18.0; client mode exists from v0.12.0),
with each stack unmodified.

| Client | `server-baseline-v1` (23) | `server-services-v1` (36) | `server-bbmd-v1` (5) | `server-extended-v1` (23) |
|---|---|---|---|---|
| bacnet-stack 1.8.0, command-line tools | All pass | 35 pass; `rle.nc1` known difference | All pass | Not run: built without segmentation, no tools for these services |
| BACnet4J 6.1.3, `LocalDevice` | All pass | All pass | 2 pass; Read-BDT, Read-FDT, Write-BDT unsupported (no client for them) | 22 pass; `scovpm.unknown-object-second` known difference |
| BACpypes3 0.2.2, `Application` | All pass | 35 pass; `wg.group1` unsupported | All pass | 22 pass; `scovpm.cancel` unsupported |
| bacnet-js 3.3.2, `BACnetClient` | 21 pass; `wpm.unknown-object-second`, `wpm.wrong-type` known differences | 29 pass; 5 unsupported (`ale.nc1`, `ale.unknown-object`, `rle.nc1`, `co.not-creatable`, `wg.group1`), 2 not tested (their read-backs) | 2 pass; Read-BDT, Read-FDT, Write-BDT unsupported | 13 pass; 9 unsupported (segmented request, `scovpm`, filtered GetEnrollmentSummary, text messages), 1 not tested |
| ulbios `227d6227` | 5 pass, 5 known differences, 13 unsupported | 4 known differences, 32 unsupported | 1 known difference, 4 unsupported | 2 known differences, 21 unsupported |
| Legacy BACpypes 0.19.0, `Application` | All pass | All pass | All pass | 20 pass; the 3 `scovpm` scenarios unsupported (no APDU) |

The known differences are limits of the client recorded in bacnet-interop
PEER_SUPPORT.md, each with the octets the server sent:

- `rle.nc1`: `bacrle` registers its reply handlers for AddListElement
  (apps/remove-list-element/main.c), so it prints nothing for the
  RemoveListElement acknowledgement. The next scenario reads
  Recipient_List back with `bacrp` and checks the removal.
- `scovpm.unknown-object-second`: BACnet4J decodes
  SubscribeCOVPropertyMultiple-Error as a CHOICE and drops the first failed
  subscription; error class and code match.
- ulbios issues Who-Is (without limits), ReadProperty and WriteProperty
  only; everything else is unsupported. It cannot decode a CharacterString
  (`rp.device.object-name`, `rp.av1.object-name`), a ReadProperty-ACK
  shorter than its own REAL one (`rp.av1.object-type`,
  `rp.bv1.present-value`, the empty Recipient_List), and it decodes an
  object identifier's type shifted left by two (`rp.av1.object-identifier`).
  Its own WriteProperty encoder (`NewWriteProperty` of ulbios' root package, used without a priority)
  carries a REAL followed by a NULL in the value; the server answers
  property/invalid-data-type (`wp.av2.high`, `wp.av2.normal` in two
  files), where the bacnet-stack and BACnet4J devices acknowledge it and the
  BACpypes3 device sends Reject invalid-tag. Clause 15.9.1.1.3 has
  one value of the property's datatype, so the server's answer stands.
- BACpypes3 0.2.2 cannot encode a conforming WriteGroup (`wg.group1`: the
  tags of its group channel value differ from clause 21) nor the
  cancellation of SubscribeCOVPropertyMultiple (`scovpm.cancel`: its
  request requires issueConfirmedNotifications, which clause 13.16 leaves
  out there). 0.0.110 (bacnet-interop v0.14.0) sent the WriteGroup, but
  could not decode a ChangeList-Error, an Error of SubscribeCOVProperty or
  an empty GetAlarmSummary or GetEnrollmentSummary ACK, and had no
  SubscribeCOVPropertyMultiple.
- bacnet-js decodes a WritePropertyMultiple-Error with its plain Error
  decoder (`client.ts _processError`), so the first failed write is lost
  and class and code come out wrong (`wpm.unknown-object-second`,
  `wpm.wrong-type`). Its unsupported scenarios are requests it has no
  encoder for (list elements of a BACnetDestination, CreateObject by type,
  WriteGroup, text messages, COV-multiple, BVLC tables, a filtered
  GetEnrollmentSummary) or cannot segment (a 3000-octet AtomicWriteFile).
  Its 3000-octet AtomicReadFile takes the server's segmented ComplexACK
  (`arf.file3.segmented-reply` passes).

Also not covered: an empty GetEventInformation reply, which `bacge` cannot
decode (also against a bacnet-stack device), and BBMD-to-BBMD forwarding.
`server-baseline-v1` passes with every client against the bacnet-stack
device image too (`make -C ../bacnet-interop client-matrix`), which cross-checks
those expectations. Where the standard leaves the error code open, the
server follows bacnet-stack ([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md)),
so agreement on those codes is partly by construction.

Defects these runs found in the server, fixed before v0.6.0: a request
repeated after its response was answered from a cache instead of being
executed (the tools reuse invoke IDs, and clause 5.4.5 makes such a request
a new one), so a second DeleteObject reported success; and AtomicWriteFile
past the end of a file was refused where bacnet-stack's storage extends the
file. The BACpypes3 runs found two more: segment 0 of a segmented request
was not acknowledged when the actual window was above 1 (clause 5.4.5
acknowledges it at once), and BACpypes3's segments, 6 octets longer than the
server's Max APDU, were dropped by the decode limit.

**An event recipient behind a BBMD** (`TestForwardedEventRecipient`): the
devices of bacnet-stack, BACpypes3, BACnet4J, legacy BACpypes and bacnet-js
answer the server's ReadProperty of their Object_Identifier, and the event
notification then goes to them and not to the BBMD. The test takes the place
of the BBMD and writes the forwarded I-Am in the device's name; what the device
does with the notification is not checked.

**A registration that leads back to a BBMD** (`TestBBMDSuspectedLoop`): the
go-bacnet BBMD and a peer's BBMD are registered with each other under a further
address, which the test simulates on this side; the peer's code is real.

| Peer BBMD | Copies sent to it / returned by it | `FactLoopSuspected` | After the test deletes the registration |
|---|---|---|---|
| bacnet-stack, BACnet4J, legacy BACpypes | 8 / 8, the limit of the [suppression](docs/SERVER_SUPPORT.md#broadcast-suppression) | reported, and no other registration | nothing goes round |
| BACpypes3 | 1 / 0: it drops a Forwarded-NPDU from a BBMD that is not in its table | **reported although nothing goes round** | nothing goes round |

So a report is a suspicion and no confirmed loop.

## cB-Sigma

`interop/cbsigma_test.go`, against bacnet-interop's `cbsigma` image (from
v0.13.0). Two roles of one image: `CBSIGMA_ROLE=device` is the `device`
package of [cB-Sigma/bacnet](https://github.com/cB-Sigma/bacnet), and
`CBSIGMA_ROLE=sim` is [cB-Sigma/bacnet-sim](https://github.com/cB-Sigma/bacnet-sim),
a test device with no Device object and switches that make it misbehave.
Both are Go, by one author, independent of go-bacnet.

| Scenario | device | sim |
|---|:---:|:---:|
| Who-Is / I-Am; Who-Has by name | ✅ | ✅ Who-Is only |
| Device object-name, object-list | ✅ | — (no Device object) |
| ReadProperty, ReadPropertyMultiple, their errors | ✅ | ✅ |
| Segmented RPM answer, receive window 1, 2, 4 and 16 | ✅ | |
| WriteProperty at a priority, relinquish; write-access-denied | ✅ | ✅ write |
| WritePropertyMultiple; segmented WPM request | ✅ | ✅ |
| COV subscribe, notify, cancel | ✅ | ✅ |
| ReadRange by position, sequence number and time; paged | | ✅ |
| ReadRange by sequence number refused | | ✅ |
| Segmented ReadRange answer, window 1 and 4 | | ✅ |
| A segment left out once | | ⚠ recovered with window 4 (NAK); with window 1 the client times out: the simulator never resends on its own |
| A segmented answer stopped | | ✅ Abort tsm-timeout, the next request succeeds |
| RPM and WPM rejected | | ✅ |
| GetAlarmSummary, GetEventInformation, AcknowledgeAlarm | | ✅ (the answers are the adapter's) |
| Foreign-device registration, Distribute-Broadcast-To-Network, its NAK | | ✅ |
| ReinitializeDevice, DCC with a wrong password, time synchronization, unconfirmed text message and private transfer | | ✅ |

## ulbios

`interop/ulbios_test.go`, against bacnet-interop's `ulbios` image (new in
v0.14.0, `ULBIOS_IMAGE`, "none" skips). [ulbios/bacnet](https://github.com/ulbios/bacnet) is a small MIT Go
library, independent of go-bacnet, pinned by commit `227d6227` (it has no
tags). Its parser knows Who-Is, I-Am, ReadProperty, WriteProperty,
Simple-ACK, Complex-ACK and Error; its encoders REAL, NULL, one-octet
Enumerated, two-octet Unsigned and object identifiers. It has no Reject or
Abort encoder, so whatever it cannot decode or answer gets no reply; the
adapter reports each such request (`"operation":"unanswered"`) and the
tests assert that line.

| Scenario | Result |
|---|---|
| Who-Is unicast without limits, with a range that holds the device, and two that do not | ✅ I-Am with max APDU 1024, no segmentation, vendor 999; none outside the range |
| `Discover` by broadcast, then read through `DeviceObservation.Target()` | ✅ ulbios' broadcast I-Am (NPDU DNET 0xFFFF) |
| ReadProperty of every property ulbios encodes: object identifier, type and list, vendor, max APDU, segmentation, protocol version, system status, present value (REAL and Enumerated), event state, units, relinquish default, priority array | ✅ Protocol_Version comes as `22 00 01`, two octets where clause 20.2.4 asks for one; go-bacnet decodes it |
| ReadProperty errors: unknown object, unknown property (Object_Name, Status_Flags, Out_Of_Service: ulbios has no encoder for them) | ✅ |
| WriteProperty at priority 8, without priority (slot 16), priority 1 (`WritePriority`), a Binary Value; the priority array afterwards | ✅ |
| WriteProperty errors: unknown object, unknown property, write-access-denied, invalid-data-type (Enumerated, Unsigned, REAL to the wrong object), value-out-of-range | ✅ definite Errors, not outcome-unknown |
| A property identifier above 255, an array index (read and write), NULL (relinquish), CharacterString, Boolean, priority 17 | ⚠ no reply: a read ends in `ErrTimeout`, a write as outcome-unknown. Clause 18.8 would have a Reject |
| ReadPropertyMultiple, ReadRange, an unrecognized service; WritePropertyMultiple, SubscribeCOV, DeviceCommunicationControl, ReinitializeDevice | ⚠ no reply: `ErrTimeout`; outcome-unknown for the four that change state (client service policy). The device still answers afterwards |
| An Object_List longer than the client's Max_APDU (fixture v9, 206 octets) | ⚠ no reply and no Abort (clause 5.4.5), so `ReadObjectList`, which falls back to element reads on an Abort only, ends in `ErrTimeout` |
| A request with segmented-response-accepted set, with `ULBIOS_KEEP_SA=1` | ⚠ ulbios' parser does not recognise it (it compares the whole first octet); the same request without SA is answered. The default image clears the bit (adapter-shim) |

The ⚠ rows are observations: the subtest asserts go-bacnet's outcome and
the adapter's reason, then skips. Unknown-object and write-access-denied
also run in the cross-peer `TestReadPropertyUnknownObjectError` and
`TestWritePropertyReadOnlyError`.

BACnet/IPv6 is out of scope. BACnet/SC has a section of its own
([below](#bacnetsc)).

## bacnet-js

`interop/bacnetjs_test.go`, against bacnet-interop's `bacnet-js` image
(new in v0.14.0; `BACNETJS_IMAGE`, default `bacnet-interop-bacnet-js:local`,
"none" skips). Upstream is [@bacnet-js/client](https://github.com/bacnet-js/client)
3.3.2 (TypeScript, MIT, the node-bacstack lineage), independent of go-bacnet.
It decodes every request and encodes every answer; it has no object model
and no service procedures, so those are the adapter's (A below). The suite
runs on `device-baseline-v2` and, for ReadRange, files, object lifecycle and
alarms, on `device-server-v1`. bacnet-js is also in the cross-peer tests
(wildcard Device instance, endpoint-only target, object list, batched RPM,
relinquish, read-only write, snapshot, unknown object, ReadRange pager, COV
renewal, broadcast discovery).

| Scenario | bacnet-js |
|---|:---:|
| Who-Is in and out of range, Who-Has by name, by identifier, unknown name | ✅ |
| ReadProperty, object-list (whole, `[0]`, invalid index), wildcard Device instance, errors | A |
| ReadPropertyMultiple with per-property errors; ALL | A |
| WriteProperty, WritePriority, relinquish, wrong type, write-access-denied | A |
| WritePropertyMultiple of two specifications; WritePropertyMultiple-Error naming the first failed write; the earlier write stays done | A |
| Segmented WPM request (client segments for a 50-octet target) | ✅ reassembled by upstream |
| RPM ALL to a client that accepts 50 octets | ✅ Abort segmentation-not-supported (no segmented send upstream) |
| SubscribeCOV confirmed and unconfirmed, SubscribeCOVProperty with increment, errors | A |
| ReadRange by position (positive and negative count), sequence number, time; paged; errors | A |
| AtomicReadFile / AtomicWriteFile stream and record, append, errors, 3000 octets in one read refused, in chunks read | A |
| CreateObject, DeleteObject and their errors | A |
| GetEventInformation, GetEnrollmentSummary, AcknowledgeAlarm and their errors | A |
| GetEnrollmentSummary with an event-state filter | ⚠ offnormal answered; normal gets no answer |
| GetAlarmSummary with an alarm | ⚠ go-bacnet refuses the ACK (context tags) |
| ReinitializeDevice, DeviceCommunicationControl | A |
| TimeSynchronization, UTC time synchronization, Confirmed/UnconfirmedPrivateTransfer | ✅ |
| AddListElement, RemoveListElement | ✅ Error services/reject-unrecognized-service |
| ConfirmedTextMessage | — no answer |

The two ⚠ rows are upstream defects, recorded as such and asserted so a
change is noticed (docs/COMPATIBILITY.md). Neither is a go-bacnet defect:
`AlarmSummary.encode` writes the object identifier, alarm state and
acknowledged transitions with context tags 12, 9 and 8
(`cc 00 80 00 02 99 03 8a 05 60` for AV-2) where clause 13.10.2 has
application tags, and `GetEnrollmentSummary.decode` treats the primitive
`[2]` event-state filter of clause 13.11.1.1.3 as an opening tag: `29 00`
decodes by accident, `29 02` throws inside upstream and the request is
dropped.

## Legacy BACpypes

`interop/bacpypes_test.go`, against bacnet-interop's `bacpypes` image
(new in v0.14.0; `BACPYPES_IMAGE`, "none" skips). PyPI
`bacpypes` 0.19.0, the asyncore code base that BACpypes3 replaced: the same
author, a separate package and repository. Agreement between it and
BACpypes3 is weaker evidence than agreement with an unrelated stack.

| Scenario | Result |
|---|---|
| Who-Is / I-Am (range, unicast, broadcast); Who-Has by name and identifier | ✅ |
| ReadProperty, ReadPropertyMultiple, their errors | ✅ |
| WriteProperty at a priority, relinquish | ✅ |
| WriteProperty of the wrong datatype; to Description | ⚠ Reject invalid-tag; write-access-denied (read-only in BACpypes) |
| WritePropertyMultiple, firstFailedWriteAttempt | A |
| Segmented RPM answer, seven device/client window pairs, device Max APDU 128 | ✅ |
| Segmented WPM request | ✅ |
| Segmented answer at client Max APDU 1476 | ⚠ 1481-octet segments; see below |
| SubscribeCOV confirmed and unconfirmed; SubscribeCOVProperty | ✅; ⚠ an unknown property is accepted |
| AtomicReadFile / AtomicWriteFile, stream and record, 3000 octets segmented | ✅ (contents A) |
| ReadRange by position and sequence number | A |
| DCC disable-initiation (Who-Is still answered), password; DCC disable | ✅; ⚠ acknowledged, then silent until enable |
| ReinitializeDevice; messaging services | A |
| CreateObject, DeleteObject, event, alarm and enrollment summaries | ✅ Reject unrecognized-service |
| Read-BDT, Read-FDT, Delete-FDT, FD registration, segmented answer as BBMD | ✅ |
| FDT remaining time; Write-BDT; Delete-FDT of an absent entry | ⚠ TTL + 5 (clause J.5.2.3: + 30); NAK 0x0010 (as J.4.4.2 asks for); NAK 0x0050 |

**Oversized segments (peer behaviour):** BACpypes fills each segment of a
ComplexACK with Max-APDU-accepted octets of service data and puts the
5-octet header in front. A raw-socket probe recorded segments of 1481, 1481
and 62 octets for the 3000-octet file at 1476 advertised (1029, 1029 and 966
at 1024). Clause 20.1.2.5 bounds an APDU by the receiver's
Max_APDU_Length_Accepted. The go-bacnet client advertises 1476 and by
default receives APDUs up to the datagram bound, as the server does
(BACpypes3 sends such segments too), so the read succeeds;
`TestBACpypesOversizedSegments` asserts the answer at the default limits and
the timeout with `DecodeLimits.MaxAPDUSize` 1476, which drops the longer
segments.

## Against our own released image

`interop/otfabric_test.go` runs this commit against
`ghcr.io/otfabric/bacnet-interop-otfabric` (bacnet-interop `own/go-bacnet`),
which is the latest go-bacnet release behind the bacnet-interop contracts. The
released client runs every scenario file against this commit's server, and
this commit's client reads the released device. The test runs only with
`BACNET_INTEROP_OTFABRIC_IMAGE` set, which the manual **Self-interop** workflow
does. It finds a wire change that breaks an earlier release. It is not
independent evidence, because both sides are go-bacnet, so it adds nothing to
the peer results above. The released client reports `reinit.undefined-state`
as `unsupported`, because its `service.EncodeReinitializeDevice` refuses state 9.

## What the peer tests found

Legacy BACpypes sends segments 5 octets longer than the Max APDU the client
advertises (above, "Oversized segments"); up to v0.7.0 the client dropped
them at its default decode limit and the read timed out. Fixed in v0.8.0:
the client receives APDUs up to the datagram bound by default, as the server
does; `TestSegmentLongerThanAdvertisedMaxAPDU` keeps it fixed.

With a receive window above 1 (`client.WithSegmentWindow`), go-bacnet up to
v0.5.x did not acknowledge segment 0 of a segmented answer, so every one
timed out; found against cB-Sigma and BACpypes3, fixed in v0.6.0, and
`TestSegmentedAnswerWithReceiveWindow` keeps it fixed.

Defects in go-bacnet that only showed up against real stacks, all fixed in
v0.4.0 ([RELEASE.md](RELEASE.md)):

- Broadcasts went to 255.255.255.255 only and reached two of four stacks.
- An empty list could not be read (every stack sends `3E 3F`).
- `ReadRangeAll` stopped after the first page.
- The audit codecs did not match what bacnet-stack and BACpypes3 encode.
- An Error with a foreign error-choice, and a plain Error in answer to
  WritePropertyMultiple, were dropped or reported as malformed.
- Router-Busy and Router-Available were swapped; the NPDU hop count sat in
  the wrong place when both addresses were present.
