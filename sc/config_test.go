// SPDX-License-Identifier: MIT

package sc

import (
	"bytes"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/otfabric/go-bacnet/bip"
)

func TestNodeConfigRejects(t *testing.T) {
	p := newPKI(t)
	_, d := newScript(t, p.hubTLS())
	cases := map[string]func(*NodeConfig){
		"zero UUID":          func(c *NodeConfig) { c.DeviceUUID = DeviceUUID{} },
		"no primary":         func(c *NodeConfig) { c.PrimaryHubURI = "" },
		"ws scheme":          func(c *NodeConfig) { c.PrimaryHubURI = "ws://hub.example/" },
		"no host":            func(c *NodeConfig) { c.PrimaryHubURI = "wss:///hub" },
		"malformed":          func(c *NodeConfig) { c.PrimaryHubURI = "wss://[::1" },
		"https failover":     func(c *NodeConfig) { c.FailoverHubURI = "https://hub.example/" },
		"no dialer":          func(c *NodeConfig) { c.Dialer = nil },
		"no TLS":             func(c *NodeConfig) { c.TLS = nil },
		"negative timeout":   func(c *NodeConfig) { c.Heartbeat = -time.Second },
		"negative limit":     func(c *NodeConfig) { c.SendQueue = -1 },
		"BVLC limit too big": func(c *NodeConfig) { c.MaxBVLCLength = 70000 },
		"NPDU over BVLC":     func(c *NodeConfig) { c.MaxBVLCLength, c.MaxNPDULength = 1000, 1497 },
		"no randomness":      func(c *NodeConfig) { c.Rand = iotest.ErrReader(errors.New("empty")) },
	}
	for name, mod := range cases {
		cfg := nodeConfig(p, d, nil)
		mod(&cfg)
		if n, err := NewNode(cfg); err == nil {
			_ = n.Close()
			t.Errorf("%s: accepted", name)
		}
	}
	cfg := nodeConfig(p, d, nil)
	cfg.Reconnect = time.Hour
	if _, err := cfg.normalize(); err != nil || cfg.Reconnect != MaxReconnect {
		t.Fatalf("reconnect %v %v", cfg.Reconnect, err)
	}
}

func TestIdentity(t *testing.T) {
	v, err := RandomVMAC(bytes.NewReader([]byte{0xFF, 1, 2, 3, 4, 5}))
	if err != nil || v != (VMAC{0xF2, 1, 2, 3, 4, 5}) || !v.Valid() || v.String() != "f20102030405" {
		t.Fatalf("%v %v", v, err)
	}
	for range 100 {
		v, err := RandomVMAC(nil)
		if err != nil || v[0]&0x0F != 0x02 || !v.Valid() {
			t.Fatalf("%v %v", v, err)
		}
	}
	if (VMAC{}).Valid() || BroadcastVMAC.Valid() {
		t.Fatal("reserved VMAC valid")
	}
	ep := v.Endpoint()
	if back, ok := VMACOf(ep); !ok || back != v {
		t.Fatalf("round trip %v %v", back, ok)
	}
	if _, ok := VMACOf(bip.NewEndpoint(netip.MustParseAddrPort("[::1]:47808"))); ok {
		t.Fatal("IPv6 endpoint as a VMAC")
	}
	if nodeUUID.String() != "6f1c2d3e-4f50-4172-8394-a5b6c7d8e9fa" || nodeUUID.IsZero() || !(DeviceUUID{}).IsZero() {
		t.Fatal(nodeUUID.String())
	}
}

func TestNames(t *testing.T) {
	for k := FactAdmitted; k <= FactLimit+1; k++ {
		if k.String() == "" {
			t.Fatal(k)
		}
	}
	if FactKind(0).String() != "unknown" || Role(0).String() != "unknown" || Initiating.String() != "initiating" ||
		Accepting.String() != "accepting" || HubStatus(9).String() != "unknown" || HubPrimary.String() != "primary" ||
		HubFailover.String() != "failover" || HubNotConnected.String() != "not-connected" {
		t.Fatal("names")
	}
	e := &NAKError{For: 6, Class: 7, Code: 151, Details: "taken"}
	if !strings.Contains(e.Error(), "151") || !strings.Contains(e.Error(), "taken") || strings.Contains((&NAKError{}).Error(), ": :") {
		t.Fatal(e.Error())
	}
}
