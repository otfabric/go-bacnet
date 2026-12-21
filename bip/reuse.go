// SPDX-License-Identifier: MIT

//go:build unix

package bip

import "syscall"

// reuseAddrSupported: SO_REUSEADDR lets this socket and another that sets it
// share a port on different addresses (the wildcard and a broadcast address);
// a broadcast reaches each socket whose address it matches, a unicast only
// the one bound to its address or the wildcard.
const reuseAddrSupported = true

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
