// SPDX-License-Identifier: MIT

//go:build unix

package client

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

// A client on every address of the host and one on another address share the port when both bind WithReuseAddr; a
// second client on the port without it is refused, as before the option.
func TestWithReuseAddrSharesThePort(t *testing.T) {
	all, err := New(WithLocalAddr("0.0.0.0:0"), WithReuseAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = all.Close() }()
	port := all.LocalEndpoint().Addr.Port()
	one, err := New(WithLocalAddr(fmt.Sprintf("127.0.0.1:%d", port)), WithReuseAddr())
	if err != nil {
		t.Fatalf("both with WithReuseAddr: %v", err)
	}
	defer func() { _ = one.Close() }()
	if _, err := New(WithLocalAddr(fmt.Sprintf("127.0.0.1:%d", port))); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("without WithReuseAddr: %v, want EADDRINUSE", err)
	}
}
