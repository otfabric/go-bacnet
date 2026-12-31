// SPDX-License-Identifier: MIT

//go:build unix

package bip

import (
	"context"
	"net"
	"syscall"
)

// listenReuseAddr binds a socket with SO_REUSEADDR, which lets it and another
// that sets it share a port on different addresses (the wildcard and a
// broadcast address): a broadcast reaches each socket whose address it
// matches, a unicast only the one bound to its address or the wildcard.
func listenReuseAddr(addr *net.UDPAddr) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error { return reuseAddr(c) }}
	pc, err := lc.ListenPacket(context.Background(), "udp4", addr.String())
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}

// reuseAddr sets SO_REUSEADDR on the socket before it is bound.
func reuseAddr(c syscall.RawConn) error {
	var err error
	if cerr := c.Control(func(fd uintptr) {
		err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	}); cerr != nil {
		return cerr
	}
	return err
}
