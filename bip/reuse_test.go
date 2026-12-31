// SPDX-License-Identifier: MIT

//go:build unix

package bip

import (
	"errors"
	"fmt"
	"net"
	"runtime"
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

// A socket on every address and one on another address of the host share the port when both set ReuseAddr. Without it
// on either the second is refused (EADDRINUSE), as before the option; with it on the second alone Linux refuses that
// one too, while macOS asks it of the later socket only.
func TestReuseAddrSharesThePortOnAnotherAddress(t *testing.T) {
	port := freePort(t)
	plain, err := ListenUDP(UDPConfig{Port: port})
	if err != nil {
		t.Fatal(err)
	}
	beside := func(reuse bool) error {
		tr, err := ListenUDP(UDPConfig{Port: port, LocalAddr: fmt.Sprintf("127.0.0.1:%d", port), ReuseAddr: reuse})
		if err == nil {
			_ = tr.Close()
		}
		return err
	}
	if err := beside(false); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("neither with ReuseAddr: %v, want EADDRINUSE", err)
	}
	if err := beside(true); runtime.GOOS == "linux" && !errors.Is(err, syscall.EADDRINUSE) {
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

// The errors of a socket with ReuseAddr are those of one without: an address the host does not have is refused, and a
// closed socket takes no option.
func TestReuseAddrErrors(t *testing.T) {
	if tr, err := ListenUDP(UDPConfig{LocalAddr: "192.0.2.1:0", ReuseAddr: true}); !errors.Is(err, syscall.EADDRNOTAVAIL) {
		if err == nil {
			_ = tr.Close()
		}
		t.Fatalf("an address of no interface: %v, want EADDRNOTAVAIL", err)
	}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if err := reuseAddr(raw); err == nil {
		t.Fatal("SO_REUSEADDR set on a closed socket")
	}
}
