// SPDX-License-Identifier: MIT

package server

import (
	"net/netip"
	"sync"

	"github.com/otfabric/go-bacnet/internal/diag"
)

// linkShare is how many places of the link goroutine's work the datagrams
// of one source (sourceOf) hold at most, queued or running: an eighth of
// linkQueue, so that it takes at least 8 sources to fill the queue. The
// next work of a source that holds its share is refused as at a full
// queue, while the work of other sources is still queued.
const linkShare = max(1, linkQueue/8)

// linkWork is one datagram's link-layer work, and the source whose share
// it holds until it has run (none when src is not valid).
type linkWork struct {
	fn  func()
	src netip.Prefix
}

// linkShares counts the link goroutine's work by source, and the work
// refused at a source's share.
type linkShares struct {
	mu sync.Mutex
	// held counts, by source, the work queued or running; a source that
	// holds none has no entry.
	held map[netip.Prefix]int
	// refused counts the work refused at its source's share, reported
	// the number reported so far, and last is the source of the latest
	// refusal.
	refused, reported uint64
	last              netip.Prefix
}

// release gives back the place src held, once its work has run.
func (l *linkShares) release(src netip.Prefix) {
	if !src.IsValid() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held[src]--; l.held[src] <= 0 {
		delete(l.held, src)
	}
}

// sourceOf is the source whose share the datagrams from the B/IP node at
// addr take: its IPv4 address (an IPv4 address mapped into IPv6 counts as
// the IPv4 address), or the /64 prefix of an IPv6 address, which one host
// commonly holds whole. The port does not count: the nodes behind one
// address share one share. It is not valid for an address that is not
// valid.
func sourceOf(addr netip.AddrPort) netip.Prefix {
	ip := addr.Addr().Unmap().WithZone("")
	if !ip.IsValid() {
		return netip.Prefix{}
	}
	bits := 32
	if ip.Is6() {
		bits = 64
	}
	p, _ := ip.Prefix(bits) // cannot fail: bits is within the address
	return p
}

// reportShare reports the link-layer work refused at its source's share
// since the last report, as one queue_drop diagnostic. It runs on the
// housekeeping goroutine, once a second, so that a source that floods the
// server costs the receive loop no diagnostic per datagram.
func (s *Server) reportShare() {
	s.share.mu.Lock()
	n, last := s.share.refused-s.share.reported, s.share.last
	s.share.reported = s.share.refused
	total := s.share.refused
	s.share.mu.Unlock()
	if n == 0 {
		return
	}
	s.report(diag.KindQueueDrop, "link-layer work dropped: its source holds its share of the link goroutine's queue", map[string]any{
		"dropped": n, "total": total, "share": linkShare, "last_source": last.String(),
	})
}
