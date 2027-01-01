// SPDX-License-Identifier: MIT

package bacnet

import "fmt"

// Property identifiers of the Network Port object (ANSI/ASHRAE 135-2024,
// clauses 12.56 and 21; numbers from Addendum 135-2012ai).
const (
	PropertyAPDULength                     PropertyIdentifier = 399
	PropertyIPDefaultGateway               PropertyIdentifier = 401
	PropertyIPDNSServer                    PropertyIdentifier = 406
	PropertyBACnetIPMode                   PropertyIdentifier = 408
	PropertyBBMDAcceptFDRegistrations      PropertyIdentifier = 413
	PropertyBBMDBroadcastDistributionTable PropertyIdentifier = 414
	PropertyBBMDForeignDeviceTable         PropertyIdentifier = 415
	PropertyChangesPending                 PropertyIdentifier = 416
	PropertyMACAddress                     PropertyIdentifier = 423
	PropertyNetworkNumber                  PropertyIdentifier = 425
	PropertyNetworkNumberQuality           PropertyIdentifier = 426
	PropertyProtocolLevel                  PropertyIdentifier = 482
)

// BDTEntry is BACnetBDTEntry, an entry of the
// BBMD_Broadcast_Distribution_Table of a Network Port object (ANSI/ASHRAE
// 135-2024, clause 21):
//
//	bbmd-address   [0] BACnetHostNPort
//	broadcast-mask [1] OCTET STRING (B/IP only)
//
// It differs from bvlc.BDTEntry, the entry of the BVLL messages, in that the
// BBMD may be given by its host name.
type BDTEntry struct {
	BBMD HostNPort
	Mask [4]byte
}

// FDTEntry is BACnetFDTEntry, an entry of the BBMD_Foreign_Device_Table of a
// Network Port object (clause 21), for B/IP.
type FDTEntry struct {
	IP        [4]byte
	Port      uint16
	TTL       uint16 // time-to-live, seconds
	Remaining uint16 // remaining-time-to-live, seconds, with the grace period
}

// EncodeBDT encodes a BBMD_Broadcast_Distribution_Table. An entry without an
// address ("none") is refused: clause 12.56.38 does not allow it.
func EncodeBDT(entries []BDTEntry) (ApplicationValue, error) {
	els := make([]Element, 0, len(entries))
	for i, e := range entries {
		if e.BBMD.None {
			return ApplicationValue{}, fmt.Errorf("%w: BDT entry %d has no address", ErrMalformed, i)
		}
		els = append(els, Element{Value: ApplicationValue{Kind: ValueConstructed, Elements: []Element{
			{Context: true, TagNumber: 0, Value: EncodeHostNPort(e.BBMD)},
			{Context: true, TagNumber: 1, Value: ApplicationValue{Kind: ValueOctetString, OctetString: append([]byte(nil), e.Mask[:]...)}},
		}}})
	}
	return ApplicationValue{Kind: ValueConstructed, Elements: els}, nil
}

// DecodeBDT decodes a BBMD_Broadcast_Distribution_Table, from wire elements
// or from a value of EncodeBDT. An entry for B/IPv6, whose address is not of
// four octets or which has no mask, is an error that wraps ErrUnsupported.
func DecodeBDT(v ApplicationValue) ([]BDTEntry, error) {
	els, err := listElements(v)
	if err != nil {
		return nil, err
	}
	out := []BDTEntry{}
	for i := 0; i < len(els); {
		if els[i].TagNumber != 0 || !IsContextConstructed(els[i]) {
			return nil, fmt.Errorf("%w: BDT entry %d: bbmd-address", ErrMalformed, len(out))
		}
		h, err := DecodeHostNPort(els[i].Value)
		if err != nil {
			return nil, fmt.Errorf("BDT entry %d: %w", len(out), err)
		}
		if h.None {
			return nil, fmt.Errorf("%w: BDT entry %d has no address", ErrMalformed, len(out))
		}
		i++
		if i == len(els) || els[i].TagNumber != 1 {
			return nil, fmt.Errorf("%w: BDT entry %d without a broadcast-mask", ErrUnsupported, len(out))
		}
		e := BDTEntry{BBMD: h}
		if err := contextOctets(els[i], e.Mask[:]); err != nil {
			return nil, fmt.Errorf("BDT entry %d: broadcast-mask: %w", len(out), err)
		}
		i++
		out = append(out, e)
	}
	return out, nil
}

// EncodeFDT encodes a BBMD_Foreign_Device_Table.
func EncodeFDT(entries []FDTEntry) ApplicationValue {
	els := make([]Element, 0, len(entries))
	for _, e := range entries {
		els = append(els, Element{Value: ApplicationValue{Kind: ValueConstructed, Elements: []Element{
			{Context: true, TagNumber: 0, Value: ApplicationValue{Kind: ValueOctetString, OctetString: []byte{e.IP[0], e.IP[1], e.IP[2], e.IP[3], byte(e.Port >> 8), byte(e.Port)}}},
			{Context: true, TagNumber: 1, Value: UnsignedValue(uint64(e.TTL))},
			{Context: true, TagNumber: 2, Value: UnsignedValue(uint64(e.Remaining))},
		}}})
	}
	return ApplicationValue{Kind: ValueConstructed, Elements: els}
}

// DecodeFDT decodes a BBMD_Foreign_Device_Table, from wire elements or from a
// value of EncodeFDT. An entry with an address of B/IPv6 is an error that
// wraps ErrUnsupported.
func DecodeFDT(v ApplicationValue) ([]FDTEntry, error) {
	els, err := listElements(v)
	if err != nil {
		return nil, err
	}
	if len(els)%3 != 0 {
		return nil, fmt.Errorf("%w: FDT of %d elements", ErrMalformed, len(els))
	}
	out := make([]FDTEntry, 0, len(els)/3)
	for i := 0; i < len(els); i += 3 {
		for j := range 3 {
			if int(els[i+j].TagNumber) != j {
				return nil, fmt.Errorf("%w: FDT entry %d: tag %d", ErrMalformed, len(out), els[i+j].TagNumber)
			}
		}
		var b [6]byte
		if err := contextOctets(els[i], b[:]); err != nil {
			return nil, fmt.Errorf("FDT entry %d: bacnetip-address: %w", len(out), err)
		}
		ttl, err := contextUnsigned16(els[i+1])
		if err != nil {
			return nil, fmt.Errorf("FDT entry %d: time-to-live: %w", len(out), err)
		}
		rem, err := contextUnsigned16(els[i+2])
		if err != nil {
			return nil, fmt.Errorf("FDT entry %d: remaining-time-to-live: %w", len(out), err)
		}
		out = append(out, FDTEntry{IP: [4]byte(b[:4]), Port: uint16(b[4])<<8 | uint16(b[5]), TTL: ttl, Remaining: rem})
	}
	return out, nil
}

// listElements returns the elements of a list of SEQUENCEs without the
// untagged groups an encoder of this package puts around each of them.
func listElements(v ApplicationValue) ([]Element, error) {
	if v.Kind != ValueConstructed {
		return nil, fmt.Errorf("%w: not a list", ErrMalformed)
	}
	var out []Element
	for _, el := range v.Elements {
		switch {
		case el.Context:
			out = append(out, el)
		case el.Value.Kind == ValueConstructed:
			out = append(out, el.Value.Elements...)
		default:
			return nil, fmt.Errorf("%w: list element is not context tagged", ErrMalformed)
		}
	}
	return out, nil
}

// contextOctets copies the octets of a context primitive into dst. Another
// length is ErrUnsupported: the types above are those of B/IP.
func contextOctets(el Element, dst []byte) error {
	if !el.Context || el.Opening || el.Closing || el.Value.Kind == ValueConstructed {
		return fmt.Errorf("%w: not context primitive", ErrMalformed)
	}
	if len(el.Value.OctetString) != len(dst) {
		return fmt.Errorf("%w: %d octets, not %d", ErrUnsupported, len(el.Value.OctetString), len(dst))
	}
	copy(dst, el.Value.OctetString)
	return nil
}

func contextUnsigned16(el Element) (uint16, error) {
	if el.Context && el.Value.Kind == ValueUnsigned {
		if el.Value.Unsigned > 0xFFFF {
			return 0, fmt.Errorf("%w: %d exceeds Unsigned16", ErrMalformed, el.Value.Unsigned)
		}
		return uint16(el.Value.Unsigned), nil
	}
	u, err := ContextUnsigned(el)
	if err != nil {
		return 0, err
	}
	if u > 0xFFFF {
		return 0, fmt.Errorf("%w: %d exceeds Unsigned16", ErrMalformed, u)
	}
	return uint16(u), nil
}
