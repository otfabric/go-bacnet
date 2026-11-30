// SPDX-License-Identifier: MIT

package sc

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/netip"

	"github.com/otfabric/go-bacnet/bip"
)

// VMAC is the six-octet virtual MAC address of a BACnet/SC node (AB.1.5.2,
// H.7.X). It is also the node's MAC address in a BACnetAddress (AB.1.7).
type VMAC [6]byte

// BroadcastVMAC is the Local Broadcast VMAC address X'FFFFFFFFFFFF'
// (AB.1.5.2).
var BroadcastVMAC = VMAC{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}

// Valid reports whether v can be the VMAC of a node: neither
// X'000000000000' nor the Local Broadcast VMAC (H.7.X).
func (v VMAC) Valid() bool { return v != VMAC{} && v != BroadcastVMAC }

// String returns v as twelve hexadecimal digits.
func (v VMAC) String() string { return hex.EncodeToString(v[:]) }

// RandomVMAC returns a Random-48 VMAC read from r (crypto/rand.Reader when
// r is nil): the low four bits of the first octet are B'0010', the other 44
// bits are random (H.7.X). A Random-48 VMAC is never X'000000000000' or the
// broadcast VMAC.
func RandomVMAC(r io.Reader) (VMAC, error) {
	if r == nil {
		r = rand.Reader
	}
	var v VMAC
	if _, err := io.ReadFull(r, v[:]); err != nil {
		return VMAC{}, fmt.Errorf("sc: random VMAC: %w", err)
	}
	v[0] = v[0]&0xF0 | 0x02
	return v, nil
}

// Endpoint returns v as the bip.Endpoint a node's data link uses for it
// (Node implements bip.Transport): the first four octets are the IPv4
// address, the last two the port. It is not a network address; it only
// carries the six octets of the VMAC through the client and server, whose
// BACnetAddress MAC is then the VMAC.
func (v VMAC) Endpoint() bip.Endpoint {
	ip := netip.AddrFrom4([4]byte{v[0], v[1], v[2], v[3]})
	return bip.NewEndpoint(netip.AddrPortFrom(ip, binary.BigEndian.Uint16(v[4:])))
}

// VMACOf returns the VMAC that ep carries (VMAC.Endpoint). It reports false
// when ep is not a valid IPv4 endpoint.
func VMACOf(ep bip.Endpoint) (VMAC, bool) {
	if !ep.IsValid() {
		return VMAC{}, false
	}
	var v VMAC
	a := ep.Addr.Addr().As4()
	copy(v[:4], a[:])
	binary.BigEndian.PutUint16(v[4:], ep.Addr.Port())
	return v, true
}

// DeviceUUID is the Device UUID of a BACnet device (AB.1.5.3, RFC 4122):
// generated before the first deployment, stored persistently and never
// changed. The application supplies it; this package never generates one.
type DeviceUUID [16]byte

// IsZero reports whether u is all zero, which no configuration accepts.
func (u DeviceUUID) IsZero() bool { return u == DeviceUUID{} }

// String returns u in the 8-4-4-4-12 form of RFC 4122.
func (u DeviceUUID) String() string {
	h := hex.EncodeToString(u[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
