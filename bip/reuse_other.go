// SPDX-License-Identifier: MIT

//go:build !unix

package bip

import (
	"errors"
	"fmt"
	"net"
)

// listenReuseAddr refuses UDPConfig.ReuseAddr: on Windows SO_REUSEADDR lets a
// socket take a port another holds (it is not the Unix option).
func listenReuseAddr(*net.UDPAddr) (*net.UDPConn, error) {
	return nil, fmt.Errorf("bip: ReuseAddr: %w", errors.ErrUnsupported)
}
