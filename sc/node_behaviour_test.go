// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
)

func TestNodeHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		n := mustNode(t, nodeConfig(p, d, &f))
		a := hub.next()
		accept(t, a.conn)
		_ = n.WaitConnected(context.Background())
		start := time.Now()
		// Nothing received for the heartbeat timeout: Heartbeat-Request.
		m := read(t, a.conn)
		if m.Function != bvlcsc.FunctionHeartbeatRequest || time.Since(start) != 30*time.Second {
			t.Fatalf("%v after %v", m.Function, time.Since(start))
		}
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatACK, MessageID: m.MessageID})
		// Traffic from the hub defers the next one.
		time.Sleep(20 * time.Second)
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionAdvertisement, MessageID: 5,
			Payload: []byte{1, 0, 0x06, 0x40, 0x05, 0xD9}})
		start = time.Now()
		m = read(t, a.conn)
		if m.Function != bvlcsc.FunctionHeartbeatRequest || time.Since(start) != 30*time.Second {
			t.Fatalf("%v after %v", m.Function, time.Since(start))
		}
		// No answer: the connection fails after another heartbeat timeout,
		// and the node reconnects.
		b := hub.next()
		synctest.Wait()
		if !f.has(FactClosed, ErrHeartbeat) {
			t.Fatalf("closed %+v", f.of(FactClosed))
		}
		select {
		case <-a.conn.Closed():
		default:
			t.Fatal("failed connection not closed")
		}
		accept(t, b.conn)
		_ = n.WaitConnected(context.Background())
		closeNode(t, n, b.conn)
	})
}

func TestNodeAnswersHeartbeatAndPeerDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		n := mustNode(t, nodeConfig(p, d, &f))
		a := hub.next()
		accept(t, a.conn)
		_ = n.WaitConnected(context.Background())
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 77})
		if m := read(t, a.conn); m.Function != bvlcsc.FunctionHeartbeatACK || m.MessageID != 77 {
			t.Fatalf("got %v %d", m.Function, m.MessageID)
		}
		// An unsolicited Disconnect-ACK changes nothing.
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: 1})
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectRequest, MessageID: 78})
		if m := read(t, a.conn); m.Function != bvlcsc.FunctionDisconnectACK || m.MessageID != 78 {
			t.Fatalf("got %v %d", m.Function, m.MessageID)
		}
		<-a.conn.Closed()
		b := hub.next()
		synctest.Wait()
		if !f.has(FactClosed, ErrDisconnected) {
			t.Fatalf("closed %+v", f.of(FactClosed))
		}
		accept(t, b.conn)
		_ = n.WaitConnected(context.Background())
		// Close: Disconnect-Request; a NAK to it ends the connection too.
		done := make(chan struct{})
		go func() {
			defer close(done)
			m := read(t, b.conn)
			if m.Function != bvlcsc.FunctionDisconnectRequest {
				t.Errorf("got %v", m.Function)
			}
			nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionDisconnectRequest, Code: bvlcsc.ResultNAK,
				ErrorClass: ErrorClassCommunication, ErrorCode: ErrorCodeParameterOutOfRange}.Append(nil)
			write(t, b.conn, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: m.MessageID, Payload: nak})
		}()
		start := time.Now()
		_ = n.Close()
		<-done
		if time.Since(start) >= DefaultDisconnectWait {
			t.Fatalf("Close took %v", time.Since(start))
		}
		synctest.Wait()
		if !f.has(FactNAKReceived, nil) {
			t.Fatal("no NAK fact")
		}
	})
}

func TestNodeCloseWithoutAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		n := mustNode(t, nodeConfig(p, d, nil))
		a := hub.next()
		accept(t, a.conn)
		_ = n.WaitConnected(context.Background())
		go func() { read(t, a.conn) }()
		start := time.Now()
		_ = n.Close()
		if time.Since(start) != DefaultDisconnectWait {
			t.Fatalf("Close took %v", time.Since(start))
		}
		<-a.conn.Closed()
	})
}

func TestNodeFailover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		cfg := nodeConfig(p, d, &f)
		cfg.FailoverHubURI = failoverURI
		down := errors.New("primary down")
		hub.fail.Store(primaryURI, down)
		n := mustNode(t, cfg)
		a := hub.next()
		if a.uri != failoverURI {
			t.Fatalf("dialed %q", a.uri)
		}
		accept(t, a.conn)
		_ = n.WaitConnected(context.Background())
		if n.Status() != HubFailover {
			t.Fatalf("status %v", n.Status())
		}
		// An Advertisement-Solicitation gets the failover status.
		from := VMAC{0x32, 1, 1, 1, 1, 1}
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionAdvertisementSolicitation, MessageID: 3,
			Origin: bvlcsc.VMAC(from), HasOrigin: true})
		m := read(t, a.conn)
		adv, err := bvlcsc.ParseAdvertisement(m.Payload)
		if m.Function != bvlcsc.FunctionAdvertisement || VMAC(m.Dest) != from || m.MessageID == 3 || err != nil ||
			adv.HubStatus != bvlcsc.HubConnectedFailover || adv.AcceptsDirect || adv.MaxNPDULength != DefaultMaxNPDULength {
			t.Fatalf("advertisement %+v %+v %v", m, adv, err)
		}
		// The primary comes back: connected to it, the failover one is
		// disconnected.
		hub.fail.Delete(primaryURI)
		b := hub.next()
		if b.uri != primaryURI {
			t.Fatalf("dialed %q", b.uri)
		}
		accept(t, b.conn)
		if m := read(t, a.conn); m.Function != bvlcsc.FunctionDisconnectRequest {
			t.Fatalf("failover got %v", m.Function)
		} else {
			write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: m.MessageID})
		}
		<-a.conn.Closed()
		synctest.Wait()
		if n.Status() != HubPrimary {
			t.Fatalf("status %v", n.Status())
		}
		synctest.Wait()
		if !f.has(FactRefused, down) {
			t.Fatal("no refusal of the primary")
		}
		closeNode(t, n, b.conn)
	})
}

func TestNodeFailoverLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		cfg := nodeConfig(p, d, &f)
		cfg.FailoverHubURI = failoverURI
		hub.fail.Store(primaryURI, errors.New("primary down"))
		n := mustNode(t, cfg)
		a := hub.next()
		accept(t, a.conn)
		_ = n.WaitConnected(context.Background())
		// The primary is retried at a doubling interval up to MaxReconnect
		// while the failover connection lasts.
		answered := respond(a.conn)
		start := time.Now()
		time.Sleep(1700 * time.Second)
		if r := len(f.of(FactRefused)); r != 11 { // 1 + at 2, 6, 14, …, 1022, 1622 s
			t.Fatalf("%d refusals in %v", r, time.Since(start))
		}
		// The failover connection is lost; the primary is still down.
		a.conn.Abort()
		<-answered
		b := hub.next()
		if b.uri != failoverURI {
			t.Fatalf("dialed %q", b.uri)
		}
		accept(t, b.conn)
		_ = n.WaitConnected(context.Background())
		// Close while on failover.
		closeNode(t, n, b.conn)
	})
}

// A failover hub connection that ends is followed by the reconnect timeout
// (AB.6.1), as a primary one is, however often it is admitted and lost.
func TestNodeFailoverLostWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		cfg := nodeConfig(p, d, nil)
		cfg.FailoverHubURI = failoverURI
		hub.fail.Store(primaryURI, errors.New("primary down"))
		n := mustNode(t, cfg)
		defer func() { _ = n.Close() }() // after a failure too: the bubble ends
		var last time.Time
		for i := range 4 {
			a := hub.next()
			if a.uri != failoverURI {
				t.Fatalf("dialed %q", a.uri)
			}
			if d := time.Since(last); i > 0 && d != cfg.Reconnect {
				t.Errorf("connection %d opened %v after the loss, want %v", i, d, cfg.Reconnect)
			}
			accept(t, a.conn)
			_ = n.WaitConnected(context.Background())
			a.conn.Abort()
			last = time.Now()
		}
		// Close does not wait for the reconnect timeout.
		synctest.Wait()
		_ = n.Close()
		if d := time.Since(last); d != 0 {
			t.Errorf("closed after %v", d)
		}
	})
}

// A primary hub connection restored from the failover hub and then lost is
// followed by the reconnect timeout too, before the primary is dialed again.
func TestNodeRestoredPrimaryLostWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		cfg := nodeConfig(p, d, nil)
		cfg.FailoverHubURI = failoverURI
		hub.fail.Store(primaryURI, errors.New("primary down"))
		n := mustNode(t, cfg)
		defer func() { _ = n.Close() }() // after a failure too: the bubble ends
		a := hub.next()
		accept(t, a.conn)
		answered := respond(a.conn)
		hub.fail.Delete(primaryURI)
		b := hub.next()
		accept(t, b.conn)
		<-answered // the failover connection is disconnected
		synctest.Wait()
		b.conn.Abort()
		lost := time.Now()
		c := hub.next()
		if d := time.Since(lost); d != cfg.Reconnect || c.uri != primaryURI {
			t.Errorf("dialed %q %v after the loss, want the primary after %v", c.uri, d, cfg.Reconnect)
		}
		accept(t, c.conn)
		_ = n.WaitConnected(context.Background())
		closeNode(t, n, c.conn)
	})
}

func TestNodeMessages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		n := mustNode(t, nodeConfig(p, d, &f))
		a := hub.next()
		accept(t, a.conn)
		_ = n.WaitConnected(context.Background())
		from := bvlcsc.VMAC{0x42, 9, 9, 9, 9, 9}
		mu := bvlcsc.HeaderOption{Type: 7, MustUnderstand: true}
		nak := func(m bvlcsc.Message) bvlcsc.Result {
			t.Helper()
			if m.Function != bvlcsc.FunctionResult {
				t.Fatalf("got %v", m.Function)
			}
			r, err := bvlcsc.ParseResult(m.Payload)
			if err != nil || r.Code != bvlcsc.ResultNAK {
				t.Fatalf("result %+v %v", r, err)
			}
			return r
		}
		cases := []struct {
			name   string
			msg    bvlcsc.Message
			code   uint16
			marker byte
		}{
			{"must understand", bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1, Origin: from, HasOrigin: true,
				DestOptions: []bvlcsc.HeaderOption{{Type: 9}, mu}, Payload: npdu}, ErrorCodeHeaderNotUnderstood, mu.Marker()},
			{"address resolution", bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, MessageID: 2, Origin: from, HasOrigin: true},
				ErrorCodeOptionalFunctionalityNotSupported, 0},
			{"proprietary", bvlcsc.Message{Function: bvlcsc.FunctionProprietaryMessage, MessageID: 3, Payload: []byte{0, 7, 1}},
				ErrorCodeBVLCProprietaryFunctionUnknown, 0},
		}
		for _, tc := range cases {
			write(t, a.conn, tc.msg)
			m := read(t, a.conn)
			r := nak(m)
			if r.ErrorCode != tc.code || r.ErrorHeaderMarker != tc.marker || r.ResultFor != tc.msg.Function || m.MessageID != tc.msg.MessageID ||
				m.HasDest != tc.msg.HasOrigin || (m.HasDest && m.Dest != from) {
				t.Fatalf("%s: %+v %+v", tc.name, m, r)
			}
		}
		// Broadcasts are not answered: the next answer is to the probe.
		for _, msg := range []bvlcsc.Message{
			{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 4, Origin: from, HasOrigin: true, Dest: bvlcsc.BroadcastVMAC, HasDest: true,
				DestOptions: []bvlcsc.HeaderOption{mu}, Payload: npdu},
			{Function: bvlcsc.FunctionProprietaryMessage, MessageID: 5, Dest: bvlcsc.BroadcastVMAC, HasDest: true, Payload: []byte{0, 7, 1}},
			// A BVLC-Result is never answered, a malformed one neither.
			{Function: bvlcsc.FunctionResult, MessageID: 6, Payload: []byte{1, 0}},
			// Nothing to do once connected.
			{Function: bvlcsc.FunctionConnectRequest, MessageID: 7, Payload: make([]byte, 26)},
			{Function: bvlcsc.FunctionAddressResolutionACK, MessageID: 8},
		} {
			write(t, a.conn, msg)
		}
		writeRaw(t, a.conn, []byte{0x00, 0x00, 0x00, 0x09, 0x01})
		// Shorter than the header: no message ID to answer with.
		writeRaw(t, a.conn, []byte{0x0A, 0x00, 0x00})
		// An originating VMAC that no node can have is dropped.
		writeRaw(t, a.conn, append([]byte{0x01, 0x08, 0x00, 0x0A, 0, 0, 0, 0, 0, 0}, npdu...))
		// Malformed unicasts: the codec's NAK.
		probe := []struct {
			raw  []byte
			code uint16
		}{
			{[]byte{0x0D, 0x00, 0x00, 0x0B}, ErrorCodeBVLCFunctionUnknown},
			{[]byte{0x01, 0x00, 0x00, 0x0C}, 149}, // PAYLOAD_EXPECTED
			{[]byte{0x01, 0x04, 0x00, 0x0D, 1, 2}, ErrorCodeMessageIncomplete},
		}
		for _, pr := range probe {
			writeRaw(t, a.conn, pr.raw)
			m := read(t, a.conn)
			if r := nak(m); r.ErrorCode != pr.code || r.ErrorClass != ErrorClassCommunication {
				t.Fatalf("% X: %+v", pr.raw, r)
			}
		}
		synctest.Wait()
		if len(f.of(FactNAKSent)) != len(cases)+len(probe) || len(f.of(FactMalformed)) != len(probe)+3 {
			t.Fatalf("NAKs sent %d malformed %d", len(f.of(FactNAKSent)), len(f.of(FactMalformed)))
		}
		select {
		case pkt := <-n.recv:
			t.Fatalf("delivered % X", pkt.Data)
		default:
		}
		closeNode(t, n, a.conn)
	})
}

func TestNodeTLSRefusals(t *testing.T) {
	type tlsCase struct {
		hub  *tls.Config // the hub's base configuration
		node *tls.Config // a transport that ignores the node's configuration
		sub  string
		want error
	}
	cases := map[string]func(p pki) tlsCase{
		"hub signed by another CA": func(p pki) tlsCase {
			other := sctest.MustIssue(sctest.Template{Name: "other CA", CA: true}, nil)
			return tlsCase{hub: sctest.Config(sctest.MustIssue(sctest.Template{Name: "rogue hub"}, &other).TLS(), p.ca), want: ErrPeerCertificate}
		},
		"hub signed by an intermediate": func(p pki) tlsCase {
			inter := sctest.MustIssue(sctest.Template{Name: "intermediate", CA: true}, &p.ca)
			return tlsCase{hub: sctest.Config(sctest.MustIssue(sctest.Template{Name: "hub"}, &inter).TLS(inter), p.ca), want: ErrPeerCertificate}
		},
		"hub certificate expired": func(p pki) tlsCase {
			old := sctest.MustIssue(sctest.Template{Name: "old hub", NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(-time.Hour)}, &p.ca)
			return tlsCase{hub: sctest.Config(old.TLS(), p.ca), want: ErrPeerCertificate}
		},
		"wrong subprotocol": func(p pki) tlsCase {
			return tlsCase{hub: p.hubTLS(), sub: SubprotocolDirect, want: ErrSubprotocol}
		},
		"transport negotiates TLS 1.2": func(p pki) tlsCase {
			return tlsCase{hub: p.hubTLS(), node: &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12, //nolint:gosec // the test of the node's own check
				Certificates: []tls.Certificate{p.node.TLS()}}, want: ErrTLSVersion}
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				tc := mk(p)
				var f facts
				hubCfg, err := testTLS(tc.hub)
				if err != nil {
					t.Fatal(err)
				}
				if tc.node != nil {
					// The hub side accepts TLS 1.2 here: only the node's
					// check after the handshake refuses it.
					hubCfg = hubCfg.Clone()
					hubCfg.MinVersion = tls.VersionTLS12
					hubCfg.VerifyConnection = nil
				}
				conns := make(chan *sctest.Conn, 4)
				d := pipeDialer{d: &sctest.Dialer{Server: hubCfg, Subprotocol: tc.sub,
					Accept: func(_ string, c *sctest.Conn) { conns <- c }}, tls: tc.node}
				n := mustNode(t, nodeConfig(p, d, &f))
				for len(f.of(FactRefused)) == 0 {
					time.Sleep(time.Second)
				}
				_ = n.Close()
				if r := f.of(FactRefused); !errors.Is(r[0].Err, tc.want) {
					t.Fatalf("refused with %v, want %v", r[0].Err, tc.want)
				}
				if len(f.of(FactAdmitted)) != 0 {
					t.Fatal("admitted")
				}
				synctest.Wait()
				close(conns)
				for c := range conns {
					c.Abort()
				}
			})
		})
	}
}
