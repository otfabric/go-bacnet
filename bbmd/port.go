// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

// Configure replaces the Broadcast Distribution Table and sets whether
// foreign devices may register, as one change, or returns an error that
// matches ErrInvalidConfig and changes nothing. Registrations made before
// stay until they expire, except those of an address that reaches a BBMD of
// the new table: they end, as such an address could not register, and the
// next message to the BBMD reports them (FactDeleted). With
// Config.CheckRegistrations a registration made while the table had no other
// BBMD is checked when it is renewed. For up to 10 seconds, a broadcast that
// came by a BBMD of the old table and comes again by one of the new table is
// not sent to the foreign devices again. The table is kept in memory only.
func (b *BBMD) Configure(bdt []bvlc.BDTEntry, acceptRegistrations bool) error {
	if err := checkBDT(bdt); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.bdt = append([]bvlc.BDTEntry(nil), bdt...)
	b.reject = !acceptRegistrations
	for ep := range b.fdt {
		if b.reachesPeerLocked(ep) {
			delete(b.fdt, ep)
			if b.observe != nil {
				b.gone = append(b.gone, Fact{Kind: FactDeleted, Entry: ep})
			}
		}
	}
	return nil
}

// AcceptsRegistrations reports whether foreign devices may register.
func (b *BBMD) AcceptsRegistrations() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.reject
}

func checkBDT(bdt []bvlc.BDTEntry) error {
	for i, e := range bdt {
		if _, err := bvlc.NewBDTEntry(e.Endpoint, e.Mask); err != nil {
			return fmt.Errorf("%w: bbmd: BDT entry %d: %v", ErrInvalidConfig, i, err)
		}
	}
	return nil
}

// Port presents a BBMD to a Network Port object
// (object.NetworkPortConfig.BBMD), with the tables in the types of its
// properties.
type Port struct{ b *BBMD }

// Port returns b as the BBMD function of a Network Port object.
func (b *BBMD) Port() Port { return Port{b} }

// BDT returns the Broadcast Distribution Table.
func (p Port) BDT() []bacnet.BDTEntry {
	var out []bacnet.BDTEntry
	for _, e := range p.b.BDT() {
		out = append(out, bacnet.BDTEntry{BBMD: bacnet.HostNPort{IP: e.Endpoint.Addr.Addr().As4(), Port: e.Endpoint.Addr.Port()}, Mask: e.Mask})
	}
	return out
}

// FDT returns the Foreign Device Table. Unlike BBMD.FDT it does not call
// Observe: any client that may read the object causes it, and the next message
// to the BBMD reports the registrations found expired.
func (p Port) FDT() []bacnet.FDTEntry {
	p.b.mu.Lock()
	table := p.b.fdtLocked(p.b.now())
	p.b.mu.Unlock()
	var out []bacnet.FDTEntry
	for _, e := range table {
		out = append(out, bacnet.FDTEntry{IP: e.Address.Addr.Addr().As4(), Port: e.Address.Addr.Port(), TTL: e.TTL, Remaining: e.Remaining})
	}
	return out
}

// AcceptsRegistrations reports whether foreign devices may register.
func (p Port) AcceptsRegistrations() bool { return p.b.AcceptsRegistrations() }

// Configure is BBMD.Configure, and does not wait. It resolves no host names:
// an entry with one is an error.
func (p Port) Configure(_ context.Context, bdt []bacnet.BDTEntry, acceptRegistrations bool) error {
	out := make([]bvlc.BDTEntry, len(bdt))
	for i, e := range bdt {
		if e.BBMD.None || e.BBMD.Name != "" {
			return fmt.Errorf("%w: bbmd: BDT entry %d has no IPv4 address", ErrInvalidConfig, i)
		}
		out[i] = bvlc.BDTEntry{Endpoint: bip.Endpoint{Addr: netip.AddrPortFrom(netip.AddrFrom4(e.BBMD.IP), e.BBMD.Port)}, Mask: e.Mask}
	}
	return p.b.Configure(out, acceptRegistrations)
}
