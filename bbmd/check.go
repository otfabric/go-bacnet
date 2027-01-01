// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

// A registration can lead back to a BBMD under an address that the BDT does
// not tell (reachesPeerLocked). With Config.CheckRegistrations the BBMD looks
// for such a registration by asking its address for the Broadcast
// Distribution Table (J.4.4.1), and reports a
// suspicion (FactLoopSuspected). It ends no registration: an unauthenticated
// answer is a sign, not proof, and a node may be both a BBMD and a foreign
// device. Annex J ends a registration by its time or by a
// Delete-Foreign-Device-Table-Entry only (J.5.2.1.2, J.5.2.3).
//
//   - A Register-Foreign-Device that succeeds, a renewal too, is followed by
//     a Read-Broadcast-Distribution-Table to the address, when the BDT has a
//     peer. A table from that address is a sign only when it names this
//     BBMD: a node that does not have it in its BDT does not pass on what it
//     forwards. No other answer from there clears the address, since who
//     forged its registration can forge that too.
//   - The table or the NAK from a BDT peer, or the question come back to this
//     BBMD, is a sign that one of the addresses asked leads there, but not
//     which: the answer does not name the question. So the addresses asked
//     by then are asked again one at a time (the trial), each with answerTime
//     of its own, and one that is answered trialHits times in turn is
//     suspected. Who registers meanwhile is asked after the trial.
//   - A registration is reported once, until it ends.
//
// The BBMD has no goroutine and no timer: the trial goes on after the next
// message it handles. A cycle brings such messages.
const (
	// answerTime is how long an answer is waited for: longer than a turn of
	// a cycle that path.go does not end is likely to take.
	answerTime = 10 * time.Second
	// trialHits is more than one, so that an answer later than answerTime
	// is not held against another registration.
	trialHits = 2
	// maxLate is how many of those who registered during a trial are asked
	// after one message.
	maxLate = 8
)

// check is the state of the check of one registration, in its FDT entry.
type check struct {
	asked    time.Time // the last question; zero: none
	waiting  bool      // to be asked in the trial
	late     bool      // registered during the trial
	reported bool
}

// trial is the search for the registration that leads to a BBMD.
type trial struct {
	on    bool
	entry bip.Endpoint // being asked; not valid while answers under way arrive
	until time.Time
	hit   bip.Endpoint // the BBMD that answered the last question to entry
	hits  int          // questions in turn that one answered
}

// WantsBVLC reports whether the BBMD waits for fn as an answer
// (Read-Broadcast-Distribution-Table-Ack, BVLC-Result) to a question of its
// own. The server hands it such a message only then. It takes no lock.
func (b *BBMD) WantsBVLC(fn bvlc.Function) bool {
	return (fn == bvlc.FunctionReadBroadcastDistributionTableAck || fn == bvlc.FunctionResult) && b.asking.Load()
}

func (f foreign) open(now time.Time) bool {
	return !f.check.asked.IsZero() && now.Sub(f.check.asked) < answerTime
}

func (b *BBMD) hasPeerLocked() bool {
	for _, e := range b.bdt {
		if !e.Endpoint.Equal(b.self) {
			return true
		}
	}
	return false
}

// checkRegistration begins the check of ep, which has just registered.
func (b *BBMD) checkRegistration(ctx context.Context, ep bip.Endpoint, send sendFunc) {
	if !b.check {
		return
	}
	b.mu.Lock()
	f, ok := b.fdt[ep]
	ask := false
	if now := b.now(); ok && !f.check.reported && b.hasPeerLocked() {
		switch {
		case b.trial.on:
			// Its answer would be taken for that of the entry on trial.
			f.check.late = !f.check.waiting && !ep.Equal(b.trial.entry)
		case !f.open(now):
			f.check.asked, f.check.late, ask = now, false, true
			b.asking.Store(true)
		}
		b.fdt[ep] = f
	}
	b.mu.Unlock()
	if ask {
		askBDT(ctx, ep, send)
	}
}

// answer takes what may be an answer to a question of the BBMD.
func (b *BBMD) answer(ctx context.Context, msg bvlc.Message, from bip.Endpoint) {
	if !b.asking.Load() || (msg.Function == bvlc.FunctionResult && msg.ResultCode != bvlc.ResultReadBroadcastDistributionTableNAK) {
		return
	}
	peer := from.Equal(b.self) || b.isPeer(from)
	b.mu.Lock()
	now := b.now()
	f, registered := b.fdt[from]
	suspected := registered && !f.check.reported && f.open(now) && f.expires.After(now) && b.namedIn(msg)
	switch t := &b.trial; {
	case suspected:
		f.check.reported = true
		b.fdt[from] = f
	case registered || !peer:
	case !t.on:
		for ep, f := range b.fdt {
			f.check.waiting = f.open(now) && !f.check.reported
			t.on = t.on || f.check.waiting
			b.fdt[ep] = f
		}
		t.until = now.Add(answerTime) // the answers under way arrive
	case t.entry.IsValid() && now.Before(t.until):
		t.hit = from
	}
	b.mu.Unlock()
	if suspected {
		b.emit(ctx, Fact{Kind: FactLoopSuspected, From: from, Entry: from, TTL: f.ttl})
	}
}

// namedIn reports whether msg is a Broadcast Distribution Table with this
// BBMD in it.
func (b *BBMD) namedIn(msg bvlc.Message) bool {
	if msg.Function != bvlc.FunctionReadBroadcastDistributionTableAck {
		return false
	}
	table, err := bvlc.DecodeBDTEntries(msg.Payload, bacnet.DefaultDecodeLimits())
	if err != nil {
		return false
	}
	for _, e := range table {
		if e.Endpoint.Equal(b.self) {
			return true
		}
	}
	return false
}

// proceed goes on with the trial when the time of its question is up.
func (b *BBMD) proceed(ctx context.Context, send sendFunc) {
	if !b.asking.Load() {
		return
	}
	b.mu.Lock()
	ask, suspected := b.proceedLocked(b.now())
	b.mu.Unlock()
	if suspected.Entry.IsValid() {
		b.emit(ctx, suspected)
	}
	for _, ep := range ask {
		askBDT(ctx, ep, send)
	}
}

// proceedLocked returns the addresses to ask now, and the fact to report
// when its Entry is valid.
func (b *BBMD) proceedLocked(now time.Time) (ask []bip.Endpoint, suspected Fact) {
	t := &b.trial
	if t.on && now.Before(t.until) {
		return nil, suspected
	}
	question := func(ep bip.Endpoint, f foreign) {
		f.check.asked, f.check.waiting, f.check.late = now, false, false
		b.fdt[ep] = f
		ask = append(ask, ep)
	}
	late := func() {
		for ep, f := range b.fdt {
			if len(ask) == maxLate {
				return
			}
			if f.check.late && f.expires.After(now) {
				question(ep, f)
			}
		}
	}
	if !t.on {
		late()
		for _, f := range b.fdt {
			if f.open(now) {
				return ask, suspected
			}
		}
		b.asking.Store(false)
		return nil, suspected
	}
	if f, ok := b.fdt[t.entry]; ok && t.hit.IsValid() && !f.check.reported && f.expires.After(now) {
		if t.hits++; t.hits < trialHits {
			t.hit, t.until = bip.Endpoint{}, now.Add(answerTime)
			question(t.entry, f)
			return ask, suspected
		}
		f.check.reported = true
		b.fdt[t.entry] = f
		suspected = Fact{Kind: FactLoopSuspected, From: t.hit, Entry: t.entry, TTL: f.ttl}
	}
	var next bip.Endpoint
	for ep, f := range b.fdt {
		if f.check.waiting && !f.check.reported && f.expires.After(now) && (!next.IsValid() || ep.Addr.Compare(next.Addr) < 0) {
			next = ep
		}
	}
	if next.IsValid() {
		*t = trial{on: true, entry: next, until: now.Add(answerTime)}
		question(next, b.fdt[next])
		return ask, suspected
	}
	*t = trial{}
	late()
	return ask, suspected
}

func askBDT(ctx context.Context, ep bip.Endpoint, send sendFunc) {
	frame, err := bvlc.Append(nil, bvlc.Message{Function: bvlc.FunctionReadBroadcastDistributionTable})
	if err == nil {
		_ = send(ctx, bip.OutboundPacket{Data: frame, Destination: ep})
	}
}
