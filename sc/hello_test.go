// SPDX-License-Identifier: MIT

package sc

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
)

var (
	helloRelay     = bvlcsc.Hello{IdentityRelay: true}.Option()
	helloMalformed = bvlcsc.HeaderOption{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{1, 0}}
	// helloReserved are Hello options with the reserved bits 1 to 7 of
	// 'Capabilities' set, which a receiver ignores (AB.2.3.1.2).
	helloReserved      = bvlcsc.HeaderOption{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{0xFE}}
	helloReservedRelay = bvlcsc.HeaderOption{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{0xFF}}
	// helloMust is a Hello option with 'Must Understand' set.
	helloMust = bvlcsc.HeaderOption{Type: bvlcsc.OptionHello, MustUnderstand: true, HasData: true, Data: []byte{1}}

	vmacD = VMAC{0x42, 0, 0, 0, 0, 0x0D}
	vmacE = VMAC{0x52, 0, 0, 0, 0, 0x0E}
)

// helloElsewhere checks, from the peer end c of a connection, that a Hello
// option in a message other than Connect-Request and Connect-Accept
// falls under the generic header option rules (AB.2.3): with 'Must
// Understand' clear it is ignored and the Heartbeat-Request answered; with
// it set, it is answered with HEADER_NOT_UNDERSTOOD naming its marker.
func helloElsewhere(t testing.TB, c *sctest.Conn) {
	t.Helper()
	write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 0x6001, DestOptions: []bvlcsc.HeaderOption{helloRelay}})
	if m := read(t, c); m.Function != bvlcsc.FunctionHeartbeatACK || m.MessageID != 0x6001 || len(m.DestOptions) != 0 {
		t.Fatalf("answer to a Heartbeat-Request with Hello: %+v", m)
	}
	write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 0x6002, DestOptions: []bvlcsc.HeaderOption{helloMust}})
	m := read(t, c)
	r, err := bvlcsc.ParseResult(m.Payload)
	if m.Function != bvlcsc.FunctionResult || m.MessageID != 0x6002 || err != nil || r.Code != bvlcsc.ResultNAK ||
		r.ErrorCode != ErrorCodeHeaderNotUnderstood || r.ErrorHeaderMarker != helloMust.Marker() {
		t.Fatalf("answer to a Heartbeat-Request with Hello, 'Must Understand' set: %+v %+v %v", m, r, err)
	}
}

// ownHelloWire is the start of a Connect-Request or Connect-Accept this
// package sends by default after its function and message ID: the control
// octet with only 'Destination Options' set, then the Hello option as
// AB.2.3.1.2 has it: header marker 0x22 (last option, 'Must Understand'
// 0, 'Header Data Flag' 1, type 2), 'Header Length' 1, 'Capabilities' 0
// with the reserved bits 1 to 7 zero.
var ownHelloWire = []byte{0x02, 0x22, 0x00, 0x01, 0x00}

// readOwnHello reads a message from c and checks that it is a function f
// that starts with exactly ownHelloWire on the wire.
func readOwnHello(t testing.TB, c *sctest.Conn, f bvlcsc.Function) bvlcsc.Message {
	t.Helper()
	b, err := c.ReadMessage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 9 || bvlcsc.Function(b[0]) != f || !bytes.Equal(b[1:2], ownHelloWire[:1]) || !bytes.Equal(b[4:8], ownHelloWire[1:]) {
		t.Fatalf("not a %v with the Hello option: % X", f, b)
	}
	m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
	if err != nil || !isOwnHello(m.DestOptions) || len(m.DataOptions) != 0 {
		t.Fatalf("% X: %+v %v", b, m, err)
	}
	return m
}

// The node records the hub's Hello capabilities from its Connect-Accept
// (AB.2.3.1.2): absent (a hub without the option), well formed, and
// malformed, which is reported and leaves them unknown. Its own
// Connect-Request carries the Hello option by default, announcing no
// capability, so it never advertises identity relay.
func TestNodeHelloCapabilities(t *testing.T) {
	cases := []struct {
		name string
		opts []bvlcsc.HeaderOption
		want Capabilities
		bad  bool
	}{
		{"older hub", nil, Capabilities{}, false},
		{"identity relay", []bvlcsc.HeaderOption{{Type: 9, HasData: true, Data: []byte{}}, helloRelay}, Capabilities{Hello: true, IdentityRelay: true}, false},
		{"reserved bits ignored, 0xFE", []bvlcsc.HeaderOption{helloReserved}, Capabilities{Hello: true}, false},
		{"reserved bits ignored, 0xFF", []bvlcsc.HeaderOption{helloReservedRelay}, Capabilities{Hello: true, IdentityRelay: true}, false},
		{"malformed", []bvlcsc.HeaderOption{helloMalformed}, Capabilities{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				hub, d := newScript(t, p.hubTLS())
				var f facts
				n := mustNode(t, nodeConfig(p, d, &f))
				a := hub.next()
				m := readOwnHello(t, a.conn, bvlcsc.FunctionConnectRequest)
				write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID, DestOptions: c.opts,
					Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(hubVMAC), DeviceUUID: hubUUID, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
				if err := n.WaitConnected(context.Background()); err != nil {
					t.Fatal(err)
				}
				synctest.Wait() // the facts are delivered on the node's own goroutine
				adm := f.of(FactAdmitted)
				if len(adm) != 1 || adm[0].Conn.PeerCapabilities != c.want {
					t.Fatalf("admitted %+v", adm)
				}
				mal := f.of(FactMalformed)
				if c.bad != (len(mal) == 1) || (c.bad && (!errors.Is(mal[0].Err, bacnet.ErrMalformed) || mal[0].Conn.PeerVMAC != hubVMAC)) {
					t.Fatalf("malformed %+v", mal)
				}
				if len(f.of(FactNAKSent)) != 0 {
					t.Fatal("NAK sent")
				}
				// The capabilities stay with the connection, a Hello in any
				// other message changing nothing.
				helloElsewhere(t, a.conn)
				synctest.Wait()
				closeNode(t, n, a.conn)
				if cl := f.of(FactClosed); len(cl) != 1 || cl[0].Conn.PeerCapabilities != c.want {
					t.Fatalf("closed %+v", cl)
				}
			})
		})
	}
}

// isOwnHello reports whether opts is exactly the Hello option this package
// sends: a destination option, 'Must Understand' clear, capabilities 0.
func isOwnHello(opts []bvlcsc.HeaderOption) bool {
	return len(opts) == 1 && opts[0].Type == bvlcsc.OptionHello && !opts[0].MustUnderstand &&
		opts[0].HasData && bytes.Equal(opts[0].Data, []byte{0})
}

// The hub records each node's Hello capabilities from its Connect-Request
// before the admission decision and lists them in Connections, the
// reserved bits ignored. Every Connect-Accept carries the hub's Hello
// option, whatever the Connect-Request held; in the legacy compatibility
// mode none does.
func TestHubHelloCapabilities(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p := newPKI(t)
			l := newPipeListener()
			var f facts
			cfg := hubConfig(p, l, &f)
			cfg.LegacyHello = legacy
			asked := map[VMAC]Capabilities{}
			cfg.Admit = func(_ context.Context, peer ConnInfo) error {
				asked[peer.PeerVMAC] = peer.PeerCapabilities
				return nil
			}
			h := mustHub(t, cfg)
			cases := []struct {
				vmac VMAC
				uuid DeviceUUID
				opts []bvlcsc.HeaderOption
				want Capabilities
			}{
				{vmacA, uuidN(1), nil, Capabilities{}},
				{vmacB, uuidN(2), []bvlcsc.HeaderOption{helloRelay}, Capabilities{Hello: true, IdentityRelay: true}},
				{vmacC, uuidN(3), []bvlcsc.HeaderOption{helloMust}, Capabilities{}},
				{vmacD, uuidN(4), []bvlcsc.HeaderOption{helloReserved}, Capabilities{Hello: true}},
				{vmacE, uuidN(5), []bvlcsc.HeaderOption{helloReservedRelay}, Capabilities{Hello: true, IdentityRelay: true}},
			}
			var ends []nodeEnd
			for _, c := range cases {
				cfgN, _ := testTLS(p.nodeTLS())
				conn, err := l.dial(cfgN, SubprotocolHub)
				if err != nil {
					t.Fatal(err)
				}
				write(t, conn, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 0x7001, DestOptions: c.opts,
					Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(c.vmac), DeviceUUID: c.uuid, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
				if legacy {
					m := read(t, conn)
					if m.Function != bvlcsc.FunctionConnectAccept || len(m.DestOptions)+len(m.DataOptions) != 0 {
						t.Fatalf("legacy answer to %s: %+v", c.vmac, m)
					}
				} else {
					readOwnHello(t, conn, bvlcsc.FunctionConnectAccept)
				}
				if asked[c.vmac] != c.want {
					t.Fatalf("decision asked with %+v, want %+v", asked[c.vmac], c.want)
				}
				ends = append(ends, nodeEnd{c: conn, vmac: c.vmac, uuid: c.uuid})
			}
			// A Hello in any other message changes nothing.
			helloElsewhere(t, ends[0].c)
			synctest.Wait()
			got := map[VMAC]Capabilities{}
			for _, ci := range h.Connections() {
				got[ci.PeerVMAC] = ci.PeerCapabilities
			}
			for _, c := range cases {
				if got[c.vmac] != c.want {
					t.Fatalf("connection %s: %+v, want %+v", c.vmac, got[c.vmac], c.want)
				}
			}
			mal := f.of(FactMalformed)
			if len(mal) != 1 || mal[0].Conn.PeerVMAC != vmacC || !errors.Is(mal[0].Err, bacnet.ErrMalformed) || len(f.of(FactNAKSent)) != 1 {
				t.Fatalf("malformed %+v", mal) // the NAK is helloElsewhere's
			}
			closeHub(t, h, ends...)
		})
	}
}

// In the legacy compatibility mode the node's Connect-Request carries no
// header option, SendHello (deprecated) or not, and the node still records
// the hub's Hello.
func TestNodeLegacyHello(t *testing.T) {
	for _, answer := range [][]bvlcsc.HeaderOption{nil, {bvlcsc.Hello{}.Option()}} {
		for _, send := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				hub, d := newScript(t, p.hubTLS())
				var f facts
				cfg := nodeConfig(p, d, &f)
				cfg.LegacyHello = true
				cfg.SendHello = send //nolint:staticcheck // SA1019: the deprecated field has no effect
				n := mustNode(t, cfg)
				a := hub.next()
				m := read(t, a.conn)
				if m.Function != bvlcsc.FunctionConnectRequest || len(m.DestOptions) != 0 || len(m.DataOptions) != 0 {
					t.Fatalf("Connect-Request %+v", m)
				}
				write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID, DestOptions: answer,
					Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(hubVMAC), DeviceUUID: hubUUID, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
				if err := n.WaitConnected(context.Background()); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				want := Capabilities{Hello: answer != nil}
				if adm := f.of(FactAdmitted); len(adm) != 1 || adm[0].Conn.PeerCapabilities != want {
					t.Fatalf("admitted %+v", adm)
				}
				closeNode(t, n, a.conn)
			})
		}
	}
}

// The node never falls back to the legacy compatibility mode on its own:
// after a hub function closed the connection on its Connect-Request, and
// after one refused it with HEADER_NOT_UNDERSTOOD naming the Hello
// option, the next Connect-Request still carries the Hello option.
func TestHelloNoFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		hub, d := newScript(t, p.hubTLS())
		var f facts
		n := mustNode(t, nodeConfig(p, d, &f))
		// Closed without an answer.
		a := hub.next()
		readOwnHello(t, a.conn, bvlcsc.FunctionConnectRequest)
		_ = a.conn.Close()
		// Refused, the Hello option named.
		a = hub.next()
		m := readOwnHello(t, a.conn, bvlcsc.FunctionConnectRequest)
		nak, _ := bvlcsc.Result{ResultFor: bvlcsc.FunctionConnectRequest, Code: bvlcsc.ResultNAK, ErrorClass: ErrorClassCommunication,
			ErrorCode: ErrorCodeHeaderNotUnderstood, ErrorHeaderMarker: bvlcsc.Hello{}.Option().Marker()}.Append(nil)
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: m.MessageID, Payload: nak})
		// Still the Hello option.
		a = hub.next()
		m = readOwnHello(t, a.conn, bvlcsc.FunctionConnectRequest)
		write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID,
			Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(hubVMAC), DeviceUUID: hubUUID, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
		if err := n.WaitConnected(context.Background()); err != nil {
			t.Fatal(err)
		}
		if r := f.of(FactRefused); len(r) != 2 {
			t.Fatalf("refused %+v", r)
		}
		closeNode(t, n, a.conn)
	})
}

// Two go-bacnet peers, each by default or in the legacy compatibility
// mode, record each other's Hello capabilities: by default the Hello
// option goes both ways, capabilities 0 on both sides.
func TestHelloNodeAndHub(t *testing.T) {
	cases := []struct {
		name                  string
		nodeLegacy, hubLegacy bool
		atNode, atHub         Capabilities // what each side records of the other
	}{
		{"default node, default hub", false, false, Capabilities{Hello: true}, Capabilities{Hello: true}},
		{"legacy node, default hub", true, false, Capabilities{Hello: true}, Capabilities{}},
		{"default node, legacy hub", false, true, Capabilities{}, Capabilities{Hello: true}},
		{"legacy node, legacy hub", true, true, Capabilities{}, Capabilities{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				l := newPipeListener()
				var hf, nf facts
				hc := hubConfig(p, l, &hf)
				hc.LegacyHello = c.hubLegacy
				h := mustHub(t, hc)
				cfg := nodeConfig(p, l, &nf)
				cfg.LegacyHello = c.nodeLegacy
				n := mustNode(t, cfg)
				if err := n.WaitConnected(context.Background()); err != nil {
					t.Fatal(err)
				}
				// The hub records its admission after it queued the
				// Connect-Accept, which the node may have read first.
				synctest.Wait()
				if adm := nf.of(FactAdmitted); len(adm) != 1 || adm[0].Conn.PeerCapabilities != c.atNode {
					t.Fatalf("node admitted %+v", adm)
				}
				if adm := hf.of(FactAdmitted); len(adm) != 1 || adm[0].Conn.PeerCapabilities != c.atHub {
					t.Fatalf("hub admitted %+v", adm)
				}
				if len(nf.of(FactMalformed))+len(hf.of(FactMalformed))+len(nf.of(FactNAKSent))+len(hf.of(FactNAKSent)) != 0 {
					t.Fatal("malformed or NAK")
				}
				if err := n.Close(); err != nil {
					t.Fatal(err)
				}
				if err := h.Close(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// FuzzCapabilities: reading the Hello option of any Connect-Request or
// Connect-Accept never panics, reports Hello only for a well-formed
// option, returns an error only with unknown capabilities, and the option
// the node and the hub send reads back as no capability.
func FuzzCapabilities(f *testing.F) {
	conn := bvlcsc.Connect{VMAC: bvlcsc.VMAC(hubVMAC), DeviceUUID: hubUUID, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)
	for _, opts := range [][]bvlcsc.HeaderOption{nil, helloOptions(), {helloRelay}, {helloMalformed}, {{Type: 9, HasData: true, Data: []byte{}}, helloRelay}} {
		b, err := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 1, DestOptions: opts, Payload: conn})
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := bvlcsc.Parse(data, bacnet.DecodeLimits{MaxElements: 64})
		if err != nil {
			return
		}
		caps, err := capabilities(m)
		o, found := bvlcsc.FindHello(m.DestOptions)
		switch {
		case err != nil && caps != (Capabilities{}):
			t.Fatalf("error %v with capabilities %+v", err, caps)
		case caps.Hello && (!found || o.MustUnderstand || len(o.Data) != 1):
			t.Fatalf("Hello from %+v", m.DestOptions)
		case !found && (caps != (Capabilities{}) || err != nil):
			t.Fatalf("no option: %+v %v", caps, err)
		}
		sent, err := capabilities(bvlcsc.Message{DestOptions: helloOptions()})
		if err != nil || sent != (Capabilities{Hello: true}) {
			t.Fatalf("sent option reads as %+v %v", sent, err)
		}
	})
}
