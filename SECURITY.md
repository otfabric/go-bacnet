# Security Policy

## Protocol trust model (BACnet/IP)

BACnet/IP as implemented here is **unencrypted and unauthenticated**. Any peer
that can inject UDP datagrams on the path can forge Who-Is/I-Am, property
responses, COV notifications, and network messages.

Do **not** treat Device instance number alone as a trust or identity boundary.
Duplicate instance announcements from different paths are diagnosed; callers must
decide how to resolve conflicting observations.

BACnet/SC is a separate trust model: see [BACnet/SC](#bacnetsc) below.

The client answers what it receives only in three ways: a SimpleACK to a
well-formed COV, event or audit notification (before it knows whether the
notification belongs to a subscription), SegmentACKs for a response it asked
for, and a Reject or Abort to any other confirmed request. Each is one small
datagram to the sender's address, never a broadcast. COV notifications are
delivered to the application only when they match a subscription's process
identifier, object and source path; event and audit notifications are
delivered from any sender. A source address can be spoofed like everything
else in BACnet/IP. `client.WithAuthorizer` lets the application refuse,
before the client acts, the confirmed notifications it would acknowledge,
the I-Am, I-Have, notifications and Who-Am-I it would record or deliver,
and the network layer messages that would change its router table
([API.md](API.md#requests-from-devices)).

Where a discovered device or router is reached is what such messages say. A
message that a BBMD forwarded names its original source in its content, and the
client uses that address as it is, without asking there first: for a device on
the BBMD's subnet, and for a router beyond the BBMD. So whoever can send the
client a datagram can direct the requests for a discovered device, writes
included, to another node, as one who forges a source address can without a
BBMD. Where that matters, give the `Target` of a device yourself, or decide
with `client.WithAuthorizer` which of these messages count. The same messages
say how large a request a device takes, unless it said so from its own address
(`Target.MaxAPDU` overrides it), and whether it takes segments; and they can
mark a route busy or rejected, or displace it from the route cache. (The server asks
the device first, see below: nobody looks at where its notifications go.) One
exception: a router that names an address of limited reach (private or shared
by a provider, link-local, loopback) while the datagram came from an address of
another kind is taken to be the BBMD itself behind a NAT router, and is reached
where the datagram came from.

What the client sends is the application's to restrict in one place:
`client.WithAllowedConfirmedServices` and
`client.WithAllowedUnconfirmedServices` list the services it may send, on
every path (typed helpers, `InvokeConfirmed`, `InvokeUnconfirmed`, COV
renewals), beside the operation classes that gate device and network
management, on the typed helpers and `InvokeConfirmed`. A service not listed fails with `client.ErrServiceNotAllowed`
before anything is sent and is reported as a `client.FactSendRefused`.
Unset, there is no such table; set with no service, nothing of that kind is
sent ([API.md](API.md#confirmed-service-policy-registry)).

The server (`server`, `server/object`, `bbmd`) answers any peer that can
reach its port, so whoever can send it a datagram can read every property
and make every write its objects accept, unless the application decides
otherwise. Its access control:

- `WithAuthorizer` is asked before the server carries out any confirmed or
  unconfirmed service it serves, any BVLC function its BBMD acts on and
  the I-Am-Router-To-Network it learns routes from, and refuses as the
  standard allows (Error, Reject or Abort; a NAK; silence). It sees the
  request's addresses, each labelled as a network address or a claim,
  never an authenticated identity. A decision that fails or comes late
  refuses. What it does not see is listed in
  [LIMITATIONS.md](LIMITATIONS.md#decision-points-and-facts), and its
  decisions, the password checks, malformed input and the limits reached
  are reported to `WithObserver` ([OBSERVABILITY.md](OBSERVABILITY.md#security-relevant-facts)).
- `WithRouteDecision` is asked before the router table records a router for a
  network, whether the route was learnt from the SNET/SADR of any received
  NPDU or from an I-Am-Router-To-Network, so that the server does not send its
  notifications for a network to a node that claims it unless the application
  allows. This covers device recipients on remote networks too. It does not
  keep notifications secret: without an allowed route an unconfirmed
  notification is broadcast on the local network with its DNET, where every
  node, a refused one included, can read it. Nor does it decide which address
  a device recipient has: a node that announces the device as a local station,
  or as another station of a network with an allowed router, is for the
  `Authorizer` to refuse. The table is used only for the server's own requests
  (event notifications to remote recipients): a request from a refused network
  is still answered through the router it came from. Without it every route is
  recorded, as before.
- `Hooks.BeforeWrite` sees every client write to an existing object
  (WriteProperty, each write of WritePropertyMultiple, AddListElement,
  RemoveListElement) and can refuse it with a BACnet error; `BeforeDelete`
  does the same for DeleteObject. CreateObject works only for object types
  the application enables with `Device.RegisterFactory`; its initial values
  are written without `BeforeWrite`, and `AfterCreate` learns of the objects
  that were created, best-effort: it is no audit record. AtomicWriteFile also passes
  `BeforeWrite` (a write of the File's File_Size whose value carries the
  start position and the data), and so does every write a Schedule makes to
  the objects in its List_Of_Object_Property_References: the hook is asked
  for the referenced object, not only for the Schedule.
- `WithPassword` makes DeviceCommunicationControl and ReinitializeDevice
  require a password (sent in clear text). Without it none is checked. The
  configured and the received password are compared as SHA-256 digests in
  constant time; nothing in the library limits repeated attempts
  ([below](#a-lockout-after-password-failures)).
- A broadcast Who-Is gets a broadcast I-Am, so the server can be used to
  make one datagram produce one broadcast. Bind it to one interface
  (`WithInterface`, `WithLocalAddr`) on networks where that matters.
- <a id="sharing-the-port"></a>`WithReuseAddr` (client and server, off by
  default) shares the UDP port with other sockets of the host that set
  SO_REUSEADDR. On Linux another local process, of any user, can then bind
  the same address and port and receive the unicasts meant for this one. Use
  it only on a host whose processes are trusted.
- The `bbmd` package configures its BDT locally only, unless the application
  serves a Network Port object with `NetworkPortConfig.WritableBBMD`:
  Write-Broadcast-Distribution-Table is refused. With `WritableBBMD`, off by
  default although 135-2024 has a BBMD's table writable (12.56.38), whoever may
  write the object decides where the broadcasts of the network are sent, up to
  `MaxBDTEntries` (default 128) copies of each. BACnet/IP authenticates nobody
  and a source address can be forged: restrict the writes with an `Authorizer`
  and keep the port away from networks you do not trust. **`WithPassword` is not
  enough.** It guards the activation only, and travels in clear text. A table
  that anybody wrote waits until somebody with the password sends
  ACTIVATE_CHANGES or WARMSTART, for whatever reason, and then it is in use; so
  does a change of BBMD_Accept_FD_Registrations. Read both properties before you
  send either: over the network an unexpected value can only be overwritten, the
  application can drop it with `NetworkPort.DiscardChanges`. This is no
  replacement for the `Authorizer`, since a write can come between. The
  object shows both tables to whoever may read it, as Read-BDT and Read-FDT do;
  refuse the reads of both ways if that matters. Foreign-device registration
  is accepted from any address unless `RejectRegistrations` is set, except
  from a BDT peer, the BBMD itself, a broadcast address known to reach
  one of them, a multicast or unspecified address, or port 0; a registered foreign device can have its broadcasts
  distributed. A Forwarded-NPDU is passed on (to the local network and the
  FDT) only when it comes from a BDT peer; from any other node it is
  delivered to the device only. It is not sent back to its sender, nor
  through the FDT to an address known to reach a BDT peer.
- The BBMD knows a peer by its BDT entry only: its address and, from the
  mask, the broadcast addresses of its subnet. With an all-ones mask it does
  not know those broadcast addresses, and with any mask it does not know a
  further unicast address of a BBMD. It cannot recognise a registration from
  such an address, and sends forwarded broadcasts there. Two rules keep
  them from going round without end: the foreign devices get what a peer
  forwards only while it comes by the peer by which that broadcast came
  first, and at most 8 copies of it in the 10 seconds from the first. Until the registration
  ends or is deleted (`DeleteForeignDevice`) the BBMDs concerned still get
  the broadcast more than once, more often with many such registrations. A
  node that forges a peer's source address can start copies up to that limit,
  or keep further equal copies from the foreign devices for the rest of the 10
  seconds. A cycle that began in such a way, or with a copy under way for longer
  than the 10 seconds, does not end when one turn takes more than about a
  second: it goes on at no more than that rate. The BBMD remembers at least the
  last 4,096 broadcasts, and the limit holds for these. All this is for BBMDs
  of this library; a cycle of other BBMDs is not ended by it. Where registrations
  can come from untrusted networks, set `RejectRegistrations`, or allow known addresses
  only with `server.WithAuthorizer`. Do not change a mask for this purpose:
  it selects how broadcasts are distributed, and the BDTs of both BBMDs must
  agree. `bbmd.Config.CheckRegistrations` (off by default) reports a
  registration that may lead back to a BBMD. It does not remove this risk: it is
  a heuristic that misses loops and suspects legitimate registrations, and
  rests on answers that nobody authenticates. It ends no registration, and an
  application should not do so on a report alone, or whoever can forge the
  answers can cut off any foreign device. With it on, a forged registration
  makes the BBMD send one more message of 4 octets to the forged address
  ([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md#suspected-loops)).
- The BBMD distributes an Original-Broadcast-NPDU from any IPv4 sender that
  reaches its UDP port, to every BDT peer and registered foreign device. It
  does not check that the sender is on the local subnet or that the datagram
  was sent as a broadcast, which the transport does not report.
  `RejectRegistrations` does not prevent this: it refuses registrations, and
  with them Distribute-Broadcast-To-Network, only. An `Authorizer` can: it is
  asked with `RequestBVLC` and `bvlc.FunctionOriginalBroadcastNPDU`,
  `Requester.Via` is the datagram's source, and a refused message is neither
  distributed nor delivered. A Forwarded-NPDU from a node that is not a peer
  is still delivered to the device, whose broadcast answer (an I-Am) goes to
  the peers; to prevent that, refuse `bvlc.FunctionForwardedNPDU` as well,
  except from the peers. Source addresses can be forged: also filter the
  BACnet/IP port at the network boundary.
- The COV limits are totals: one source can hold every subscription
  (`WithCOVLimits`, 256) and every reference (`WithCOVReferenceLimit`, 4096),
  and by default a subscription may be without an end. Other subscribers are
  then refused. Where peers are not trusted, set a maximum lifetime
  (`WithCOVLimits`), and count or refuse subscriptions by `Requester.Via` in
  an `Authorizer`; `ErrCOVLimit` in the facts shows that a limit was
  reached, and `Server.CancelSubscriptions` frees the places.

Server resource bounds: request workers and their queue (`WithWorkers`,
default 4 and 64; one source runs on an eighth of the workers at most,
`WithSourceWorkers`, and holds at most an eighth of the queue once half
is taken, the sources served in turn; a confirmed request that finds the queue full, or
its source's share taken, gets Abort out-of-resources, an unconfirmed one
is dropped), the wait for a hook or a decision (the request's deadline
and 100 ms;
the calls left running past it, one per source and 64 in all, beyond which
only calls already running then can add to them, [API.md](API.md#hooks)), the wait for a call
into the application's objects (the same bound; the calls left running past
it, 32 for one source, 32 for one object, 256 in all, and none for an object
and a source that already have one; calls already running when a bound is
reached, one for each worker and COV subscription at most, can exceed it), COV subscriptions and
their lifetime (`WithCOVLimits`, default 256), the monitored references
across all COV subscriptions (`WithCOVReferenceLimit`, default 4096; one
SubscribeCOVPropertyMultiple holds at most as many references as fit one
notification), the FDT (`bbmd.Config.MaxForeignDevices`, default 128, and
`MaxForeignDevicesPerAddress` for one address, no limit by default),
segments per message (`WithSegmentation`), segmented requests being
reassembled and segmented replies being sent, in total and per origin
(`WithSegmentLimits`), the link goroutine's queue for the BBMD, the
`Authorizer` of BVLC functions and network layer messages and the route
decision (64 datagrams, of which one source, an IPv4 address whatever the
port, holds at most 8, queued or running, so that it takes 8 sources to
fill it, the sources' work taken in turn, each call of the application's
code there bounded by the APDU timeout and 100 ms, the BBMD's included;
[API.md](API.md#hooks)), and the decode limits below
(`WithDecodeLimits`). The source of the link goroutine's share is the
datagram's UDP source address, which a sender on the path or one that
forges source addresses chooses: the share binds the senders that do not
forge their address, and the queue's bound of 64 caps the others. Over
BACnet/SC the source is the address the server sees for the originating
VMAC (its first four octets), which the node chose.
A reply is built against the requester's reply budget and stops once it
exceeds it (ReadPropertyMultiple, Active_COV_Subscriptions,
GetEventInformation). A segmented reply runs off the request workers and
has an overall deadline. A COV notification larger than one APDU is not
sent and is reported as a diagnostic.

The in-memory File object is bounded in octets for both access methods: a
stream file by `FileConfig.MaxSize` (default 1 MiB), a record file by
`MaxSize` records (default 65536) and by `FileConfig.MaxRecordOctets` for
its records together (default 1 MiB, or the size of the records it was
created with, when that is more); a
write beyond either is answered with object/file-full before anything is
stored. AtomicReadFile asks the file for at most one octet, or one record,
more than the reply to that requester can carry.

What the server sends on its own account: one destination holds at most eight
(`WithRecipientLimits`) of the 256 invoke IDs of the server's confirmed
requests; further COV notifications for it wait their turn, further event
notifications are dropped and diagnosed. One node can appear as many
destinations, the ports of its address or the stations it claims to route for,
so COV notifications together hold at most 224 of the IDs and those to one
B/IP address at most 192; the others wait. A silent address therefore neither
stops event notifications by its COV subscriptions nor delays the COV
subscribers at other addresses. Several silent addresses can delay them, by up
to attempts times APDU timeout for every 224 notifications ahead, or part
of that (192 behind one address). An answer
counts only from the station its request went to, and an invoke ID is not used
again for that station within one APDU timeout while an answer may still come,
unless every free ID is
held back so or requests to more than eight stations ended with that ID
meanwhile. These checks compare claimed addresses;
they authenticate nobody. An AcknowledgeAlarm is reported to the recipients
only when it acknowledges a transition. A device recipient that is not bound
gets one Who-Is, and a network without a known router one
Who-Is-Router-To-Network, per answer window (APDU timeout times attempts),
however many notifications need them.

The I-Am of a device recipient that a BBMD forwarded names the device's
address in its content, where anyone can write one. The server sends no
notification there on that word: it reads the Object_Identifier of the device
at that address, and then at the address the datagram came from, and uses the
first that answers as the device. So a forwarded I-Am cannot direct
notifications to a node that did not answer for the device. An I-Am that was
not forwarded is still taken from the address it came from, without a
question, and who can forge a UDP source address can name any. Nor is the
question an authentication: a node that answers as the device, at an address
of its own, gets its notifications, and false claims that keep coming can
prevent the check. For each recipient, a claim makes the server send at most
two small requests to the address it names, and a further claim none before the
APDU timeout has passed. The server does not recognise the broadcast address
of a subnet: a claim that names one puts those requests before every node there.
With `WithRouteDecision` a device on a remote network is not asked; the router
table decides where its notifications go.

The address tables filled from received traffic, both sized by
`WithRecipientLimits`: the device address cache (default 256 entries)
records an I-Am only for a device that is an event recipient (a
Recipient_List names it, or a Who-Is was sent for it); the router table
(default 64 networks) records what it observes, and keeps the router that
answered the server's own Who-Is-Router-To-Network against later
observations, asking again at most once in five minutes (default) per
network. When either table is
full the entry heard from longest ago makes room, which is reported as a
`registry_eviction` diagnostic. BACnet/IP being unauthenticated, an I-Am or
an I-Am-Router-To-Network can still be sent by any node that hears the
question.

Application code that the server or the client calls and that does not
return normally (a panic, `runtime.Goexit`) is stopped there, reported as a
diagnostic and ends neither the process nor the library's goroutines
([API.md](API.md#hooks)); a decision that fails refuses.

DeviceCommunicationControl and ReinitializeDevice passwords are sent in clear
text, as the protocol defines. The library never logs them
([OBSERVABILITY.md](OBSERVABILITY.md)).

## BACnet/SC

Package `sc` is a BACnet/SC node (Annex AB): every connection is TLS 1.3
with mutual authentication, and the hub's operational certificate must be
signed directly by an issuer certificate the application configures
(AB.7.4). `sc.TLSConfigWith` turns the application's `tls.Config`
(operational certificate and key) and `sc.VerifyOptions` (the issuer
certificates) into one that enforces this:

- TLS 1.3 only (a `MaxVersion` below it is refused); a client certificate
  is always required; session tickets and the client session cache are
  off; ALPN offers `http/1.1` only.
- The cipher suite application profile of AB.7.4 (Addendum 135-2020cd;
  unchanged in 135-2024, printed p. 1489):
  key exchange with secp256r1 is always offered (a `CurvePreferences`
  without `tls.CurveP256` is refused); TLS_AES_128_GCM_SHA256 and
  ecdsa_secp256r1_sha256 are always enabled by `crypto/tls`. A peer that
  implements only the profile can verify an operational certificate only
  when it is ECDSA P-256 signed with SHA-256: which certificates an
  installation issues is its choice.
- A configuration the server's `GetConfigForClient` selects for a
  connection goes through `sc.TLSConfigWith`, with the same options, too; one it refuses fails the
  handshake.
- The peer's operational certificate is verified as ANSI/ASHRAE 135-2024,
  AB.7.4 (printed pp. 1488-1489), asks (`sc.BACnetSCValidation`, the
  default): well formed (it parses), valid at the configuration's `Time`
  or now, not revoked when that is known (`sc.VerifyOptions.Revoked`, the
  application's revocation information), and directly signed by one of
  the configured issuer certificates (`sc.VerifyOptions.Issuers`): its
  signature validates with that certificate's public key. An MD5 or SHA-1
  signature on the peer's certificate is refused with bad_certificate, as
  RFC 8446, 4.4.2.4 has TLS 1.3 do (required for MD5, recommended for
  SHA-1); an issuer certificate's own signature is never validated, so its
  algorithm does not matter. Nothing else of either
  certificate is checked, so a peer whose issuer certificate is expired or
  not marked as a CA is accepted, as AB.7.4 asks by default. The issuer
  certificates are the only trust: the certificates the peer sends after
  its own are never used, and the system roots never. A certificate that
  reaches an issuer certificate only through an intermediate one is
  refused.
- `sc.StrictX509Validation` is hardening an installation can enable: every
  check above and Go's chain validation as well (issuer validity period,
  basic constraints, certificate-signing key usage, name constraints).
  It is the verification of v0.19.0 and earlier, and the only one that
  works from a `RootCAs` pool alone; without it, a configuration with
  `RootCAs` and no `Issuers` is refused (`sc.ErrTLSConfig`).
- Identity is not a connection criterion: no host name, Subject, Subject
  Alternative Name or extended key usage check (AB.7.4). An application
  that wants one adds it in its `VerifyConnection`, or refuses a node in
  `HubConfig.Admit`. `RootCAs` and `ClientCAs`, when set, must hold exactly
  the issuer certificates.
- The application's own `VerifyPeerCertificate` and `VerifyConnection` run
  after these checks, so they can refuse more but never accept what the
  checks refused. `InsecureSkipVerify` in the result only turns off
  `crypto/tls`'s own verification, which is replaced: the result always
  has the library's `VerifyConnection`, which crypto/tls calls on every
  handshake. The `VerifiedChains` those hooks see is empty, since
  crypto/tls built no chain; `sc.ConnInfo.PeerCertificate` is set only for
  a peer that passed.
- The node verifies the TLS state of every connection again
  (`sc.VerifyStateWith`, with the same `NodeConfig.Verify` as the
  handshake) before it sends a BVLC message, whatever the transport did
  with the configuration, and refuses a connection whose WebSocket
  subprotocol is not `hub.bsc.bacnet.org`.

A node's or hub's membership of a BACnet/SC network (its certificate
passed AB.7.4, the hub admitted it) is not authentication of the device
that originated a message. Addendum 135-2020cp says so itself: a node with
a certificate is a "Secure Path" device, and a compromised one "can claim
to be another device" (clause 17.3.5, p. 5); the identity of an
originating device is what an Identity data option carries (clause 17.3.2,
p. 4), accepted only from a peer that both announces the 'identity relay'
capability in its Hello option and has the permission in its certificate
(clause 17.3.3, p. 4). This library implements no Identity option, so
nothing it delivers carries an authenticated originator, and it reads the
'identity relay' bit of a peer's Hello option (`sc.ConnInfo.PeerCapabilities`)
only as the peer's claim: it is never taken as a permission.

What it authenticates is the hub. The other nodes are what the hub says
they are: the originating VMAC of a message, and the address the client
and the server see, are the hub's claims. The Device UUID and VMAC in a
Connect-Accept are the hub's claims too (`sc.ConnInfo`). Revocation is
checked only against what the application reports
(`sc.VerifyOptions.Revoked`, or its own `VerifyConnection`).

The node bounds what a hub can make it hold: messages longer than
`MaxBVLCLength` end the connection (the transport's read limit), the
send and receive queues are bounded (`SendQueue`, `ReceiveQueue`; a full
queue drops the message and reports a `FactLimit`), writes are bounded by
`WriteTimeout`, and a hub that answers nothing is dropped after two
heartbeat timeouts. The private key never leaves the `tls.Config`; the
library logs nothing.

The hub function (`sc.Hub`) applies the same `sc.TLSConfigWith`, with
`HubConfig.Verify`, to its listener and checks every accepted connection
again with the same options: TLS 1.3, a client
certificate signed directly by a configured issuer certificate, the subprotocol
`hub.bsc.bacnet.org`. What it authenticates is the node's certificate;
the VMAC and Device UUID in the node's Connect-Request are the node's
claims, used only for the duplicate rules of AB.6.2.3. Any node with a
certificate of a configured CA can connect: `HubConfig.Admit` is where the
application refuses one (by its certificate, its claimed identity or its
address; `sc.ErrRefused`), and the hub asks it before the duplicate rules,
so that a refused node cannot displace the connection of a device whose
Device UUID it claims. A node the decision admits can claim another
device's Device UUID and so replace that device's connection
(`sc.ErrReplaced`): AB.6.2.3 asks for this, since a device that
reconnects leaves a stale connection behind, and the certificate is the
only thing that tells two devices apart. The hub puts the sender's VMAC
in every message it forwards, so a node cannot pose as another node
towards the rest. What a replaced connection sends after its VMAC was
released is not forwarded; a message the hub was already forwarding may
still go out.

**One certificate can hold every place of the hub, unless you set a limit.**
`MaxConnections` is a total for all nodes, and the connections of one
certificate can each have a Device UUID and VMAC of their own. Other nodes
then cannot connect until places are free; those already connected stay so.
`MaxConnectionsPerCertificate` limits this. It is a mitigation that you have
to configure: the default, 0, gives no protection, because a limit would
disconnect sites whose nodes share a certificate.

- Set it to the largest number of nodes that share a certificate, 1 where none
  do. With a smaller number the nodes over it are refused, and try again.
- The limit is for connected nodes. For a while as many connections again may
  be open with the certificate: those being verified, those that wait for
  their Connect-Request, and those being closed. Nodes need this allowance to
  connect again while the hub still holds their lost connections. So up to
  twice the limit is open with one certificate, and **`MaxConnections` has to
  be larger than that**, or the limit protects nobody. A node that connects
  while the allowance is used up is refused and can try again.
- A device that replaces its own connection (same Device UUID and certificate)
  is let in at the limit. One that comes back with another Device UUID is not,
  until its old connection ended, after `IdleTimeout` at the latest.
- A renewed certificate counts apart from the old one, so that a renewal
  refuses nobody. Who holds both has two shares until the old one expires or
  is revoked.

What it does not do: it tells certificates apart, not who holds them. Who has
several certificates gets a share for each, and several of them together can
still fill the hub. Nodes that share a certificate also share its places: one
of them can keep the others from connecting, now with fewer connections than
before. It does not bound TLS handshakes (`MaxHandshakes`), nor keep a node
from replacing another by its Device UUID. A failover hub keeps nodes
reachable meanwhile.

The hub bounds what nodes can make it hold: at most `MaxConnections`
connections, those waiting for their Connect-Request included (one more
is closed at once, unless 64 such connections already wait to be closed:
that one is left to its transport and counted in `RefusedUnclosed`); the opening of a connection, its TLS handshake (the
TLS configuration's callbacks included) and its upgrade request together,
bounded by `scws.Listener.HandshakeTimeout` from the TCP accept, after
which the connection is closed and its place given back even while a
callback such as `GetCertificate` has not returned, unless `MaxHandshakes`
such goroutines are kept already: then the connection keeps its place
until its goroutine ends, so that the goroutines of connections in their
opening are at most twice `MaxHandshakes` whatever the number of sources;
at most `MaxHandshakes` connections in their opening and
`MaxHandshakesPerSource` of one source (an IPv4 address, or the /64
prefix of an IPv6 address), one more closed at once; at most `AcceptQueue` connections
waiting for the hub (one more is closed with status 1013); the header of an
upgrade request at most `MaxHeaderBytes` (16 KiB, and 4096 octets that net/http
adds), read only after the TLS handshake verified the client's certificate; the
Connect-Request and the admission decision bounded by `ConnectWait`;
messages longer than `MaxBVLCLength` end the connection; a message is
forwarded only to the nodes whose declared Max-BVLC-Length holds it, so that
a node cannot end another node's connection with a message too long for it; a bounded send
queue per connection, in messages (`SendQueue`) and octets
(`SendQueueBytes`, 256 KiB), whose overflow drops the forwarded message rather
than slowing the sender or the other nodes; writes bounded by
`WriteTimeout`; and a connection silent for `IdleTimeout` closed. A
broadcast is encoded once for all receivers.

The WebSocket transport is the module `github.com/otfabric/go-bacnet/scws`,
over `github.com/coder/websocket`: binary messages only, no compression,
no redirects, no proxy, a bounded closing handshake. Its `Listener`
accepts TLS on any path without negotiating ALPN, answers an upgrade
that does not offer the subprotocol with HTTP 400, and closes the TCP
connection after every answer but a 101. A TLS handshake that fails there
(another CA, no client certificate, below TLS 1.3) is not reported to the
hub's observer.

## A lockout after password failures

The server does not lock DeviceCommunicationControl and ReinitializeDevice
after failed passwords, and has no option for it. An application builds
one from two parts it already has: the observer of `WithObserver` receives
a `FactPassword` for each check (`ErrPasswordFailure` or nil, with
`Request.Requester`), and the `Authorizer`, which the server asks before
it checks the password, refuses the two services while the lockout lasts:

```go
func (l *lockout) authorize(_ context.Context, r server.Request) error {
	if r.Kind == server.RequestConfirmed &&
		(r.Service == apdu.ServiceDeviceCommunicationControl || r.Service == apdu.ServiceReinitializeDevice) &&
		l.locked(r.Requester) {
		return object.Err(bacnet.ErrorClassSecurity, bacnet.ErrorCodePasswordFailure)
	}
	return nil
}

func (l *lockout) observe(f server.Fact) {
	if f.Kind == server.FactPassword {
		l.count(f.Request.Requester, f.Err != nil) // reset on success
	}
}
```

The observer gets each fact on the delivery goroutine of the facts, so a
failure counts once its fact is delivered; checks of requests that are
in flight together end before their facts are delivered, as they did when
the workers ran the observer. The password facts have
places of their own in the facts' queue (`PasswordFactQueue`, 32), which
no other fact takes, and diagnostics have another queue, so facts that any peer can cause
(`FactLimit`, malformed datagrams, a BBMD's facts) never crowd them out
(`server.TestPasswordCheckWithAFullQueue`). One source (an IPv4 address or
an IPv6 /64 of the datagram's sender) holds at most 4 of them. A check
whose fact does not fit fails whatever the password, so a check the count
missed tells the requester nothing, and the checks of one address leave
places to the others (`server.TestPasswordCheckWithoutItsFactFails`). That
share binds only a sender that does not forge its address: over UDP the
source address is the sender's choice, and the checks of 8 addresses take
all 32 places. Every check then fails, the operator's included, until the
observer has received some of the facts
(`server.TestPasswordFactsOfEightSourcesTakeEveryPlace`). An observer that
is merely slow, slower than the checks arrive, is enough for that.
This is a deliberate property: the check requires its audit record. An
observer that does not return makes the server refuse the two services to
everyone once the places are taken, until it returns; a diagnostic
function or log handler that does not return has no such effect
(`server.TestFactsBesideABlockedDiagnosticConsumer`). Keep the
observer short, for example by appending the fact to a buffer of the
application's own, and limit at the network who can reach the server.

`e2e.TestPasswordLockoutRecipe` runs this recipe over the in-memory
network: three failures lock out the right password too, and the period's
end lets it in. Answering a locked-out request with password-failure, as a
wrong password is answered, leaves a guesser unable to tell a lockout from
a failure.

The choices are the site's, which is why the library does not make them:
BACnet/IP authenticates no sender, so counting per address
(`Requester.Via`) is evaded by a sender that changes its source address,
and counting all requesters together lets anyone who can send a few
datagrams lock the operator out. The threshold, the period and the key
(per address, per network, global, or an allow-list of operator
addresses decided before the count) belong to the deployment.

## Allocation limits

All public parsers honour `bacnet.DecodeLimits` (datagram size, APDU size,
constructed depth, element counts, string/octet/bit lengths, segment counts,
reassembled APDU size). Application-configured hard bounds win over
peer-advertised maxima. The client and the server default to
`bacnet.DefaultDecodeLimits` with `MaxAPDUSize` raised to `MaxDatagramSize`
(65535), so an APDU longer than the advertised Max APDU is still received;
`WithDecodeLimits` sets a lower bound. Malformed or hostile inputs should fail with
`ErrMalformed` / `ErrLimitExceeded` rather than unbounded allocation.

Device observation retention is bounded by `client.RegistryOptions`
(defaults: 4096 observations, 8 paths per instance, 30-minute TTL). Hostile
I-Am floods must not grow process memory without bound; eviction is reported
via diagnostics.

BACnet/IP endpoints are IPv4-only. Custom transports that inject IPv6
`ImmediatePeer` values are diagnosed and discarded before BVLC handling,
in the client, the server and the BBMD; they must not panic. The client's
source-path match fails closed for such a peer.

## Supported versions

| Version | Supported |
|---------|-----------|
| Latest release | Yes |
| Older releases | No |


## Reporting a vulnerability

Report security vulnerabilities **privately** — do not open a public GitHub
issue.

Send a report to: **security@otfabric.io**

Include:

- Description and potential impact
- Steps to reproduce or a minimal proof-of-concept
- Affected version / commit

**Expected acknowledgement:** within 5 business days.

We coordinate fix and disclosure timing with reporters and aim to ship a patch
within 90 days of confirmation.

## Scope

In scope:

- Panics from malformed BVLC / BVLC-SC / NPDU / APDU / service payloads
- A BACnet/SC connection accepted, or kept, with a peer certificate that
  AB.7.4 refuses, or below TLS 1.3
- A BACnet/SC hub function that forwards a message with an originating
  VMAC other than the sender's, admits a connection its admission decision
  refused, or forwards to a node other than the destination
- Memory exhaustion via peer-controlled lengths or nesting
- Data races detectable with the race detector
- Defects that let a remote peer crash or deadlock the process

Out of scope:

- Inherent lack of BACnet/IP confidentiality or authenticity
- Issues in dependencies not maintained here
- Attacks requiring physical access to the host

## Disclosure

Coordinated disclosure. Please allow a reasonable fix window before public
disclosure. Reporters are credited in release notes unless they prefer anonymity.
