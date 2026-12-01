// SPDX-License-Identifier: MIT

package bvlcsc_test

import (
	"bytes"
	"encoding/hex"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

func mustHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Encoding examples of Addendum 135-2016bj, Clause YY.2.17 (Annex AB.2.17),
// Figures YY-6 and YY-7 as corrected by the bj errata of 2020-07-06 (item 1:
// control flags X'08', no Data Options).
const (
	// Figure YY-5: Encapsulated-NPDU, ReadProperty to the hub.
	figure5 = "01 07 B5EC 927BF71A96A2" +
		" BF 0007 022B BAC5ECC099" + // proprietary destination option, vendor 555
		" 3F 0003 0309 39" + // proprietary destination option, vendor 777
		" 01" + // Secure Path data option
		" 01 04 0000010C0C000000051955" // NPDU
	// Figure YY-6: BVLC-Result NAK with Error Details "Unmöglicher Code!".
	figure6 = "00 08 B5EC 927BF71A96A2 01 01 BF 0007 0111" +
		" 556E6DC3B6676C6963686572 20 436F646521"
	// Figure YY-7: BVLC-Result NAK without Error Details.
	figure7 = "00 08 B5EC 927BF71A96A2 01 01 3F 0007 0117"
)

var vmac = bvlcsc.VMAC{0x92, 0x7B, 0xF7, 0x1A, 0x96, 0xA2}

func TestSpecExampleEncapsulatedNPDU(t *testing.T) {
	raw := mustHex(t, figure5)
	m, err := bvlcsc.Parse(raw, bacnet.DefaultDecodeLimits())
	if err != nil {
		t.Fatal(err)
	}
	want := bvlcsc.Message{
		Function:  bvlcsc.FunctionEncapsulatedNPDU,
		MessageID: 0xB5EC,
		Dest:      vmac, HasDest: true,
		DestOptions: []bvlcsc.HeaderOption{
			{Type: bvlcsc.OptionProprietary, HasData: true, Data: mustHex(t, "022BBAC5ECC099")},
			{Type: bvlcsc.OptionProprietary, HasData: true, Data: mustHex(t, "030939")},
		},
		DataOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionSecurePath}},
		Payload:     mustHex(t, "01040000010C0C000000051955"),
	}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("got  %+v\nwant %+v", m, want)
	}
	p, err := bvlcsc.ParseProprietary(m.DestOptions[0].Data)
	if err != nil || p.VendorID != 555 || !bytes.Equal(p.Data, mustHex(t, "C5ECC099")) || p.Function != 0xBA {
		t.Fatalf("first option: %+v %v", p, err)
	}
	p, err = bvlcsc.ParseProprietary(m.DestOptions[1].Data)
	if err != nil || p.VendorID != 777 || p.Function != 0x39 || len(p.Data) != 0 {
		t.Fatalf("second option: %+v %v", p, err)
	}
	enc, err := bvlcsc.Append(nil, want)
	if err != nil || !bytes.Equal(enc, raw) {
		t.Fatalf("encode: %v\n got % X\nwant % X", err, enc, raw)
	}
}

func TestSpecExampleResults(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bvlcsc.Result
	}{
		{"figure 6", figure6, bvlcsc.Result{
			ResultFor: bvlcsc.FunctionEncapsulatedNPDU, Code: bvlcsc.ResultNAK, ErrorHeaderMarker: 0xBF,
			ErrorClass: 7, ErrorCode: 273, ErrorDetails: "Unmöglicher Code!",
		}},
		{"figure 7", figure7, bvlcsc.Result{
			ResultFor: bvlcsc.FunctionEncapsulatedNPDU, Code: bvlcsc.ResultNAK, ErrorHeaderMarker: 0x3F,
			ErrorClass: 7, ErrorCode: 279,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := mustHex(t, tc.raw)
			m, err := bvlcsc.Parse(raw, bacnet.DefaultDecodeLimits())
			if err != nil {
				t.Fatal(err)
			}
			if m.Function != bvlcsc.FunctionResult || m.MessageID != 0xB5EC || !m.HasOrigin || m.Origin != vmac || m.HasDest {
				t.Fatalf("header %+v", m)
			}
			r, err := bvlcsc.ParseResult(m.Payload)
			if err != nil || r != tc.want {
				t.Fatalf("result %+v %v", r, err)
			}
			payload, err := tc.want.Append(nil)
			if err != nil {
				t.Fatal(err)
			}
			enc, err := bvlcsc.Append(nil, bvlcsc.Message{
				Function: bvlcsc.FunctionResult, MessageID: 0xB5EC, Origin: vmac, HasOrigin: true, Payload: payload,
			})
			if err != nil || !bytes.Equal(enc, raw) {
				t.Fatalf("encode: %v\n got % X\nwant % X", err, enc, raw)
			}
		})
	}
}

// The figures as first published carried a Data Option on a BVLC-Result,
// which AB.2.4 forbids; the errata removed it. The codec rejects the
// uncorrected form as an unexpected control flag.
func TestUncorrectedFigureRejected(t *testing.T) {
	raw := mustHex(t, "00 09 B5EC 927BF71A96A2 01 01 01 3F 0007 0117")
	m, err := bvlcsc.Parse(raw, bacnet.DefaultDecodeLimits())
	wantCode(t, err, bvlcsc.ErrorClassCommunication, bvlcsc.ErrorCodeParameterOutOfRange)
	if m.MessageID != 0xB5EC || m.Origin != vmac {
		t.Fatalf("header for the NAK not kept: %+v", m)
	}
}

func wantCode(t *testing.T, err error, class, code uint16) {
	t.Helper()
	var e *bvlcsc.Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is not a *bvlcsc.Error", err)
	}
	if e.Class != class || e.Code != code {
		t.Fatalf("error %v: class/code %d/%d, want %d/%d", err, e.Class, e.Code, class, code)
	}
	if !strings.HasPrefix(e.Error(), "bvlcsc: ") {
		t.Fatalf("message %q", e.Error())
	}
	if class == bvlcsc.ErrorClassResources {
		if !errors.Is(err, bacnet.ErrLimitExceeded) {
			t.Fatalf("%v does not wrap ErrLimitExceeded", err)
		}
	} else if !errors.Is(err, bacnet.ErrMalformed) {
		t.Fatalf("%v does not wrap ErrMalformed", err)
	}
}

func messages(t testing.TB) []bvlcsc.Message {
	t.Helper()
	other := bvlcsc.VMAC{1, 2, 3, 4, 5, 6}
	nak, err := bvlcsc.Result{ResultFor: bvlcsc.FunctionAddressResolution, Code: bvlcsc.ResultNAK,
		ErrorClass: 7, ErrorCode: 45}.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := bvlcsc.Result{ResultFor: bvlcsc.FunctionEncapsulatedNPDU}.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	adv, err := bvlcsc.Advertisement{HubStatus: bvlcsc.HubConnectedFailover, AcceptsDirect: true,
		MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := bvlcsc.Connect{VMAC: other, DeviceUUID: [16]byte{0: 0xA1, 15: 0x5F},
		MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)
	prop := bvlcsc.Proprietary{VendorID: 555, Function: 7, Data: []byte{1, 2}}.Append(nil)
	mu := bvlcsc.HeaderOption{Type: 9, MustUnderstand: true, HasData: true, Data: []byte{}}
	return []bvlcsc.Message{
		{Function: bvlcsc.FunctionResult, MessageID: 1, Payload: ack},
		{Function: bvlcsc.FunctionResult, MessageID: 2, Origin: other, HasOrigin: true, Dest: vmac, HasDest: true, Payload: nak},
		{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 3, Dest: bvlcsc.BroadcastVMAC, HasDest: true,
			DataOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionSecurePath, MustUnderstand: true}},
			Payload:     []byte{0x01, 0x20, 0xFF, 0xFF, 0x00, 0xFF, 0x10, 0x08}},
		{Function: bvlcsc.FunctionAddressResolution, MessageID: 4, Dest: other, HasDest: true},
		{Function: bvlcsc.FunctionAddressResolutionACK, MessageID: 4, Origin: other, HasOrigin: true,
			Payload: []byte("wss://192.0.2.7:4443 wss://[2001:db8::7]:4443")},
		{Function: bvlcsc.FunctionAddressResolutionACK, MessageID: 5},
		{Function: bvlcsc.FunctionAdvertisement, MessageID: 6, Payload: adv},
		{Function: bvlcsc.FunctionAdvertisementSolicitation, MessageID: 7, Dest: other, HasDest: true,
			DestOptions: []bvlcsc.HeaderOption{mu}},
		{Function: bvlcsc.FunctionConnectRequest, MessageID: 8, Payload: conn},
		{Function: bvlcsc.FunctionConnectAccept, MessageID: 8, Payload: conn},
		// As NodeConfig.SendHello and the hub's answer send them.
		{Function: bvlcsc.FunctionConnectRequest, MessageID: 12, DestOptions: []bvlcsc.HeaderOption{bvlcsc.Hello{}.Option()}, Payload: conn},
		{Function: bvlcsc.FunctionConnectAccept, MessageID: 12, DestOptions: []bvlcsc.HeaderOption{bvlcsc.Hello{}.Option()}, Payload: conn},
		{Function: bvlcsc.FunctionDisconnectRequest, MessageID: 9},
		{Function: bvlcsc.FunctionDisconnectACK, MessageID: 9},
		{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 10},
		{Function: bvlcsc.FunctionHeartbeatACK, MessageID: 10,
			DestOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionProprietary, HasData: true, Data: prop}, mu}},
		{Function: bvlcsc.FunctionProprietaryMessage, MessageID: 11, Dest: bvlcsc.BroadcastVMAC, HasDest: true, Payload: prop},
	}
}

func TestRoundTripEveryFunction(t *testing.T) {
	seen := map[bvlcsc.Function]bool{}
	for _, m := range messages(t) {
		seen[m.Function] = true
		raw, err := bvlcsc.Append([]byte{0xEE}, m)
		if err != nil {
			t.Fatalf("%v: %v", m.Function, err)
		}
		if raw[0] != 0xEE {
			t.Fatalf("%v: dst prefix overwritten", m.Function)
		}
		got, err := bvlcsc.Parse(raw[1:], bacnet.DecodeLimits{})
		if err != nil {
			t.Fatalf("%v: %v\n% X", m.Function, err, raw)
		}
		if len(m.Payload) == 0 && len(got.Payload) == 0 {
			got.Payload = m.Payload
		}
		if !reflect.DeepEqual(got, m) {
			t.Fatalf("%v:\n got %+v\nwant %+v", m.Function, got, m)
		}
	}
	for f := bvlcsc.FunctionResult; f.Known(); f++ {
		if !seen[f] {
			t.Errorf("no round trip for %v", f)
		}
	}
}

func TestPayloadRoundTrips(t *testing.T) {
	r := bvlcsc.Result{ResultFor: bvlcsc.FunctionConnectRequest, Code: bvlcsc.ResultNAK, ErrorHeaderMarker: 0,
		ErrorClass: 7, ErrorCode: 151, ErrorDetails: "duplicate"}
	b, err := r.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := bvlcsc.ParseResult(b); err != nil || got != r {
		t.Fatalf("result %+v %v", got, err)
	}
	a := bvlcsc.Advertisement{HubStatus: bvlcsc.HubNotConnected, MaxBVLCLength: 0xFFFF, MaxNPDULength: 1}
	b, err = a.Append(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := bvlcsc.ParseAdvertisement(b); err != nil || got != a {
		t.Fatalf("advertisement %+v %v", got, err)
	}
	c := bvlcsc.Connect{VMAC: vmac, DeviceUUID: [16]byte{1, 2, 3}, MaxBVLCLength: 2, MaxNPDULength: 3}
	if got, err := bvlcsc.ParseConnect(c.Append(nil)); err != nil || got != c {
		t.Fatalf("connect %+v %v", got, err)
	}
	if !bytes.Equal(c.Append(nil), mustHex(t, "927BF71A96A2 01020300000000000000000000000000 0002 0003")) {
		t.Fatalf("connect layout % X", c.Append(nil))
	}
}

func TestParseErrors(t *testing.T) {
	const (
		comm = bvlcsc.ErrorClassCommunication
		res  = bvlcsc.ErrorClassResources
	)
	conn := strings.Repeat("00", 26)
	for _, tc := range []struct {
		name  string
		raw   string
		class uint16
		code  uint16
		limit int
	}{
		{"empty", "", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"header 3 octets", "01 00 00", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"reserved flag", "0A 10 0001", comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"origin truncated", "01 08 0001 0102030405", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"dest truncated", "01 04 0001 01", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"dest options absent", "0A 02 0001", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"more options, list ends", "0A 02 0001 89", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"header length truncated", "0A 02 0001 29 00", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"header data truncated", "0A 02 0001 29 0003 0102", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"data options truncated", "01 01 0001", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"option type 0", "0A 02 0001 00", comm, bvlcsc.ErrorCodeHeaderEncodingError, 0},
		{"secure path with data", "01 01 0001 21 0000 01 00", comm, bvlcsc.ErrorCodeHeaderEncodingError, 0},
		{"proprietary option without data", "0A 02 0001 1F", comm, bvlcsc.ErrorCodeHeaderEncodingError, 0},
		{"proprietary option 2 octets", "0A 02 0001 3F 0002 022B", comm, bvlcsc.ErrorCodeHeaderEncodingError, 0},
		{"too many options", "0A 02 0001 89 89 09", res, bvlcsc.ErrorCodeOutOfMemory, 2},
		{"unknown function", "0D 00 0001", comm, bvlcsc.ErrorCodeBVLCFunctionUnknown, 0},
		{"connect-request with origin", "06 08 0001 010203040506" + conn, comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"heartbeat with dest", "0A 04 0001 010203040506", comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"result with data options", "00 01 0001 01 0100", comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"advertisement solicitation with data options", "05 01 0001 01", comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"encapsulated-npdu without payload", "01 00 0001", comm, bvlcsc.ErrorCodePayloadExpected, 0},
		{"encapsulated-npdu, options only", "01 01 0001 01", comm, bvlcsc.ErrorCodePayloadExpected, 0},
		{"result without payload", "00 00 0001", comm, bvlcsc.ErrorCodePayloadExpected, 0},
		{"result 1 octet", "00 00 0001 01", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"result for unknown function", "00 00 0001 0D 00", comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"result code 2", "00 00 0001 01 02", comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"result ACK with more", "00 00 0001 01 00 00", comm, bvlcsc.ErrorCodeUnexpectedData, 0},
		{"result NAK truncated", "00 00 0001 01 01 00 0007 00", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"advertisement without payload", "04 00 0001", comm, bvlcsc.ErrorCodePayloadExpected, 0},
		{"advertisement 5 octets", "04 00 0001 0101 0640 05", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"advertisement 7 octets", "04 00 0001 0101 0640 05D9 00", comm, bvlcsc.ErrorCodeUnexpectedData, 0},
		{"hub status 3", "04 00 0001 0301 0640 05D9", comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"accept direct 2", "04 00 0001 0102 0640 05D9", comm, bvlcsc.ErrorCodeParameterOutOfRange, 0},
		{"connect-accept without payload", "07 00 0001", comm, bvlcsc.ErrorCodePayloadExpected, 0},
		{"connect-request 25 octets", "06 00 0001" + conn[2:], comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"connect-request 27 octets", "06 00 0001" + conn + "00", comm, bvlcsc.ErrorCodeUnexpectedData, 0},
		{"proprietary message without payload", "0C 00 0001", comm, bvlcsc.ErrorCodePayloadExpected, 0},
		{"proprietary message 2 octets", "0C 00 0001 022B", comm, bvlcsc.ErrorCodeMessageIncomplete, 0},
		{"disconnect-request with payload", "08 00 0001 00", comm, bvlcsc.ErrorCodeUnexpectedData, 0},
		{"address-resolution with payload", "02 00 0001 00", comm, bvlcsc.ErrorCodeUnexpectedData, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := bvlcsc.Parse(mustHex(t, tc.raw), bacnet.DecodeLimits{MaxElements: tc.limit})
			wantCode(t, err, tc.class, tc.code)
		})
	}
}

// A NAK needs the message ID and the originating address of the message it
// answers (AB.3.1.2, AB.3.1.3): Parse keeps them when the header was read.
func TestParseKeepsHeaderOnError(t *testing.T) {
	m, err := bvlcsc.Parse(mustHex(t, "0D 0C 1234 010203040506 FFFFFFFFFFFF 00"), bacnet.DefaultDecodeLimits())
	wantCode(t, err, bvlcsc.ErrorClassCommunication, bvlcsc.ErrorCodeBVLCFunctionUnknown)
	if m.Function != 0x0D || m.MessageID != 0x1234 || !m.HasOrigin || m.Origin != (bvlcsc.VMAC{1, 2, 3, 4, 5, 6}) ||
		!m.HasDest || m.Dest != bvlcsc.BroadcastVMAC || len(m.Payload) != 1 {
		t.Fatalf("header %+v", m)
	}
}

func TestAppendRejects(t *testing.T) {
	comm := bvlcsc.ErrorClassCommunication
	for _, tc := range []struct {
		name string
		m    bvlcsc.Message
		code uint16
	}{
		{"unknown function", bvlcsc.Message{Function: 0x0D}, bvlcsc.ErrorCodeBVLCFunctionUnknown},
		{"connect-request with dest", bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, HasDest: true},
			bvlcsc.ErrorCodeParameterOutOfRange},
		{"data options on a heartbeat", bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest,
			DataOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionSecurePath}}}, bvlcsc.ErrorCodeParameterOutOfRange},
		{"empty NPDU", bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU}, bvlcsc.ErrorCodePayloadExpected},
		{"option type 0", bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest,
			DestOptions: []bvlcsc.HeaderOption{{Type: 0}}}, bvlcsc.ErrorCodeHeaderEncodingError},
		{"option type 32", bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest,
			DestOptions: []bvlcsc.HeaderOption{{Type: 32}}}, bvlcsc.ErrorCodeHeaderEncodingError},
		{"data without the flag", bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, Payload: []byte{1, 0},
			DataOptions: []bvlcsc.HeaderOption{{Type: 4, Data: []byte{1}}}}, bvlcsc.ErrorCodeHeaderEncodingError},
		{"option data over 65535", bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest,
			DestOptions: []bvlcsc.HeaderOption{{Type: 4, HasData: true, Data: make([]byte, 65536)}}},
			bvlcsc.ErrorCodeHeaderEncodingError},
		{"secure path with data", bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, Payload: []byte{1, 0},
			DataOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionSecurePath, HasData: true}}},
			bvlcsc.ErrorCodeHeaderEncodingError},
		{"short proprietary option", bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest,
			DestOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionProprietary, HasData: true, Data: []byte{2, 0x2B}}}},
			bvlcsc.ErrorCodeHeaderEncodingError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := []byte{0xAA}
			out, err := bvlcsc.Append(dst, tc.m)
			wantCode(t, err, comm, tc.code)
			if !bytes.Equal(out, dst) {
				t.Fatalf("dst changed to % X", out)
			}
		})
	}
}

func TestPayloadAppendRejects(t *testing.T) {
	comm := bvlcsc.ErrorClassCommunication
	_, err := bvlcsc.Result{ResultFor: 0x0D}.Append(nil)
	wantCode(t, err, comm, bvlcsc.ErrorCodeParameterOutOfRange)
	// A NAK answers an unknown function too (AB.3.1.5) and names it.
	nak := bvlcsc.Result{ResultFor: 0x0D, Code: bvlcsc.ResultNAK, ErrorClass: comm, ErrorCode: bvlcsc.ErrorCodeBVLCFunctionUnknown}
	b, err := nak.Append(nil)
	if err != nil || !bytes.Equal(b, []byte{0x0D, 0x01, 0x00, 0x00, 0x07, 0x00, 0x8F}) {
		t.Fatalf("NAK for an unknown function: % X %v", b, err)
	}
	if got, err := bvlcsc.ParseResult(b); err != nil || got != nak {
		t.Fatalf("NAK for an unknown function parsed as %+v %v", got, err)
	}
	if _, err := bvlcsc.ParseResult([]byte{0x0D, 0x00}); err == nil {
		t.Fatal("ACK for an unknown function parsed")
	} else {
		wantCode(t, err, comm, bvlcsc.ErrorCodeParameterOutOfRange)
	}
	_, err = bvlcsc.Result{Code: 2}.Append(nil)
	wantCode(t, err, comm, bvlcsc.ErrorCodeParameterOutOfRange)
	for _, r := range []bvlcsc.Result{{ErrorHeaderMarker: 1}, {ErrorClass: 7}, {ErrorCode: 1}, {ErrorDetails: "x"}} {
		_, err = r.Append(nil)
		wantCode(t, err, comm, bvlcsc.ErrorCodeUnexpectedData)
	}
	_, err = bvlcsc.Advertisement{HubStatus: 3}.Append(nil)
	wantCode(t, err, comm, bvlcsc.ErrorCodeParameterOutOfRange)
}

func TestParseProprietaryShort(t *testing.T) {
	_, err := bvlcsc.ParseProprietary([]byte{2, 0x2B})
	wantCode(t, err, bvlcsc.ErrorClassCommunication, bvlcsc.ErrorCodeMessageIncomplete)
}

func TestFunctionNames(t *testing.T) {
	if got := bvlcsc.FunctionHeartbeatACK.String(); got != "Heartbeat-ACK" {
		t.Fatal(got)
	}
	if got := bvlcsc.FunctionProprietaryMessage.String(); got != "Proprietary-Message" {
		t.Fatal(got)
	}
	if got := bvlcsc.Function(0x0D).String(); got != "Function(0x0D)" {
		t.Fatal(got)
	}
	if bvlcsc.Function(0x0D).Known() || !bvlcsc.FunctionResult.Known() {
		t.Fatal("Known")
	}
}

// 'Error Header Marker' (AB.2.4.1) is the marker of the failing option;
// figure YY-6 reports X'BF' for the first option of figure YY-5, whose
// marker carries 'More Options'. Marker returns the flag clear.
func TestOptionMarker(t *testing.T) {
	for _, tc := range []struct {
		o    bvlcsc.HeaderOption
		want byte
	}{
		{bvlcsc.HeaderOption{Type: bvlcsc.OptionProprietary, HasData: true}, 0x3F},
		{bvlcsc.HeaderOption{Type: bvlcsc.OptionSecurePath, MustUnderstand: true}, 0x41},
		{bvlcsc.HeaderOption{Type: bvlcsc.OptionSecurePath}, 0x01},
	} {
		if got := tc.o.Marker(); got != tc.want {
			t.Errorf("%+v: marker %#02x, want %#02x", tc.o, got, tc.want)
		}
	}
}

// Option data and the payload alias the input; the only allocations are one
// slice per option list.
func TestParseAllocations(t *testing.T) {
	raw := mustHex(t, figure5)
	limits := bacnet.DefaultDecodeLimits()
	allocs := testing.AllocsPerRun(100, func() {
		if _, err := bvlcsc.Parse(raw, limits); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 2 {
		t.Fatalf("%v allocations, want at most 2", allocs)
	}
	m, _ := bvlcsc.Parse(raw, limits)
	raw[len(raw)-1] ^= 0xFF
	if m.Payload[len(m.Payload)-1] != raw[len(raw)-1] {
		t.Fatal("payload does not alias the input")
	}
}

// A hostile list of one-octet options is refused at the limit, before the
// option slice is allocated: the octets allocated per Parse stay far below
// the 60000 options the list would hold (about 2 MB as HeaderOptions).
// Measured in bytes, not allocations, which the race detector changes.
func TestParseOptionLimitBoundsAllocation(t *testing.T) {
	raw := append([]byte{0x0A, 0x02, 0, 1}, bytes.Repeat([]byte{0x89}, 60000)...)
	raw = append(raw, 0x09)
	const runs = 20
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range runs {
		_, err := bvlcsc.Parse(raw, bacnet.DefaultDecodeLimits())
		if !errors.Is(err, bacnet.ErrLimitExceeded) {
			t.Fatal(err)
		}
	}
	runtime.ReadMemStats(&after)
	if perRun := (after.TotalAlloc - before.TotalAlloc) / runs; perRun > 4096 {
		t.Fatalf("%d octets allocated per Parse", perRun)
	}
}
