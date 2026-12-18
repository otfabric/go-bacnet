// SPDX-License-Identifier: MIT

//go:build !unix

package bip

import "syscall"

// reuseAddrSupported is false: on Windows SO_REUSEADDR lets a socket take a
// port another holds (it is not the Unix option), so UDPConfig.ReuseAddr is
// refused.
const reuseAddrSupported = false

func reuseAddr(syscall.RawConn) error { return nil }
