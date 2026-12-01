// SPDX-License-Identifier: MIT

package bvlcsc

import (
	"encoding/binary"
	"fmt"
)

// ResultCode is the 'Result Code' of a BVLC-Result (AB.2.4.1).
type ResultCode uint8

// Result codes (AB.2.4.1).
const (
	ResultACK ResultCode = 0x00
	ResultNAK ResultCode = 0x01
)

// Result is the payload of a BVLC-Result (AB.2.4.1). The NAK fields are
// zero for an ACK.
type Result struct {
	ResultFor Function
	Code      ResultCode

	// ErrorHeaderMarker is the header marker of the destination option
	// that caused the failure, X'00' when the NAK concerns no option.
	ErrorHeaderMarker byte
	ErrorClass        uint16
	ErrorCode         uint16
	// ErrorDetails is UTF-8 text without a character set octet or a
	// terminating zero, possibly empty.
	ErrorDetails string
}

// ParseResult decodes a BVLC-Result payload. The 'Result For BVLC
// Function' of a NAK may be any value: a NAK answering an unknown function
// (BVLC_FUNCTION_UNKNOWN, AB.3.1.5) names that function. An ACK for a
// function Table AB-1 does not define is out of range.
func ParseResult(p []byte) (Result, error) {
	var r Result
	switch {
	case len(p) == 0:
		return r, payloadExpected("BVLC-Result")
	case len(p) < 2:
		return r, incomplete("BVLC-Result payload truncated")
	}
	r.ResultFor, r.Code = Function(p[0]), ResultCode(p[1])
	switch r.Code {
	case ResultACK:
		// Only a known function can have succeeded; a NAK answers an
		// unknown one too (BVLC_FUNCTION_UNKNOWN, AB.3.1.5), naming it.
		if !r.ResultFor.Known() {
			return r, outOfRange(fmt.Sprintf("BVLC-Result ACK for BVLC Function 0x%02X", p[0]))
		}
		if len(p) > 2 {
			return r, unexpectedData("BVLC-Result ACK followed by more octets")
		}
		return r, nil
	case ResultNAK:
		if len(p) < 7 {
			return r, incomplete("BVLC-Result NAK parameters truncated")
		}
		r.ErrorHeaderMarker = p[2]
		r.ErrorClass = binary.BigEndian.Uint16(p[3:5])
		r.ErrorCode = binary.BigEndian.Uint16(p[5:7])
		r.ErrorDetails = string(p[7:])
		return r, nil
	default:
		return r, outOfRange(fmt.Sprintf("Result Code 0x%02X", p[1]))
	}
}

// Append encodes r after dst. An ACK with any NAK field set, or for a
// function Table AB-1 does not define, is refused; a NAK may answer any
// function, the unknown one of a BVLC_FUNCTION_UNKNOWN included.
func (r Result) Append(dst []byte) ([]byte, error) {
	switch r.Code {
	case ResultACK:
		if !r.ResultFor.Known() {
			return dst, outOfRange(fmt.Sprintf("BVLC-Result ACK for BVLC Function 0x%02X", uint8(r.ResultFor)))
		}
		if r.ErrorHeaderMarker != 0 || r.ErrorClass != 0 || r.ErrorCode != 0 || r.ErrorDetails != "" {
			return dst, unexpectedData("BVLC-Result ACK with NAK parameters")
		}
		return append(dst, byte(r.ResultFor), byte(r.Code)), nil
	case ResultNAK:
		dst = append(dst, byte(r.ResultFor), byte(r.Code), r.ErrorHeaderMarker)
		dst = binary.BigEndian.AppendUint16(dst, r.ErrorClass)
		dst = binary.BigEndian.AppendUint16(dst, r.ErrorCode)
		return append(dst, r.ErrorDetails...), nil
	default:
		return dst, outOfRange(fmt.Sprintf("Result Code 0x%02X", uint8(r.Code)))
	}
}

// HubConnectionStatus is the 'Hub Connection Status' of an Advertisement
// (AB.2.8.1).
type HubConnectionStatus uint8

// Hub connection states (AB.2.8.1).
const (
	HubNotConnected      HubConnectionStatus = 0x00
	HubConnectedPrimary  HubConnectionStatus = 0x01
	HubConnectedFailover HubConnectionStatus = 0x02
)

// Payload sizes (AB.2.8.1, AB.2.10.1, AB.2.11.1, AB.2.16.1).
const (
	advertisementLength  = 6
	connectLength        = 6 + 16 + 2 + 2
	proprietaryMinLength = 3
)

// Advertisement is the payload of an Advertisement (AB.2.8.1).
type Advertisement struct {
	HubStatus     HubConnectionStatus
	AcceptsDirect bool
	MaxBVLCLength uint16
	MaxNPDULength uint16
}

// ParseAdvertisement decodes an Advertisement payload.
func ParseAdvertisement(p []byte) (Advertisement, error) {
	var a Advertisement
	switch {
	case len(p) == 0:
		return a, payloadExpected("Advertisement")
	case len(p) < advertisementLength:
		return a, incomplete("Advertisement payload truncated")
	case len(p) > advertisementLength:
		return a, unexpectedData("Advertisement payload longer than 6 octets")
	case p[0] > byte(HubConnectedFailover):
		return a, outOfRange(fmt.Sprintf("Hub Connection Status 0x%02X", p[0]))
	case p[1] > 1:
		return a, outOfRange(fmt.Sprintf("Accept Direct Connections 0x%02X", p[1]))
	}
	a.HubStatus = HubConnectionStatus(p[0])
	a.AcceptsDirect = p[1] == 1
	a.MaxBVLCLength = binary.BigEndian.Uint16(p[2:4])
	a.MaxNPDULength = binary.BigEndian.Uint16(p[4:6])
	return a, nil
}

// Append encodes a after dst.
func (a Advertisement) Append(dst []byte) ([]byte, error) {
	if a.HubStatus > HubConnectedFailover {
		return dst, outOfRange(fmt.Sprintf("Hub Connection Status 0x%02X", uint8(a.HubStatus)))
	}
	var direct byte
	if a.AcceptsDirect {
		direct = 1
	}
	dst = append(dst, byte(a.HubStatus), direct)
	dst = binary.BigEndian.AppendUint16(dst, a.MaxBVLCLength)
	return binary.BigEndian.AppendUint16(dst, a.MaxNPDULength), nil
}

// Connect is the payload of a Connect-Request (AB.2.10.1) or a
// Connect-Accept (AB.2.11.1): the VMAC and device UUID of the sending node
// (for a hub connection's Connect-Accept, of the node and device that hold
// the hub function) and its size limits.
type Connect struct {
	VMAC          VMAC
	DeviceUUID    [16]byte
	MaxBVLCLength uint16
	MaxNPDULength uint16
}

// ParseConnect decodes a Connect-Request or Connect-Accept payload.
func ParseConnect(p []byte) (Connect, error) {
	var c Connect
	switch {
	case len(p) == 0:
		return c, payloadExpected("Connect-Request/Connect-Accept")
	case len(p) < connectLength:
		return c, incomplete("Connect payload truncated")
	case len(p) > connectLength:
		return c, unexpectedData("Connect payload longer than 26 octets")
	}
	c.VMAC = VMAC(p[0:6])
	c.DeviceUUID = [16]byte(p[6:22])
	c.MaxBVLCLength = binary.BigEndian.Uint16(p[22:24])
	c.MaxNPDULength = binary.BigEndian.Uint16(p[24:26])
	return c, nil
}

// Append encodes c after dst.
func (c Connect) Append(dst []byte) []byte {
	dst = append(dst, c.VMAC[:]...)
	dst = append(dst, c.DeviceUUID[:]...)
	dst = binary.BigEndian.AppendUint16(dst, c.MaxBVLCLength)
	return binary.BigEndian.AppendUint16(dst, c.MaxNPDULength)
}

// Proprietary is the payload of a Proprietary-Message (AB.2.16.1) and the
// header data of a Proprietary header option (AB.2.3.2): the vendor
// identifier of the defining organisation, its function or option type, and
// its data. Data aliases the parsed buffer.
type Proprietary struct {
	VendorID uint16
	Function uint8
	Data     []byte
}

// ParseProprietary decodes a Proprietary-Message payload or Proprietary
// header option data.
func ParseProprietary(p []byte) (Proprietary, error) {
	if len(p) < proprietaryMinLength {
		return Proprietary{}, incomplete("proprietary payload shorter than 3 octets")
	}
	return Proprietary{
		VendorID: binary.BigEndian.Uint16(p[0:2]),
		Function: p[2],
		Data:     p[3:len(p):len(p)],
	}, nil
}

// Append encodes p after dst.
func (p Proprietary) Append(dst []byte) []byte {
	dst = binary.BigEndian.AppendUint16(dst, p.VendorID)
	dst = append(dst, p.Function)
	return append(dst, p.Data...)
}
