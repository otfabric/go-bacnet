// SPDX-License-Identifier: MIT

package bvlcsc_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

func TestHelloOption(t *testing.T) {
	for _, relay := range []bool{false, true} {
		o := bvlcsc.Hello{IdentityRelay: relay}.Option()
		want := byte(0)
		if relay {
			want = 1
		}
		// AB.2.3.1.2: 'Must Understand' 0, 'Header Data Flag' 1, type 2,
		// one octet of capabilities, reserved bits 0.
		if o.Type != bvlcsc.OptionHello || o.MustUnderstand || !o.HasData || !bytes.Equal(o.Data, []byte{want}) || o.Marker() != 0x22 {
			t.Fatalf("relay %v: %+v marker %02X", relay, o, o.Marker())
		}
		h, err := bvlcsc.ParseHello(o)
		if err != nil || h.IdentityRelay != relay {
			t.Fatalf("relay %v: %+v %v", relay, h, err)
		}
	}
}

func TestParseHello(t *testing.T) {
	ok := map[string]struct {
		data  byte
		relay bool
	}{
		"none":                  {0x00, false},
		"identity relay":        {0x01, true},
		"reserved bits ignored": {0xFE, false},
		"relay and reserved":    {0xFF, true},
	}
	for name, c := range ok {
		h, err := bvlcsc.ParseHello(bvlcsc.HeaderOption{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{c.data}})
		if err != nil || h.IdentityRelay != c.relay {
			t.Errorf("%s: %+v %v", name, h, err)
		}
	}
	bad := map[string]bvlcsc.HeaderOption{
		"other type":      {Type: bvlcsc.OptionSecurePath},
		"must understand": {Type: bvlcsc.OptionHello, MustUnderstand: true, HasData: true, Data: []byte{0}},
		"no header data":  {Type: bvlcsc.OptionHello},
		"empty data":      {Type: bvlcsc.OptionHello, HasData: true, Data: []byte{}},
		"two octets":      {Type: bvlcsc.OptionHello, HasData: true, Data: []byte{1, 0}},
	}
	for name, o := range bad {
		_, err := bvlcsc.ParseHello(o)
		var e *bvlcsc.Error
		if !errors.As(err, &e) || e.Code != bvlcsc.ErrorCodeHeaderEncodingError || !errors.Is(err, bacnet.ErrMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFindHello(t *testing.T) {
	first := bvlcsc.HeaderOption{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{1}}
	second := bvlcsc.HeaderOption{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{0}}
	other := bvlcsc.HeaderOption{Type: 9, HasData: true, Data: []byte{}}
	if o, ok := bvlcsc.FindHello([]bvlcsc.HeaderOption{other, first, second}); !ok || !bytes.Equal(o.Data, first.Data) {
		t.Fatalf("%+v %v", o, ok)
	}
	for _, opts := range [][]bvlcsc.HeaderOption{nil, {other}} {
		if _, ok := bvlcsc.FindHello(opts); ok {
			t.Fatalf("found in %v", opts)
		}
	}
}

// A Connect-Request with the Hello option as its destination option, as
// AB.2.3.1.2 places it, encodes and decodes losslessly.
func TestHelloInConnectRequest(t *testing.T) {
	conn := bvlcsc.Connect{VMAC: bvlcsc.VMAC{1, 2, 3, 4, 5, 6}, MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)
	raw, err := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 1,
		DestOptions: []bvlcsc.HeaderOption{bvlcsc.Hello{}.Option()}, Payload: conn})
	if err != nil {
		t.Fatal(err)
	}
	// Function, control flags (destination options), message ID, then the
	// option: marker X'22', length 1, capabilities 0.
	if !bytes.Equal(raw[:8], []byte{0x06, 0x02, 0x00, 0x01, 0x22, 0x00, 0x01, 0x00}) {
		t.Fatalf("% X", raw[:8])
	}
	m, err := bvlcsc.Parse(raw, bacnet.DecodeLimits{})
	if err != nil {
		t.Fatal(err)
	}
	o, ok := bvlcsc.FindHello(m.DestOptions)
	if !ok {
		t.Fatal("no Hello")
	}
	if h, err := bvlcsc.ParseHello(o); err != nil || h.IdentityRelay {
		t.Fatalf("%+v %v", h, err)
	}
}

// FuzzParseHello: ParseHello never panics, refuses only with a
// *bvlcsc.Error, accepts only the format of AB.2.3.1.2, and what it accepts
// encodes back to an option with the same capability and no reserved bit.
func FuzzParseHello(f *testing.F) {
	conn := bvlcsc.Connect{MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)
	for _, o := range []bvlcsc.HeaderOption{
		bvlcsc.Hello{}.Option(),
		bvlcsc.Hello{IdentityRelay: true}.Option(),
		{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{0xFF}},
		{Type: bvlcsc.OptionHello, MustUnderstand: true, HasData: true, Data: []byte{1}},
		{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{}},
		{Type: bvlcsc.OptionHello, HasData: true, Data: []byte{1, 2}},
		{Type: bvlcsc.OptionHello},
	} {
		for _, fn := range []bvlcsc.Function{bvlcsc.FunctionConnectRequest, bvlcsc.FunctionConnectAccept} {
			raw, err := bvlcsc.Append(nil, bvlcsc.Message{Function: fn, MessageID: 1,
				DestOptions: []bvlcsc.HeaderOption{o}, Payload: conn})
			if err != nil {
				f.Fatal(err)
			}
			f.Add(raw)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := bvlcsc.Parse(data, bacnet.DecodeLimits{MaxElements: 64})
		if err != nil {
			return
		}
		for _, o := range m.DestOptions {
			if o.Type != bvlcsc.OptionHello {
				continue
			}
			h, err := bvlcsc.ParseHello(o)
			if err != nil {
				var e *bvlcsc.Error
				if !errors.As(err, &e) {
					t.Fatalf("error %v is not a *bvlcsc.Error", err)
				}
				continue
			}
			if o.MustUnderstand || !o.HasData || len(o.Data) != 1 || h.IdentityRelay != (o.Data[0]&1 != 0) {
				t.Fatalf("accepted %+v as %+v", o, h)
			}
			re := h.Option()
			if re.Data[0]&^1 != 0 {
				t.Fatalf("reserved bits sent: %+v", re)
			}
			if h2, err := bvlcsc.ParseHello(re); err != nil || h2 != h {
				t.Fatalf("round trip %+v -> %+v %v", h, h2, err)
			}
		}
	})
}
