// SPDX-License-Identifier: MIT

package bbmd

import (
	"hash/maphash"
	"time"

	"github.com/otfabric/go-bacnet/bip"
)

// A Forwarded-NPDU does not say which BBMDs it went through, and the BDT does
// not tell every address of a peer: a registration can lead back to a BBMD
// without this one knowing (reachesPeerLocked). Two rules keep a broadcast
// from going round through the FDTs without end. Both are for what a peer
// forwards and concern its copies to the foreign devices only:
//
//   - A broadcast goes to them while it comes by the peer by which it came
//     first. While each BBMD had it from one that had it before, these ways
//     form a tree, and a cycle ends at the BBMD where it closes.
//   - No more than maxCopies of it go to them within pathMemory. That ends
//     what the first rule cannot: a cycle that began with a forged source
//     address or with a copy that was under way longer than pathMemory, and
//     the multiplication by many registrations of the same BBMD. A cycle that
//     takes longer than pathMemory for maxCopies turns goes on at that rate.
//
// Both hold while the tables remember the broadcast: at least maxPaths others
// have to follow within pathMemory to push it out, and once they stop, a
// cycle ends as above.
//
// J.4.5 sends every Forwarded-NPDU of a peer to each foreign device. With the
// one way to each subnet that J.4.3 asks for (Addendum 135-2008o: no
// forwarding loop) a broadcast comes by one peer only, unless its foreign
// device is registered twice, its origin moved or a peer's address is forged;
// and only a sender that repeats the same octets more often than maxCopies
// meets a limit.
//
// A copy held back has the origin and the octets of one that was sent to the
// foreign devices within pathMemory. One that registered since then, or did
// not receive that one, misses it. The rebroadcast on the local network and
// the delivery to the device do not depend on these rules, so that nobody can
// suppress those with a forged copy.
const (
	// pathMemory is the time from the first copy of a broadcast in which the
	// rules hold for it: far longer than a datagram takes from BBMD to BBMD,
	// and short enough for a node that moved to another BBMD.
	pathMemory = 10 * time.Second
	maxCopies  = 8
	// maxPaths bounds each of the two tables of ways.
	maxPaths = 4096
)

type pathKey struct {
	origin bip.Endpoint
	npdu   uint64 // maphash
}

type path struct {
	from   bip.Endpoint // the peer, or this BBMD for a broadcast that entered here
	copies int
	until  time.Time
}

// paths remembers the ways of the broadcasts of the last pathMemory. When
// recent is full or old enough it becomes old, and old is dropped.
type paths struct {
	seed        maphash.Seed
	recent, old map[pathKey]*path
	since       time.Time // of recent
}

func newPaths() paths {
	return paths{seed: maphash.MakeSeed(), recent: map[pathKey]*path{}}
}

// take reports whether a broadcast that comes from a peer goes to the
// foreign devices, and counts it if so. It never extends the time of an
// entry, so that a sender that repeats is not held back for good.
func (p *paths) take(origin, from bip.Endpoint, npdu []byte, now time.Time) bool {
	k := pathKey{origin, maphash.Bytes(p.seed, npdu)}
	w := p.recent[k]
	if w == nil {
		w = p.old[k]
	}
	if w == nil || !now.Before(w.until) {
		p.put(k, from, now)
		return true
	}
	if w.from != from || w.copies >= maxCopies {
		return false
	}
	w.copies++
	return true
}

// enter remembers that a broadcast entered the network of BBMDs here.
func (p *paths) enter(origin, self bip.Endpoint, npdu []byte, now time.Time) {
	p.put(pathKey{origin, maphash.Bytes(p.seed, npdu)}, self, now)
}

func (p *paths) put(k pathKey, from bip.Endpoint, now time.Time) {
	if len(p.recent) >= maxPaths || now.Sub(p.since) >= pathMemory {
		p.old, p.recent, p.since = p.recent, map[pathKey]*path{}, now
	}
	p.recent[k] = &path{from: from, copies: 1, until: now.Add(pathMemory)}
}
