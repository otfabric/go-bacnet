// SPDX-License-Identifier: MIT

package bacnet_test

import (
	"bytes"
	"errors"
	"reflect"
	"testing"

	"github.com/otfabric/go-bacnet"
)

func ctx(tag uint8, b ...byte) bacnet.Element {
	return bacnet.Element{Context: true, TagNumber: tag, Value: bacnet.ApplicationValue{Kind: bacnet.ValueContext, OctetString: b}}
}

func group(tag uint8, els ...bacnet.Element) bacnet.Element {
	return bacnet.Element{Context: true, TagNumber: tag, Value: bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: els}}
}

func list(els ...bacnet.Element) bacnet.ApplicationValue {
	return bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: els}
}

// The octets are those of the productions of clause 21, as BACpypes3 encodes
// the same table.
func TestBDTWire(t *testing.T) {
	in := []bacnet.BDTEntry{
		{BBMD: bacnet.HostNPort{IP: [4]byte{10, 0, 0, 1}, Port: 47808}, Mask: [4]byte{255, 255, 255, 255}},
		{BBMD: bacnet.HostNPort{Name: "b", Port: 47809}, Mask: [4]byte{255, 255, 255, 0}},
	}
	v, err := bacnet.EncodeBDT(in)
	if err != nil {
		t.Fatal(err)
	}
	wire := mustAppend(t, v)
	want := []byte{
		0x0E, 0x0E, 0x1C, 10, 0, 0, 1, 0x0F, 0x1A, 0xBA, 0xC0, 0x0F, 0x1C, 255, 255, 255, 255,
		0x0E, 0x0E, 0x2A, 0x00, 'b', 0x0F, 0x1A, 0xBA, 0xC1, 0x0F, 0x1C, 255, 255, 255, 0,
	}
	if !bytes.Equal(wire, want) {
		t.Fatalf("wire % x\nwant % x", wire, want)
	}
	for _, v := range []bacnet.ApplicationValue{v, mustParse(t, wire)} {
		if got, err := bacnet.DecodeBDT(v); err != nil || !reflect.DeepEqual(got, in) {
			t.Fatalf("%+v %v", got, err)
		}
	}
	if got, err := bacnet.DecodeBDT(list()); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty table: %v %v", got, err)
	}
	if _, err := bacnet.EncodeBDT([]bacnet.BDTEntry{{BBMD: bacnet.HostNPort{None: true}}}); !errors.Is(err, bacnet.ErrMalformed) {
		t.Fatalf("entry without an address: %v", err)
	}
}

func TestDecodeBDTRefuses(t *testing.T) {
	addr := group(0, group(0, ctx(1, 10, 0, 0, 1)), ctx(1, 0xBA, 0xC0))
	mask := ctx(1, 255, 255, 255, 0)
	for name, tc := range map[string]struct {
		v    bacnet.ApplicationValue
		want error
	}{
		"no list":           {bacnet.UnsignedValue(1), bacnet.ErrMalformed},
		"application value": {list(bacnet.Element{Value: bacnet.UnsignedValue(1)}), bacnet.ErrMalformed},
		"mask first":        {list(mask, addr), bacnet.ErrMalformed},
		"primitive address": {list(ctx(0, 1), mask), bacnet.ErrMalformed},
		"broken address":    {list(group(0, ctx(1, 1)), mask), bacnet.ErrMalformed},
		"no address":        {list(group(0, group(0, ctx(0)), ctx(1, 0)), mask), bacnet.ErrMalformed},
		"constructed mask":  {list(addr, group(1)), bacnet.ErrMalformed},
		"no mask":           {list(addr), bacnet.ErrUnsupported},
		"no mask, more":     {list(addr, addr, mask), bacnet.ErrUnsupported},
		"short mask":        {list(addr, ctx(1, 255, 255)), bacnet.ErrUnsupported},
		"IPv6":              {list(group(0, group(0, ctx(1, make([]byte, 16)...)), ctx(1, 0xBA, 0xC0)), mask), bacnet.ErrUnsupported},
	} {
		if got, err := bacnet.DecodeBDT(tc.v); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

func TestFDTWire(t *testing.T) {
	in := []bacnet.FDTEntry{{IP: [4]byte{10, 0, 0, 9}, Port: 47808, TTL: 60, Remaining: 300}, {IP: [4]byte{10, 0, 0, 8}, Port: 1}}
	v := bacnet.EncodeFDT(in)
	wire := mustAppend(t, v)
	want := []byte{0x0D, 6, 10, 0, 0, 9, 0xBA, 0xC0, 0x19, 60, 0x2A, 1, 44, 0x0D, 6, 10, 0, 0, 8, 0, 1, 0x19, 0, 0x29, 0}
	if !bytes.Equal(wire, want) {
		t.Fatalf("wire % x\nwant % x", wire, want)
	}
	for _, v := range []bacnet.ApplicationValue{v, mustParse(t, wire)} {
		if got, err := bacnet.DecodeFDT(v); err != nil || !reflect.DeepEqual(got, in) {
			t.Fatalf("%+v %v", got, err)
		}
	}
	a := ctx(0, 10, 0, 0, 9, 0xBA, 0xC0)
	for name, tc := range map[string]struct {
		v    bacnet.ApplicationValue
		want error
	}{
		"no list":        {bacnet.UnsignedValue(1), bacnet.ErrMalformed},
		"two elements":   {list(a, ctx(1, 1)), bacnet.ErrMalformed},
		"order":          {list(a, ctx(2, 1), ctx(1, 1)), bacnet.ErrMalformed},
		"IPv6":           {list(ctx(0, make([]byte, 18)...), ctx(1, 1), ctx(2, 1)), bacnet.ErrUnsupported},
		"long TTL":       {list(a, ctx(1, 1, 0, 0), ctx(2, 1)), bacnet.ErrMalformed},
		"long TTL value": {list(a, bacnet.Element{Context: true, TagNumber: 1, Value: bacnet.UnsignedValue(1 << 16)}, ctx(2, 1)), bacnet.ErrMalformed},
		"group":          {list(a, ctx(1, 1), group(2)), bacnet.ErrMalformed},
	} {
		if got, err := bacnet.DecodeFDT(tc.v); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

// Whatever decodes encodes to a table that decodes to the same.
func FuzzDecodeBDTAndFDT(f *testing.F) {
	f.Add([]byte{0x0E, 0x0E, 0x1C, 10, 0, 0, 1, 0x0F, 0x1A, 0xBA, 0xC0, 0x0F, 0x1C, 255, 255, 255, 255})
	f.Add([]byte{0x0D, 6, 10, 0, 0, 9, 0xBA, 0xC0, 0x19, 60, 0x2A, 1, 44})
	f.Fuzz(func(t *testing.T, b []byte) {
		els, _, err := bacnet.ParseSequence(b, bacnet.DefaultDecodeLimits(), -1)
		if err != nil {
			return
		}
		if bdt, err := bacnet.DecodeBDT(list(els...)); err == nil {
			v, err := bacnet.EncodeBDT(bdt)
			if err != nil {
				t.Fatal(err)
			}
			if again, err := bacnet.DecodeBDT(v); err != nil || !reflect.DeepEqual(again, bdt) {
				t.Fatalf("%+v, again %+v %v", bdt, again, err)
			}
		}
		if fdt, err := bacnet.DecodeFDT(list(els...)); err == nil {
			if again, err := bacnet.DecodeFDT(bacnet.EncodeFDT(fdt)); err != nil || !reflect.DeepEqual(again, fdt) {
				t.Fatalf("%+v, again %+v %v", fdt, again, err)
			}
		}
	})
}
