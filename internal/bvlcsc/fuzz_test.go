// SPDX-License-Identifier: MIT

package bvlcsc_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// FuzzParseBVLCSC: Parse never panics, every failure is a *bvlcsc.Error,
// and every message Parse accepts encodes back to the same octets (the
// codec is lossless), with payload decoders that agree with Parse.
func FuzzParseBVLCSC(f *testing.F) {
	for _, s := range []string{figure5, figure6, figure7} {
		f.Add(mustHex(f, s))
	}
	for _, m := range messages(f) {
		raw, err := bvlcsc.Append(nil, m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(raw)
	}
	f.Add([]byte{0x0A, 0x02, 0x00, 0x01, 0x89, 0x29, 0x00, 0x00, 0x09})
	f.Fuzz(func(t *testing.T, data []byte) {
		limits := bacnet.DecodeLimits{MaxElements: 64}
		m, err := bvlcsc.Parse(data, limits)
		if err != nil {
			var e *bvlcsc.Error
			if !errors.As(err, &e) {
				t.Fatalf("error %v is not a *bvlcsc.Error", err)
			}
			return
		}
		enc, err := bvlcsc.Append(nil, m)
		if err != nil {
			t.Fatalf("Append refuses a parsed message: %v\n% X", err, data)
		}
		if !bytes.Equal(enc, data) {
			t.Fatalf("round trip differs\n got % X\nwant % X", enc, data)
		}
		var payload []byte
		switch m.Function {
		case bvlcsc.FunctionResult:
			r, err := bvlcsc.ParseResult(m.Payload)
			if err == nil {
				payload, err = r.Append(nil)
			}
			if err != nil {
				t.Fatal(err)
			}
		case bvlcsc.FunctionAdvertisement:
			a, err := bvlcsc.ParseAdvertisement(m.Payload)
			if err == nil {
				payload, err = a.Append(nil)
			}
			if err != nil {
				t.Fatal(err)
			}
		case bvlcsc.FunctionConnectRequest, bvlcsc.FunctionConnectAccept:
			c, err := bvlcsc.ParseConnect(m.Payload)
			if err != nil {
				t.Fatal(err)
			}
			payload = c.Append(nil)
		case bvlcsc.FunctionProprietaryMessage:
			p, err := bvlcsc.ParseProprietary(m.Payload)
			if err != nil {
				t.Fatal(err)
			}
			payload = p.Append(nil)
		default:
			payload = m.Payload
		}
		if !bytes.Equal(payload, m.Payload) {
			t.Fatalf("payload round trip differs\n got % X\nwant % X", payload, m.Payload)
		}
	})
}
