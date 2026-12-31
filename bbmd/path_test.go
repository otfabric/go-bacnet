// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

// network carries datagrams between BBMDs that are each reachable under
// several addresses, and counts the Forwarded-NPDUs that reach a BBMD.
type network struct {
	t     *testing.T
	nodes map[bip.Endpoint]*BBMD
	alias map[bip.Endpoint]bip.Endpoint // further address: BBMD
	// broadcasts counts the local rebroadcasts of each BBMD.
	broadcasts map[bip.Endpoint]int
	// after, when set, is called after each hop.
	after func(hops int)
}

type datagram struct {
	from bip.Endpoint
	bip.OutboundPacket
}

func (n *network) run(start bip.Endpoint, m bvlc.Message, from bip.Endpoint, limit int) (hops int) {
	n.t.Helper()
	var queue []datagram
	handle := func(at bip.Endpoint, m bvlc.Message, from bip.Endpoint) {
		n.nodes[at].HandleBVLC(context.Background(), m, from, func(_ context.Context, p bip.OutboundPacket) error {
			queue = append(queue, datagram{at, p})
			return nil
		})
	}
	handle(start, m, from)
	for len(queue) > 0 && hops < limit {
		d := queue[0]
		queue = queue[1:]
		if d.Broadcast {
			n.broadcasts[d.from]++
			continue
		}
		to, ok := n.alias[d.Destination]
		if !ok {
			to = d.Destination
		}
		if n.nodes[to] == nil {
			continue
		}
		m, err := bvlc.Parse(d.Data, bacnet.DefaultDecodeLimits())
		if err != nil {
			n.t.Fatal(err)
		}
		hops++
		if n.after != nil {
			n.after(hops)
		}
		handle(to, m, d.from)
	}
	return hops
}

// ring is size BBMDs with all-ones masks, each registered at every other one
// that its BDT names, under further addresses of its own that no BDT tells.
// chain: a BDT names the neighbours only, else every BBMD.
func ring(t *testing.T, size, further int, suffix string, chain bool) (*network, []bip.Endpoint, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1000, 0)}
	n := &network{t: t, nodes: map[bip.Endpoint]*BBMD{}, alias: map[bip.Endpoint]bip.Endpoint{}, broadcasts: map[bip.Endpoint]int{}}
	var addrs []bip.Endpoint
	for i := range size {
		addrs = append(addrs, ep(fmt.Sprintf("10.0.%d.1:47808", i+1)))
	}
	for i, a := range addrs {
		var bdt []bvlc.BDTEntry
		var regs []bip.Endpoint
		for j, o := range addrs {
			if chain && (j < i-1 || j > i+1) {
				continue
			}
			bdt = append(bdt, bvlc.BDTEntry{Endpoint: o, Mask: ones})
			for k := range further {
				if j != i {
					r := ep(fmt.Sprintf("10.%d.%d.%s:47808", k, j+1, suffix))
					n.alias[r] = o
					regs = append(regs, r)
				}
			}
		}
		b, err := clocked(Config{Self: a, BDT: bdt, MaxForeignDevices: 1000}, clk)
		if err != nil {
			t.Fatal(err)
		}
		n.nodes[a] = b
		for _, r := range regs {
			if err := b.admit(r, 0xFFFF); err != nil {
				t.Fatal(err)
			}
		}
	}
	return n, addrs, clk
}

// BBMDs that are registered with each other under addresses the BDT does not
// tell: a broadcast does not go round, wherever and in whichever function it
// enters, and still reaches every subnet.
func TestRegistrationsOfUnknownPeerAddressesDoNotLoop(t *testing.T) {
	for _, size := range []int{2, 3, 4} {
		for _, suffix := range []string{"255", "9"} { // a broadcast and a unicast address
			t.Run(fmt.Sprintf("%d BBMDs at .%s", size, suffix), func(t *testing.T) {
				n, addrs, clk := ring(t, size, 1, suffix, false)
				node := ep("192.0.2.77:47808")
				if err := n.nodes[addrs[0]].admit(node, 0xFFFF); err != nil {
					t.Fatal(err)
				}
				for _, f := range []bvlc.Function{bvlc.FunctionOriginalBroadcastNPDU, bvlc.FunctionDistributeBroadcastToNetwork} {
					for i := range 2 { // the sender repeats it
						clear(n.broadcasts)
						// Each BBMD has it once from each other one by the
						// BDT, and at most twice more by the FDTs.
						limit := 3*size*size + 1
						if hops := n.run(addrs[0], bvlc.Message{Function: f, Payload: whoIs}, node, limit); hops >= limit {
							t.Fatalf("%v, sending %d: still going round after %d hops", f, i, hops)
						}
						for _, a := range addrs[1:] {
							if n.broadcasts[a] == 0 {
								t.Fatalf("%v, sending %d: not rebroadcast at %v", f, i, a)
							}
						}
						clk.t = clk.t.Add(time.Second)
					}
				}
			})
		}
	}
}

// What the first way does not end: a cycle whose start no BBMD had, a copy
// that comes back when its way is forgotten, and many registrations of the
// same BBMD. Each BBMD sends its foreign devices at most maxCopies of it.
func TestCopiesBounded(t *testing.T) {
	origin := ep("192.0.2.77:47808")
	fw := bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: whoIs}
	entered := bvlc.Message{Function: bvlc.FunctionOriginalBroadcastNPDU, Payload: whoIs}
	for _, tc := range []struct {
		name          string
		size, further int
		chain         bool
		forged, late  bool
	}{
		{"forged peer, 2 BBMDs", 2, 1, false, true, false},
		{"forged peer, 4 BBMDs", 4, 1, false, true, false},
		{"forged peer, two further addresses", 2, 2, false, true, false},
		{"late copy, 2 BBMDs", 2, 1, false, false, true},
		{"late copy, 3 BBMDs", 3, 1, false, false, true},
		{"many registrations", 2, 128, false, false, false},
		{"chain with many registrations", 5, 20, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, addrs, clk := ring(t, tc.size, tc.further, "9", tc.chain)
			m, from := entered, ep("10.0.1.20:47808")
			if tc.forged {
				m, from = fw, addrs[1]
			}
			if tc.late {
				n.after = func(hops int) {
					if hops == tc.size-1 {
						clk.t = clk.t.Add(pathMemory + time.Second)
					}
				}
			}
			// Sent by each BBMD: maxCopies to every entry of its FDT, in each
			// of the two times that a late copy makes of it, and once through
			// the BDT.
			fdt := 0
			for _, b := range n.nodes {
				fdt += len(b.FDT())
			}
			limit := 2*maxCopies*fdt + tc.size
			if hops := n.run(addrs[0], m, from, limit+1); hops > limit {
				t.Fatalf("more than %d datagrams", limit)
			} else {
				t.Logf("%d datagrams, limit %d", hops, limit)
			}
		})
	}
}

// What a copy by another way changes, and for how long.
func TestCopyByAnotherWay(t *testing.T) {
	b, r, clk := newTest(t)
	ctx := context.Background()
	if err := b.admit(fd, 0xFFFF); err != nil {
		t.Fatal(err)
	}
	origin := ep("10.1.0.30:47808")
	fw := bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: whoIs}
	other := fw
	other.Payload = append([]byte(nil), whoIs...)
	other.Payload[len(other.Payload)-1]++
	elsewhere := fw
	elsewhere.OriginPort++
	for _, st := range []struct {
		name  string
		after time.Duration
		msg   bvlc.Message
		from  bip.Endpoint
		toFD  bool
	}{
		{"first", 0, fw, peerTwo, true},
		{"by another way", time.Second, fw, peerOne, false},
		{"repeated by the same way", time.Second, fw, peerTwo, true},
		{"until the time has passed", pathMemory - 3*time.Second, fw, peerOne, false},
		{"other octets", 0, other, peerOne, true},
		{"another origin", 0, elsewhere, peerOne, true},
		{"after the memory, by the other way", time.Second, fw, peerOne, true},
		{"which is now the way", 0, fw, peerTwo, false},
	} {
		clk.t = clk.t.Add(st.after)
		deliver, o := b.HandleBVLC(ctx, st.msg, st.from, r.send)
		if want, _ := st.msg.OriginAddrPort(); !deliver || o.Addr != want {
			t.Fatalf("%s: delivered %v from %v", st.name, deliver, o)
		}
		d := dests(r.take())
		if _, got := d[fd.String()]; got != st.toFD {
			t.Fatalf("%s: to the foreign device: %v, want %v", st.name, got, st.toFD)
		}
		// A two-hop peer's broadcast is always rebroadcast: nobody can
		// suppress that by sending a copy first.
		if _, got := d["broadcast"]; got != st.from.Equal(peerOne) {
			t.Fatalf("%s: rebroadcast %v", st.name, got)
		}
	}
}

// A sender that repeats the same octets often: maxCopies of them go to the
// foreign devices in each pathMemory, not only in the first.
func TestFrequentRepeatsAreNotHeldBackForGood(t *testing.T) {
	p := newPaths()
	now := time.Unix(1000, 0)
	for period := range 3 {
		taken := 0
		for i := range 40 {
			if p.take(local, peerOne, whoIs, now.Add(time.Duration(i)*pathMemory/40)) {
				taken++
			}
		}
		if taken != maxCopies {
			t.Fatalf("period %d: %d copies, want %d", period, taken, maxCopies)
		}
		now = now.Add(pathMemory)
	}
}

// The memory is bounded, and a full one still knows the latest broadcasts.
func TestPathsBounded(t *testing.T) {
	p := newPaths()
	now := time.Unix(1000, 0)
	key := func(i int) []byte { return []byte{byte(i), byte(i >> 8), byte(i >> 16)} }
	for i := range 5*maxPaths + 7 {
		if !p.take(local, peerOne, key(i), now) {
			t.Fatalf("%d refused", i)
		}
		if len(p.recent) > maxPaths || len(p.old) > maxPaths {
			t.Fatalf("%d and %d entries", len(p.recent), len(p.old))
		}
	}
	for i := 4*maxPaths + 7; i < 5*maxPaths+7; i++ {
		if p.take(local, peerTwo, key(i), now) {
			t.Fatalf("%d forgotten", i)
		}
	}
}
