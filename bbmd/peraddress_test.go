// SPDX-License-Identifier: MIT

package bbmd

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/bvlc"
)

// registrar registers and deletes foreign devices at a BBMD that allows two
// per address.
type registrar struct {
	t   *testing.T
	b   *BBMD
	log factLog
	clk *fakeClock
}

func newRegistrar(t *testing.T, limit, total int) *registrar {
	r := &registrar{t: t, clk: &fakeClock{t: time.Unix(1000, 0)}}
	b, err := clocked(Config{Self: self, MaxForeignDevices: total, MaxForeignDevicesPerAddress: limit, Observe: r.log.observe}, r.clk)
	if err != nil {
		t.Fatal(err)
	}
	r.b = b
	return r
}

// want registers from and expects the answer and the fact for err.
func (r *registrar) want(from bip.Endpoint, err error) {
	r.t.Helper()
	var rec recorder
	r.log.take()
	r.b.HandleBVLC(context.Background(), bvlc.Message{Function: bvlc.FunctionRegisterForeignDevice, TTL: 10}, from, rec.send)
	code, kind := bvlc.ResultSuccessfulCompletion, FactRegistered
	if err != nil {
		code, kind = bvlc.ResultRegisterForeignDeviceNAK, FactRegistrationRefused
	}
	if got := resultCode(r.t, rec.take(), from); got != code {
		r.t.Fatalf("%s: result %#x, want %#x", from, got, code)
	}
	f := r.log.take()
	if last := f[len(f)-1]; last.Kind != kind || !errors.Is(last.Err, err) {
		r.t.Fatalf("%s: fact %+v, want %v %v", from, last, kind, err)
	}
}

func port(host string, n int) bip.Endpoint { return ep(fmt.Sprintf("%s:%d", host, n)) }

// One address registers from as many ports as allowed: a renewal takes no
// place, another address has places of its own, and deletion and expiry give
// a place back.
func TestForeignDevicesPerAddress(t *testing.T) {
	const a, b = "192.168.5.5", "192.168.5.6"
	r := newRegistrar(t, 2, 10)
	r.want(port(a, 1), nil)
	r.want(port(a, 2), nil)
	r.want(port(a, 3), ErrTooManyPerAddress)
	for range 3 {
		r.want(port(a, 1), nil)
		r.want(port(a, 2), nil)
	}
	r.want(port(a, 3), ErrTooManyPerAddress)
	r.want(port(b, 1), nil)
	r.want(port(b, 2), nil)
	r.want(port(b, 3), ErrTooManyPerAddress)
	if n := len(r.b.FDT()); n != 4 {
		t.Fatalf("%d entries", n)
	}

	// Deleted by the application, and by a node.
	if !r.b.DeleteForeignDevice(port(a, 1)) {
		t.Fatal("not deleted")
	}
	r.want(port(a, 3), nil)
	r.want(port(a, 1), ErrTooManyPerAddress)
	del, err := bvlc.EncodeDeleteFDTEntry(nil, port(a, 2))
	if err != nil {
		t.Fatal(err)
	}
	var rec recorder
	r.b.HandleBVLC(context.Background(), bvlc.Message{Function: bvlc.FunctionDeleteForeignDeviceTableEntry, Payload: del}, port(b, 1), rec.send)
	r.want(port(a, 1), nil)
	r.want(port(a, 2), ErrTooManyPerAddress)

	// Expired: at the TTL and the grace period, not before.
	r.clk.t = r.clk.t.Add(10*time.Second + GracePeriod - time.Nanosecond)
	r.want(port(a, 2), ErrTooManyPerAddress)
	r.clk.t = r.clk.t.Add(time.Nanosecond)
	r.want(port(a, 2), nil)
	r.want(port(a, 4), nil)
	r.want(port(a, 5), ErrTooManyPerAddress)
}

// The size of the table holds beside the limit, and zero sets no limit.
func TestForeignDevicesPerAddressAndTable(t *testing.T) {
	r := newRegistrar(t, 2, 3)
	r.want(port("192.168.5.5", 1), nil)
	r.want(port("192.168.5.5", 2), nil)
	r.want(port("192.168.5.6", 1), nil)
	r.want(port("192.168.5.6", 2), ErrTableFull)
	r.want(port("192.168.5.5", 3), ErrTooManyPerAddress)

	r = newRegistrar(t, 0, 3)
	for n := range 3 {
		r.want(port("192.168.5.5", n+1), nil)
	}
	r.want(port("192.168.5.5", 4), ErrTableFull)

	if _, err := New(Config{Self: self, MaxForeignDevicesPerAddress: -1}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("negative limit: %v", err)
	}
}
