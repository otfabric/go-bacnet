// SPDX-License-Identifier: MIT

// Package bvlcsc encodes and decodes BACnet/SC Virtual Link Control
// (BVLC-SC) messages: ANSI/ASHRAE 135-2024 Annex AB.2, introduced as Annex YY
// by Addendum 135-2016bj and corrected by the bj errata of 2020-07-06.
//
// It is a wire codec and nothing more: no WebSocket, no TLS, no connection
// state machine, no hub function, hub connector or node switch. The package
// is internal: package sc, which has the node and the hub function, uses it
// on what it receives from the network.
//
// Parse never panics, allocates at most one slice per header option list
// (bounded by DecodeLimits.MaxElements), and returns option data and
// payloads that alias its input.
//
// Clause references name Annex AB; the clause numbers are those of Annex YY
// in Addendum bj with YY replaced by AB (AB.2.3.1 Secure Path is cited so by
// Addendum 135-2020cp).
package bvlcsc

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/otfabric/go-bacnet"
)

// Function is a BVLC-SC function (AB.2, Table AB-1).
type Function uint8

// BVLC-SC functions (AB.2, Table AB-1).
const (
	FunctionResult                    Function = 0x00
	FunctionEncapsulatedNPDU          Function = 0x01
	FunctionAddressResolution         Function = 0x02
	FunctionAddressResolutionACK      Function = 0x03
	FunctionAdvertisement             Function = 0x04
	FunctionAdvertisementSolicitation Function = 0x05
	FunctionConnectRequest            Function = 0x06
	FunctionConnectAccept             Function = 0x07
	FunctionDisconnectRequest         Function = 0x08
	FunctionDisconnectACK             Function = 0x09
	FunctionHeartbeatRequest          Function = 0x0A
	FunctionHeartbeatACK              Function = 0x0B
	FunctionProprietaryMessage        Function = 0x0C
)

var functionNames = [...]string{
	"BVLC-Result", "Encapsulated-NPDU", "Address-Resolution", "Address-Resolution-ACK",
	"Advertisement", "Advertisement-Solicitation", "Connect-Request", "Connect-Accept",
	"Disconnect-Request", "Disconnect-ACK", "Heartbeat-Request", "Heartbeat-ACK",
	"Proprietary-Message",
}

// Known reports whether f is one of the functions of Table AB-1.
func (f Function) Known() bool { return int(f) < len(functionNames) }

// String returns the name Table AB-1 gives f.
func (f Function) String() string {
	if f.Known() {
		return functionNames[f]
	}
	return fmt.Sprintf("Function(0x%02X)", uint8(f))
}

// connectionOnly reports the functions whose originating and destination
// virtual addresses are always absent (AB.2.10 to AB.2.15).
func (f Function) connectionOnly() bool {
	return f >= FunctionConnectRequest && f <= FunctionHeartbeatACK
}

// Control flags (AB.2.2).
const (
	flagDataOptions = 0x01
	flagDestOptions = 0x02
	flagDest        = 0x04
	flagOrigin      = 0x08
	flagsReserved   = 0xF0
)

// VMAC is a BACnet/SC virtual MAC address (AB.1.5.2).
type VMAC [6]byte

// BroadcastVMAC is the Local Broadcast VMAC address X'FFFFFFFFFFFF' (AB.1.5.2).
var BroadcastVMAC = VMAC{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}

// Message is a BVLC-SC message (AB.2.1). Option data and Payload alias the
// buffer Parse was given.
type Message struct {
	Function  Function
	MessageID uint16

	// Origin is the Originating Virtual Address, present when HasOrigin.
	Origin    VMAC
	HasOrigin bool
	// Dest is the Destination Virtual Address, present when HasDest.
	Dest    VMAC
	HasDest bool

	// DestOptions and DataOptions are the header option lists. A list
	// with no option is absent on the wire.
	DestOptions []HeaderOption
	DataOptions []HeaderOption

	// Payload is everything after the header. Parse checks it against the
	// function's format; ParseResult, ParseAdvertisement, ParseConnect and
	// ParseProprietary decode it.
	Payload []byte
}

// Parse decodes one BVLC-SC message, the binary payload of one WebSocket
// message (AB.7.3).
//
// A failure is a *Error naming the 'Error Class' and 'Error Code' of the
// BVLC-Result NAK AB.3.1.5 asks for. When the header was decoded before the
// failure, the returned Message holds it (Function, MessageID, the virtual
// addresses), so that a caller can address the NAK; whether to send one
// (never for a broadcast or a response) is the caller's decision.
func Parse(data []byte, limits bacnet.DecodeLimits) (Message, error) {
	limits = limits.Normalize()
	var m Message
	if len(data) < 4 {
		return m, incomplete("header truncated")
	}
	m.Function = Function(data[0])
	flags := data[1]
	m.MessageID = binary.BigEndian.Uint16(data[2:4])
	if flags&flagsReserved != 0 {
		return m, outOfRange(fmt.Sprintf("reserved control flags 0x%02X", flags&flagsReserved))
	}
	rest := data[4:]
	if flags&flagOrigin != 0 {
		if len(rest) < 6 {
			return m, incomplete("Originating Virtual Address truncated")
		}
		m.Origin, m.HasOrigin = VMAC(rest[:6]), true
		rest = rest[6:]
	}
	if flags&flagDest != 0 {
		if len(rest) < 6 {
			return m, incomplete("Destination Virtual Address truncated")
		}
		m.Dest, m.HasDest = VMAC(rest[:6]), true
		rest = rest[6:]
	}
	var err error
	if flags&flagDestOptions != 0 {
		if m.DestOptions, rest, err = parseOptions(rest, limits.MaxElements); err != nil {
			return m, err
		}
	}
	if flags&flagDataOptions != 0 {
		if m.DataOptions, rest, err = parseOptions(rest, limits.MaxElements); err != nil {
			return m, err
		}
	}
	m.Payload = rest
	if err := m.check(); err != nil {
		return m, err
	}
	return m, nil
}

// check applies the per-function rules of AB.2.4 to AB.2.16 that Parse and
// Append share.
func (m *Message) check() error {
	f := m.Function
	if !f.Known() {
		return &Error{Class: ErrorClassCommunication, Code: ErrorCodeBVLCFunctionUnknown,
			Reason: fmt.Sprintf("BVLC function 0x%02X", uint8(f)), err: bacnet.ErrMalformed}
	}
	// "Absent, is always from/for connection peer node": a control flag
	// with an unexpected value (AB.3.1.5).
	if f.connectionOnly() && (m.HasOrigin || m.HasDest) {
		return outOfRange(f.String() + " with a virtual address")
	}
	// Data Options "Shall be absent" for every message but
	// Encapsulated-NPDU (AB.2.3, AB.2.4.1 to AB.2.16.1).
	if f != FunctionEncapsulatedNPDU && len(m.DataOptions) > 0 {
		return outOfRange(f.String() + " with Data Options")
	}
	p := m.Payload
	var err error
	switch f {
	case FunctionResult:
		_, err = ParseResult(p)
	case FunctionEncapsulatedNPDU:
		if len(p) == 0 {
			err = payloadExpected("Encapsulated-NPDU")
		}
	case FunctionAdvertisement:
		_, err = ParseAdvertisement(p)
	case FunctionConnectRequest, FunctionConnectAccept:
		_, err = ParseConnect(p)
	case FunctionProprietaryMessage:
		if len(p) == 0 {
			err = payloadExpected("Proprietary-Message")
		} else {
			_, err = ParseProprietary(p)
		}
	case FunctionAddressResolutionACK:
		// The payload is the UTF-8 list of WebSocket URIs; an empty one
		// is allowed (AB.2.7.1).
	default:
		// Address-Resolution, Advertisement-Solicitation, Disconnect-*,
		// Heartbeat-*: no payload.
		if len(p) > 0 {
			err = unexpectedData(f.String() + " with a payload")
		}
	}
	return err
}

// Append encodes m after dst. It refuses a message Parse would reject.
func Append(dst []byte, m Message) ([]byte, error) {
	if err := m.check(); err != nil {
		return dst, err
	}
	for _, list := range [][]HeaderOption{m.DestOptions, m.DataOptions} {
		for _, o := range list {
			if err := o.check(); err != nil {
				return dst, err
			}
		}
	}
	var flags byte
	if m.HasOrigin {
		flags |= flagOrigin
	}
	if m.HasDest {
		flags |= flagDest
	}
	if len(m.DestOptions) > 0 {
		flags |= flagDestOptions
	}
	if len(m.DataOptions) > 0 {
		flags |= flagDataOptions
	}
	dst = append(dst, byte(m.Function), flags)
	dst = binary.BigEndian.AppendUint16(dst, m.MessageID)
	if m.HasOrigin {
		dst = append(dst, m.Origin[:]...)
	}
	if m.HasDest {
		dst = append(dst, m.Dest[:]...)
	}
	dst = appendOptions(dst, m.DestOptions)
	dst = appendOptions(dst, m.DataOptions)
	return append(dst, m.Payload...), nil
}

// OptionType is a numeric header option type (AB.2.3, Table AB-3).
type OptionType uint8

// Header option types of Table AB-3 that this codec knows by name. Types
// 2 to 5 (Hello, Identity, Hint, Token) are added by Addendum 135-2020cp.
// Parse and Append carry them, like any other type, without checking
// their format; ParseHello decodes a Hello option.
const (
	OptionSecurePath  OptionType = 1
	OptionHello       OptionType = 2
	OptionProprietary OptionType = 31
)

// Header marker bits (AB.2.3).
const (
	markerMore           = 0x80
	markerMustUnderstand = 0x40
	markerHasData        = 0x20
	markerType           = 0x1F
)

// HeaderOption is one header option (AB.2.3), of either list. Data aliases
// the buffer Parse was given.
type HeaderOption struct {
	Type OptionType
	// MustUnderstand is bit 6 of the header marker, whose meaning depends on
	// the list the option is in (135-2024, AB.2.3, printed p. 1465, as
	// changed by Addendum 135-2020cf):
	//   - in Message.DestOptions it is 'Must Understand': the destination
	//     node refuses the message when it does not know the option
	//     (AB.3.1.4, printed pp. 1475-1476);
	//   - in Message.DataOptions it is 'Every Segment': the option goes with
	//     each segment of a segmented message, not only with the first. It
	//     asks nothing of a node that does not know the option: the message
	//     is delivered, and no node or hub function alters its data options.
	MustUnderstand bool
	// HasData is the 'Header Data Flag': the 'Header Length' and 'Header
	// Data' fields are present, Data possibly empty.
	HasData bool
	Data    []byte
}

// Marker returns the header marker of o with the 'More Options' flag clear,
// the value a BVLC-Result NAK reports as 'Error Header Marker' (AB.2.4.1)
// for the last option of a list.
func (o HeaderOption) Marker() byte {
	b := byte(o.Type) & markerType
	if o.MustUnderstand {
		b |= markerMustUnderstand
	}
	if o.HasData {
		b |= markerHasData
	}
	return b
}

// check applies the option formats of AB.2.3 to AB.2.3.2.
func (o HeaderOption) check() error {
	switch {
	case o.Type == 0 || o.Type > markerType:
		// 'Header Option Type' is 1..31.
		return headerEncoding(fmt.Sprintf("header option type %d", o.Type))
	case !o.HasData && len(o.Data) > 0:
		return headerEncoding("header data without the Header Data Flag")
	case len(o.Data) > math.MaxUint16:
		return headerEncoding("header data longer than 65535 octets")
	case o.Type == OptionSecurePath && o.HasData:
		// 'Header Data Flag' = 0 (AB.2.3.1).
		return headerEncoding("Secure Path with header data")
	case o.Type == OptionProprietary && (!o.HasData || len(o.Data) < 3):
		// 'Header Data Flag' = 1 and at least the vendor identifier and
		// the proprietary option type (AB.2.3.2).
		return headerEncoding("Proprietary header option shorter than 3 octets")
	}
	return nil
}

// parseOptions decodes a header option list that the control flags say is
// present: at least one option, the last with 'More Options' clear.
func parseOptions(b []byte, maxOptions int) ([]HeaderOption, []byte, error) {
	// First pass: walk the list to find its length and count, so that the
	// slice is allocated once and only for a well-formed list.
	n, end := 0, 0
	for {
		if end >= len(b) {
			return nil, b, incomplete("header option list truncated")
		}
		marker := b[end]
		end++
		if marker&markerHasData != 0 {
			if len(b)-end < 2 {
				return nil, b, incomplete("Header Length truncated")
			}
			l := int(binary.BigEndian.Uint16(b[end:]))
			end += 2
			if len(b)-end < l {
				return nil, b, incomplete("Header Data truncated")
			}
			end += l
		}
		n++
		if n > maxOptions {
			return nil, b, &Error{Class: ErrorClassResources, Code: ErrorCodeOutOfMemory,
				Reason: fmt.Sprintf("more than %d header options in a list", maxOptions), err: bacnet.ErrLimitExceeded}
		}
		if marker&markerMore == 0 {
			break
		}
	}
	opts := make([]HeaderOption, 0, n)
	for i := 0; len(opts) < n; {
		marker := b[i]
		i++
		o := HeaderOption{
			Type:           OptionType(marker & markerType),
			MustUnderstand: marker&markerMustUnderstand != 0,
			HasData:        marker&markerHasData != 0,
		}
		if o.HasData {
			l := int(binary.BigEndian.Uint16(b[i:]))
			i += 2
			o.Data = b[i : i+l : i+l]
			i += l
		}
		if err := o.check(); err != nil {
			return nil, b, err
		}
		opts = append(opts, o)
	}
	return opts, b[end:], nil
}

func appendOptions(dst []byte, opts []HeaderOption) []byte {
	for i, o := range opts {
		marker := o.Marker()
		if i < len(opts)-1 {
			marker |= markerMore
		}
		dst = append(dst, marker)
		if o.HasData {
			// HeaderOption.check bounds len(o.Data) to 65535.
			dst = binary.BigEndian.AppendUint16(dst, uint16(len(o.Data)))
			dst = append(dst, o.Data...)
		}
	}
	return dst
}
