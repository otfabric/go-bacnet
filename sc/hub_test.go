// SPDX-License-Identifier: MIT

package sc

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
)

var (
	vmacA = VMAC{0x12, 0, 0, 0, 0, 0x0A}
	vmacB = VMAC{0x22, 0, 0, 0, 0, 0x0B}
	vmacC = VMAC{0x32, 0, 0, 0, 0, 0x0C}
)

// closeHub closes h while the node ends answer its Disconnect-Requests.
func closeHub(t testing.TB, h *Hub, ends ...nodeEnd) {
	t.Helper()
	var done []<-chan struct{}
	for _, e := range ends {
		done = append(done, e.answerClose())
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	for i, d := range done {
		ends[i].c.Abort()
		<-d
	}
}

func TestHubForwards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		h := mustHub(t, hubConfig(p, l, &f))
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		b := mustJoin(t, l, p, vmacB, uuidN(2))
		c := mustJoin(t, l, p, vmacC, uuidN(3))
		synctest.Wait()
		if len(h.Connections()) != 3 || h.VMAC() != hubVMAC || h.Addr() != "pipe" {
			t.Fatalf("%d connections", len(h.Connections()))
		}
		synctest.Wait()
		if adm := f.of(FactAdmitted); len(adm) != 3 || adm[0].Conn.Role != Accepting || adm[0].Conn.PeerCertificate.Subject.CommonName != "node" {
			t.Fatalf("admitted %+v", adm)
		}

		// Unicast: origin added (a claimed origin replaced), destination
		// removed, options and payload as sent.
		opts := []bvlcsc.HeaderOption{{Type: bvlcsc.OptionSecurePath, MustUnderstand: true}}
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1, HasOrigin: true, Origin: bvlcsc.VMAC(vmacC),
			HasDest: true, Dest: bvlcsc.VMAC(vmacB), DataOptions: opts, Payload: npdu})
		m := read(t, b.c)
		if m.Function != bvlcsc.FunctionEncapsulatedNPDU || m.MessageID != 1 || !m.HasOrigin || VMAC(m.Origin) != vmacA || m.HasDest ||
			len(m.DataOptions) != 1 || !bytes.Equal(m.Payload, npdu) {
			t.Fatalf("forwarded %+v", m)
		}
		// Broadcast: to every other node, the destination kept.
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 2,
			HasDest: true, Dest: bvlcsc.BroadcastVMAC, Payload: npdu})
		for _, e := range []nodeEnd{b, c} {
			if m := read(t, e.c); !m.HasDest || m.Dest != bvlcsc.BroadcastVMAC || VMAC(m.Origin) != vmacA || m.MessageID != 2 {
				t.Fatalf("broadcast %+v", m)
			}
		}
		// Unknown destination, and the sender itself: discarded. A
		// Heartbeat-Request is answered, and nothing else arrives first.
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 3, HasDest: true, Dest: bvlcsc.VMAC{0x42, 9, 9, 9, 9, 9}, Payload: npdu})
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 4, HasDest: true, Dest: bvlcsc.VMAC(vmacA), Payload: npdu})
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 5})
		if m := read(t, a.c); m.Function != bvlcsc.FunctionHeartbeatACK || m.MessageID != 5 {
			t.Fatalf("got %+v", m)
		}
		// For the hub function itself.
		cases := []struct {
			m    bvlcsc.Message
			code uint16
		}{
			{bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, MessageID: 6}, ErrorCodeOptionalFunctionalityNotSupported},
			{bvlcsc.Message{Function: bvlcsc.FunctionProprietaryMessage, MessageID: 7, Payload: []byte{0, 7, 1}}, ErrorCodeBVLCProprietaryFunctionUnknown},
			{bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 8, Payload: npdu,
				DestOptions: []bvlcsc.HeaderOption{{Type: 30, MustUnderstand: true}}}, ErrorCodeHeaderNotUnderstood},
		}
		for _, tc := range cases {
			write(t, a.c, tc.m)
			m := read(t, a.c)
			r, _ := bvlcsc.ParseResult(m.Payload)
			if m.Function != bvlcsc.FunctionResult || m.MessageID != tc.m.MessageID || r.ErrorCode != tc.code || m.HasDest {
				t.Fatalf("%v: %+v %+v", tc.m.Function, m, r)
			}
		}
		// Discarded: an NPDU, a solicitation, a stray ACK and Result for
		// the hub; a malformed message is answered.
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 9, Payload: npdu})
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionAdvertisementSolicitation, MessageID: 10})
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: 11})
		nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionHeartbeatRequest, Code: bvlcsc.ResultNAK, ErrorClass: 7, ErrorCode: 1}.Append(nil)
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: 12, Payload: nak})
		writeRaw(t, a.c, []byte{0x01, 0x04, 0x00, 0x0D, 0x01, 0x02})
		if m := read(t, a.c); m.Function != bvlcsc.FunctionResult || m.MessageID != 0x0D {
			t.Fatalf("got %+v", m)
		}
		synctest.Wait()
		if !f.has(FactMalformed, nil) || !f.has(FactNAKReceived, nil) || len(f.of(FactNAKSent)) != 4 {
			t.Fatalf("facts %+v", f.l)
		}

		// A node leaves: no more forwarding to it, the others stay.
		b.leave(t)
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 13, HasDest: true, Dest: bvlcsc.BroadcastVMAC, Payload: npdu})
		if m := read(t, c.c); m.MessageID != 13 {
			t.Fatalf("got %+v", m)
		}
		synctest.Wait()
		if !f.has(FactClosed, ErrDisconnected) || len(h.Connections()) != 2 {
			t.Fatalf("closed %+v", f.of(FactClosed))
		}
		closeHub(t, h, a, c)
		if cl := f.of(FactClosed); len(cl) != 3 || cl[1].Err != nil || cl[2].Err != nil {
			t.Fatalf("closed %+v", cl)
		}
	})
}

func TestHubDuplicates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		h := mustHub(t, hubConfig(p, l, &f))
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		b := mustJoin(t, l, p, vmacB, uuidN(2))

		// Another device with A's VMAC: NODE_DUPLICATE_VMAC, closed.
		x, m := join(t, l, p, vmacA, uuidN(9))
		r, _ := bvlcsc.ParseResult(m.Payload)
		if m.Function != bvlcsc.FunctionResult || r.ErrorCode != ErrorCodeNodeDuplicateVMAC || r.ResultFor != bvlcsc.FunctionConnectRequest || m.MessageID != 0x7001 {
			t.Fatalf("got %+v %+v", m, r)
		}
		<-x.c.Closed()
		// Device A again with B's VMAC: a collision too, A stays.
		x, m = join(t, l, p, vmacB, uuidN(1))
		if r, _ := bvlcsc.ParseResult(m.Payload); r.ErrorCode != ErrorCodeNodeDuplicateVMAC {
			t.Fatalf("got %+v", m)
		}
		<-x.c.Closed()
		// A reserved VMAC.
		x, m = join(t, l, p, VMAC{}, uuidN(8))
		if r, _ := bvlcsc.ParseResult(m.Payload); r.ErrorCode != ErrorCodeParameterOutOfRange {
			t.Fatalf("got %+v", m)
		}
		<-x.c.Closed()

		// Device A reconnects with a new VMAC: accepted, the stale
		// connection disconnected.
		a2 := mustJoin(t, l, p, vmacC, uuidN(1))
		if m := read(t, a.c); m.Function != bvlcsc.FunctionDisconnectRequest {
			t.Fatalf("stale connection got %v", m.Function)
		} else {
			write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: m.MessageID})
		}
		<-a.c.Closed()
		synctest.Wait()
		if !f.has(FactClosed, ErrReplaced) {
			t.Fatalf("closed %+v", f.of(FactClosed))
		}
		// Its old VMAC is free; messages to the new one arrive.
		write(t, b.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 1, HasDest: true, Dest: bvlcsc.VMAC(vmacC), Payload: npdu})
		if m := read(t, a2.c); VMAC(m.Origin) != vmacB {
			t.Fatalf("got %+v", m)
		}
		// Device A once more, same VMAC: the stale one does not answer and
		// is closed after the disconnect wait timeout.
		a3 := mustJoin(t, l, p, vmacC, uuidN(1))
		start := time.Now()
		<-a2.c.Closed()
		if d := time.Since(start); d != DefaultDisconnectWait {
			t.Fatalf("closed after %v", d)
		}
		if refused := f.of(FactRefused); len(refused) != 3 {
			t.Fatalf("refused %+v", refused)
		}
		closeHub(t, h, b, a3)
	})
}

// What a connection sends after a new one of the same device replaced it is
// not forwarded, although it stays open until it answers the hub's
// Disconnect-Request: its VMAC is free by then, and may
// be another connection's.
func TestHubReplacedConnectionDoesNotForward(t *testing.T) {
	for _, tc := range []struct {
		name string
		// again is the VMAC the device connects with again, holder the
		// connection that then has its first VMAC.
		again  VMAC
		holder func(t *testing.T, l *pipeListener, p pki, a2 nodeEnd) nodeEnd
	}{
		{"VMAC taken by another device", vmacC, func(t *testing.T, l *pipeListener, p pki, _ nodeEnd) nodeEnd {
			return mustJoin(t, l, p, vmacA, uuidN(4))
		}},
		{"VMAC kept by the device", vmacA, func(_ *testing.T, _ *pipeListener, _ pki, a2 nodeEnd) nodeEnd { return a2 }},
		{"VMAC free", vmacC, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				l := newPipeListener()
				var f facts
				h := mustHub(t, hubConfig(p, l, &f))
				defer func() { _ = h.Close() }() // after a failure too: the bubble ends
				a1 := mustJoin(t, l, p, vmacA, uuidN(1))
				b := mustJoin(t, l, p, vmacB, uuidN(2))
				a2 := mustJoin(t, l, p, tc.again, uuidN(1))
				req := read(t, a1.c)
				if req.Function != bvlcsc.FunctionDisconnectRequest {
					t.Fatalf("got %v", req.Function)
				}
				ends := []nodeEnd{b, a2}
				sender := a2
				if tc.holder != nil {
					if sender = tc.holder(t, l, p, a2); sender.c != a2.c {
						ends = append(ends, sender)
					}
				}
				start := time.Now()
				for i, dest := range []bvlcsc.VMAC{bvlcsc.VMAC(vmacB), bvlcsc.BroadcastVMAC} {
					write(t, a1.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 0x101 + uint16(i),
						HasDest: true, Dest: dest, Payload: npdu})
				}
				synctest.Wait()
				write(t, sender.c, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 0x200,
					HasDest: true, Dest: bvlcsc.VMAC(vmacB), Payload: npdu})
				if m := read(t, b.c); m.MessageID != 0x200 || VMAC(m.Origin) != sender.vmac {
					t.Errorf("got message 0x%X of %s, want 0x200 of %s", m.MessageID, VMAC(m.Origin), sender.vmac)
				}
				// It still ends on its Disconnect-ACK.
				write(t, a1.c, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: req.MessageID})
				<-a1.c.Closed()
				synctest.Wait()
				if d := time.Since(start); d >= DefaultDisconnectWait || !f.has(FactClosed, ErrReplaced) {
					t.Errorf("after %v: closed %+v", d, f.of(FactClosed))
				}
				closeHub(t, h, ends...)
			})
		})
	}
}

// Close during the disconnection of a replaced connection leaves that
// disconnection as it is: one Disconnect-Request, and the reason stays
// ErrReplaced.
func TestHubCloseWhileReplacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		h := mustHub(t, hubConfig(p, l, &f))
		defer func() { _ = h.Close() }() // after a failure too: the bubble ends
		a1 := mustJoin(t, l, p, vmacA, uuidN(1))
		a2 := mustJoin(t, l, p, vmacA, uuidN(1))
		req := read(t, a1.c)
		if req.Function != bvlcsc.FunctionDisconnectRequest {
			t.Fatalf("got %v", req.Function)
		}
		closed := make(chan struct{})
		go func() { _ = h.Close(); close(closed) }()
		synctest.Wait()
		write(t, a1.c, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: req.MessageID})
		if b, err := a1.c.ReadMessage(context.Background()); err == nil {
			t.Errorf("a further message on the replaced connection: % X", b)
		}
		req = read(t, a2.c)
		write(t, a2.c, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: req.MessageID})
		<-closed
		if !f.has(FactClosed, ErrReplaced) {
			t.Errorf("closed %+v", f.of(FactClosed))
		}
	})
}

func TestHubAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		cfg := hubConfig(p, l, &f)
		var asked []ConnInfo
		cfg.Admit = func(ctx context.Context, peer ConnInfo) error {
			asked = append(asked, peer)
			switch peer.PeerUUID {
			case uuidN(1):
				return nil
			case uuidN(2):
				return errors.New("not on the list")
			case uuidN(3):
				panic("decision bug")
			default:
				<-ctx.Done() // never answers in time
				return nil
			}
		}
		h := mustHub(t, cfg)
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		if len(asked) != 1 || asked[0].PeerVMAC != vmacA || asked[0].PeerCertificate == nil || asked[0].Role != Accepting {
			t.Fatalf("asked %+v", asked)
		}
		for i := byte(2); i <= 4; i++ {
			cfgN, _ := testTLS(p.nodeTLS())
			c, err := l.dial(cfgN, SubprotocolHub)
			if err != nil {
				t.Fatal(err)
			}
			write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 1,
				Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC{0x52, 0, 0, 0, 0, i}, DeviceUUID: uuidN(i), MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
			if _, err := c.ReadMessage(context.Background()); err == nil {
				t.Fatalf("refused %d answered", i)
			}
		}
		synctest.Wait()
		dec := f.of(FactDecided)
		if len(dec) != 4 || dec[0].Err != nil {
			t.Fatalf("decided %+v", dec)
		}
		for _, d := range dec[1:] {
			if !errors.Is(d.Err, ErrRefused) {
				t.Fatalf("decided %+v", d)
			}
		}
		if r := f.of(FactRefused); len(r) != 3 || !errors.Is(r[2].Err, context.DeadlineExceeded) {
			t.Fatalf("refused %+v", r)
		}
		closeHub(t, h, a)
	})
}

func TestHubRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		cfg := hubConfig(p, l, &f)
		cfg.MaxConnections = 2
		cfg.IdleTimeout = time.Minute
		h := mustHub(t, cfg)
		nodeCfg, _ := testTLS(p.nodeTLS())

		// Silent until the connect wait timeout; messages before the
		// Connect-Request are discarded, a malformed one answered.
		c, _ := l.dial(nodeCfg, SubprotocolHub)
		write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 1})
		writeRaw(t, c, []byte{0x01, 0x04, 0x00, 0x0D, 0x01, 0x02})
		if m := read(t, c); m.Function != bvlcsc.FunctionResult {
			t.Fatalf("got %+v", m)
		}
		start := time.Now()
		<-c.Closed()
		if d := time.Since(start); d != DefaultConnectWait {
			t.Fatalf("closed after %v", d)
		}
		// The other subprotocol.
		c, _ = l.dial(nodeCfg, SubprotocolDirect)
		<-c.Closed()
		// A transport that ignored the configuration: TLS 1.2, then a
		// client of another CA.
		old := p.hubTLS()
		old.MaxVersion = tls.VersionTLS12
		old.ClientAuth = tls.RequireAnyClientCert
		l.tls = old
		oldClient := &tls.Config{Certificates: []tls.Certificate{p.node.TLS()}, InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12} //nolint:gosec // G402: an old client
		c, err := l.dial(oldClient, SubprotocolHub)
		if err != nil {
			t.Fatal(err)
		}
		<-c.Closed()
		other := sctest.MustIssue(sctest.Template{Name: "other CA", CA: true}, nil)
		l.tls = &tls.Config{Certificates: []tls.Certificate{p.hub.TLS()}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13}
		rogue := &tls.Config{Certificates: []tls.Certificate{sctest.MustIssue(sctest.Template{Name: "rogue"}, &other).TLS()}, InsecureSkipVerify: true} //nolint:gosec // G402: the rogue client
		c, err = l.dial(rogue, SubprotocolHub)
		if err != nil {
			t.Fatal(err)
		}
		<-c.Closed()
		l.tls = nil
		synctest.Wait()
		for _, want := range []error{ErrConnectWait, ErrSubprotocol, ErrTLSVersion, ErrPeerCertificate} {
			if !f.has(FactRefused, want) {
				t.Errorf("no refusal %v: %+v", want, f.of(FactRefused))
			}
		}

		// Two connections at most.
		a := mustJoin(t, l, p, vmacA, uuidN(1))
		b := mustJoin(t, l, p, vmacB, uuidN(2))
		c, _ = l.dial(nodeCfg, SubprotocolHub)
		<-c.Closed()
		synctest.Wait()
		if !f.has(FactLimit, ErrTooManyConnections) {
			t.Fatalf("limit %+v", f.of(FactLimit))
		}
		// A connection silent for the idle timeout is closed; one that
		// sends something meanwhile lasts longer.
		start = time.Now()
		time.Sleep(30 * time.Second)
		write(t, a.c, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 2})
		read(t, a.c)
		<-b.c.Closed()
		if d := time.Since(start); d != time.Minute {
			t.Fatalf("idle closed after %v", d)
		}
		synctest.Wait()
		if !f.has(FactClosed, ErrHeartbeat) {
			t.Fatalf("closed %+v", f.of(FactClosed))
		}
		<-a.c.Closed()
		// Close with a node that never answers: the disconnect wait.
		d := mustJoin(t, l, p, vmacC, uuidN(3))
		start = time.Now()
		_ = h.Close()
		if d := time.Since(start); d != DefaultDisconnectWait {
			t.Fatalf("Close took %v", d)
		}
		d.c.Abort()
	})
}

func TestHubConfigRejects(t *testing.T) {
	p := newPKI(t)
	cases := map[string]func(*HubConfig){
		"zero UUID":        func(c *HubConfig) { c.DeviceUUID = DeviceUUID{} },
		"no listener":      func(c *HubConfig) { c.Listener = nil },
		"no TLS":           func(c *HubConfig) { c.TLS = nil },
		"negative timeout": func(c *HubConfig) { c.IdleTimeout = -1 },
		"negative limit":   func(c *HubConfig) { c.MaxConnections = -1 },
		"too long":         func(c *HubConfig) { c.MaxBVLCLength = 70000 },
		"too short":        func(c *HubConfig) { c.MaxBVLCLength = 1500 },
		"broadcast VMAC":   func(c *HubConfig) { c.VMAC = BroadcastVMAC },
		"no randomness":    func(c *HubConfig) { c.VMAC, c.Rand = VMAC{}, bytes.NewReader(nil) },
		"listen fails":     func(c *HubConfig) { c.Listener = &pipeListener{fail: errors.New("in use")} },
	}
	for name, mod := range cases {
		cfg := hubConfig(p, newPipeListener(), nil)
		mod(&cfg)
		if h, err := NewHub(cfg); err == nil {
			_ = h.Close()
			t.Errorf("%s: accepted", name)
		}
	}
	cfg := hubConfig(p, newPipeListener(), nil)
	cfg.VMAC = VMAC{}
	h := mustHub(t, cfg)
	if v := h.VMAC(); !v.Valid() || v[0]&0x0F != 2 {
		t.Fatalf("VMAC %s", v)
	}
	_ = h.Close()
}

// Two nodes through the hub: the node and the hub of this package agree.
func TestNodesThroughHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var hf facts
		h := mustHub(t, hubConfig(p, l, &hf))
		cfgA := nodeConfig(p, nil, nil)
		cfgA.Dialer = l
		cfgB := cfgA
		cfgB.DeviceUUID = uuidN(2)
		a, b := mustNode(t, cfgA), mustNode(t, cfgB)
		ctx := context.Background()
		_ = a.WaitConnected(ctx)
		_ = b.WaitConnected(ctx)
		frame := []byte{0x81, 0x0A, 0x00, byte(4 + len(npdu))}
		frame = append(frame, npdu...)
		if err := a.Send(ctx, bip.OutboundPacket{Data: frame, Destination: b.VMAC().Endpoint()}); err != nil {
			t.Fatal(err)
		}
		pkt, err := b.Recv(ctx)
		if err != nil || pkt.ImmediatePeer != a.VMAC().Endpoint() || !bytes.HasSuffix(pkt.Data, npdu) {
			t.Fatalf("%+v %v", pkt, err)
		}
		// The hub closes: both nodes are disconnected and reconnect after
		// the reconnect timeout to a hub that no longer accepts.
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if a.Status() != HubNotConnected || len(hf.of(FactClosed)) != 2 {
			t.Fatalf("status %v closed %+v", a.Status(), hf.of(FactClosed))
		}
		_ = a.Close()
		_ = b.Close()
	})
}

func TestHubQueues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		var f facts
		h := mustHub(t, hubConfig(p, newPipeListener(), &f))
		full := func(id uint64) *peer {
			q := newPeer(newStuckConn(), ConnInfo{ID: id, PeerVMAC: vmacA}, 1, time.Hour, nil)
			q.send([]byte{1})
			synctest.Wait()
			q.send([]byte{2})
			return q
		}
		// A Disconnect-ACK that does not fit: ended at once.
		q := full(1)
		h.handle(q, encode(t, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectRequest, MessageID: 1}))
		if !errors.Is(q.reason(), ErrDisconnected) {
			t.Fatal(q.reason())
		}
		// A forwarded message to a full queue; a Disconnect-Request that
		// does not fit.
		q = full(2)
		h.send(q, []byte{3})
		synctest.Wait()
		if !f.has(FactLimit, ErrQueueFull) {
			t.Fatal("no limit fact")
		}
		h.disconnectFor(q, ErrReplaced)
		if !errors.Is(q.reason(), ErrReplaced) {
			t.Fatal(q.reason())
		}
		// A NODE_DUPLICATE_VMAC that does not fit.
		h.mu.Lock()
		h.byVMAC[vmacA] = &peer{}
		h.mu.Unlock()
		q = full(3)
		q.info.PeerVMAC, q.info.PeerUUID = vmacA, uuidN(7)
		if h.admit(q, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 1}) {
			t.Fatal("admitted")
		}
		var ne *NAKError
		if !errors.As(q.reason(), &ne) || ne.Code != ErrorCodeNodeDuplicateVMAC {
			t.Fatal(q.reason())
		}
		h.mu.Lock()
		delete(h.byVMAC, vmacA)
		h.mu.Unlock()
		// A NAK answering the hub's Disconnect-Request ends it.
		q = newPeer(newStuckConn(), ConnInfo{ID: 4}, 4, time.Hour, nil)
		q.localReason = ErrReplaced
		q.disconnecting.Store(true)
		nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionDisconnectRequest, Code: bvlcsc.ResultNAK, ErrorClass: 7, ErrorCode: 1}.Append(nil)
		h.handle(q, encode(t, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: 1, Payload: nak}))
		if !errors.Is(q.reason(), ErrReplaced) {
			t.Fatal(q.reason())
		}
		// A malformed broadcast is not answered.
		q = newPeer(newStuckConn(), ConnInfo{ID: 5}, 4, time.Hour, nil)
		defer q.fail(nil)
		h.handle(q, []byte{0x01, 0x04, 0x00, 0x0D, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0x01, 0x02})
		synctest.Wait()
		if len(q.out) != 0 || len(f.of(FactNAKSent)) != 1 {
			t.Fatalf("answered: %d %+v", len(q.out), f.of(FactNAKSent))
		}
		// Nor is an unsupported function from an invalid origin.
		h.handle(q, encode(t, bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, MessageID: 1,
			HasOrigin: true, Origin: bvlcsc.BroadcastVMAC}))
		synctest.Wait()
		if len(q.out) != 0 || len(f.of(FactNAKSent)) != 1 {
			t.Fatalf("answered: %d %+v", len(q.out), f.of(FactNAKSent))
		}
		_ = h.Close()
	})
}
