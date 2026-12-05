// SPDX-License-Identifier: MIT

package sc

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

var npdu = []byte{0x01, 0x04, 0x00, 0x00, 0x01, 0x0C, 0x0C, 0x00, 0x00, 0x00, 0x05, 0x19, 0x55}

func TestNodeConnectsAndExchanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		n := mustNode(t, nodeConfig(p, d, &f))
		a := hub.next()
		if a.uri != primaryURI {
			t.Fatalf("dialed %q", a.uri)
		}
		req := accept(t, a.conn)
		v := n.VMAC()
		if VMAC(req.VMAC) != v || v[0]&0x0F != 0x02 || !v.Valid() {
			t.Fatalf("Connect-Request VMAC %s, node %s", VMAC(req.VMAC), v)
		}
		if req.DeviceUUID != nodeUUID || req.MaxBVLCLength != DefaultMaxBVLCLength || req.MaxNPDULength != DefaultMaxNPDULength {
			t.Fatalf("Connect-Request %+v", req)
		}
		if err := n.WaitConnected(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n.Status() != HubPrimary || n.Local() != v.Endpoint() {
			t.Fatalf("status %v local %v", n.Status(), n.Local())
		}
		synctest.Wait()
		adm := f.of(FactAdmitted)
		if len(adm) != 1 || adm[0].Conn.PeerVMAC != hubVMAC || adm[0].Conn.PeerUUID != hubUUID ||
			adm[0].Conn.PeerCertificate == nil || adm[0].Conn.PeerCertificate.Subject.CommonName != "hub" ||
			adm[0].Conn.Role != Initiating || adm[0].Conn.URI != primaryURI || adm[0].Conn.RemoteAddr == "" {
			t.Fatalf("admitted %+v", adm)
		}

		// Unicast out: an Original-Unicast-NPDU to a VMAC endpoint.
		dest := VMAC{0x12, 0x34, 0x56, 0x78, 0x9A, 0xBC}
		frame, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalUnicastNPDU, Payload: npdu})
		if err := n.Send(context.Background(), bip.OutboundPacket{Data: frame, Destination: dest.Endpoint()}); err != nil {
			t.Fatal(err)
		}
		m := read(t, a.conn)
		if m.Function != bvlcsc.FunctionEncapsulatedNPDU || !m.HasDest || VMAC(m.Dest) != dest || m.HasOrigin ||
			!bytes.Equal(m.Payload, npdu) || len(m.DataOptions) != 0 {
			t.Fatalf("sent %+v", m)
		}
		// Broadcast out, both ways.
		bframe, _ := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: npdu})
		for _, pkt := range []bip.OutboundPacket{{Data: bframe}, {Data: frame, Broadcast: true}, {Data: frame, Destination: BroadcastVMAC.Endpoint()}} {
			if err := n.Send(context.Background(), pkt); err != nil {
				t.Fatal(err)
			}
			if m := read(t, a.conn); VMAC(m.Dest) != BroadcastVMAC || !m.HasDest {
				t.Fatalf("broadcast sent %+v", m)
			}
		}

		// Unicast in, from another node through the hub.
		from := VMAC{0x22, 0, 0, 0, 0, 7}
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 9,
			Origin: bvlcsc.VMAC(from), HasOrigin: true, Payload: npdu,
			DataOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionSecurePath, MustUnderstand: true}}})
		pkt, err := n.Recv(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got, err := bvlc.Parse(pkt.Data, bacnet.DecodeLimits{})
		if err != nil || got.Function != bvlc.FunctionOriginalUnicastNPDU || !bytes.Equal(got.Payload, npdu) || pkt.ImmediatePeer != from.Endpoint() {
			t.Fatalf("received %+v from %v: %v", got, pkt.ImmediatePeer, err)
		}
		// Broadcast in.
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 10,
			Origin: bvlcsc.VMAC(from), HasOrigin: true, Dest: bvlcsc.BroadcastVMAC, HasDest: true, Payload: npdu})
		pkt, _ = n.Recv(context.Background())
		if got, _ := bvlc.Parse(pkt.Data, bacnet.DecodeLimits{}); got.Function != bvlc.FunctionOriginalBroadcastNPDU {
			t.Fatalf("broadcast received as %v", got.Function)
		}
		// From the hub's node itself (no origin): the Connect-Accept VMAC.
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 11, Payload: npdu})
		if pkt, _ = n.Recv(context.Background()); pkt.ImmediatePeer != hubVMAC.Endpoint() {
			t.Fatalf("from %v", pkt.ImmediatePeer)
		}
		// A unicast for another node is dropped (AB.5.4); the next message
		// arrives.
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 12,
			Dest: bvlcsc.VMAC(from), HasDest: true, Payload: npdu})
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 13, Payload: []byte{1, 0}})
		if pkt, _ = n.Recv(context.Background()); !bytes.HasSuffix(pkt.Data, []byte{1, 0}) {
			t.Fatalf("got % X", pkt.Data)
		}

		closeNode(t, n, a.conn)
		synctest.Wait()
		if !f.has(FactClosed, nil) || f.of(FactClosed)[0].Err != nil {
			t.Fatalf("closed facts %+v", f.of(FactClosed))
		}
		if _, err := n.Recv(context.Background()); !errors.Is(err, ErrClosed) || !errors.Is(err, bacnet.ErrClosed) {
			t.Fatalf("Recv after Close: %v", err)
		}
		if err := n.Send(context.Background(), bip.OutboundPacket{Data: frame, Destination: dest.Endpoint()}); !errors.Is(err, ErrClosed) {
			t.Fatalf("Send after Close: %v", err)
		}
		if err := n.WaitConnected(context.Background()); !errors.Is(err, ErrClosed) {
			t.Fatalf("WaitConnected after Close: %v", err)
		}
		if err := n.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNodeDuplicateVMAC(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		n := mustNode(t, nodeConfig(p, d, &f))
		a := hub.next()
		m := read(t, a.conn)
		first, _ := bvlcsc.ParseConnect(m.Payload)
		nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionConnectRequest, Code: bvlcsc.ResultNAK,
			ErrorClass: ErrorClassCommunication, ErrorCode: ErrorCodeNodeDuplicateVMAC}.Append(nil)
		// A NAK with another message ID does not answer the request.
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: m.MessageID + 1, Payload: nak})
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: m.MessageID, Payload: nak})
		start := time.Now()
		b := hub.next() // after the reconnect timeout
		if time.Since(start) < 2*time.Second {
			t.Fatalf("reconnected after %v", time.Since(start))
		}
		second := accept(t, b.conn)
		if second.VMAC == first.VMAC || VMAC(second.VMAC)[0]&0x0F != 0x02 {
			t.Fatalf("VMAC %x then %x", first.VMAC, second.VMAC)
		}
		synctest.Wait()
		vf := f.of(FactVMAC)
		if len(vf) != 1 || vf[0].VMAC != VMAC(second.VMAC) {
			t.Fatalf("VMAC facts %+v", vf)
		}
		var ne *NAKError
		if r := f.of(FactRefused); len(r) != 1 || !errors.As(r[0].Err, &ne) || ne.Code != ErrorCodeNodeDuplicateVMAC {
			t.Fatalf("refused %+v", r)
		}
		_ = n.WaitConnected(context.Background())
		closeNode(t, n, b.conn)
	})
}

func TestNodeRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		cfg := nodeConfig(p, d, &f)
		cfg.ConnectWait = 5 * time.Second
		n := mustNode(t, cfg)

		// Another NAK: refused, retried after the reconnect timeout with the
		// same VMAC.
		a := hub.next()
		m := read(t, a.conn)
		nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionConnectRequest, Code: bvlcsc.ResultNAK,
			ErrorClass: ErrorClassCommunication, ErrorCode: ErrorCodeParameterOutOfRange, ErrorDetails: "no"}.Append(nil)
		// Messages before Connect-Accept are discarded, a malformed one
		// answered.
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatACK, MessageID: 1})
		writeRaw(t, a.conn, []byte{0x01, 0x00, 0x00, 0x05})
		if r := read(t, a.conn); r.Function != bvlcsc.FunctionResult {
			t.Fatalf("got %v", r.Function)
		}
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: m.MessageID, Payload: nak})
		v := n.VMAC()

		// Connect wait timeout: the hub never answers.
		b := hub.next()
		read(t, b.conn)
		c := hub.next() // after connect wait + reconnect (doubled)
		if n.VMAC() != v {
			t.Fatal("VMAC changed without a collision")
		}
		synctest.Wait()
		if !f.has(FactRefused, ErrConnectWait) {
			t.Fatalf("refused %+v", f.of(FactRefused))
		}
		var ne *NAKError
		if r := f.of(FactRefused); !errors.As(r[0].Err, &ne) || ne.Code != ErrorCodeParameterOutOfRange || ne.Details != "no" {
			t.Fatalf("first refusal %+v", r[0])
		}
		if !f.has(FactMalformed, bacnet.ErrMalformed) {
			t.Fatal("no malformed fact")
		}
		accept(t, c.conn)
		_ = n.WaitConnected(context.Background())
		closeNode(t, n, c.conn)
	})
}
