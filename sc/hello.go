// SPDX-License-Identifier: MIT

package sc

import "github.com/otfabric/go-bacnet/internal/bvlcsc"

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
