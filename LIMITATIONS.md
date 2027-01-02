# Limitations

What go-bacnet does not do, or does with restrictions. Per-capability status
and evidence: [docs/CLIENT_SUPPORT.md](docs/CLIENT_SUPPORT.md) and
[docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md). Peer quirks:
[docs/COMPATIBILITY.md](docs/COMPATIBILITY.md).

## Certification and validation

- **Nothing here is certified.** There is no BTL listing and no formal PICS;
  [docs/CLIENT_PROFILE.md](docs/CLIENT_PROFILE.md) is a descriptive profile.
- **No live device was tested.** Evidence comes from open-source stacks in
  containers, Wireshark's dissector ([INTEROP.md](INTEROP.md)) and traffic
  of physical devices recorded by others at plugfests and in labs
  ([testdata/captures](testdata/captures/README.md)): the client against
  their recorded answers, the server against their recorded requests where
  the answer does not depend on the device's own objects. Behaviour the
  recordings do not hold (most write paths, alarms and events at a real
  device, BBMD forwarding between real BBMDs, segmented requests from the
  go-bacnet client) is not verified against a device. The checklist for
  field runs is [docs/FIELD_VALIDATION.md](docs/FIELD_VALIDATION.md).
- **Recorded differences** from the devices are classified in
  [testdata/captures/README.md](testdata/captures/README.md#differences-that-remain):
  an empty ReadPropertyMultiple property list and the reserved max-APDU
  codes are refused, where a Lithonia SYSC MLX answers; a password failure
  is answered with class security, where older devices use services.

## Decoders: what is refused and what is still accepted

The decoders of package `service` refuse a message that has no single
reading (`ErrMalformed`): a field that comes twice (AcknowledgeAlarm,
GetEnrollmentSummary, CreateObject, SubscribeCOVProperty,
SubscribeCOVPropertyMultiple, Add/RemoveListElement,
COVNotificationMultiple, the typed notification parameters `extended` and
`buffer-ready`), a field at another place than its own (an array index
after the value in a ReadPropertyMultiple-ACK or a COVNotificationMultiple;
positional notification parameters with another context tag), a second
list of results for one object, an AtomicReadFile-ACK with no access
alternative or with two, a COVNotificationMultiple timestamp that is not a
Date and a Time, a GetEnrollmentSummary filter the decoder does not
know, and an AuthRequest whose parameters are not one constructed context
tag [0].

Still accepted, because devices send it or nothing is misread; a later
minor release may refuse these, after a check against field traffic:

- a ReadPropertyMultiple-ACK with an object that has no list of results, an
  empty list, or no object at all;
- an AtomicReadFile-ACK whose returnedRecordCount differs from the number
  of records it carries (both are returned as sent);
- a COVNotificationMultiple without its list of notifications;
- typed notification parameters `extended` and `buffer-ready` with fields
  left out (they read as zero) or with tags the decoder does not know (the
  raw elements keep them);
- a GetEnrollmentSummary acknowledgment filter above not-acked (2), which
  the server serves as "all";
- a COV notification without values, and an AddListElement or
  RemoveListElement with an empty list of elements, although clauses
  13.6.1.1.5, 15.1.1.1.4 and 15.2.1.1.4 ask for one or more and the
  encoders do not write them. The server passes such a request to
  `Hooks.BeforeWrite` and the object with no elements.

The text fields of TextMessage, LifeSafetyOperation, audit notifications,
Who-Am-I and You-Are are returned as the octets sent, with their character
set in a field of their own (`MessageEncoding`, `RequestingSourceEncoding`,
`SourceCommentEncoding`, `TargetCommentEncoding`, `ModelNameEncoding`,
`SerialNumberEncoding`); `bacnet.CharacterString.Text` converts UTF-8,
UCS-2, UCS-4 and ISO 8859-1 and returns `ErrUnsupported` for DBCS and JIS
X 0208. A TextMessage's message class is returned in its `numeric`
alternative only; the `character` alternative is skipped.

## Not implemented

- A BACnet router (no routing between networks, for client or server).
- Server objects beyond Device, analog/binary/multi-state points,
  Notification Class, Trend Log, File, Calendar, Schedule, CharacterString,
  Integer and Positive Integer Value, Structured View, and Network Port of a
  B/IP port (the BBMD's settings are all a client can write, and only with
  `NetworkPortConfig.WritableBBMD`); other types need
  an application `object.Object`. The server keeps state in memory only.
- MS/TP, BACnet/IPv6.
- Of BACnet/SC (Annex AB), everything but the node with its hub connector
  and the hub function (package `sc`, see "BACnet/SC" below): direct
  connections and the node switch (AB.4), and the Network Port object of a
  BACnet/SC port (the application configures the node and the hub in code;
  nothing is readable or writable over BACnet).
- On the client side, a schedule object database: the client decodes
  Weekly_Schedule, Exception_Schedule, calendar entries and HostNPort, but
  keeps no model of a remote schedule.
- Authentication or encryption: BACnet/IP has none and this library adds
  none ([SECURITY.md](SECURITY.md)).

## Partial

- **AuthRequest**: opaque parameters inside context tag [0], codec and unit
  evidence only; no stable
  stack implements the service.
- **Unsubscribed COV notifications**: the client delivers those of the
  UnconfirmedCOVNotification service (`WithUnsubscribedCOVHandler`); an
  unsubscribed UnconfirmedCOVNotificationMultiple (Clause 13.1.2) is ignored.
  The server sends neither, and no restart notification (Clause 19.3).
- **`WithReuseAddr`** works on Unix only; elsewhere `New` fails with
  `errors.ErrUnsupported`. A socket bound to a subnet's broadcast address
  does not receive the limited broadcast 255.255.255.255, which some devices
  use.
- **VT-Open, VT-Close, VT-Data**: codec evidence only, no session anywhere;
  inbound VT-Data is not handled.
- **Network-layer messages** beyond those the client needs: typed codecs and
  raw preservation; the client is not a router.
- **Segmented ComplexACK receive** uses window 1 by default
  (`client.WithSegmentWindow` raises it).
- **Server intrinsic reporting**: out-of-range, change-of-state and
  change-of-reliability only. A Multi-state Output does not report (its
  algorithm, command-failure on Feedback_Value, is not implemented), and
  multi-state points do not re-alarm on a different alarm value or apply
  Time_Delay_Normal. A confirmed event notification to a broadcast recipient
  is not sent.
- **Vendor extensions and newer revision constructs** are preserved as raw
  ASN.1 where typed models are incomplete.

## BACnet/SC

The node (`sc.Node`) connects to a primary and a failover hub function and
carries the client's and the server's NPDUs; the hub function (`sc.Hub`)
accepts nodes and forwards among them. Tested against scripted hub
functions and scripted nodes over an in-memory TLS 1.3 pipe and over
`scws` on loopback, and with the client and the server end to end through
`sc.Hub` over `scws`; and against one independent implementation,
bacnet-stack 1.8.0 as hub function and as node (INTEROP.md "BACnet/SC":
connection, forwarding, heartbeat, disconnect, failover, recovery and
certificate refusals in both directions). No other independent
implementation, and no device, has been run against them. Within the node
and the hub:

- The normative text the node was written from is Addendum 135-2016bj
  (Annex YY), its errata of 2020-07-06, and Addendum 135-2020cp. Of the
  text of 135-2024 Annex AB itself, these clauses have been checked:
  AB.7.4 Connection Security (printed p. 1488; the verification of the
  peer's operational certificate and the TLS V1.3 cipher suite
  application profile), AB.2.3.1.2 Hello Header Option (printed
  p. 1467, unchanged from Addendum 135-2020cp), and for bit 6 of the
  header marker AB.2.3 (printed p. 1465) and AB.3.1.4 (printed
  pp. 1475-1476). The rest is not yet checked against it.
- Header options: only the Hello option is read, from a Connect-Request
  or Connect-Accept, into `sc.ConnInfo.PeerCapabilities`, kept for the
  connection's lifetime, the reserved capability bits ignored. A Hello
  option in any other message is handled like any other header option.
  Any destination option that must be understood is answered with
  HEADER_NOT_UNDERSTOOD (or ignores a broadcast). That holds for
  destination options only (135-2024, AB.3.1.4, printed pp. 1475-1476): in a
  data option the same bit of the header marker is 'Every Segment' (AB.2.3,
  printed p. 1465, from Addendum 135-2020cf), so an NPDU with an unknown
  data option is delivered whether the bit is set or not. Data options
  (Secure Path among them) are not passed to the network layer. The hub
  forwards a message's header options unchanged.
- The Hello option (135-2024, AB.2.3.1.2, printed p. 1467) is sent as
  that clause has it: the node includes it in every Connect-Request and
  the hub function in every Connect-Accept, as a destination option with
  'Must Understand' clear, announcing the capabilities implemented: none,
  since identity is never relayed. Those capabilities never change, so
  the reconnection AB.2.3.1.2 asks for after a change of capabilities
  never arises. No other header option is sent. The default has been
  tested against go-bacnet's own node and hub and at the wire level only,
  not against an independent implementation (INTEROP.md). None of the
  Identity, Hint and Token options of 135-2020cp is implemented, so
  identity is neither attached, relayed nor accepted.
- **Deviation from AB.2.3.1.2, opt-in:** the legacy compatibility mode
  (`sc.NodeConfig.LegacyHello`, `sc.HubConfig.LegacyHello`) omits the
  Hello option from the node's Connect-Request or from the hub's
  Connect-Accept; nothing else differs. It is meant only for a peer that
  does not have the Hello option (protocol revision 29), such as bacnet-stack
  1.8.0, which the interoperability suite runs in this mode. Neither side
  falls back to it on its own, whatever a connection attempt meets.
- Address-Resolution is answered with OPTIONAL_FUNCTIONALITY_NOT_SUPPORTED
  by the node and by the hub: there are no direct connections to resolve
  for.
- A Proprietary-Message is answered with BVLC_PROPRIETARY_FUNCTION_UNKNOWN.
- The timers are configurable without the ranges of AB.6 being enforced;
  the defaults are within them. The hub closes a connection silent for
  `IdleTimeout` (600 s by default, twice the longest heartbeat timeout of
  AB.6.3) rather than tracking each node's heartbeat timer.
- A connection that fails the TLS handshake at the hub's listener (another
  CA, no client certificate, below TLS 1.3) is closed by the listener and
  reported as no fact: the hub sees only connections whose handshake
  completed (`FactRefused` for those whose TLS state then fails).
- The hub function has no failover partner of its own and no persistence:
  a node that loses it reconnects to its failover hub (AB.5.2), and a
  restarted hub starts with no connections.
- Revocation: `sc` fetches no CRL and asks no OCSP responder. AB.7.4 asks
  for the check when the status is known and makes its upkeep a local
  matter; the application reports what it knows through
  `sc.VerifyOptions.Revoked`, and a certificate it reports revoked is
  refused. `Revoked` must answer from what the application already knows:
  one that does not return refuses the connection at a bound (the connect
  wait timeout, or in the hub's TLS handshake the listener's handshake
  timeout) and is counted as abandoned until it returns, so a slow
  revocation source refuses connections rather than admitting them.
- The certificate is judged when a connection opens, and not again: a
  connection that is open stays open when the certificate expires or is
  revoked afterwards, on the node and on the hub. The hub has no call that
  ends one connection; closing the hub, or the node, ends them.
- The default verification (`sc.BACnetSCValidation`, 135-2024 AB.7.4,
  printed pp. 1488-1489) checks the peer's operational certificate: well
  formed, valid at the current time, not revoked when known, and directly
  signed by one of the configured issuer certificates
  (`sc.VerifyOptions.Issuers`), and nothing else of either certificate.
  Where it is narrower or more definite than the text:
  - "well formed" is what `crypto/x509` parses (DER, the structure of RFC
    5280, the same signature algorithm inside and outside the signed
    part); a certificate it refuses fails the handshake;
  - signature algorithms Go does not implement (DSA among them) are
    refused, and `crypto/rsa` refuses RSA keys below 1024 bits;
  - a peer certificate that is itself a configured issuer certificate is
    accepted when it is self-signed: its signature validates with a
    configured issuer certificate's public key.
- An operational certificate signed with MD5 or SHA-1 is refused, with
  the bad_certificate alert, in both modes. This is TLS 1.3, which AB.7.4
  requires, not a check beyond it: RFC 8446, 4.4.2.4 requires it for an
  MD5 signature the endpoint validates and recommends it for SHA-1. The
  accepted algorithms are ECDSA or RSA (PKCS #1 v1.5 or PSS) with SHA-256,
  SHA-384 or SHA-512, and Ed25519. The restriction covers only signatures
  the verification validates: an issuer certificate's own signature is
  never validated, so an issuer certificate self-signed with SHA-1 or
  signed with MD5 serves as an issuer like any other, in both modes (Go's
  chain validation does not check the signature of the certificate it
  ends at).
- `sc.StrictX509Validation`, opt-in, adds Go's chain validation
  (`x509.Certificate.Verify`): the issuer certificate's validity period,
  basic constraints and key usage, name constraints, unhandled critical
  extensions of either certificate, and a chain of exactly the peer's
  certificate and one issuer certificate. These are additional checks
  that AB.7.4 permits only when the installation enables them.
- An `x509.CertPool` cannot list its certificates, so `RootCAs` alone is
  not enough for the default verification: `sc.TLSConfigWith`,
  `sc.NewNode` and `sc.NewHub` refuse it (`sc.ErrTLSConfig`) unless
  `StrictX509Validation` is selected. `sc.TLSConfig` is deprecated and
  always fails; `sc.VerifyState` is `StrictX509Validation` against a pool.
- The WebSocket transport is the separate module `scws`; the core module
  has no dependency outside the standard library.
- `scws.Listener` holds at most `MaxHandshakes` (64) connections in their
  opening, and at most `MaxHandshakesPerSource` (8) of one source: an IPv4
  address, or the /64 prefix of an IPv6 address. The residual is bounded:
  it takes 8 sources (8 IPv4 addresses, or 8 IPv6 /64s) whose connections
  say nothing to hold every opening, each for `HandshakeTimeout` (10 s)
  at most; a host with more /64s than that (an IPv6 /56 or /48) can do
  so. Raising `MaxHandshakesPerSource` lowers the number of sources it
  takes. A TLS callback of the application that does not return keeps
  its goroutine and its source's share, not a place, for at most
  `MaxHandshakes` such goroutines; past that, a connection closed at the
  timeout keeps its place until its goroutine ends. The goroutines of
  connections in their opening are at most twice `MaxHandshakes` (128)
  in total, whatever the number of sources: while the callback does not
  return, sources enough to fill `MaxHandshakes` twice over (16 of the
  default share) keep new connections out, and memory stays bounded.
- TLS 1.3 only. Addendum 135-2020cd, AB.7.4 (printed p. 2), and
  135-2024, AB.7.4 (printed pp. 1488-1489), make other
  versions a local matter; a peer that offers TLS 1.2 only cannot connect.
  bacnet-stack 1.8.0 negotiates TLS 1.3 with go-bacnet (it also accepts
  TLS 1.2: a capability difference, INTEROP.md).

- **Max-NPDU-Length of a peer** is recorded and not enforced: a node sends,
  and the hub forwards, a longer NPDU when the message is within the peer's
  Max-BVLC-Length. Nodes that allow NPDUs over 1497 octets exchange them
  through a hub with the default limits.
- **A message too long for the receiver** is dropped by the hub without an
  answer to the sender. The largest NPDU needs a `NodeConfig.MaxBVLCLength`
  of `MaxNPDULength` + 10 to arrive as a unicast and + 16 as a broadcast,
  plus the header options the sender adds; `NewNode` accepts + 4.
- **A hub that declares too small a Max-BVLC-Length**, 0 included, leaves the
  node connected but unable to send: `Send` returns `sc.ErrTooLong` each
  time, without a fact and without a change to the failover hub.
- **The hub's connection places are not shared out per certificate** unless
  `HubConfig.MaxConnectionsPerCertificate` is set ([SECURITY.md](SECURITY.md)).

## Decision points and facts

What the application can and cannot decide or observe (policy 1.7,
SEC-R02 and OBS-R02; [API.md](API.md#decision-points)):

- **No authenticated identity over BACnet/IP.** BACnet/IP authenticates
  nobody. Every identity a decision or fact carries is a network address
  (the datagram's source) or a claim (a Forwarded-NPDU's origin, an NPDU's
  SNET/SADR, a device instance in an I-Am). A decision on them can be
  fooled by a sender that forges them. Over BACnet/SC the node
  authenticates the hub (its certificate, `sc.ConnInfo.PeerCertificate`),
  not the other nodes: the originating VMAC of a message is the hub's
  claim, and so is the address the client and the server see.
- **The BACnet/SC node** decides one thing: whether to keep a hub
  connection whose certificate passed AB.7.4, by the `VerifyConnection` or
  `VerifyPeerCertificate` of the `tls.Config` the application passes (run
  after the checks of `sc.TLSConfigWith`, which it cannot weaken). There is no
  decision per message: what the hub forwards reaches the client's or the
  server's own decision points. The node's facts (admission, refusal,
  close, VMAC change, NAKs, malformed messages, limits) go to
  `sc.NodeConfig.Observer`.
- **The BACnet/SC hub function** decides one thing: whether to admit a
  node whose certificate passed AB.7.4 (`HubConfig.Admit`, asked once per
  connection with the verified certificate and the claimed VMAC and Device
  UUID; `FactDecided`). There is no decision per forwarded message: the
  hub forwards what an admitted node sends, with the node's own VMAC as
  its origin. Its facts go to `sc.HubConfig.Observer`.
- **The password** of DeviceCommunicationControl and ReinitializeDevice is
  the protocol's only credential, sent in clear text. The server counts
  nothing and locks nothing after failures. An application that wants a
  lockout builds it from the `FactPassword` of each check and its
  `Authorizer`, which is asked before the password
  ([SECURITY.md](SECURITY.md#a-lockout-after-password-failures)); the
  library offers no option for it, because the only key it could count
  by is an address a sender can forge or no key at all.
- **Exemptions of the server's `Authorizer`**, answered or dropped the
  same way whoever asks: a confirmed service the server does not serve
  (Reject unrecognized-service), the segments of a request before it is
  complete (bounded by `WithSegmentLimits`; the complete request is asked),
  the BVLC functions when the server has no BBMD (each answered with its
  NAK, nothing changed), the network layer messages other than
  I-Am-Router-To-Network (dropped), and SegmentACK, Abort and the answers to
  the server's own requests. The routes the server learns from the
  SNET/SADR of a received NPDU are not asked of the `Authorizer`: they are
  recorded before the request is decided (bounded by
  `WithRecipientLimits`; an answered route is kept against them), unless
  `WithRouteDecision` is set, which decides every route before the table
  records it. Its decision is on the claimed SNET/SADR and the router's
  address, never on an authenticated router.
- **The shares of the link goroutine and the workers are per address, not
  per node.** One source, the datagrams of one IPv4 address whatever their
  port, holds at most 8 of the 64 places of the link goroutine's queue, runs
  on an eighth of the workers at most (one of the default 4), and, once half
  of it is taken, holds an eighth of the workers' queue; the sources take turns, and while a
  hook or a decision for a source has not returned past its deadline, that
  source's requests are refused without one. A peer BBMD that
  forwards the broadcasts of a whole network, or the nodes behind one
  NAT address, share that one share while a decision waits. The source is
  the UDP source address, which a forging sender chooses, so the share
  binds only the senders that do not forge it; the queue's bound caps the
  rest. Over BACnet/SC it is the first four octets of the originating
  VMAC, the node's own choice. The link goroutine's share is fixed; the
  workers' follow `WithWorkers` and `WithSourceWorkers`.
- **An object that does not return keeps its goroutines.** The server stops
  waiting for a call into an application's object at the request's
  deadline, but Go cannot end the call: up to 32 goroutines for one source
  and one object, and 256 in all, stay until their calls return. Only calls
  left running count: those in progress when a bound is reached, one for each
  worker and COV subscription at most, can exceed it. At those
  bounds the server calls the objects concerned, and at 256 every object
  that runs the application's code, no more until a call returned
  (device/busy). A write answered with an error at the deadline may still
  take effect when the application's `Set` returns. An object whose
  `SetNotifier` never returns also stays in the Device, although its
  CreateObject was answered with an error; DeleteObject or `Device.Detach`
  removes it.
- **Subscribers that do not answer can delay other COV notifications.** COV
  notifications hold at most 224 of the 256 invoke IDs, those to one B/IP
  address at most 192. One silent address does not delay subscribers at
  others. Two or more can: at the default timing (4 attempts of 3 s) by up to
  12 s with the default 256 subscriptions, 48 s with 1024 and 216 s with 4096.
  All stations behind one router, and all devices behind one BBMD, have its
  address: silent ones there delay the others there, by up to 12 s, 60 s and
  252 s. These hold for one notification: a change made while one waits is
  reported by the next, and can take twice as long. The caps are fixed.
- **Event notifications have no cap of their own.** More than 32 confirmed
  ones waiting for recipients that do not answer, while COV notifications hold
  their 224, use up the invoke IDs, and further ones are dropped and
  diagnosed.
- **A late answer can still complete a later request** to the same station
  when it comes more than one APDU timeout after the first request ended, when
  it is a second answer to a request sent once, or when so many requests ended
  without an answer that an ID held back had to be used, or that requests to
  more than eight stations ended with the same ID.
- **An equal request with the same invoke ID, sent at once, can be missed.**
  Until the server has ended a transaction, just after it sent the answer, a
  request with the same content, or a first segment with the same octets,
  counts as a repeat and is dropped: a write
  must not be carried out twice for one that was under way. The requester has
  to send it again after its timeout. A client that takes a new invoke ID for
  each request, as this library's does, is not affected.
- **An application's own BBMD that is slow delays the link-layer work.** A
  call of its `HandleBVLC` holds the link goroutine until the APDU timeout
  and 100 ms at most, for one datagram of each source in turn, and a
  `LocalBroadcast` holds whoever sent the broadcast as long. The message of
  a call that took longer is dropped or answered with its NAK, although the
  BBMD may already have acted on it. At 64 `HandleBVLC` calls that have not
  returned, from as many sources, the BBMD gets no messages until one
  returns. The library's own `bbmd.BBMD` does not wait for anything but the
  transport's `Send`.
- **A very late answer can meet a reused invoke ID.** An ID is held back for
  one APDU timeout after its request ended. An answer that arrives later,
  while the ID is in use for the same device and service again, is taken for
  the later request's: a read is refused when it names another object
  (`ErrProtocolViolation`), but a SimpleACK carries nothing to tell two
  writes apart. A new `Client` knows nothing of the requests of an earlier
  one on the same port, and every client starts with invoke ID 0. After a
  `Close` with a write unanswered, wait one APDU timeout before a new client
  writes to the same device from the same port.
- **A Write-BDT can be taken for confirmed by a Result that comes too late.**
  The client holds back the next table write or registration for one APDU
  timeout after an unanswered one. A BVLC-Result that is later than that has
  nothing to tell it from the answer to the next.
- **Event recipients behind a BBMD have to answer a question first.** When a
  BBMD forwarded the I-Am of a device recipient (`recipient` by Device
  identifier), the server reads the device's Object_Identifier at the address
  the message names, and sends notifications there only once it answered as
  that device. Notifications until then are skipped, as for any recipient
  whose address is not known. A device that does not answer a ReadProperty of
  the server, or whose answer does not reach it, gets none: give such a
  recipient by its address. The answer shows where the device is reached, not
  who it is. False claims that keep coming can delay or prevent the check, and a
  node that answers as the device takes its place, as it does with an I-Am of its own. Tested with
  devices of five independent stacks, with the test in the place of the BBMD;
  behind a router beyond a BBMD in unit tests only.
- **The client reaches a router beyond a BBMD at the address that the
  forwarded message names**, and the message does not say whether that address
  can be reached. The BBMD's address is used instead only when the message
  names a private or shared (100.64.0.0/10), link-local or loopback address and
  the datagram came from an address of another kind, such as a public one. So
  a router that is the BBMD itself is not reached behind NAT between two
  private networks, when it names another of its addresses that the client
  cannot reach, or when a BBMD near the client passed its message on; nor is
  a router behind NAT that is not the BBMD. Give the `Target` with an
  `Endpoint` that reaches the router there. Unit-tested only.
- **The BBMD knows its peers only as the BDT describes them.** It does not
  know the subnet of an entry with an all-ones mask, or a further unicast
  address of a BBMD, and accepts a registration from such an address. The
  broadcasts then reach that BBMD more than once, at most 8 times in the 10 seconds from
  the first copy for each foreign device. A cycle ends, except one with slow turns
  ([SECURITY.md](SECURITY.md)): a residual risk that is accepted.
  `bbmd.Config.CheckRegistrations` can make such a registration visible, by a
  heuristic that neither finds every one nor proves one
  ([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md#suspected-loops)).
- **The Foreign Device Table has no share per address by default.** An entry is an
  address and port, and one address can register from many ports until the
  table (`bbmd.Config.MaxForeignDevices`) is full; other foreign devices are
  then refused (`ErrTableFull`) until entries expire, which can take the
  longest Time-to-Live, about 18 hours. Nodes behind one NAT address do the
  same legitimately. `bbmd.Config.MaxForeignDevicesPerAddress` bounds the
  entries of one address (`ErrTooManyPerAddress`), nodes behind a NAT address
  together. It does not stop a sender that forges addresses: where
  registrations can come from untrusted networks, refuse them by
  `Requester.Via` in an `Authorizer`; `DeleteForeignDevice` frees places.
- **A foreign device can miss a copy of a broadcast that peers forward.** A
  second copy by another peer, and more than 8 equal ones of the same
  origin in the 10 seconds from the first, are not sent to the foreign devices: they got an
  equal one within that time. Copies count, not sendings: where a BBMD is
  registered with its peer under further addresses, each sending costs several.
  A device that registered since, or did not
  receive that one, misses it. The local network gets every copy.
- **The BBMD cannot tell a broadcast datagram from a unicast one.** The
  transport does not report the destination address, so an
  Original-Broadcast-NPDU is distributed however it was sent.
- **Two BBMDs on one link must not have two-hop entries (all-ones masks) for
  each other.** Each rebroadcasts on the link what the other forwards, so
  broadcasts are repeated without any foreign device being registered. The
  BBMD does not detect this. J.4.3 (Addendum 135-2008o) forbids common entries
  in the BDTs of BBMDs on one subnet for this reason. Run one of them without the BBMD function, or
  remove the entries for each other.
- **The COV limits have no share per source** ([SECURITY.md](SECURITY.md)).
- **A COV value that always takes longer than the deadline is not
  notified.** An evaluation that an object does not answer in time is made
  again, once a minute at the longest, until it does; the notification
  waits for that.
- **A password check needs its audit record.** With an observer that does
  not return, or is slower than the checks arrive, DeviceCommunicationControl
  and ReinitializeDevice are refused to everyone while the 32 places are
  taken, by 8 source addresses at least; over UDP these can be forged
  (OBSERVABILITY.md, "Security-relevant facts"). There is no option to pass
  a check without its fact.
- **`object.Base`'s `Update` and `View` are the caller's critical section.**
  What the function given to them does while it holds the object's lock is
  not bounded: a function that waits holds up every request about that
  object, and event detection with it.
- **Granularity.** A decision is per request: an application that decides
  per object or property decodes `Request.Payload` with package `service`,
  or refuses in `Hooks.BeforeWrite` and `BeforeDelete`, which are asked per
  write and per object. There is no per-property hook for reads, so one
  ReadPropertyMultiple is allowed or refused as a whole. A COV notification
  is not decided again: the subscription is.
- **What the client sends.** The operation class gates device and network
  management (`WithDeviceManagementEnabled`,
  `WithNetworkManagementEnabled`, `client.ConfirmedServicePolicyFor`); of
  the BVLC requests it gates Write-Broadcast-Distribution-Table and
  Delete-Foreign-Device-Table-Entry, not the registration of the client itself
  (`WithForeignDevice`). It applies to confirmed requests,
  `InvokeConfirmed` included; unconfirmed services have no class;
  `WithAllowedConfirmedServices` and `WithAllowedUnconfirmedServices` are
  the application's per-service tables beside it. There is no
  per-destination table: the destination is the application's own
  argument. BVLC management requests and network layer messages (for
  example Who-Is-Router-To-Network) are not services and are in neither
  table.
- **The client's answers.** Its SegmentACKs, Rejects of services it does
  not serve, and the matching of answers to its own requests are not
  decided by its `Authorizer`.
- **No fact of an answer written.** Facts report decisions, checks,
  refusals and admissions, not that an answer reached the network or the
  peer.

## Evidence weaker than multi-peer

Implemented, but not run against two or more stacks: see the "Interop
evidence" column of [docs/CLIENT_SUPPORT.md](docs/CLIENT_SUPPORT.md). Examples:
Write-Broadcast-Distribution-Table and segmented confirmed-request send
(one peer), SubscribeCOVPropertyMultiple and COVNotificationMultiple (codec
evidence: no stack executes the subscription), WritePropertyMultipleBatched
and ReadFileRecords (codec or unit evidence).

## Server evidence

Six independent clients drive the server, each an unmodified upstream
stack in a bacnet-interop client-mode image (from v0.12.0; the pin is v0.18.0): the bacnet-stack 1.8.0
command-line tools, BACnet4J 6.1.3, BACpypes3 0.2.2, legacy BACpypes 0.19.0,
@bacnet-js/client 3.3.2 and ulbios/bacnet `227d6227` (Who-Is, ReadProperty
and WriteProperty only). Between them they
cover discovery, reads and writes and their error cases, SubscribeCOV,
SubscribeCOVProperty, SubscribeCOVPropertyMultiple (BACnet4J, and BACpypes3 without the cancellation),
ReadRange, DeviceCommunicationControl, ReinitializeDevice, stream, record and
segmented AtomicReadFile and AtomicWriteFile, AddListElement and
RemoveListElement, CreateObject and DeleteObject, GetEventInformation,
GetAlarmSummary, GetEnrollmentSummary and AcknowledgeAlarm, time
synchronization, text messages, private transfer, WriteGroup, and the BBMD
as seen by a foreign device. Not covered by any of them: BBMD-to-BBMD
forwarding and the object types other than those of the `device-server-v1`
fixture (Calendar, Schedule, Structured View and the value types are
verified against the go-bacnet client only, `e2e/server*_test.go`). Where
the standard leaves the error code open the server follows bacnet-stack, so
agreement on those codes is partly by construction
([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md)). Every datagram the server
sends in the e2e tests is dissected by Wireshark (`make dissector`), except
Abort and SegmentACK frames.

