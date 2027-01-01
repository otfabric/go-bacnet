// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/bvlc"
)

func TestPortConfigure(t *testing.T) {
	b, rec, _ := newTest(t)
	p := b.Port()
	if got := p.BDT(); len(got) != 3 || got[0].BBMD.IP != self.Addr.Addr().As4() || got[0].BBMD.Port != self.Addr.Port() || got[2].Mask != c24 {
		t.Fatalf("table %+v", got)
	}
	if err := b.admit(fd, 60); err != nil || !p.AcceptsRegistrations() {
		t.Fatal(err)
	}
	if got := p.FDT(); len(got) != 1 || got[0].IP != fd.Addr.Addr().As4() || got[0].Port != fd.Addr.Port() || got[0].TTL != 60 || got[0].Remaining != 90 {
		t.Fatalf("foreign devices %+v", got)
	}

	before := b.BDT()
	one := p.BDT()[:2]
	for name, e := range map[string]bacnet.BDTEntry{
		"name": {BBMD: bacnet.HostNPort{Name: "x", Port: 1}, Mask: ones},
		"none": {BBMD: bacnet.HostNPort{None: true}, Mask: ones},
		"mask": {BBMD: one[0].BBMD, Mask: bvlc.IPv4Mask{0, 255, 0, 0}},
	} {
		if err := p.Configure(append(one[:2:2], e), false); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !reflect.DeepEqual(b.BDT(), before) || !p.AcceptsRegistrations() {
		t.Fatal("a refused change was applied in part")
	}

	// Without the third entry a broadcast goes to the second and to the
	// foreign device registered before; no other may register.
	if err := p.Configure(one, false); err != nil {
		t.Fatal(err)
	}
	b.LocalBroadcast(context.Background(), whoIs, rec.send)
	got := dests(rec.take())
	if len(got) != 2 || got[peerOne.String()].Function != bvlc.FunctionForwardedNPDU || got[fd.String()].Function != bvlc.FunctionForwardedNPDU {
		t.Fatalf("sent to %v", got)
	}
	if err := b.admit(local, 60); !errors.Is(err, ErrRegistrationsRejected) {
		t.Fatalf("registration: %v", err)
	}
}
