// SPDX-License-Identifier: MIT

package bvlcsc

import "fmt"

// Hello is the content of a Hello header option (AB.2.3.1.2, Addendum
// 135-2020cp): the capabilities of a connecting peer, a destination option
// of Connect-Request and Connect-Accept.
type Hello struct {
	// IdentityRelay is bit 0 of 'Capabilities', 'identity relay': the
	// sender's claim that it can relay the identity of other devices
	// (clause 17.3.3).
	IdentityRelay bool
}

// helloIdentityRelay is bit 0 of 'Capabilities'; bits 1 to 7 are reserved.
const helloIdentityRelay = 0x01

// Option returns the Hello header option of h (AB.2.3.1.2): 'Must
// Understand' 0, 'Header Data Flag' 1, 'Header Length' 1, and the
// 'Capabilities' octet with the reserved bits 1 to 7 set to 0.
func (h Hello) Option() HeaderOption {
	var c byte
	if h.IdentityRelay {
		c = helloIdentityRelay
	}
	return HeaderOption{Type: OptionHello, HasData: true, Data: []byte{c}}
}

// ParseHello decodes the Hello header option o. It refuses, with
// HEADER_ENCODING_ERROR, an option that is not of type Hello or breaks the
// format of AB.2.3.1.2: 'Must Understand' set, no header data, or a
// 'Header Length' other than 1. The reserved bits 1 to 7 of
// 'Capabilities' are ignored, as AB.2.3.1.2 asks of a receiver.
func ParseHello(o HeaderOption) (Hello, error) {
	switch {
	case o.Type != OptionHello:
		return Hello{}, headerEncoding(fmt.Sprintf("header option type %d is not Hello", o.Type))
	case o.MustUnderstand:
		return Hello{}, headerEncoding("Hello with 'Must Understand' set")
	case !o.HasData || len(o.Data) != 1:
		return Hello{}, headerEncoding(fmt.Sprintf("Hello with %d octets of header data, not 1", len(o.Data)))
	}
	return Hello{IdentityRelay: o.Data[0]&helloIdentityRelay != 0}, nil
}

// FindHello returns the first Hello header option of opts. AB.2.3.1.2
// says nothing of a second one; it is not looked at.
func FindHello(opts []HeaderOption) (HeaderOption, bool) {
	for _, o := range opts {
		if o.Type == OptionHello {
			return o, true
		}
	}
	return HeaderOption{}, false
}
