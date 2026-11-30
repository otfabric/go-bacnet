// SPDX-License-Identifier: MIT

package bvlcsc

import "github.com/otfabric/go-bacnet"

// BACnet error classes and codes a BVLC-Result NAK carries for a message
// the codec rejects (clause 21; codes 143 to 151 are added by Addendum
// 135-2016bj).
const (
	ErrorClassResources     uint16 = 3
	ErrorClassCommunication uint16 = 7

	ErrorCodeParameterOutOfRange uint16 = 80
	ErrorCodeOutOfMemory         uint16 = 133
	ErrorCodeBVLCFunctionUnknown uint16 = 143
	ErrorCodeHeaderEncodingError uint16 = 145
	ErrorCodeMessageIncomplete   uint16 = 147
	ErrorCodePayloadExpected     uint16 = 149
	ErrorCodeUnexpectedData      uint16 = 150
)

// Error is a message the codec rejects, with the 'Error Class' and 'Error
// Code' of the BVLC-Result NAK that AB.3.1.5 asks a receiver to return for
// it (a unicast message only). It wraps bacnet.ErrMalformed, or
// bacnet.ErrLimitExceeded for a local decode limit.
//
// The codes follow AB.3.1.5: a truncated field is MESSAGE_INCOMPLETE, an
// unknown function BVLC_FUNCTION_UNKNOWN, a missing payload
// PAYLOAD_EXPECTED, a header option that breaks its format
// HEADER_ENCODING_ERROR, an unexpected control flag or a payload parameter
// out of range PARAMETER_OUT_OF_RANGE. Octets beyond a message's format,
// a BVLC-Result ACK followed by NAK parameters included, are UNEXPECTED_DATA
// ("Data was found that was not expected", the clause 18 definition the
// addendum adds; bacnet-stack 1.6.1 reports the same and cites the
// clarification EA-001-4 for it). A header option list longer than
// the local limit is RESOURCES / OUT_OF_MEMORY, as bacnet-stack reports it;
// that limit is a local matter.
type Error struct {
	Class  uint16
	Code   uint16
	Reason string
	err    error
}

func (e *Error) Error() string { return "bvlcsc: " + e.Reason }

// Unwrap returns bacnet.ErrMalformed or bacnet.ErrLimitExceeded.
func (e *Error) Unwrap() error { return e.err }

func communication(code uint16, reason string) *Error {
	return &Error{Class: ErrorClassCommunication, Code: code, Reason: reason, err: bacnet.ErrMalformed}
}

func incomplete(reason string) *Error { return communication(ErrorCodeMessageIncomplete, reason) }
func outOfRange(reason string) *Error { return communication(ErrorCodeParameterOutOfRange, reason) }
func headerEncoding(reason string) *Error {
	return communication(ErrorCodeHeaderEncodingError, reason)
}
func unexpectedData(reason string) *Error { return communication(ErrorCodeUnexpectedData, reason) }
func payloadExpected(function string) *Error {
	return communication(ErrorCodePayloadExpected, function+" without a payload")
}
