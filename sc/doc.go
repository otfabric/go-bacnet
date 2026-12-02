// SPDX-License-Identifier: MIT

// Package sc is the BACnet Secure Connect datalink of ANSI/ASHRAE 135-2024
// Annex AB: a node with its hub connector (AB.5.2), usable as the
// datalink of package client and package server, and a hub function
// (AB.5.3).
//
// A Node keeps one hub connection, to the primary hub function when it can
// and to the failover hub function while it cannot (AB.5.2), with the
// heartbeat (AB.6.3), the local and remote disconnection (AB.6.2) and the
// reconnect timeout doubling up to MaxReconnect (AB.6.1). It implements
// bip.Transport: Send takes the Annex J frames the client and the server
// write (Original-Unicast-NPDU to a VMAC endpoint, Original-Broadcast-NPDU)
// and sends Encapsulated-NPDUs; Recv returns those received as Annex J
// frames from the endpoint of the originating VMAC (VMAC.Endpoint). The
// network layer above is unchanged.
//
// Identity: the application supplies the Device UUID (AB.1.5.3), which
// must persist across restarts; the node chooses a Random-48 VMAC (H.7.X)
// and chooses a new one after a BVLC-Result NAK NODE_DUPLICATE_VMAC
// (FactVMAC). The Network Port object of a BACnet/SC port is not
// implemented.
//
// Security: every connection is TLS 1.3 with mutual authentication; a
// peer's operational certificate must be directly signed by a configured
// issuer certificate (VerifyOptions.Issuers), valid at the current time
// and not known to be revoked, with no other check by default
// (BACnetSCValidation, AB.7.4); StrictX509Validation adds Go's chain
// validation. TLSConfigWith builds such a configuration from the
// application's credentials and enforces it; the node applies it, with NodeConfig.Verify,
// to the configuration it is given and verifies the connection state again
// with the same options before any BACnet/SC message. Security-relevant facts (admission, refusal, close, VMAC
// change, NAKs, malformed messages, limits) go to NodeConfig.Observer.
//
// A Hub is a hub function: it accepts hub connections (AB.6.2.3), asks
// HubConfig.Admit whether to admit each node (the application's admission
// decision), applies the duplicate VMAC and Device UUID rules, and
// forwards each message with a destination VMAC: unicast to the node with
// that VMAC, broadcast to every other node, always with the sender's VMAC
// as the originating VMAC. Its facts go to HubConfig.Observer.
//
// The WebSocket transport is an interface (Dialer, Listener, Conn): this
// package uses the standard library only. The module
// github.com/otfabric/go-bacnet/scws implements it over
// github.com/coder/websocket (docs/adr/0001).
//
// A peer's Hello header option (ANSI/ASHRAE 135-2024, AB.2.3.1.2) in its
// Connect-Request or Connect-Accept is recorded as ConnInfo.PeerCapabilities,
// the peer's claim. The node includes its own in every Connect-Request and
// the hub in every Connect-Accept, announcing no capability. The legacy
// compatibility mode for peers that predate the option
// (NodeConfig.LegacyHello, HubConfig.LegacyHello) omits it.
//
// Not implemented: direct connections (AB.4), address resolution (a node
// and a hub answer it with a NAK), header options other than Hello and
// those the codec checks (a destination option that must be understood is
// answered with HEADER_NOT_UNDERSTOOD; data options are not passed up), and
// the Identity, Hint and Token options of Addendum 135-2020cp.
package sc
