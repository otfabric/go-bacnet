// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

// slow carries datagrams in virtual time: each takes delay.
type slow struct {
	t     *testing.T
	clk   *fakeClock
	delay time.Duration
	nodes map[bip.Endpoint]*BBMD
	alias map[bip.Endpoint]bip.Endpoint
	// silent nodes answer no Read-Broadcast-Distribution-Table.
	silent map[bip.Endpoint]bool
	queue  []timed
	sent   map[bvlc.Function]int
	// copies is how often each answer arrives; 0 is once.
	copies int
}

type timed struct {
	at time.Time
	datagram
}

func (n *slow) deliver(at bip.Endpoint, m bvlc.Message, from bip.Endpoint) {
	b := n.nodes[at]
	if (m.Function == bvlc.FunctionResult || m.Function == bvlc.FunctionReadBroadcastDistributionTableAck) && !b.WantsBVLC(m.Function) {
		return
	}
	b.HandleBVLC(context.Background(), m, from, func(_ context.Context, p bip.OutboundPacket) error {
		if !p.Broadcast {
			n.queue = append(n.queue, timed{n.clk.t.Add(n.delay), datagram{at, p}})
		}
		return nil
	})
}

// run delivers what is due within d.
func (n *slow) run(d time.Duration) {
	n.t.Helper()
	end := n.clk.t.Add(d)
	for len(n.queue) > 0 && !n.queue[0].at.After(end) {
		q := n.queue[0]
		n.queue = n.queue[1:]
		n.clk.t = q.at
		m, err := bvlc.Parse(q.Data, bacnet.DefaultDecodeLimits())
		if err != nil {
			n.t.Fatal(err)
		}
		n.sent[m.Function]++
		to, ok := n.alias[q.Destination]
		if !ok {
			to = q.Destination
		}
		if n.nodes[to] == nil || (n.silent[to] && m.Function == bvlc.FunctionReadBroadcastDistributionTable) {
			continue
		}
		n.deliver(to, m, q.from)
		if m.Function == bvlc.FunctionResult || m.Function == bvlc.FunctionReadBroadcastDistributionTableAck {
			for range n.copies - 1 {
				n.deliver(to, m, q.from)
			}
		}
	}
	n.clk.t = end
}

var (
	bbmdA, bbmdB = ep("10.0.1.1:47808"), ep("10.0.2.1:47808")
	aliasA       = ep("10.9.1.9:47808")
	aliasB       = ep("10.9.2.9:47808")
)

// pair is two BBMDs with each other in the BDT, and the facts of A.
func pair(t *testing.T, delay time.Duration, react func(*BBMD, Fact)) (*slow, *BBMD, *factLog) {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1000, 0)}
	n := &slow{t: t, clk: clk, delay: delay, nodes: map[bip.Endpoint]*BBMD{}, sent: map[bvlc.Function]int{}, silent: map[bip.Endpoint]bool{},
		alias: map[bip.Endpoint]bip.Endpoint{aliasA: bbmdA, aliasB: bbmdB}}
	bdt := []bvlc.BDTEntry{{Endpoint: bbmdA, Mask: ones}, {Endpoint: bbmdB, Mask: ones}}
	log := &factLog{}
	for _, self := range []bip.Endpoint{bbmdA, bbmdB} {
		cfg := Config{Self: self, BDT: bdt, CheckRegistrations: true}
		var b *BBMD
		cfg.Observe = func(f Fact) {
			if self == bbmdA {
				log.observe(f)
			}
			if react != nil {
				react(b, f)
			}
		}
		var err error
		if b, err = clocked(cfg, clk); err != nil {
			t.Fatal(err)
		}
		n.nodes[self] = b
	}
	return n, n.nodes[bbmdA], log
}

func found(l *factLog) (out []bip.Endpoint) {
	for _, f := range l.take() {
		if f.Kind == FactLoopSuspected {
			out = append(out, f.Entry)
		}
	}
	return out
}

func register(n *slow, at, from bip.Endpoint) {
	n.deliver(at, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 0xFFFF}, from)
}

// tick keeps A handling messages, as a cycle or its network does.
func (n *slow) tick(d time.Duration) {
	for range int(d / time.Second) {
		n.deliver(bbmdA, bvlc.Message{Function: bvlc.FunctionReadForeignDeviceTable}, ep("192.0.2.200:47808"))
		n.run(time.Second)
	}
}

// A further address of a peer that registered is found among foreign devices
// that do not answer, and nothing is ended.
func TestCheckFindsTheRegistrationOfAPeer(t *testing.T) {
	for _, delay := range []time.Duration{time.Millisecond, 700 * time.Millisecond, 4 * time.Second} {
		n, a, log := pair(t, delay, nil)
		for _, from := range []string{"10.1.0.1:47808", "10.8.0.1:47808", "10.9.9.9:47808", "192.0.2.1:47808"} {
			register(n, bbmdA, ep(from))
		}
		register(n, bbmdA, aliasB)
		n.tick(2 * time.Minute)
		got := found(log)
		if len(got) != 1 || got[0] != aliasB {
			t.Errorf("delay %v: found %v, want %v", delay, got, aliasB)
		}
		if len(a.FDT()) != 5 {
			t.Errorf("delay %v: %d registrations left, want 5", delay, len(a.FDT()))
		}
		if asked := n.sent[bvlc.FunctionReadBroadcastDistributionTable]; asked > 5+5+1 {
			t.Errorf("delay %v: %d questions", delay, asked)
		}
		if a.WantsBVLC(bvlc.FunctionResult) {
			t.Error("still waits for answers")
		}
	}
}

// An application that ends what is found ends a cycle that the limits of
// path.go do not: one turn takes longer than pathMemory / maxCopies. One that
// does nothing keeps it, at the rate of those limits.
func TestCheckAndDeletionEndASlowCycle(t *testing.T) {
	for _, enforce := range []bool{false, true} {
		n, _, _ := pair(t, 700*time.Millisecond, func(b *BBMD, f Fact) {
			if enforce && f.Kind == FactLoopSuspected {
				b.DeleteForeignDevice(f.Entry)
			}
		})
		origin := ep("192.0.2.77:47808")
		register(n, bbmdA, aliasB)
		register(n, bbmdB, aliasA)
		n.deliver(bbmdA, bvlc.Message{Function: bvlc.FunctionForwardedNPDU, OriginIP: origin.Addr.Addr().As4(), OriginPort: origin.Addr.Port(), Payload: whoIs}, bbmdB)
		n.run(2 * time.Minute)
		clear(n.sent)
		n.run(time.Minute)
		if got := n.sent[bvlc.FunctionForwardedNPDU]; (got == 0) != enforce {
			t.Errorf("enforced %v: %d datagrams in the last minute", enforce, got)
		}
	}
}

// Nodes that answer and lead to no cycle are not reported.
func TestCheckLegitimateAnswers(t *testing.T) {
	table := func(e ...bvlc.BDTEntry) bvlc.Message {
		p, _ := bvlc.EncodeBDTEntries(nil, e)
		return bvlc.Message{Function: bvlc.FunctionReadBroadcastDistributionTableAck, Payload: p}
	}
	own := bvlc.BDTEntry{Endpoint: fd, Mask: ones}
	for name, tc := range map[string]struct {
		m    bvlc.Message
		want int
	}{
		"NAK of a node that is no BBMD": {bvlc.Message{Function: bvlc.FunctionResult, ResultCode: bvlc.ResultReadBroadcastDistributionTableNAK}, 0},
		"empty table":                   {table(), 0},
		"table without this BBMD":       {table(own), 0},
		"malformed table":               {bvlc.Message{Function: bvlc.FunctionReadBroadcastDistributionTableAck, Payload: []byte{1}}, 0},
		"another Result":                {bvlc.Message{Function: bvlc.FunctionResult}, 0},
		"table with this BBMD":          {table(own, bvlc.BDTEntry{Endpoint: bbmdA, Mask: ones}), 1},
	} {
		n, _, log := pair(t, time.Millisecond, nil)
		register(n, bbmdA, fd)
		n.deliver(bbmdA, tc.m, fd)
		n.tick(time.Minute)
		if got := found(log); len(got) != tc.want {
			t.Errorf("%s: found %v", name, got)
		}
	}
}

// Nothing is asked without the option, without Observe or without a peer,
// and an answer that nobody asked for changes nothing.
func TestCheckOff(t *testing.T) {
	both := []bvlc.BDTEntry{{Endpoint: bbmdA, Mask: ones}, {Endpoint: bbmdB, Mask: ones}}
	observe := func(Fact) {}
	for name, cfg := range map[string]Config{
		"default":    {Self: bbmdA, BDT: both, Observe: observe},
		"no Observe": {Self: bbmdA, BDT: both, CheckRegistrations: true},
		"no peer":    {Self: bbmdA, BDT: both[:1], CheckRegistrations: true, Observe: observe},
	} {
		b, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		r := &recorder{}
		b.HandleBVLC(context.Background(), bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, fd, r.send)
		if got := r.take(); len(got) != 1 {
			t.Errorf("%s: %d messages, want the Result only", name, len(got))
		}
		if b.WantsBVLC(bvlc.FunctionReadBroadcastDistributionTableAck) || b.WantsBVLC(bvlc.FunctionResult) {
			t.Errorf("%s: waits for an answer", name)
		}
	}
}

// What forged answers do: a report for a foreign device that leads nowhere,
// when they name the peer's address while two questions in turn wait. This
// is why nothing is ended by itself.
func TestCheckForgedPeerAnswers(t *testing.T) {
	n, a, log := pair(t, time.Millisecond, nil)
	register(n, bbmdA, fd)
	nak := bvlc.Message{Function: bvlc.FunctionResult, ResultCode: bvlc.ResultReadBroadcastDistributionTableNAK}
	for range 60 {
		if a.WantsBVLC(nak.Function) {
			n.deliver(bbmdA, nak, bbmdB)
		}
		n.tick(time.Second)
	}
	if got := found(log); len(got) != 1 || len(a.FDT()) != 1 {
		t.Errorf("found %v, %d registrations", got, len(a.FDT()))
	}
}

var readNAK = bvlc.Message{Function: bvlc.FunctionResult, ResultCode: bvlc.ResultReadBroadcastDistributionTableNAK}

// Who forges the registration of a peer's further address can forge its NAK
// too: that does not hide it.
func TestCheckForgedNAKHidesNothing(t *testing.T) {
	n, a, log := pair(t, 50*time.Millisecond, nil)
	register(n, bbmdA, aliasB)
	for range 60 {
		if a.WantsBVLC(readNAK.Function) {
			n.deliver(bbmdA, readNAK, aliasB)
		}
		n.tick(time.Second)
	}
	if got := found(log); len(got) != 1 || got[0] != aliasB {
		t.Errorf("found %v, want %v", got, aliasB)
	}
}

// Renewals of silent foreign devices, whose addresses come first, do not keep
// the trial from its end, and each registration is reported once.
func TestCheckTrialEnds(t *testing.T) {
	for _, tc := range []struct{ devices, renewal int }{{1, 5}, {12, 30}, {40, 30}} {
		n, a, log := pair(t, time.Millisecond, nil)
		for s := range 1800 {
			if s%tc.renewal == 0 {
				for i := range tc.devices {
					register(n, bbmdA, bip.Endpoint{Addr: netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 1, 0, byte(i + 1)}), 47808)})
				}
				register(n, bbmdA, aliasB)
			}
			n.tick(time.Second)
		}
		if got := found(log); len(got) != 1 || got[0] != aliasB {
			t.Errorf("%+v: found %v, want %v once", tc, got, aliasB)
		}
		a.mu.Lock()
		if a.trial.on {
			t.Errorf("%+v: the trial goes on", tc)
		}
		a.mu.Unlock()
	}
}

// Two answers to each question, as of duplicated datagrams, count once: the
// device asked next is not suspected for what is left of them.
func TestCheckDuplicatedAnswers(t *testing.T) {
	n, a, log := pair(t, time.Second, nil)
	n.copies = 3
	register(n, bbmdA, aliasB)
	register(n, bbmdA, ep("192.0.2.1:47808")) // asked after aliasB
	n.tick(3 * time.Minute)
	if got := found(log); len(got) != 1 || got[0] != aliasB {
		t.Errorf("found %v, want %v", got, aliasB)
	}
	if a.WantsBVLC(readNAK.Function) {
		t.Error("still waits for answers")
	}
}

// A registration that ended during its trial is neither reported nor asked.
func TestCheckEndedRegistration(t *testing.T) {
	for name, end := range map[string]func(*slow, *BBMD){
		"deleted": func(_ *slow, a *BBMD) { a.DeleteForeignDevice(aliasB) },
		"expired": func(n *slow, _ *BBMD) { n.clk.t = n.clk.t.Add(time.Hour) },
	} {
		n, a, log := pair(t, time.Millisecond, nil)
		n.deliver(bbmdA, bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, aliasB)
		n.tick(15 * time.Second) // one answer of two
		end(n, a)
		clear(n.sent)
		n.tick(time.Minute)
		if got := found(log); len(got) != 0 {
			t.Errorf("%s: found %v", name, got)
		}
		if asked := n.sent[bvlc.FunctionReadBroadcastDistributionTable]; asked != 0 {
			t.Errorf("%s: %d questions after the end", name, asked)
		}
	}
}

// The check runs beside registrations, renewals, answers and deletions.
func TestCheckConcurrent(t *testing.T) {
	bdt := []bvlc.BDTEntry{{Endpoint: bbmdA, Mask: ones}, {Endpoint: bbmdB, Mask: ones}}
	b, err := New(Config{Self: bbmdA, BDT: bdt, CheckRegistrations: true, Observe: func(Fact) {}})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			send := func(context.Context, bip.OutboundPacket) error { return nil }
			for i := range 300 {
				from := bip.Endpoint{Addr: netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 1, byte(g), byte(i)}), 47808)}
				b.HandleBVLC(context.Background(), bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 60}, from, send)
				if b.WantsBVLC(readNAK.Function) {
					b.HandleBVLC(context.Background(), readNAK, bbmdB, send)
				}
				b.DeleteForeignDevice(from)
			}
		})
	}
	wg.Wait()
}

// Those who registered during a trial are all asked after it, a few with each
// message.
func TestCheckLateRegistrations(t *testing.T) {
	n, a, log := pair(t, time.Millisecond, nil)
	register(n, bbmdA, fd)
	n.deliver(bbmdA, readNAK, bbmdB) // forged: starts a trial
	for i := range 50 {
		register(n, bbmdA, bip.Endpoint{Addr: netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, 1, 0, byte(i + 1)}), 47808)})
	}
	n.run(time.Second)
	clear(n.sent)
	most := 0
	for range 60 {
		before := n.sent[bvlc.FunctionReadBroadcastDistributionTable]
		n.tick(time.Second)
		most = max(most, n.sent[bvlc.FunctionReadBroadcastDistributionTable]-before)
	}
	if asked := n.sent[bvlc.FunctionReadBroadcastDistributionTable]; asked != 1+50 || most > maxLate {
		t.Errorf("%d questions, at most %d for a message; want 51 and %d", asked, most, maxLate)
	}
	if got := found(log); len(got) != 0 || a.WantsBVLC(readNAK.Function) {
		t.Errorf("found %v, waits %v", got, a.WantsBVLC(readNAK.Function))
	}
}

// One that renews before its turn after a trial is asked once.
func TestCheckLateRenewal(t *testing.T) {
	n, a, _ := pair(t, time.Millisecond, nil)
	register(n, bbmdA, fd)
	n.run(time.Second) // the first question arrives
	a.mu.Lock()
	f := a.fdt[fd]
	f.check = check{late: true}
	a.fdt[fd] = f
	a.mu.Unlock()
	clear(n.sent)
	register(n, bbmdA, fd)
	n.tick(5 * time.Second)
	if asked := n.sent[bvlc.FunctionReadBroadcastDistributionTable]; asked != 1 {
		t.Errorf("%d questions, want 1", asked)
	}
}
