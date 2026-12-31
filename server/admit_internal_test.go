// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"math/rand/v2"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-bacnet"
)

// admitCall is one request in the model of TestAdmitModel.
type admitCall struct {
	addr, station int
	cov           bool
	cancel        context.CancelFunc
	release       func() // set once admitted
	over          bool   // released, refused or cancelled
}

func (c *admitCall) waits() bool { return !c.over && c.release == nil }

// admitModel is what the requester should hold: the requests in the order
// in which they came.
type admitModel struct {
	per   int
	calls []*admitCall
}

// fits reports whether what c needs is free.
func (m *admitModel) fits(c *admitCall) bool {
	all, addr, dest := 0, 0, 0
	for _, o := range m.calls {
		if o.over || o.release == nil {
			continue
		}
		if o.cov {
			all++
			if o.addr == c.addr {
				addr++
			}
		}
		if o.addr == c.addr && o.station == c.station {
			dest++
		}
	}
	return dest < m.per && (!c.cov || all < maxCOVInvokeIDs && addr < maxCOVInvokeIDsPerAddress)
}

// next is the waiting request that should be admitted now, nil without one.
func (m *admitModel) next() *admitCall {
	for _, c := range m.calls {
		if c.waits() && m.fits(c) {
			return c
		}
	}
	return nil
}

// TestAdmitModel admits, releases and cancels requests at random: a COV
// notification waits only for what is not free, the one that came first of
// those that can go is admitted, whatever is given back and by whom, and
// nothing stays held.
func TestAdmitModel(t *testing.T) {
	for seed := range uint64(10) {
		synctest.Test(t, func(t *testing.T) { runAdmitModel(t, rand.New(rand.NewPCG(seed, 9))) })
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

func runAdmitModel(t *testing.T, r *rand.Rand) {
	m := &admitModel{per: []int{1, 8, 40, 300}[r.IntN(4)]}
	addrs, stations := 1+r.IntN(4), []int{2, 8, 40}[r.IntN(3)]
	s := &Server{cfg: defaultConfig()}
	s.cfg.recipLimits.PendingPerDestination = m.per
	q := newRequester(s)

	admit := func() {
		ctx, cancel := context.WithCancel(context.Background())
		c := &admitCall{addr: r.IntN(addrs), station: r.IntN(stations), cov: r.IntN(8) > 0, cancel: cancel}
		fits := m.fits(c)
		m.calls = append(m.calls, c)
		go func() {
			release, err := q.admit(ctx, sourceEP(c.addr+1, 47808), bacnet.RemoteStation(5, bacnet.MustMAC([]byte{byte(c.station)})), c.cov)
			c.release, c.over = release, err != nil
		}()
		synctest.Wait()
		if admitted := c.release != nil; admitted != fits || !c.cov && !fits && !c.over {
			t.Errorf("admitted %v refused %v, want admitted %v (cov %v)", admitted, c.over, fits, c.cov)
		}
	}
	// giveBack ends c, and the request that should go then does.
	giveBack := func(c *admitCall) {
		c.over = true
		want := m.next()
		c.release()
		synctest.Wait()
		if want != nil && want.release == nil {
			t.Error("the first request that could go was not admitted")
		}
	}
	check := func() {
		all, waiting := 0, 0
		m.calls = slices.DeleteFunc(m.calls, func(c *admitCall) bool { return c.over })
		for _, c := range m.calls {
			if c.waits() {
				waiting++
			} else if c.cov {
				all++
			}
		}
		if m.next() != nil {
			t.Error("a request waits although what it needs is free")
		}
		if q.covHeld != all || q.waiting.Len() != waiting {
			t.Errorf("held %d waiting %d, want %d and %d", q.covHeld, q.waiting.Len(), all, waiting)
		}
	}
	for step := 0; step < 900 && !t.Failed(); step++ {
		admits := 80
		if step > 600 {
			admits = 25
		}
		switch c := (*admitCall)(nil); {
		case r.IntN(100) < admits || len(m.calls) == 0:
			admit()
		default:
			if c = m.calls[r.IntN(len(m.calls))]; c.waits() {
				c.cancel()
				synctest.Wait()
				if !c.over {
					t.Error("a cancelled request still waits")
				}
			} else {
				giveBack(c)
			}
		}
		check()
	}
	for len(m.calls) > 0 && !t.Failed() {
		i := slices.IndexFunc(m.calls, func(c *admitCall) bool { return !c.waits() })
		if i < 0 {
			t.Error("requests wait for ever")
			break
		}
		giveBack(m.calls[i])
		check()
	}
	for _, c := range m.calls { // after a failure: end what waits
		c.cancel()
	}
	if !t.Failed() && (q.covHeld != 0 || len(q.covBy) != 0 || len(q.dests) != 0) {
		t.Errorf("left: %d %v %v", q.covHeld, q.covBy, q.dests)
	}
}
