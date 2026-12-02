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
)

var (
	helloRelay     = bvlcsc.Hello{IdentityRelay: true}.Option()
	helloMalformed = bvlcsc.HeaderOption{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{1, 0}}
)

// The node records the hub's Hello capabilities from its Connect-Accept
// (AB.2.3.1.2): absent (an older hub), well formed, and malformed, which
// is reported and leaves them unknown. Its own Connect-Request carries no
// header option, so it never advertises identity relay.
func TestNodeHelloCapabilities(t *testing.T) {
	cases := []struct {
		name string
		opts []bvlcsc.HeaderOption
		want Capabilities
		bad  bool
	}{
		{"older hub", nil, Capabilities{}, false},
		{"identity relay", []bvlcsc.HeaderOption{{Type: 9, HasData: true, Data: []byte{}}, helloRelay}, Capabilities{Hello: true, IdentityRelay: true}, false},
		{"no capability, reserved bits", []bvlcsc.HeaderOption{{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{0xFE}}}, Capabilities{Hello: true}, false},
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
				m := read(t, a.conn)
				if m.Function != bvlcsc.FunctionConnectRequest || len(m.DestOptions) != 0 || len(m.DataOptions) != 0 {
					t.Fatalf("Connect-Request %+v", m)
				}
				write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID, DestOptions: c.opts,
					Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(hubVMAC), DeviceUUID: hubUUID, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
				if err := n.WaitConnected(context.Background()); err != nil {
					t.Fatal(err)
				}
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
				// The capabilities stay with the connection.
				synctest.Wait()
				closeNode(t, n, a.conn)
				if cl := f.of(FactClosed); len(cl) != 1 || cl[0].Conn.PeerCapabilities != c.want {
					t.Fatalf("closed %+v", cl)
				}
			})
		})
	}
}

// The hub records each node's Hello capabilities from its Connect-Request
// before the admission decision, lists them in Connections, and answers a
// well-formed Hello option, and only that, with its own.
func TestHubHelloCapabilities(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var f facts
		cfg := hubConfig(p, l, &f)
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
			echo bool
		}{
			{vmacA, uuidN(1), nil, Capabilities{}, false},
			{vmacB, uuidN(2), []bvlcsc.HeaderOption{helloRelay}, Capabilities{Hello: true, IdentityRelay: true}, true},
			{vmacC, uuidN(3), []bvlcsc.HeaderOption{{Type: bvlcsc.OptionHello, MustUnderstand: true, HasData: true, Data: []byte{1}}}, Capabilities{}, false},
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
			m := read(t, conn)
			if m.Function != bvlcsc.FunctionConnectAccept || len(m.DataOptions) != 0 {
				t.Fatalf("answer %+v", m)
			}
			// A well-formed Hello is answered with the hub's own, which
			// announces no capability; anything else with no option.
			if !c.echo && len(m.DestOptions) != 0 {
				t.Fatalf("answer to %s with options %+v", c.vmac, m.DestOptions)
			}
			if c.echo {
				h, err := bvlcsc.ParseHello(m.DestOptions[0])
				if len(m.DestOptions) != 1 || err != nil || h.IdentityRelay {
					t.Fatalf("answer to %s with options %+v: %+v %v", c.vmac, m.DestOptions, h, err)
				}
			}
			if asked[c.vmac] != c.want {
				t.Fatalf("decision asked with %+v, want %+v", asked[c.vmac], c.want)
			}
			ends = append(ends, nodeEnd{c: conn, vmac: c.vmac, uuid: c.uuid})
		}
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
		if len(mal) != 1 || mal[0].Conn.PeerVMAC != vmacC || !errors.Is(mal[0].Err, bacnet.ErrMalformed) || len(f.of(FactNAKSent)) != 0 {
			t.Fatalf("malformed %+v", mal)
		}
		closeHub(t, h, ends...)
	})
}

// With SendHello the node's Connect-Request carries the Hello option,
// announcing no capability (never identity relay), and it records the
// hub's answer; without it, the Connect-Request carries no option (above).
func TestNodeSendHello(t *testing.T) {
	for _, answer := range [][]bvlcsc.HeaderOption{nil, {bvlcsc.Hello{}.Option()}} {
		synctest.Test(t, func(t *testing.T) {
			p := newPKI(t)
			hub, d := newScript(t, p.hubTLS())
			var f facts
			cfg := nodeConfig(p, d, &f)
			cfg.SendHello = true
			n := mustNode(t, cfg)
			a := hub.next()
			m := read(t, a.conn)
			if m.Function != bvlcsc.FunctionConnectRequest || len(m.DestOptions) != 1 || len(m.DataOptions) != 0 {
				t.Fatalf("Connect-Request %+v", m)
			}
			if h, err := bvlcsc.ParseHello(m.DestOptions[0]); err != nil || h.IdentityRelay || !bytes.Equal(m.DestOptions[0].Data, []byte{0}) {
				t.Fatalf("Hello %+v: %+v %v", m.DestOptions[0], h, err)
			}
			write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID, DestOptions: answer,
				Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(hubVMAC), DeviceUUID: hubUUID, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
			if err := n.WaitConnected(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := Capabilities{Hello: answer != nil}
			if adm := f.of(FactAdmitted); len(adm) != 1 || adm[0].Conn.PeerCapabilities != want {
				t.Fatalf("admitted %+v", adm)
			}
			closeNode(t, n, a.conn)
		})
	}
}

// Two go-bacnet peers: a node with SendHello and a hub exchange the Hello
// option and record each other's capabilities; a node without it gets a
// Connect-Accept without one.
func TestHelloNodeAndHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var hf facts
		h := mustHub(t, hubConfig(p, l, &hf))
		var nodes []*Node
		var nf [2]facts
		for i, send := range []bool{true, false} {
			cfg := NodeConfig{DeviceUUID: uuidN(byte(10 + i)), PrimaryHubURI: primaryURI, TLS: p.nodeTLS(), Verify: p.verify(), Dialer: l,
				Observer: nf[i].observe, SendHello: send}
			n := mustNode(t, cfg)
			if err := n.WaitConnected(context.Background()); err != nil {
				t.Fatal(err)
			}
			nodes = append(nodes, n)
		}
		for i, want := range []Capabilities{{Hello: true}, {}} {
			if adm := nf[i].of(FactAdmitted); len(adm) != 1 || adm[0].Conn.PeerCapabilities != want {
				t.Fatalf("node %d admitted %+v", i, adm)
			}
		}
		got := map[DeviceUUID]Capabilities{}
		for _, ci := range h.Connections() {
			got[ci.PeerUUID] = ci.PeerCapabilities
		}
		if got[uuidN(10)] != (Capabilities{Hello: true}) || got[uuidN(11)] != (Capabilities{}) {
			t.Fatalf("hub connections %+v", got)
		}
		for _, n := range nodes {
			if err := n.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
	})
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
