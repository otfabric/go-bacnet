// SPDX-License-Identifier: MIT

package sc

import (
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
// before the admission decision, lists them in Connections, and answers
// with a Connect-Accept that carries no header option.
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
		}{
			{vmacA, uuidN(1), nil, Capabilities{}},
			{vmacB, uuidN(2), []bvlcsc.HeaderOption{helloRelay}, Capabilities{Hello: true, IdentityRelay: true}},
			{vmacC, uuidN(3), []bvlcsc.HeaderOption{{Type: bvlcsc.OptionHello, MustUnderstand: true, HasData: true, Data: []byte{1}}}, Capabilities{}},
		}
		var ends []nodeEnd
		for _, c := range cases {
			cfgN, _ := TLSConfig(p.nodeTLS())
			conn, err := l.dial(cfgN, SubprotocolHub)
			if err != nil {
				t.Fatal(err)
			}
			write(t, conn, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 0x7001, DestOptions: c.opts,
				Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(c.vmac), DeviceUUID: c.uuid, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
			m := read(t, conn)
			if m.Function != bvlcsc.FunctionConnectAccept || len(m.DestOptions) != 0 || len(m.DataOptions) != 0 {
				t.Fatalf("answer %+v", m)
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
