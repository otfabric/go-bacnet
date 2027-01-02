// SPDX-License-Identifier: MIT

package object_test

import (
	"context"
	"errors"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/server/object"
)

// Object_List by index is Object_List whole, also after the table changed,
// and a list given out is the caller's.
func TestObjectListByIndex(t *testing.T) {
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 7, Name: "D", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	read := func(i *uint32) (bacnet.ApplicationValue, error) {
		return dev.ReadProperty(context.Background(), bacnet.PropertyReference{Identifier: bacnet.PropertyObjectList, ArrayIndex: i})
	}
	check := func(want int) {
		t.Helper()
		whole, err := read(nil)
		if err != nil || len(whole.Elements) != want {
			t.Fatalf("list %+v %v, want %d", whole, err, want)
		}
		zero := uint32(0)
		if n, err := read(&zero); err != nil || n.Unsigned != uint64(want) {
			t.Fatalf("length %+v %v", n, err)
		}
		ids := dev.ObjectIdentifiers()
		for i := range want {
			idx := uint32(i + 1)
			if v, err := read(&idx); err != nil || v.ObjectID != whole.Elements[i].Value.ObjectID || v.ObjectID != ids[i] {
				t.Fatalf("index %d: %+v %v", idx, v, err)
			}
		}
		for _, idx := range []uint32{uint32(want) + 1, 1<<32 - 1} {
			if _, err := read(&idx); !errors.Is(err, object.ErrInvalidArrayIndex) {
				t.Fatalf("index %d: %v", idx, err)
			}
		}
	}
	check(1)
	id := func(n uint32) bacnet.ObjectIdentifier { return bacnet.ObjectIdentifier{Type: 200, Instance: n} }
	for _, n := range []uint32{3, 1, 2} {
		if err := dev.Add(object.NewBase(id(n), string(rune('a'+n)))); err != nil {
			t.Fatal(err)
		}
		check(len(dev.ObjectIdentifiers()))
	}
	got := dev.ObjectIdentifiers()
	got[1] = bacnet.ObjectIdentifier{}
	check(4)
	if err := dev.Remove(id(2)); err != nil {
		t.Fatal(err)
	}
	check(3)
}

// Reading one item does not build the list: no memory in proportion to it.
func TestObjectListIndexIsCheap(t *testing.T) {
	dev, err := object.NewDevice(object.DeviceConfig{Instance: 7, Name: "D", VendorID: 999})
	if err != nil {
		t.Fatal(err)
	}
	for n := range uint32(2000) {
		if err := dev.Add(object.NewBase(bacnet.ObjectIdentifier{Type: 200, Instance: n}, "o"+string(rune(0x4E00+n)))); err != nil {
			t.Fatal(err)
		}
	}
	idx := uint32(1000)
	ref := bacnet.PropertyReference{Identifier: bacnet.PropertyObjectList, ArrayIndex: &idx}
	if allocs := testing.AllocsPerRun(100, func() {
		if _, err := dev.ReadProperty(context.Background(), ref); err != nil {
			t.Fatal(err)
		}
	}); allocs > 0 {
		t.Errorf("%v allocations for one item", allocs)
	}
}
