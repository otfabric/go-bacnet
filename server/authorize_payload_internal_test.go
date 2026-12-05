// SPDX-License-Identifier: MIT

package server

import (
	"bytes"
	"context"
	"testing"

	"github.com/otfabric/go-bacnet/apdu"
)

// TestAuthorizerPayloadIsACopy: an Authorizer that rewrites the Payload it
// is given, as WriteProperty of another value and as ReadProperty of
// another object, changes nothing the server decodes or answers. Up to
// v0.22.0 the Payload was the server's own buffer.
func TestAuthorizerPayloadIsACopy(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		other := writeOf(t, av1, 99)
		h := newHarness(t, WithAuthorizer(func(_ context.Context, r Request) error {
			if r.Service == apdu.ServiceWriteProperty && len(r.Payload) == len(other) {
				copy(r.Payload, other)
			} else {
				for i := range r.Payload {
					r.Payload[i] = 0xFF
				}
			}
			return nil
		}))
		write := writeOf(t, av1, 5)
		if bytes.Equal(write, other) {
			t.Fatal("same encoding")
		}
		h.confirmed(1, apdu.ServiceWriteProperty, write)
		h.expectType(apdu.TypeSimpleACK)
		if v, _ := h.av.ReadProperty(context.Background(), pvRef); v.Real != 5 {
			t.Fatalf("present value %v, want 5", v.Real)
		}
		h.confirmed(2, apdu.ServiceReadProperty, readPV(t))
		got := h.expectType(apdu.TypeComplexACK)
		if got.pdu.ComplexACK.ServiceChoice != apdu.ServiceReadProperty {
			t.Fatalf("answer %+v", got.pdu.ComplexACK)
		}
	})
}
