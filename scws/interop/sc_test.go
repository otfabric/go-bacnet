//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/sc"
)

// The scenarios of bacnet-interop fixtures/topology/topology-sc-v1.json
// (sc.node-to-peer-hub, sc.peer-device-to-consumer-hub, sc.tls-negative)
// and more, each a result with a stable ID (results_test.go).

var (
	nodeOnPeerHub = map[string]string{"hub": peerName, "node": ownName}
	peerOnOwnHub  = map[string]string{"hub": ownName, "node": peerName}
)

// TestNodeToPeerHub: the image as hub function, the image as device on it,
// and go-bacnet nodes on it (sc.node-to-peer-hub).
func TestNodeToPeerHub(t *testing.T) {
	img := scImage(t)
	top := loadTopology(t)
	p := newPKI(t)
	net := network(t)
	port := freePort(t)
	startPeer(t, img, peerRun{role: "hub", certs: newIdentity(t, "hub", p.site, p.site, "hub", "localhost", "127.0.0.1").dir,
		network: net, alias: "hub", publish: port, awaitReady: true})
	startPeer(t, img, peerRun{role: "device", certs: newIdentity(t, "device", p.site, p.site).dir,
		network: net, hubURI: fmt.Sprintf("wss://hub:%d/", top.Port), awaitReady: true})
	uri := fmt.Sprintf("wss://127.0.0.1:%d/", port)
	id := newIdentity(t, "node", p.site, p.site)
	a := newGoNode(t, id, uri, "", nil)
	b := newGoNode(t, id, uri, "", nil)

	scenario{id: "sc.node-to-peer-hub.connect", feature: "hub-connector",
		title: "go-bacnet nodes connect to the peer's hub function (Connect-Request, Connect-Accept over TLS 1.3)",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		a.waitConnected(s.T, 20*time.Second)
		b.waitConnected(s.T, 20*time.Second)
		for _, n := range []*goNode{a, b} {
			if st := n.Status(); st != sc.HubPrimary {
				s.Fatalf("status %v, want primary", st)
			}
			if n.wire.count(true, bvlcsc.FunctionConnectRequest) == 0 || n.wire.count(false, bvlcsc.FunctionConnectAccept) == 0 {
				s.Fatalf("no Connect-Request/Connect-Accept: %s", n.wire.summary())
			}
			f, ok := n.facts.waitFor(factWait, kind(sc.FactAdmitted))
			if !ok || !f.Conn.PeerVMAC.Valid() || f.Conn.PeerCertificate == nil || f.Conn.PeerCertificate.Subject.CommonName != "hub" {
				s.Fatalf("admitted fact %+v", f)
			}
			// The peer sends no Hello header option (AB.2.3.1.2): its
			// capabilities are unknown, and that is no malformed message.
			if f.Conn.PeerCapabilities != (sc.Capabilities{}) || n.facts.count(sc.FactMalformed) != 0 {
				s.Fatalf("peer capabilities %+v, %d malformed", f.Conn.PeerCapabilities, n.facts.count(sc.FactMalformed))
			}
		}
		s.observe("hub VMAC in Connect-Accept %s; no Hello option, capabilities %+v",
			mustAdmitted(s, a).Conn.PeerVMAC, mustAdmitted(s, a).Conn.PeerCapabilities)
	})

	scenario{id: "sc.node-to-peer-hub.read-peer-device", feature: "encapsulated-npdu",
		title: "a go-bacnet client discovers (Who-Is broadcast, I-Am) and reads the peer device through the peer's hub",
		roles: map[string]string{"hub": peerName, "client": ownName, "server": peerName}}.run(t, func(s *sct) {
		// The client owns b from here on (its Close closes the node).
		mustReadName(s.T, newClient(s.T, b.Node), top.Roles.Device.DeviceInstance, top.Roles.Device.ObjectName)
		if b.wire.count(true, bvlcsc.FunctionEncapsulatedNPDU) == 0 || b.wire.count(false, bvlcsc.FunctionEncapsulatedNPDU) == 0 {
			s.Fatalf("no Encapsulated-NPDU each way: %s", b.wire.summary())
		}
	})

	scenario{id: "sc.node-to-peer-hub.node-to-node", feature: "hub-forwarding",
		title: "a go-bacnet client reads a go-bacnet server on another node, forwarded by the peer's hub (unicast and broadcast)",
		roles: map[string]string{"hub": peerName, "client": ownName, "server": ownName}}.run(t, func(s *sct) {
		// The client and the server own their node (Close closes it).
		srv := newGoNode(s.T, id, uri, "", nil)
		cli := newGoNode(s.T, id, uri, "", nil)
		srv.waitConnected(s.T, 20*time.Second)
		cli.waitConnected(s.T, 20*time.Second)
		serveDevice(s.T, srv.Node, 4194101)
		mustReadName(s.T, newClient(s.T, cli.Node), 4194101, "go-bacnet-4194101")
	})

	scenario{id: "sc.node-to-peer-hub.heartbeat", feature: "heartbeat",
		title: "the peer's hub answers the node's Heartbeat-Requests (AB.6.3); the connection stays up",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		hb := newGoNode(s.T, id, uri, "", func(c *sc.NodeConfig) { c.Heartbeat = time.Second })
		hb.waitConnected(s.T, 20*time.Second)
		time.Sleep(4500 * time.Millisecond)
		req, ack := hb.wire.count(true, bvlcsc.FunctionHeartbeatRequest), hb.wire.count(false, bvlcsc.FunctionHeartbeatACK)
		if req < 2 || ack < req-1 {
			s.Fatalf("%d Heartbeat-Requests, %d Heartbeat-ACKs: %s", req, ack, hb.wire.summary())
		}
		if n := hb.facts.count(sc.FactClosed); n != 0 || hb.Status() != sc.HubPrimary {
			s.Fatalf("connection lost: %s", hb.facts.summary())
		}
		s.observe("%d Heartbeat-Requests, %d Heartbeat-ACKs in 4.5 s", req, ack)
	})

	scenario{id: "sc.node-to-peer-hub.disconnect", feature: "disconnect",
		title: "the node's Close sends Disconnect-Request; the peer's hub answers Disconnect-ACK (AB.6.2.2)",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		d := newGoNode(s.T, id, uri, "", func(c *sc.NodeConfig) { c.DisconnectWait = 10 * time.Second })
		d.waitConnected(s.T, 20*time.Second)
		start := time.Now()
		if err := d.Close(); err != nil {
			s.Fatal(err)
		}
		if d.wire.count(true, bvlcsc.FunctionDisconnectRequest) != 1 || d.wire.count(false, bvlcsc.FunctionDisconnectACK) != 1 {
			s.Fatalf("no Disconnect-Request/ACK: %s", d.wire.summary())
		}
		if f, ok := d.facts.waitFor(factWait, kind(sc.FactClosed)); !ok || f.Err != nil {
			s.Fatalf("closed fact %+v", f)
		}
		s.observe("Disconnect-ACK after %v", time.Since(start).Round(time.Millisecond))
	})

	scenario{id: "sc.node-to-peer-hub.failover", feature: "hub-connector",
		title: "a node whose primary hub is unreachable connects to the peer as its failover hub (AB.5.2)",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		dead := fmt.Sprintf("wss://127.0.0.1:%d/", freePort(s.T))
		f := newGoNode(s.T, id, dead, uri, nil)
		f.waitConnected(s.T, 30*time.Second)
		if st := f.Status(); st != sc.HubFailover {
			s.Fatalf("status %v, want failover", st)
		}
		mustReadName(s.T, newClient(s.T, f.Node), top.Roles.Device.DeviceInstance, top.Roles.Device.ObjectName)
	})

	scenario{id: "sc.header-options.none-exchanged", feature: "header-options",
		title: "header options on the connections to the peer's hub",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		in, out := 0, 0
		for _, n := range []*goNode{a, b} {
			for _, m := range n.wire.snapshot() {
				if m.err != nil {
					s.Fatalf("undecodable message from the peer: %v", m.err)
				}
				if len(m.m.DestOptions)+len(m.m.DataOptions) == 0 {
					continue
				}
				if m.out {
					out++
				} else {
					in++
				}
			}
			for _, k := range []sc.FactKind{sc.FactMalformed, sc.FactNAKReceived, sc.FactNAKSent} {
				if c := n.facts.count(k); c != 0 {
					s.Fatalf("%d %v facts: %s", c, k, n.facts.summary())
				}
			}
		}
		if in != 0 || out != 0 {
			s.Fatalf("%d messages with header options received, %d sent", in, out)
		}
		s.observe("no header option in either direction; no NAK and no malformed message")
	})
}

// TestNodeRecoveryPeerHub: the node reconnects after the peer's hub
// function restarts (AB.6.1).
func TestNodeRecoveryPeerHub(t *testing.T) {
	img := scImage(t)
	p := newPKI(t)
	port := freePort(t)
	hub := startPeer(t, img, peerRun{role: "hub", certs: newIdentity(t, "hub", p.site, p.site, "localhost", "127.0.0.1").dir,
		publish: port, awaitReady: true})
	scenario{id: "sc.node-to-peer-hub.recovery", feature: "reconnect",
		title: "the node reconnects after the peer's hub function restarts",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		n := newGoNode(s.T, newIdentity(s.T, "node", p.site, p.site), fmt.Sprintf("wss://127.0.0.1:%d/", port), "", nil)
		n.waitConnected(s.T, 20*time.Second)
		hub.restart()
		if _, err := hub.waitReady(2, readyTimeout); err != nil {
			s.Fatal(err)
		}
		if _, ok := n.facts.waitFor(30*time.Second, kind(sc.FactClosed)); !ok {
			s.Fatalf("the restart did not end the connection: %s", n.facts.summary())
		}
		if _, ok := n.facts.waitFor(60*time.Second, func(f sc.Fact) bool { return f.Kind == sc.FactAdmitted && f.Conn.ID > 1 }); !ok {
			s.Fatalf("no reconnection: %s", n.facts.summary())
		}
		n.waitConnected(s.T, 5*time.Second)
		s.observe("reconnected: %s", n.facts.summary())
	})
}

// TestPeerDeviceToConsumerHub: a go-bacnet hub function, the image as a
// device connected to it, and a go-bacnet node on it
// (sc.peer-device-to-consumer-hub).
func TestPeerDeviceToConsumerHub(t *testing.T) {
	img := scImage(t)
	top := loadTopology(t)
	p := newPKI(t)
	hubID := newIdentity(t, "gohub", p.site, p.site, hostAlias, "localhost", "127.0.0.1")
	h := newGoHub(t, hubID, 0)
	dev := startPeer(t, img, peerRun{role: "device", certs: newIdentity(t, "device", p.site, p.site).dir,
		hubURI: h.uriForContainer(), awaitReady: true})
	_ = dev
	n := newGoNode(t, newIdentity(t, "node", p.site, p.site), h.uriForHost(), "", nil)

	scenario{id: "sc.peer-device-to-consumer-hub.connect", feature: "hub-function",
		title: "the peer's node connects to the go-bacnet hub function (TLS 1.3, Connect-Request, Connect-Accept)",
		roles: peerOnOwnHub}.run(t, func(s *sct) {
		f, ok := h.facts.waitFor(10*time.Second, func(f sc.Fact) bool {
			return f.Kind == sc.FactAdmitted && f.Conn.PeerCertificate != nil && f.Conn.PeerCertificate.Subject.CommonName == "device"
		})
		if !ok {
			s.Fatalf("no admission of the device: %s", h.facts.summary())
		}
		if h.wire.count(false, bvlcsc.FunctionConnectRequest) == 0 || h.wire.count(true, bvlcsc.FunctionConnectAccept) == 0 {
			s.Fatalf("no Connect-Request/Connect-Accept: %s", h.wire.summary())
		}
		// The device sends no Hello header option (AB.2.3.1.2): unknown
		// capabilities, in the fact and in the hub's connection list.
		listed, found := sc.Capabilities{}, false
		for _, ci := range h.Connections() {
			if ci.ID == f.Conn.ID {
				listed, found = ci.PeerCapabilities, true
			}
		}
		if f.Conn.PeerCapabilities != (sc.Capabilities{}) || !found || listed != (sc.Capabilities{}) || h.facts.count(sc.FactMalformed) != 0 {
			s.Fatalf("peer capabilities %+v, listed %v %+v, %d malformed", f.Conn.PeerCapabilities, found, listed, h.facts.count(sc.FactMalformed))
		}
		s.observe("device VMAC %s, Device UUID %s (claimed); the hub verified TLS 1.3 and the certificate; no Hello option, capabilities %+v",
			f.Conn.PeerVMAC, f.Conn.PeerUUID, f.Conn.PeerCapabilities)
	})

	scenario{id: "sc.peer-device-to-consumer-hub.read", feature: "hub-forwarding",
		title: "a go-bacnet client discovers and reads the peer device through the go-bacnet hub function",
		roles: map[string]string{"hub": ownName, "client": ownName, "server": peerName}}.run(t, func(s *sct) {
		n.waitConnected(s.T, 20*time.Second)
		mustReadName(s.T, newClient(s.T, n.Node), top.Roles.Device.DeviceInstance, top.Roles.Device.ObjectName)
	})

	scenario{id: "sc.peer-device-to-consumer-hub.heartbeat", feature: "heartbeat",
		title: "the go-bacnet hub function answers the peer node's Heartbeat-Request (AB.6.3; the peer's heartbeat timeout is 60 s)",
		roles: peerOnOwnHub}.run(t, func(s *sct) {
		_, ok := h.wire.waitFor(90*time.Second, func(m wireMsg) bool {
			return !m.out && m.err == nil && m.m.Function == bvlcsc.FunctionHeartbeatRequest
		})
		if !ok {
			s.Fatalf("no Heartbeat-Request from the peer: %s", h.wire.summary())
		}
		if _, ok := h.wire.waitFor(5*time.Second, func(m wireMsg) bool {
			return m.out && m.err == nil && m.m.Function == bvlcsc.FunctionHeartbeatACK
		}); !ok {
			s.Fatalf("no Heartbeat-ACK: %s", h.wire.summary())
		}
		devConn := deviceConn(s, h)
		if _, closed := h.facts.waitFor(0, func(f sc.Fact) bool { return f.Kind == sc.FactClosed && f.Conn.ID == devConn }); closed {
			s.Fatalf("the device's connection closed: %s", h.facts.summary())
		}
	})

	scenario{id: "sc.peer-device-to-consumer-hub.disconnect", feature: "disconnect",
		title: "the go-bacnet hub function's Close sends Disconnect-Request; the peer node answers Disconnect-ACK (AB.6.2.3)",
		roles: peerOnOwnHub}.run(t, func(s *sct) {
		if err := h.close(); err != nil {
			s.Fatal(err)
		}
		devConn := deviceConn(s, h)
		if f, ok := h.facts.waitFor(factWait, func(f sc.Fact) bool { return f.Kind == sc.FactClosed && f.Conn.ID == devConn }); !ok || f.Err != nil {
			s.Fatalf("device connection closed with %+v; %s", f, h.facts.summary())
		}
		var req, ack bool
		for _, m := range h.wire.snapshot() {
			req = req || (m.out && m.m.Function == bvlcsc.FunctionDisconnectRequest)
			ack = ack || (!m.out && m.m.Function == bvlcsc.FunctionDisconnectACK)
		}
		if !req || !ack {
			s.Fatalf("Disconnect-Request %v, Disconnect-ACK %v: %s", req, ack, h.wire.summary())
		}
	})

	scenario{id: "sc.peer-device-to-consumer-hub.recovery", feature: "reconnect",
		title: "the peer node reconnects to a go-bacnet hub function restarted on the same port",
		roles: peerOnOwnHub}.run(t, func(s *sct) {
		h2 := newGoHub(s.T, hubID, h.port)
		if _, ok := h2.facts.waitFor(60*time.Second, func(f sc.Fact) bool {
			return f.Kind == sc.FactAdmitted && f.Conn.PeerCertificate != nil && f.Conn.PeerCertificate.Subject.CommonName == "device"
		}); !ok {
			s.Fatalf("the device did not reconnect: %s", h2.facts.summary())
		}
	})
}

// TestTLSNegative: certificates AB.7.4 refuses, on both sides
// (sc.tls-negative).
func TestTLSNegative(t *testing.T) {
	img := scImage(t)
	p := newPKI(t)
	port := freePort(t)
	startPeer(t, img, peerRun{role: "hub", certs: newIdentity(t, "hub", p.site, p.site, "localhost", "127.0.0.1").dir,
		publish: port, awaitReady: true})
	uri := fmt.Sprintf("wss://127.0.0.1:%d/", port)
	expired := func(t *testing.T, name string) identity {
		return newIdentityValidity(t, name, p.site, p.site, time.Now().Add(-48*time.Hour), time.Now().Add(-24*time.Hour), hostAlias, "localhost")
	}

	refusedNode := func(s *sct, id identity) *goNode {
		n := newGoNode(s.T, id, uri, "", func(c *sc.NodeConfig) { c.Reconnect = 500 * time.Millisecond })
		if _, ok := n.facts.waitFor(15*time.Second, kind(sc.FactRefused)); !ok {
			s.Fatalf("no refusal: %s", n.facts.summary())
		}
		time.Sleep(2 * time.Second)
		if n.facts.count(sc.FactAdmitted) != 0 || n.Status() != sc.HubNotConnected {
			s.Fatalf("admitted: %s", n.facts.summary())
		}
		return n
	}

	scenario{id: "sc.tls-negative.peer-hub-refuses-other-ca", feature: "certificate-validation",
		title: "the peer's hub refuses a go-bacnet node whose certificate another CA signed (AB.7.4 (d))",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		n := refusedNode(s, newIdentity(s.T, "rogue", p.other, p.site))
		s.observe("node refused: %s", firstErr(n.facts, sc.FactRefused))
	})

	scenario{id: "sc.tls-negative.peer-hub-refuses-expired", feature: "certificate-validation",
		title: "the peer's hub refuses a go-bacnet node whose certificate has expired (AB.7.4 (b))",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		n := refusedNode(s, expired(s.T, "expired-node"))
		s.observe("node refused: %s", firstErr(n.facts, sc.FactRefused))
	})

	scenario{id: "sc.tls-negative.peer-hub-refuses-no-certificate", feature: "mutual-authentication",
		title: "the peer's hub refuses a client that presents no certificate (mutual authentication, AB.7.4)",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cfg := &tls.Config{RootCAs: newIdentity(s.T, "x", p.site, p.site).tls.RootCAs, MinVersion: tls.VersionTLS13, ServerName: "localhost"}
		c, err := rawDial(ctx, uri, cfg)
		if err == nil {
			// TLS 1.3: the client's handshake completes before the
			// server checks the client's certificate; the refusal ends
			// the connection at the first exchange.
			_, err = connectRaw(ctx, c, s.T)
			c.Abort()
		}
		if err == nil {
			s.Fatal("connected without a certificate")
		}
		s.observe("refused: %v", err)
	})

	scenario{id: "sc.tls-negative.consumer-node-refuses-peer-hub-other-ca", feature: "certificate-validation",
		title: "a go-bacnet node refuses the peer's hub whose certificate another CA signed (AB.7.4 (d))",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		port2 := freePort(s.T)
		startPeer(s.T, img, peerRun{role: "hub", certs: newIdentity(s.T, "hub", p.other, p.site, "localhost").dir,
			publish: port2, awaitReady: true})
		n := newGoNode(s.T, newIdentity(s.T, "node", p.site, p.site), fmt.Sprintf("wss://127.0.0.1:%d/", port2), "", nil)
		f, ok := n.facts.waitFor(15*time.Second, kind(sc.FactRefused))
		if !ok || !errors.Is(f.Err, sc.ErrPeerCertificate) {
			s.Fatalf("want a refusal with ErrPeerCertificate: %s", n.facts.summary())
		}
		if n.facts.count(sc.FactAdmitted) != 0 {
			s.Fatalf("admitted: %s", n.facts.summary())
		}
	})

	scenario{id: "sc.tls-negative.consumer-hub-refuses-peer-other-ca", feature: "certificate-validation",
		title: "the go-bacnet hub function refuses the peer's node whose certificate another CA signed (AB.7.4 (d))",
		roles: peerOnOwnHub}.run(t, func(s *sct) {
		h := newGoHub(s.T, newIdentity(s.T, "gohub", p.site, p.site, hostAlias), 0)
		dev := startPeer(s.T, img, peerRun{role: "device", certs: newIdentity(s.T, "device", p.other, p.site).dir, hubURI: h.uriForContainer()})
		if _, err := dev.waitReady(1, 15*time.Second); err == nil {
			s.Fatal("the device became ready (connected)")
		}
		if c := h.facts.count(sc.FactAdmitted); c != 0 {
			s.Fatalf("admitted: %s", h.facts.summary())
		}
	})

	scenario{id: "sc.tls-negative.consumer-hub-refuses-peer-expired", feature: "certificate-validation",
		title: "the go-bacnet hub function refuses the peer's node whose certificate has expired (AB.7.4 (b))",
		roles: peerOnOwnHub}.run(t, func(s *sct) {
		h := newGoHub(s.T, newIdentity(s.T, "gohub", p.site, p.site, hostAlias), 0)
		dev := startPeer(s.T, img, peerRun{role: "device", certs: expired(s.T, "device").dir, hubURI: h.uriForContainer()})
		if _, err := dev.waitReady(1, 15*time.Second); err == nil {
			s.Fatal("the device became ready (connected)")
		}
		if c := h.facts.count(sc.FactAdmitted); c != 0 {
			s.Fatalf("admitted: %s", h.facts.summary())
		}
	})
}

// TestTLSVersions records which TLS versions the peer's hub negotiates:
// TLS 1.3 is mandatory, others a local matter declared in the PICS
// (135-2020cd, AB.7.4). go-bacnet negotiates TLS 1.3 only.
func TestTLSVersions(t *testing.T) {
	img := scImage(t)
	p := newPKI(t)
	port := freePort(t)
	startPeer(t, img, peerRun{role: "hub", certs: newIdentity(t, "hub", p.site, p.site, "localhost", "127.0.0.1").dir,
		publish: port, awaitReady: true})
	uri := fmt.Sprintf("wss://127.0.0.1:%d/", port)
	id := newIdentity(t, "node", p.site, p.site)

	probe := func(s *sct, minV, maxV uint16) (uint16, bvlcsc.Function, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cfg := id.tls.Clone()
		cfg.MinVersion, cfg.MaxVersion, cfg.ServerName = minV, maxV, "localhost"
		c, err := rawDial(ctx, uri, cfg)
		if err != nil {
			return 0, 0, err
		}
		defer c.Abort()
		f, err := connectRaw(ctx, c, s.T)
		return c.ConnectionState().Version, f, err
	}

	scenario{id: "sc.tls.peer-hub-tls13", feature: "tls-version",
		title: "the peer's hub negotiates TLS 1.3 and answers Connect-Request with Connect-Accept",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		v, f, err := probe(s, tls.VersionTLS13, tls.VersionTLS13)
		if err != nil || v != tls.VersionTLS13 || f != bvlcsc.FunctionConnectAccept {
			s.Fatalf("version %#04x, answer %v, error %v", v, f, err)
		}
	})

	scenario{id: "sc.tls.peer-hub-tls12-capability", feature: "tls-version",
		title: "capability record: the TLS versions other than 1.3 the peer's hub accepts (a local matter, AB.7.4)",
		roles: nodeOnPeerHub}.run(t, func(s *sct) {
		v, f, err := probe(s, tls.VersionTLS12, tls.VersionTLS12)
		// Recorded behaviour of bacnet-stack 1.7.0 with libwebsockets
		// v4.3.10 and OpenSSL 3 (no TLS version setting in its
		// configuration): TLS 1.2 is accepted. A change is noticed here.
		if err != nil || v != tls.VersionTLS12 || f != bvlcsc.FunctionConnectAccept {
			s.Fatalf("TLS 1.2: version %#04x, answer %v, error %v (recorded: accepted)", v, f, err)
		}
		s.observe("the peer's hub accepts BACnet/SC over TLS 1.2 as well as 1.3; go-bacnet negotiates TLS 1.3 only")
	})
}

// TestDirectConnect: direct connections (AB.4) are not implemented by
// go-bacnet.
func TestDirectConnect(t *testing.T) {
	scenario{id: "sc.direct-connect", feature: "direct-connection",
		title: "direct connection between two nodes (AB.4), with address resolution",
		roles: map[string]string{"initiating": ownName, "accepting": peerName}}.run(t, func(s *sct) {
		s.notCovered("go-bacnet implements no direct connection and no node switch (AB.4); bacnet-stack 1.7.0 has them (BACNET_SC_DIRECT_CONNECT_*)")
	})
}

// TestRegressionOwnHub runs go-bacnet against go-bacnet: a regression test,
// not interoperability evidence. Both sides use the default, the Hello
// option in every Connect-Request and Connect-Accept, and record each
// other's (capabilities 0).
func TestRegressionOwnHub(t *testing.T) {
	scenario{id: "sc.regression.node-to-own-hub", feature: "hub-forwarding", regression: true,
		title: "go-bacnet client and server on two go-bacnet nodes through a go-bacnet hub function (regression)",
		roles: map[string]string{"hub": ownName, "client": ownName, "server": ownName}}.run(t, func(s *sct) {
		p := newPKI(s.T)
		h := newGoHub(s.T, newIdentity(s.T, "gohub", p.site, p.site), 0, func(c *sc.HubConfig) { c.LegacyHello = false })
		id := newIdentity(s.T, "node", p.site, p.site)
		a := newGoNode(s.T, id, h.uriForHost(), "", defaultHello)
		b := newGoNode(s.T, id, h.uriForHost(), "", defaultHello)
		a.waitConnected(s.T, 10*time.Second)
		b.waitConnected(s.T, 10*time.Second)
		hello := sc.Capabilities{Hello: true}
		for _, n := range []*goNode{a, b} {
			if f := mustAdmitted(s, n); f.Conn.PeerCapabilities != hello {
				s.Fatalf("the node recorded %+v of the hub", f.Conn.PeerCapabilities)
			}
		}
		for _, ci := range h.Connections() {
			if ci.PeerCapabilities != hello {
				s.Fatalf("the hub recorded %+v of %s", ci.PeerCapabilities, ci.PeerVMAC)
			}
		}
		serveDevice(s.T, a.Node, 4194201)
		mustReadName(s.T, newClient(s.T, b.Node), 4194201, "go-bacnet-4194201")
	})
}

func mustAdmitted(s *sct, n *goNode) sc.Fact {
	s.Helper()
	f, ok := n.facts.waitFor(factWait, kind(sc.FactAdmitted))
	if !ok {
		s.Fatalf("no admission: %s", n.facts.summary())
	}
	return f
}

// factWait bounds the wait for a fact: since go-bacnet v0.23.0 the
// Observer receives facts on a goroutine of its own, so a fact can arrive
// after the call that caused it (WaitConnected, Close) returned. The wait
// ends as soon as the fact is recorded.
const factWait = 10 * time.Second

func firstErr(f *facts, k sc.FactKind) error {
	x, _ := f.waitFor(factWait, kind(k))
	return x.Err
}

// deviceConn returns the ID of the connection the hub admitted for the
// peer's device (certificate "device").
func deviceConn(s *sct, h *goHub) uint64 {
	s.Helper()
	f, ok := h.facts.waitFor(factWait, func(f sc.Fact) bool {
		return f.Kind == sc.FactAdmitted && f.Conn.PeerCertificate != nil && f.Conn.PeerCertificate.Subject.CommonName == "device"
	})
	if !ok {
		s.Fatalf("no admission of the device: %s", h.facts.summary())
	}
	return f.Conn.ID
}
