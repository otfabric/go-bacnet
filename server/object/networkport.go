// SPDX-License-Identifier: MIT

package object

import (
	"context"
	"errors"
	"net/netip"
	"sync"

	"github.com/otfabric/go-bacnet"
)

// Values of a Network Port object for B/IP over IPv4 (ANSI/ASHRAE 135-2024,
// clauses 12.56 and 21).
const (
	networkTypeIPv4          uint32 = 5
	protocolLevelApplication uint32 = 2
	networkQualityUnknown    uint32 = 0
	networkQualityConfigured uint32 = 3
	ipModeNormal             uint32 = 0
	ipModeBBMD               uint32 = 2
)

// PortBBMD is the BBMD function of a network port: what the BBMD properties
// of a NetworkPort show and configure. bbmd.Port implements it. Its methods
// run without a lock of the object, as the functions of Property do. All but
// Configure answer at once, from memory.
type PortBBMD interface {
	// BDT returns the Broadcast Distribution Table in use.
	BDT() []bacnet.BDTEntry
	// FDT returns the Foreign Device Table.
	FDT() []bacnet.FDTEntry
	// AcceptsRegistrations reports whether foreign devices may register.
	AcceptsRegistrations() bool
	// Configure replaces the Broadcast Distribution Table and sets whether
	// foreign devices may register, both or, when it returns an error,
	// neither. ctx ends with the request that activates the change: after
	// that its answer no longer reaches the client.
	Configure(ctx context.Context, bdt []bacnet.BDTEntry, acceptRegistrations bool) error
}

// NetworkPortConfig configures a Network Port object.
type NetworkPortConfig struct {
	Instance    uint32
	Name        string
	Description string
	// Address is the B/IP address of the port.
	Address netip.AddrPort
	// SubnetMask, DefaultGateway and DNSServers are IP_Subnet_Mask,
	// IP_Default_Gateway and IP_DNS_Server. No DNS server is one entry
	// 0.0.0.0 (clause 12.56.31).
	SubnetMask     [4]byte
	DefaultGateway [4]byte
	DNSServers     [][4]byte
	// NetworkNumber is the configured number of the network, zero when it
	// is not known.
	NetworkNumber uint16
	// APDULength is APDU_Length (default 1476).
	APDULength uint32
	// BBMD is the BBMD function of the port. nil: the port has none
	// (BACnet_IP_Mode NORMAL).
	BBMD PortBBMD
	// WritableBBMD lets clients write BBMD_Broadcast_Distribution_Table and
	// BBMD_Accept_FD_Registrations. Clause 12.56.38 and 12.56.39 require
	// them writable on a BBMD; they are read-only unless this is set,
	// because whoever writes them decides where the broadcasts of the
	// network are sent. BACnet/IP authenticates nobody: restrict the writes
	// with an authorizer. A password (server.WithPassword) guards only the
	// activation, and whoever has it activates what anybody wrote.
	WritableBBMD bool
	// MaxBDTEntries bounds the table a client writes (default 128).
	MaxBDTEntries int
}

// NetworkPort is a Network Port object (clause 12.56) for a B/IP port over
// IPv4. Of its configuration only that of the BBMD can be written
// (NetworkPortConfig.WritableBBMD): a write sets Changes_Pending, is what the
// property reads from then on, and takes effect with ActivateChanges, which
// the server calls for ReinitializeDevice with ACTIVATE_CHANGES or WARMSTART.
// A table written is kept in memory only: an application that wants it after
// a restart stores it in its PortBBMD.
type NetworkPort struct {
	*Base
	bbmd PortBBMD
	max  int

	activating chan struct{} // holds one value: one activation at a time

	pmu     sync.Mutex
	pending *portChanges // nil: no changes pending
}

// portChanges are the values written and not active, nil for a property that
// was not written. A portChanges is replaced and never changed.
type portChanges struct {
	bdt    *[]bacnet.BDTEntry
	accept *bool
}

// NewNetworkPort returns a Network Port object.
func NewNetworkPort(cfg NetworkPortConfig) (*NetworkPort, error) {
	addr := cfg.Address.Addr()
	switch {
	case cfg.Instance >= bacnet.MaxObjectInstance:
		return nil, errorf("instance %d out of range", cfg.Instance)
	case cfg.Name == "":
		return nil, errorf("object name required")
	case !addr.Is4() || addr.IsUnspecified() || cfg.Address.Port() == 0:
		return nil, errorf("address %v is not that of an IPv4 port", cfg.Address)
	case cfg.NetworkNumber == 0xFFFF:
		return nil, errorf("network number %d out of range", cfg.NetworkNumber)
	case !contiguous(cfg.SubnetMask):
		return nil, errorf("subnet mask %v is not contiguous", cfg.SubnetMask)
	case cfg.WritableBBMD && cfg.BBMD == nil:
		return nil, errorf("WritableBBMD without a BBMD")
	}
	if cfg.APDULength == 0 {
		cfg.APDULength = 1476
	}
	if cfg.MaxBDTEntries <= 0 {
		cfg.MaxBDTEntries = 128
	}
	if len(cfg.DNSServers) == 0 {
		cfg.DNSServers = [][4]byte{{}}
	}
	np := &NetworkPort{
		Base: NewBase(bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeNetworkPort, Instance: cfg.Instance}, cfg.Name),
		bbmd: cfg.BBMD, max: cfg.MaxBDTEntries, activating: make(chan struct{}, 1),
	}
	quality := networkQualityConfigured
	if cfg.NetworkNumber == 0 {
		quality = networkQualityUnknown
	}
	mode := ipModeNormal
	if cfg.BBMD != nil {
		mode = ipModeBBMD
	}
	ip, port := addr.As4(), cfg.Address.Port()
	dns := make([]bacnet.Element, len(cfg.DNSServers))
	for i, d := range cfg.DNSServers {
		dns[i] = bacnet.Element{Value: octets(d[:]...)}
	}
	if cfg.Description != "" {
		np.define(bacnet.PropertyDescription, &Property{Value: charString(cfg.Description)})
	}
	// Table 12-71: what every Network Port object has.
	np.define(bacnet.PropertyStatusFlags, &Property{Required: true, Value: statusFlags(false, false, false, false)})
	np.define(bacnet.PropertyReliability, &Property{Required: true, Value: bacnet.EnumValue(0)})
	np.define(bacnet.PropertyOutOfService, &Property{Required: true, Value: bacnet.BoolValue(false)})
	np.define(bacnet.PropertyNetworkType, &Property{Required: true, Value: bacnet.EnumValue(networkTypeIPv4)})
	np.define(bacnet.PropertyProtocolLevel, &Property{Required: true, Value: bacnet.EnumValue(protocolLevelApplication)})
	np.Define(bacnet.PropertyChangesPending, &Property{Required: true, Get: func() bacnet.ApplicationValue {
		return bacnet.BoolValue(np.changes() != nil)
	}})
	// Table 12-71.3: what one for IPv4 has besides. For ReadPropertyMultiple
	// REQUIRED and OPTIONAL these count as optional (Table 12-71).
	for _, p := range []struct {
		id bacnet.PropertyIdentifier
		v  bacnet.ApplicationValue
	}{
		{bacnet.PropertyNetworkNumber, bacnet.UnsignedValue(uint64(cfg.NetworkNumber))},
		{bacnet.PropertyNetworkNumberQuality, bacnet.EnumValue(quality)},
		{bacnet.PropertyAPDULength, bacnet.UnsignedValue(uint64(cfg.APDULength))},
		{bacnet.PropertyMACAddress, octets(ip[0], ip[1], ip[2], ip[3], byte(port>>8), byte(port))},
		{bacnet.PropertyBACnetIPMode, bacnet.EnumValue(mode)},
		{bacnet.PropertyBACnetIPUDPPort, bacnet.UnsignedValue(uint64(port))},
		{bacnet.PropertyIPAddress, octets(ip[:]...)},
		{bacnet.PropertyIPSubnetMask, octets(cfg.SubnetMask[:]...)},
		{bacnet.PropertyIPDefaultGateway, octets(cfg.DefaultGateway[:]...)},
	} {
		np.define(p.id, &Property{Value: p.v})
	}
	np.define(bacnet.PropertyIPDNSServer, &Property{Array: true, Value: bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: dns}})
	if cfg.BBMD != nil {
		// Defined as the application's: the BBMD may run the
		// application's code.
		np.Define(bacnet.PropertyBBMDBroadcastDistributionTable, &Property{Writable: cfg.WritableBBMD, Get: np.bdt, Set: np.writeBDT})
		np.Define(bacnet.PropertyBBMDAcceptFDRegistrations, &Property{Writable: cfg.WritableBBMD, Get: np.accept, Set: np.writeAccept})
		np.Define(bacnet.PropertyBBMDForeignDeviceTable, &Property{Get: func() bacnet.ApplicationValue { return bacnet.EncodeFDT(np.bbmd.FDT()) }})
	}
	return np, nil
}

func octets(b ...byte) bacnet.ApplicationValue {
	return bacnet.ApplicationValue{Kind: bacnet.ValueOctetString, OctetString: append([]byte(nil), b...)}
}

// contiguous reports whether m is ones followed by zeros.
func contiguous(m [4]byte) bool {
	inv := ^(uint32(m[0])<<24 | uint32(m[1])<<16 | uint32(m[2])<<8 | uint32(m[3]))
	return inv&(inv+1) == 0
}

// changes returns the pending changes, nil when there are none.
func (np *NetworkPort) changes() *portChanges {
	np.pmu.Lock()
	defer np.pmu.Unlock()
	return np.pending
}

// bdt is BBMD_Broadcast_Distribution_Table: the last value written while it
// is pending, the table in use otherwise (clause 12.56.38).
func (np *NetworkPort) bdt() bacnet.ApplicationValue {
	table := []bacnet.BDTEntry(nil)
	if c := np.changes(); c != nil && c.bdt != nil {
		table = *c.bdt
	} else {
		table = np.bbmd.BDT()
	}
	v, err := bacnet.EncodeBDT(table)
	if err != nil {
		return bacnet.ApplicationValue{Kind: bacnet.ValueConstructed}
	}
	return v
}

func (np *NetworkPort) accept() bacnet.ApplicationValue {
	if c := np.changes(); c != nil && c.accept != nil {
		return bacnet.BoolValue(*c.accept)
	}
	return bacnet.BoolValue(np.bbmd.AcceptsRegistrations())
}

func (np *NetworkPort) writeBDT(w Write) ([]bacnet.PropertyIdentifier, error) {
	if w.Property.ArrayIndex != nil {
		return nil, ErrNotAnArray
	}
	table, err := bacnet.DecodeBDT(w.Value)
	switch {
	case errors.Is(err, bacnet.ErrUnsupported):
		return nil, ErrValueOutOfRange
	case err != nil:
		return nil, ErrInvalidDataType
	case len(table) > np.max:
		return nil, ErrNoSpaceToWriteProperty
	}
	for _, e := range table {
		// A host name is not resolved here, and is refused rather than
		// accepted without effect.
		ip := netip.AddrFrom4(e.BBMD.IP)
		if e.BBMD.Name != "" || e.BBMD.Port == 0 || ip.IsUnspecified() || ip.IsMulticast() || e.BBMD.IP[0] >= 240 || !contiguous(e.Mask) {
			return nil, ErrValueOutOfRange
		}
	}
	np.change(func(c *portChanges) { c.bdt = &table })
	return []bacnet.PropertyIdentifier{w.Property.Identifier, bacnet.PropertyChangesPending}, nil
}

func (np *NetworkPort) writeAccept(w Write) ([]bacnet.PropertyIdentifier, error) {
	if w.Property.ArrayIndex != nil {
		return nil, ErrNotAnArray
	}
	if w.Value.Kind != bacnet.ValueBoolean {
		return nil, ErrInvalidDataType
	}
	np.change(func(c *portChanges) { c.accept = &w.Value.Boolean })
	return []bacnet.PropertyIdentifier{w.Property.Identifier, bacnet.PropertyChangesPending}, nil
}

// change adds one change to the pending ones.
func (np *NetworkPort) change(fn func(*portChanges)) {
	np.pmu.Lock()
	defer np.pmu.Unlock()
	next := portChanges{}
	if np.pending != nil {
		next = *np.pending
	}
	fn(&next)
	np.pending = &next
}

// ActivateChanges implements ChangesActivator: it gives the pending changes
// to the BBMD, with what is in use for a property that was not written (what
// the application configures in the BBMD between that read and the change is
// replaced). They stay pending when it refuses them, and so does a change
// written meanwhile. It waits for an activation in progress until ctx ends.
func (np *NetworkPort) ActivateChanges(ctx context.Context) error {
	changed, err := np.activate(ctx)
	if changed {
		np.Update(bbmdProperties)
	}
	return err
}

// bbmdProperties are what an activation or a discard can change.
func bbmdProperties() []bacnet.PropertyIdentifier {
	return []bacnet.PropertyIdentifier{bacnet.PropertyChangesPending, bacnet.PropertyBBMDBroadcastDistributionTable, bacnet.PropertyBBMDAcceptFDRegistrations}
}

// activate reports whether the BBMD took a change.
func (np *NetworkPort) activate(ctx context.Context) (bool, error) {
	select {
	case np.activating <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-np.activating }()
	c := np.changes()
	if c == nil {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var table []bacnet.BDTEntry
	if c.bdt != nil {
		table = append(table, *c.bdt...)
	} else {
		table = np.bbmd.BDT()
	}
	accept := false
	if c.accept != nil {
		accept = *c.accept
	} else {
		accept = np.bbmd.AcceptsRegistrations()
	}
	if err := np.bbmd.Configure(ctx, table, accept); err != nil {
		return false, err
	}
	np.pmu.Lock()
	defer np.pmu.Unlock()
	if np.pending != nil {
		// What was written meanwhile stays, property by property.
		left := *np.pending
		if left.bdt == c.bdt {
			left.bdt = nil
		}
		if left.accept == c.accept {
			left.accept = nil
		}
		np.pending = nil
		if left != (portChanges{}) {
			np.pending = &left
		}
	}
	return true, nil
}

// DiscardChanges drops the pending changes, so that the properties read what
// is in use again, and reports whether there were any. Changes that an
// activation in progress took already are not undone: read the properties
// again when one may be running.
func (np *NetworkPort) DiscardChanges() bool {
	np.pmu.Lock()
	had := np.pending != nil
	np.pending = nil
	np.pmu.Unlock()
	if had {
		np.Update(bbmdProperties)
	}
	return had
}

// ChangesActivator is implemented by objects whose written configuration
// takes effect only when it is activated: the server calls ActivateChanges
// for ReinitializeDevice with ACTIVATE_CHANGES or WARMSTART, after the
// Reinitialize hook, if any, accepted it. It may run application code, and
// does nothing when no change is pending.
type ChangesActivator interface {
	ActivateChanges(ctx context.Context) error
}
