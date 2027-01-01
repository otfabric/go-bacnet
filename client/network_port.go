// SPDX-License-Identifier: MIT

package client

import (
	"context"

	"github.com/otfabric/go-bacnet"
)

// ReadNetworkPortBDT reads the BBMD_Broadcast_Distribution_Table of a Network
// Port object, the way ANSI/ASHRAE 135-2024 has a BBMD configured (J.4.4).
// While changes are pending it is the table last written, not the one in use
// (clause 12.56.38): ReadBroadcastDistributionTable reads that one. port is
// the identifier of the object, of type network-port.
func (c *Client) ReadNetworkPortBDT(ctx context.Context, target Target, port bacnet.ObjectIdentifier) ([]bacnet.BDTEntry, error) {
	v, err := c.ReadProperty(ctx, target, port, bacnet.PropertyReference{Identifier: bacnet.PropertyBBMDBroadcastDistributionTable})
	if err != nil {
		return nil, err
	}
	return bacnet.DecodeBDT(v)
}

// WriteNetworkPortBDT writes the whole BBMD_Broadcast_Distribution_Table of a
// Network Port object. Requires WithNetworkManagementEnabled, as
// WriteBroadcastDistributionTable does, which BBMDs of 135-2024 refuse.
//
// The table need not be in use when it returns nil: a device sets
// Changes_Pending, and applies all pending changes of its ports when it gets
// a ReinitializeDevice with service.ReinitializedActivateChanges (clauses
// 12.56.15 and 12.56.38). Send that with Client.ReinitializeDevice, which has
// its own opt-in. bacnet-stack uses the table at once all the same. Read the
// table first and keep the entries that are to stay, normally that of the
// BBMD itself among them.
func (c *Client) WriteNetworkPortBDT(ctx context.Context, target Target, port bacnet.ObjectIdentifier, entries []bacnet.BDTEntry) error {
	if !c.cfg.networkManagementEnabled {
		return ErrNetworkManagementDisabled
	}
	v, err := bacnet.EncodeBDT(entries)
	if err != nil {
		return err
	}
	return c.WriteProperty(ctx, target, port, bacnet.PropertyReference{Identifier: bacnet.PropertyBBMDBroadcastDistributionTable}, v, nil)
}
