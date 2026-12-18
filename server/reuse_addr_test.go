// SPDX-License-Identifier: MIT

//go:build unix

package server

import (
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/otfabric/go-bacnet/server/object"
)

// A server on every address of the host and another on another address share the port when both bind
// WithReuseAddr; a third without it is refused, as before the option.
func TestWithReuseAddrSharesThePort(t *testing.T) {
	dev := func(inst uint32) *object.Device {
		d, err := object.NewDevice(object.DeviceConfig{Instance: inst, Name: fmt.Sprint("dev", inst), VendorID: 999})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	all, err := New(dev(1), WithLocalAddr("0.0.0.0:0"), WithReuseAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = all.Close() }()
	port := all.Local().Addr.Port()
	one, err := New(dev(2), WithLocalAddr(fmt.Sprintf("127.0.0.1:%d", port)), WithReuseAddr())
	if err != nil {
		t.Fatalf("both with WithReuseAddr: %v", err)
	}
	defer func() { _ = one.Close() }()
	if _, err := New(dev(3), WithLocalAddr(fmt.Sprintf("127.0.0.1:%d", port))); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("without WithReuseAddr: %v, want EADDRINUSE", err)
	}
}
