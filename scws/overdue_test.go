// SPDX-License-Identifier: MIT

package scws

import (
	"fmt"
	"testing"
	"time"
)

// counters are the counters of Stats since v0.6.0.
type counters interface {
	Overdue() int
	TimedOut() uint64
}

// C5, C6: openings whose goroutines never end, as in a callback of the TLS
// configuration that never returns, from more sources than it takes to
// fill MaxHandshakes: each is closed at its handshake timeout, at most
// MaxHandshakes goroutines are overdue, those past that keep their places,
// and then further openings are refused. The goroutines in their opening
// stay at most twice MaxHandshakes, whatever the number of sources.
func TestOverdueOpeningsBoundedInTotal(t *testing.T) {
	const n = 16 // MaxHandshakes; a share of 2
	p := newPKI()
	var st Stats
	a := listen(t, p, Listener{MaxHandshakes: n, HandshakeTimeout: 50 * time.Millisecond, Stats: &st})
	var all []*openingConn
	defer func() { endAll(all) }()
	next := 0
	sources := func(k int) []string {
		var ips []string
		for range k {
			next++
			ips = append(ips, fmt.Sprintf("198.18.%d.%d", next/256, next%256))
		}
		return ips
	}
	open := func(per int, ips []string) int {
		got, opened := openFrom(a, per, ips...)
		all = append(all, opened...)
		total := 0
		for _, k := range got {
			total += k
		}
		return total
	}
	c, ok := any(&st).(counters)
	timedOut := func(want uint64) {
		t.Helper()
		waitFor(t, fmt.Sprintf("%d handshake timeouts", want), func() bool { return ok && c.TimedOut() == want })
	}

	// 7 sources take 14 places; at their timeout their goroutines are
	// overdue and give their places back.
	if got := open(2, sources(7)); got != 14 {
		t.Fatalf("7 sources got %d openings, want 14", got)
	}
	waitFor(t, "places given back at the handshake timeout", func() bool { return st.Opening() == 0 })
	// 8 more sources take every place; at their timeout 2 more goroutines
	// are overdue, MaxHandshakes in all, and the other 14 keep their places.
	if got := open(2, sources(8)); got != n {
		t.Fatalf("8 more sources got %d openings, want %d", got, n)
	}
	timedOut(30)
	if c.Overdue() != n || st.Opening() != 14 {
		t.Fatalf("overdue %d, opening %d; want %d, 14", c.Overdue(), st.Opening(), n)
	}
	// The last 2 places, then none.
	if got := open(2, sources(1)); got != 2 {
		t.Fatalf("a 16th source got %d openings, want 2", got)
	}
	timedOut(32)
	refused := st.Refused()
	if got := open(1, sources(8)); got != 0 {
		t.Fatalf("further sources got %d openings with every place kept", got)
	}
	if c.Overdue() != n || st.Opening() != n || st.Refused() != refused+8 {
		t.Fatalf("overdue %d, opening %d, refused %d; want %d, %d, %d", c.Overdue(), st.Opening(), st.Refused(), n, n, refused+8)
	}
	if len(a.opening) != 2*n {
		t.Fatalf("%d goroutines in their opening, want %d", len(a.opening), 2*n)
	}
}
