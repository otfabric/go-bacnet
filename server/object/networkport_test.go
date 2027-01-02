// SPDX-License-Identifier: MIT

package object

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
)

type fakeBBMD struct {
	bdt    []bacnet.BDTEntry
	accept bool
	err    error
	during func() // runs in Configure
	calls  int
}

func (f *fakeBBMD) BDT() []bacnet.BDTEntry { return f.bdt }
func (f *fakeBBMD) FDT() []bacnet.FDTEntry {
	return []bacnet.FDTEntry{{IP: [4]byte{10, 0, 0, 9}, Port: 47808, TTL: 60, Remaining: 90}}
}
func (f *fakeBBMD) AcceptsRegistrations() bool { return f.accept }
func (f *fakeBBMD) Configure(_ context.Context, bdt []bacnet.BDTEntry, accept bool) error {
	f.calls++
	if f.during != nil {
		f.during()
	}
	if f.err != nil {
		return f.err
	}
	f.bdt, f.accept = bdt, accept
	return nil
}

func bdtOf(last ...byte) (out []bacnet.BDTEntry) {
	for _, b := range last {
		out = append(out, bacnet.BDTEntry{BBMD: bacnet.HostNPort{IP: [4]byte{10, 0, b, 1}, Port: 47808}, Mask: [4]byte{255, 255, 255, 255}})
	}
	return out
}

func portConfig() NetworkPortConfig {
	return NetworkPortConfig{Instance: 1, Name: "port", Address: netip.MustParseAddrPort("10.0.1.1:47808"), SubnetMask: [4]byte{255, 255, 255, 0}}
}

func TestNetworkPortConfig(t *testing.T) {
	for name, change := range map[string]func(*NetworkPortConfig){
		"instance":      func(c *NetworkPortConfig) { c.Instance = bacnet.MaxObjectInstance },
		"name":          func(c *NetworkPortConfig) { c.Name = "" },
		"no address":    func(c *NetworkPortConfig) { c.Address = netip.AddrPort{} },
		"wildcard":      func(c *NetworkPortConfig) { c.Address = netip.MustParseAddrPort("0.0.0.0:47808") },
		"IPv6":          func(c *NetworkPortConfig) { c.Address = netip.MustParseAddrPort("[::1]:47808") },
		"port 0":        func(c *NetworkPortConfig) { c.Address = netip.MustParseAddrPort("10.0.1.1:0") },
		"network":       func(c *NetworkPortConfig) { c.NetworkNumber = 0xFFFF },
		"mask":          func(c *NetworkPortConfig) { c.SubnetMask = [4]byte{255, 0, 255, 0} },
		"writable none": func(c *NetworkPortConfig) { c.WritableBBMD = true },
	} {
		cfg := portConfig()
		change(&cfg)
		if _, err := NewNetworkPort(cfg); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// The properties of Table 12-71 are required ones, those of Table 12-71.3
// count as optional; a port without a BBMD function has none of the BBMD
// properties.
func TestNetworkPortProperties(t *testing.T) {
	cfg := portConfig()
	cfg.Description, cfg.NetworkNumber = "uplink", 7
	np, err := NewNetworkPort(cfg)
	if err != nil {
		t.Fatal(err)
	}
	all, req := np.Properties()
	for _, id := range []bacnet.PropertyIdentifier{
		bacnet.PropertyObjectIdentifier, bacnet.PropertyObjectName, bacnet.PropertyObjectType, bacnet.PropertyStatusFlags, bacnet.PropertyReliability,
		bacnet.PropertyOutOfService, bacnet.PropertyNetworkType, bacnet.PropertyProtocolLevel, bacnet.PropertyChangesPending, bacnet.PropertyPropertyList,
	} {
		if !req[id] {
			t.Errorf("%v is not required", id)
		}
	}
	if len(req) != 10 || len(all) != 21 {
		t.Errorf("%d required of %d", len(req), len(all))
	}
	for id, want := range map[bacnet.PropertyIdentifier]bacnet.ApplicationValue{
		bacnet.PropertyNetworkType:          bacnet.EnumValue(5),
		bacnet.PropertyProtocolLevel:        bacnet.EnumValue(2),
		bacnet.PropertyChangesPending:       bacnet.BoolValue(false),
		bacnet.PropertyNetworkNumber:        bacnet.UnsignedValue(7),
		bacnet.PropertyNetworkNumberQuality: bacnet.EnumValue(3),
		bacnet.PropertyAPDULength:           bacnet.UnsignedValue(1476),
		bacnet.PropertyMACAddress:           octets(10, 0, 1, 1, 0xBA, 0xC0),
		bacnet.PropertyIPAddress:            octets(10, 0, 1, 1),
		bacnet.PropertyIPSubnetMask:         octets(255, 255, 255, 0),
		bacnet.PropertyIPDefaultGateway:     octets(0, 0, 0, 0),
		bacnet.PropertyBACnetIPUDPPort:      bacnet.UnsignedValue(47808),
		bacnet.PropertyBACnetIPMode:         bacnet.EnumValue(0),
	} {
		if got, err := np.ReadProperty(context.Background(), prop(id)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%v: %+v %v", id, got, err)
		}
	}
	if v, err := np.ReadProperty(context.Background(), propAt(bacnet.PropertyIPDNSServer, 1)); err != nil || !reflect.DeepEqual(v, octets(0, 0, 0, 0)) {
		t.Errorf("IP_DNS_Server %+v %v", v, err)
	}
	if _, err := np.ReadProperty(context.Background(), prop(bacnet.PropertyBBMDBroadcastDistributionTable)); !errors.Is(err, ErrUnknownProperty) {
		t.Errorf("table without a BBMD: %v", err)
	}
	if err := np.ActivateChanges(context.Background()); err != nil {
		t.Errorf("nothing pending: %v", err)
	}
	cfg.NetworkNumber = 0
	np, _ = NewNetworkPort(cfg)
	if v, _ := np.ReadProperty(context.Background(), prop(bacnet.PropertyNetworkNumberQuality)); v.Enumerated != 0 {
		t.Errorf("quality of an unknown number: %v", v.Enumerated)
	}
}

type portTest struct {
	*testing.T
	np *NetworkPort
	f  *fakeBBMD
}

func newPortTest(t *testing.T, writable bool) portTest {
	f := &fakeBBMD{bdt: bdtOf(1), accept: true}
	cfg := portConfig()
	cfg.BBMD, cfg.WritableBBMD, cfg.MaxBDTEntries = f, writable, 3
	np, err := NewNetworkPort(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return portTest{t, np, f}
}

func (p portTest) write(ref bacnet.PropertyReference, v bacnet.ApplicationValue) error {
	return p.np.WriteProperty(context.Background(), Write{Property: ref, Value: v})
}

func (p portTest) writeBDT(table []bacnet.BDTEntry) error {
	p.Helper()
	v, err := bacnet.EncodeBDT(table)
	if err != nil {
		p.Fatal(err)
	}
	return p.write(prop(bacnet.PropertyBBMDBroadcastDistributionTable), onWire(p.T, v))
}

func (p portTest) want(pending bool, table []bacnet.BDTEntry, accept bool) {
	p.Helper()
	read := func(id bacnet.PropertyIdentifier) bacnet.ApplicationValue {
		v, err := p.np.ReadProperty(context.Background(), prop(id))
		if err != nil {
			p.Fatal(err)
		}
		return v
	}
	if got := read(bacnet.PropertyChangesPending).Boolean; got != pending {
		p.Fatalf("Changes_Pending %v", got)
	}
	if got, err := bacnet.DecodeBDT(read(bacnet.PropertyBBMDBroadcastDistributionTable)); err != nil || !reflect.DeepEqual(got, table) {
		p.Fatalf("table %+v %v", got, err)
	}
	if got := read(bacnet.PropertyBBMDAcceptFDRegistrations).Boolean; got != accept {
		p.Fatalf("accept %v", got)
	}
}

// Clauses 12.56.15, 12.56.38 and 12.56.39: what is written reads back at
// once and is used after it was activated.
func TestNetworkPortActivation(t *testing.T) {
	p := newPortTest(t, true)
	var changes []Change
	p.np.SetNotifier(func(c Change) { changes = append(changes, c) })
	p.want(false, bdtOf(1), true)
	if v, _ := p.np.ReadProperty(context.Background(), prop(bacnet.PropertyBACnetIPMode)); v.Enumerated != 2 {
		t.Fatalf("mode %v", v.Enumerated)
	}
	if v, _ := p.np.ReadProperty(context.Background(), prop(bacnet.PropertyBBMDForeignDeviceTable)); len(v.Elements) != 1 {
		t.Fatalf("foreign devices %+v", v)
	}
	if err := p.writeBDT(bdtOf(1, 2)); err != nil {
		t.Fatal(err)
	}
	if err := p.write(prop(bacnet.PropertyBBMDAcceptFDRegistrations), bacnet.BoolValue(false)); err != nil {
		t.Fatal(err)
	}
	p.want(true, bdtOf(1, 2), false)
	if p.f.calls != 0 || len(p.f.bdt) != 1 {
		t.Fatal("used before the activation")
	}
	if len(changes) != 2 || len(changes[0].Properties) != 2 {
		t.Fatalf("changes reported %+v", changes)
	}

	p.f.err = errors.New("no")
	if err := p.np.ActivateChanges(context.Background()); err == nil {
		t.Fatal("refusal not returned")
	}
	p.want(true, bdtOf(1, 2), false)
	p.f.err = nil
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.np.ActivateChanges(ended); !errors.Is(err, context.Canceled) || p.f.calls != 1 {
		t.Fatalf("ended context: %v, %d calls", err, p.f.calls)
	}

	if err := p.np.ActivateChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.want(false, bdtOf(1, 2), false)
	if len(p.f.bdt) != 2 || p.f.accept || len(changes) != 3 {
		t.Fatalf("not applied: %+v, %d changes", p.f, len(changes))
	}
	if err := p.writeBDT(nil); err != nil {
		t.Fatal(err)
	}
	p.want(true, []bacnet.BDTEntry{}, false)
}

// A table written while the BBMD takes the one before stays pending.
func TestNetworkPortWriteDuringActivation(t *testing.T) {
	p := newPortTest(t, true)
	if err := p.writeBDT(bdtOf(1, 2)); err != nil {
		t.Fatal(err)
	}
	p.f.during = func() {
		if err := p.writeBDT(bdtOf(3)); err != nil {
			t.Error(err)
		}
	}
	if err := p.np.ActivateChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.want(true, bdtOf(3), true)
	if !reflect.DeepEqual(p.f.bdt, bdtOf(1, 2)) {
		t.Fatalf("in use %+v", p.f.bdt)
	}
}

func TestNetworkPortRefusedWrites(t *testing.T) {
	ro := newPortTest(t, false)
	if err := ro.writeBDT(bdtOf(2)); !errors.Is(err, ErrWriteAccessDenied) {
		t.Fatalf("read-only table: %v", err)
	}
	if err := ro.write(prop(bacnet.PropertyBBMDAcceptFDRegistrations), bacnet.BoolValue(false)); !errors.Is(err, ErrWriteAccessDenied) {
		t.Fatalf("read-only accept: %v", err)
	}
	p := newPortTest(t, true)
	entry := func(change func(*bacnet.BDTEntry)) []bacnet.BDTEntry {
		e := bdtOf(1)
		change(&e[0])
		return e
	}
	for name, tc := range map[string]struct {
		table []bacnet.BDTEntry
		want  error
	}{
		"too many":    {bdtOf(1, 2, 3, 4), ErrNoSpaceToWriteProperty},
		"host name":   {entry(func(e *bacnet.BDTEntry) { e.BBMD.Name = "bbmd" }), ErrValueOutOfRange},
		"port 0":      {entry(func(e *bacnet.BDTEntry) { e.BBMD.Port = 0 }), ErrValueOutOfRange},
		"unspecified": {entry(func(e *bacnet.BDTEntry) { e.BBMD.IP = [4]byte{} }), ErrValueOutOfRange},
		"multicast":   {entry(func(e *bacnet.BDTEntry) { e.BBMD.IP = [4]byte{224, 0, 0, 1} }), ErrValueOutOfRange},
		"broadcast":   {entry(func(e *bacnet.BDTEntry) { e.BBMD.IP = [4]byte{255, 255, 255, 255} }), ErrValueOutOfRange},
		"mask":        {entry(func(e *bacnet.BDTEntry) { e.Mask = [4]byte{0, 255, 0, 0} }), ErrValueOutOfRange},
	} {
		if err := p.writeBDT(tc.table); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	table, accept := prop(bacnet.PropertyBBMDBroadcastDistributionTable), prop(bacnet.PropertyBBMDAcceptFDRegistrations)
	v, _ := bacnet.EncodeBDT(bdtOf(1))
	noMask := bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: onWire(t, v).Elements[:1]}
	for name, tc := range map[string]struct {
		ref  bacnet.PropertyReference
		v    bacnet.ApplicationValue
		want error
	}{
		"table type":   {table, bacnet.UnsignedValue(1), ErrInvalidDataType},
		"no mask":      {table, noMask, ErrValueOutOfRange},
		"table index":  {propAt(bacnet.PropertyBBMDBroadcastDistributionTable, 1), v, ErrNotAnArray},
		"accept type":  {accept, bacnet.UnsignedValue(1), ErrInvalidDataType},
		"accept index": {propAt(bacnet.PropertyBBMDAcceptFDRegistrations, 1), bacnet.BoolValue(true), ErrNotAnArray},
		"FDT":          {prop(bacnet.PropertyBBMDForeignDeviceTable), bacnet.EncodeFDT(nil), ErrWriteAccessDenied},
		"IP address":   {prop(bacnet.PropertyIPAddress), octets(1, 2, 3, 4), ErrWriteAccessDenied},
	} {
		if err := p.write(tc.ref, tc.v); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	p.want(false, bdtOf(1), true)
}

// A change of one property leaves the other as the application has it, also
// when it changed after the write.
func TestNetworkPortKeepsTheOtherProperty(t *testing.T) {
	p := newPortTest(t, true)
	if err := p.write(prop(bacnet.PropertyBBMDAcceptFDRegistrations), bacnet.BoolValue(false)); err != nil {
		t.Fatal(err)
	}
	p.f.bdt = bdtOf(1, 2)
	p.want(true, bdtOf(1, 2), false)
	if err := p.np.ActivateChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.want(false, bdtOf(1, 2), false)
	if err := p.writeBDT(bdtOf(3)); err != nil {
		t.Fatal(err)
	}
	p.f.accept = true
	if err := p.np.ActivateChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.want(false, bdtOf(3), true)
}

func TestNetworkPortDiscardChanges(t *testing.T) {
	p := newPortTest(t, true)
	if p.np.DiscardChanges() {
		t.Fatal("nothing was pending")
	}
	if err := p.writeBDT(bdtOf(2)); err != nil {
		t.Fatal(err)
	}
	if !p.np.DiscardChanges() {
		t.Fatal("a change was pending")
	}
	p.want(false, bdtOf(1), true)
	if err := p.np.ActivateChanges(context.Background()); err != nil || p.f.calls != 0 {
		t.Fatalf("%v, %d calls", err, p.f.calls)
	}
}

// An activation that hangs holds the next one only until its context ends.
func TestNetworkPortActivationWaitIsBounded(t *testing.T) {
	p := newPortTest(t, true)
	if err := p.writeBDT(bdtOf(2)); err != nil {
		t.Fatal(err)
	}
	p.f.during = func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		if err := p.np.ActivateChanges(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("second activation: %v", err)
		}
	}
	if err := p.np.ActivateChanges(context.Background()); err != nil || p.f.calls != 1 {
		t.Fatalf("%v, %d calls", err, p.f.calls)
	}
}

// What is written during an activation stays pending, and nothing else does.
func TestNetworkPortOtherPropertyDuringActivation(t *testing.T) {
	p := newPortTest(t, true)
	if err := p.writeBDT(bdtOf(1, 2)); err != nil {
		t.Fatal(err)
	}
	p.f.during = func() {
		if err := p.write(prop(bacnet.PropertyBBMDAcceptFDRegistrations), bacnet.BoolValue(false)); err != nil {
			t.Error(err)
		}
	}
	if err := p.np.ActivateChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.f.during = nil
	p.f.bdt = bdtOf(3) // by the application
	p.want(true, bdtOf(3), false)
	if err := p.np.ActivateChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.want(false, bdtOf(3), false)
}

// A discard that comes too late for an activation: the change is in use, and
// that is notified after it is.
func TestNetworkPortDiscardDuringActivation(t *testing.T) {
	p := newPortTest(t, true)
	if err := p.writeBDT(bdtOf(2)); err != nil {
		t.Fatal(err)
	}
	var seen [][]bacnet.BDTEntry
	p.f.during = func() {
		p.np.SetNotifier(func(Change) { seen = append(seen, p.f.bdt) })
		p.np.DiscardChanges()
	}
	if err := p.np.ActivateChanges(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.want(false, bdtOf(2), true)
	if len(seen) != 2 || !reflect.DeepEqual(seen[1], bdtOf(2)) {
		t.Fatalf("notified with %+v in use", seen)
	}
}

// The notifier is called when the activation is over.
func TestNetworkPortNotifierMayActivate(t *testing.T) {
	p := newPortTest(t, true)
	if err := p.writeBDT(bdtOf(2)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p.np.SetNotifier(func(Change) {
		if err := p.np.ActivateChanges(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := p.np.ActivateChanges(ctx); err != nil || p.f.calls != 1 {
		t.Fatalf("%v, %d calls", err, p.f.calls)
	}
}
