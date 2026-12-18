// SPDX-License-Identifier: MIT

//go:build unix

package bip

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
)

// freePort is a UDP port nothing holds (it was free a moment ago).
func freePort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// A socket on every address and one on another address of the host share the port when both set ReuseAddr; without
// it on the first, the second is refused (EADDRINUSE), as before the option.
func TestReuseAddrSharesThePortOnAnotherAddress(t *testing.T) {
	port := freePort(t)
	plain, err := ListenUDP(UDPConfig{Port: port})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ListenUDP(UDPConfig{Port: port, LocalAddr: fmt.Sprintf("127.0.0.1:%d", port), ReuseAddr: true})
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("beside a socket without ReuseAddr: %v, want EADDRINUSE", err)
	}
	_ = plain.Close()

	port = freePort(t)
	all, err := ListenUDP(UDPConfig{Port: port, ReuseAddr: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = all.Close() }()
	one, err := ListenUDP(UDPConfig{Port: port, LocalAddr: fmt.Sprintf("127.0.0.1:%d", port), ReuseAddr: true})
	if err != nil {
		t.Fatalf("both with ReuseAddr: %v", err)
	}
	defer func() { _ = one.Close() }()
	if got := one.Local().Addr.Port(); got != uint16(port) {
		t.Fatalf("bound to port %d, want %d", got, port)
	}
}
