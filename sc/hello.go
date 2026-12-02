// SPDX-License-Identifier: MIT

package sc

import "github.com/otfabric/go-bacnet/internal/bvlcsc"

// helloOptions is the destination option list of a Connect-Request or
// Connect-Accept that carries the Hello option (AB.2.3.1.2), 'Must
// Understand' clear. It announces the capabilities this package implements:
// none, since it relays no identity. They never change, so the
// reconnection AB.2.3.1.2 asks for after a change of capabilities never
// arises.
func helloOptions() []bvlcsc.HeaderOption {
	return []bvlcsc.HeaderOption{bvlcsc.Hello{}.Option()}
}

// capabilities reads the Hello header option among the destination
// options of the Connect-Request or Connect-Accept m (AB.2.3.1.2). No
// option is unknown capabilities, and so is a malformed one, returned
// with its error. The first Hello option counts.
func capabilities(m bvlcsc.Message) (Capabilities, error) {
	o, ok := bvlcsc.FindHello(m.DestOptions)
	if !ok {
		return Capabilities{}, nil
	}
	h, err := bvlcsc.ParseHello(o)
	if err != nil {
		return Capabilities{}, err
	}
	return Capabilities{Hello: true, IdentityRelay: h.IdentityRelay}, nil
}
