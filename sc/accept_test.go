// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// A Connect-Accept that breaks a rule connects the node and is reported: a
// message ID other than the Connect-Request's (AB.3.1.3), and a VMAC no
// node has, from which no NPDU is then delivered.
func TestConnectAcceptChecked(t *testing.T) {
	for _, tc := range []struct {
		name      string
		vmac      VMAC
		idOffset  uint16
		malformed int
		delivered bool
	}{
		{"as sent", hubVMAC, 0, 0, true},
		{"message ID", hubVMAC, 1, 1, true},
		{"broadcast VMAC", BroadcastVMAC, 0, 1, false},
		{"zero VMAC", VMAC{}, 0, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPKI(t)
				hub, d := newScript(t, p.hubTLS())
				var f facts
				n := mustNode(t, nodeConfig(p, d, &f))
				a := hub.next()
				req := read(t, a.conn)
				write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: req.MessageID + tc.idOffset,
					Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(tc.vmac), DeviceUUID: hubUUID, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
				if err := n.WaitConnected(context.Background()); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if got := f.of(FactMalformed); len(got) != tc.malformed || (tc.malformed > 0 && !f.has(FactMalformed, bacnet.ErrMalformed)) {
					t.Fatalf("malformed %+v, want %d", got, tc.malformed)
				}

				// The hub's own NPDU: no originating VMAC.
				write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 9, Payload: npdu})
				synctest.Wait()
				if got := len(n.recv) == 1; got != tc.delivered {
					t.Fatalf("delivered %v, want %v", got, tc.delivered)
				}
				want := tc.malformed
				if !tc.delivered {
					want++
				}
				if got := f.of(FactMalformed); len(got) != want {
					t.Fatalf("malformed %+v, want %d", got, want)
				}
				// Another node's NPDU is delivered whatever the hub's VMAC.
				before := len(n.recv)
				write(t, a.conn, bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 10, Payload: npdu,
					Origin: bvlcsc.VMAC{0x22, 0, 0, 0, 0, 7}, HasOrigin: true})
				synctest.Wait()
				if len(n.recv) != before+1 {
					t.Fatal("an NPDU with an originating VMAC was not delivered")
				}
				closeNode(t, n, a.conn)
			})
		})
	}
}
