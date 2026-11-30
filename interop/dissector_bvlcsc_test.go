//go:build dissector

// SPDX-License-Identifier: MIT

package interop

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
)

// writeExportedPDUPcap writes each frame as a Wireshark "Upper PDU export"
// record (LINKTYPE_WIRESHARK_UPPER_PDU) that names the dissector, so that
// tshark dissects the octets as BVLC-SC without a WebSocket and TLS
// session around them.
func writeExportedPDUPcap(t *testing.T, path, dissector string, frames [][]byte) {
	t.Helper()
	var buf bytes.Buffer
	le := binary.LittleEndian
	hdr := make([]byte, 24)
	le.PutUint32(hdr[0:], 0xa1b2c3d4)
	le.PutUint16(hdr[4:], 2)
	le.PutUint16(hdr[6:], 4)
	le.PutUint32(hdr[16:], 65535)
	le.PutUint32(hdr[20:], 252) // LINKTYPE_WIRESHARK_UPPER_PDU
	buf.Write(hdr)
	for i, payload := range frames {
		var pkt []byte
		pkt = binary.BigEndian.AppendUint16(pkt, 12) // EXP_PDU_TAG_DISSECTOR_NAME
		pkt = binary.BigEndian.AppendUint16(pkt, uint16(len(dissector)))
		pkt = append(pkt, dissector...)
		pkt = append(pkt, 0, 0, 0, 0) // EXP_PDU_TAG_END_OF_OPT
		pkt = append(pkt, payload...)
		rec := make([]byte, 16)
		le.PutUint32(rec[0:], uint32(1700000000+i))
		le.PutUint32(rec[8:], uint32(len(pkt)))
		le.PutUint32(rec[12:], uint32(len(pkt)))
		buf.Write(rec)
		buf.Write(pkt)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

type bvlcscCase struct {
	name string
	msg  bvlcsc.Message
	// fields are labelled values Wireshark's BSCVLC dissector must show
	// (whitespace-insensitive).
	fields []string
}

func bvlcscCases(t *testing.T) []bvlcscCase {
	t.Helper()
	origin := bvlcsc.VMAC{0x02, 0x11, 0x22, 0x33, 0x44, 0x55}
	dest := bvlcsc.VMAC{0x92, 0x7B, 0xF7, 0x1A, 0x96, 0xA2}
	must := func(b []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	ack := must(bvlcsc.Result{ResultFor: bvlcsc.FunctionAdvertisementSolicitation}.Append(nil))
	nak := must(bvlcsc.Result{ResultFor: bvlcsc.FunctionEncapsulatedNPDU, Code: bvlcsc.ResultNAK,
		ErrorHeaderMarker: 0x5F, ErrorClass: 7, ErrorCode: 146, ErrorDetails: "header not understood"}.Append(nil))
	adv := must(bvlcsc.Advertisement{HubStatus: bvlcsc.HubConnectedFailover, AcceptsDirect: true,
		MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil))
	conn := bvlcsc.Connect{VMAC: origin, DeviceUUID: [16]byte{0: 0x6B, 6: 0x40, 8: 0x80, 15: 0x01},
		MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)
	prop := bvlcsc.Proprietary{VendorID: 555, Function: 0x42, Data: []byte{0xCA, 0xFE}}.Append(nil)
	// Who-Is, broadcast: NPDU version 1, no APDU options, unconfirmed Who-Is.
	whoIs := []byte{0x01, 0x00, 0x10, 0x08}
	// The encoding example of Annex AB.2.17 (Addendum 135-2016bj, Figure
	// YY-5): ReadProperty sent to the hub with two proprietary destination
	// options and a Secure Path data option.
	figure5, err := hex.DecodeString("0107b5ec927bf71a96a2bf0007022bbac5ecc0993f0003030939010104" +
		"0000010c0c000000051955")
	if err != nil {
		t.Fatal(err)
	}
	example, err := bvlcsc.Parse(figure5, bacnet.DefaultDecodeLimits())
	if err != nil {
		t.Fatal(err)
	}
	return []bvlcscCase{
		{"AB.2.17 example", example,
			[]string{"Message ID: 46572", "DVMAC: 927bf71a96a2", "Header Data: 022bbac5ecc099", "Header Data: 030939",
				// The APDU labels differ between Wireshark versions (4.2 names
				// the object identifier otherwise than 4.6); the service and
				// property labels are the same in both.
				"Header Type: Secure Path (0x01)", "Service Choice: readProperty (12)",
				"Property Identifier: present-value (85)"}},
		{"BVLC-Result ACK", bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: 7, Payload: ack},
			[]string{"Function: BVLC-Result (0x00)", "Message ID: 7", "Function: Advertisement-Solicitation (0x05)",
				"Result: Successful completion (ACK) (0x00)"}},
		{"BVLC-Result NAK", bvlcsc.Message{Function: bvlcsc.FunctionResult, MessageID: 8,
			Origin: origin, HasOrigin: true, Payload: nak},
			[]string{"SVMAC: 021122334455", "Result: Completion failed (NAK) (0x01)", "Header Error Marker: 0x5f",
				"Error Class: communication (7)", "Error Code: header-not-understood (146)",
				"Result Data: " + hex.EncodeToString([]byte("header not understood"))}},
		{"Encapsulated-NPDU broadcast", bvlcsc.Message{Function: bvlcsc.FunctionEncapsulatedNPDU, MessageID: 9,
			Dest: bvlcsc.BroadcastVMAC, HasDest: true,
			DataOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionSecurePath, MustUnderstand: true}},
			Payload:     whoIs},
			[]string{"Function: Encapsulated-NPDU (0x01)", "DVMAC: ffffffffffff", "Header Type: Secure Path (0x01)",
				"Header Must Understand: This header option must be understood", "Service Choice: who-Is (8)"}},
		{"Address-Resolution", bvlcsc.Message{Function: bvlcsc.FunctionAddressResolution, MessageID: 10,
			Dest: dest, HasDest: true},
			[]string{"Function: Address-Resolution (0x02)", "DVMAC: 927bf71a96a2"}},
		{"Address-Resolution-ACK", bvlcsc.Message{Function: bvlcsc.FunctionAddressResolutionACK, MessageID: 10,
			Origin: dest, HasOrigin: true, Payload: []byte("wss://192.0.2.7:4443 wss://node.example:4443")},
			[]string{"Function: Address-Resolution-ACK (0x03)", "SVMAC: 927bf71a96a2",
				"URI's: " + hex.EncodeToString([]byte("wss://192.0.2.7:4443 wss://node.example:4443"))}},
		{"Advertisement", bvlcsc.Message{Function: bvlcsc.FunctionAdvertisement, MessageID: 11, Payload: adv},
			[]string{"Function: Advertisement (0x04)", "Hub Connection Status: Connected to failover hub (0x02)",
				"Hub Accepts Connections: The node supports accepting direct connections (0x01)",
				"Max. BVLC Length: 1600", "Max. NPDU Length: 1497"}},
		{"Advertisement-Solicitation", bvlcsc.Message{Function: bvlcsc.FunctionAdvertisementSolicitation,
			MessageID: 12, Dest: dest, HasDest: true},
			[]string{"Function: Advertisement-Solicitation (0x05)"}},
		{"Connect-Request", bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 13, Payload: conn},
			[]string{"Function: Connect-Request (0x06)", "Connecting VMAC: 021122334455",
				"Connecting UUID: 6b000000000040008000000000000001", "Max. BVLC Length: 1600", "Max. NPDU Length: 1497"}},
		{"Connect-Accept", bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: 13, Payload: conn},
			[]string{"Function: Connect-Accept (0x07)", "Connecting VMAC: 021122334455"}},
		{"Disconnect-Request", bvlcsc.Message{Function: bvlcsc.FunctionDisconnectRequest, MessageID: 14},
			[]string{"Function: Disconnect-Request (0x08)", "Message ID: 14"}},
		{"Disconnect-ACK", bvlcsc.Message{Function: bvlcsc.FunctionDisconnectACK, MessageID: 14},
			[]string{"Function: Disconnect-ACK (0x09)"}},
		{"Heartbeat-Request", bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatRequest, MessageID: 15,
			DestOptions: []bvlcsc.HeaderOption{{Type: bvlcsc.OptionProprietary, HasData: true, Data: prop}}},
			[]string{"Function: Heartbeat-Request (0x0a)", "Header Type: Proprietary Header Option (0x1f)",
				"Header Data Length: 5", "Header Data: 022b42cafe"}},
		{"Heartbeat-ACK", bvlcsc.Message{Function: bvlcsc.FunctionHeartbeatACK, MessageID: 15},
			[]string{"Function: Heartbeat-ACK (0x0b)"}},
		{"Proprietary-Message", bvlcsc.Message{Function: bvlcsc.FunctionProprietaryMessage, MessageID: 16,
			Dest: dest, HasDest: true, Payload: prop},
			[]string{"Function: Proprietary-Message (0x0c)", "Vendor ID: 0x022b", "Proprietary Type: 0x42",
				"Proprietary Data: cafe"}},
	}
}

// Every BVLC-SC function the codec encodes, dissected by Wireshark's
// BACnet/SC dissector (BSCVLC): no frame may be malformed or carry an
// expert warning, and the listed fields must decode as encoded. This is the
// independent check of the codec's wire format; go-bacnet has no BACnet/SC
// datalink, so there is no peer to talk to yet.
func TestDissectorAcceptsBVLCSC(t *testing.T) {
	tshark, err := exec.LookPath("tshark")
	if err != nil {
		if os.Getenv("BACNET_DISSECTOR_REQUIRED") != "" {
			t.Fatal("tshark not found on PATH")
		}
		t.Skip("tshark not found on PATH")
	}
	cases := bvlcscCases(t)
	frames := make([][]byte, 0, len(cases))
	for _, tc := range cases {
		raw, err := bvlcsc.Append(nil, tc.msg)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		frames = append(frames, raw)
	}
	pcap := filepath.Join(t.TempDir(), "bvlcsc.pcap")
	writeExportedPDUPcap(t, pcap, "bscvlc", frames)
	if keep := os.Getenv("BACNET_DISSECTOR_BVLCSC_PCAP"); keep != "" {
		writeExportedPDUPcap(t, keep, "bscvlc", frames)
		t.Logf("pcap kept at %s", keep)
	}
	out, err := exec.Command(tshark, "-r", pcap, "-T", "fields", "-E", "separator=|",
		"-e", "frame.number", "-e", "_ws.col.protocol", "-e", "_ws.col.info",
		"-e", "_ws.malformed", "-e", "_ws.expert.severity", "-e", "_ws.expert.message").Output()
	if err != nil {
		t.Fatalf("tshark: %v\n%s", err, out)
	}
	verbose, err := exec.Command(tshark, "-r", pcap, "-V").Output()
	if err != nil {
		t.Fatalf("tshark -V: %v", err)
	}
	var trees []string
	for _, block := range strings.Split("\n"+string(verbose), "\nFrame ")[1:] {
		trees = append(trees, strings.Join(strings.Fields(block), " "))
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(frames) || len(trees) != len(frames) {
		t.Fatalf("tshark reported %d/%d frames for %d written:\n%s", len(lines), len(trees), len(frames), out)
	}
	for n, line := range lines {
		tc := cases[n]
		f := strings.SplitN(line, "|", 6)
		if len(f) != 6 {
			t.Errorf("%s: unexpected tshark line %q", tc.name, line)
			continue
		}
		proto, info, malformed, severity, expert := f[1], f[2], f[3], f[4], f[5]
		t.Logf("%-28s %-8s %s", tc.name, proto, info)
		if !strings.Contains(trees[n], "BACnet Secure Connect Virtual Link Control") {
			t.Errorf("%s: not dissected as BVLC-SC (%s)", tc.name, proto)
		}
		if malformed != "" || strings.Contains(strings.ToLower(info), "malformed") {
			t.Errorf("%s: malformed: %s | %s\n  frame % x", tc.name, info, expert, frames[n])
		}
		for _, sev := range strings.Split(severity, ",") {
			if sev == "6291456" || sev == "8388608" {
				t.Errorf("%s: expert warning/error: %s\n  frame % x", tc.name, expert, frames[n])
				break
			}
		}
		for _, want := range tc.fields {
			if !strings.Contains(trees[n], strings.Join(strings.Fields(want), " ")) {
				t.Errorf("%s: Wireshark does not decode %q\n  frame % x", tc.name, want, frames[n])
			}
		}
	}
}
