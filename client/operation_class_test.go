// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
)

// InvokeConfirmed needs the operation class of the service, as the typed
// helpers do: without the opt-in every service of a gated class fails
// before an invoke ID is taken or anything is sent, also when it is listed;
// with it, and for every other service, one request is sent.
func TestInvokeConfirmedNeedsOperationClass(t *testing.T) {
	refusals := map[OperationClass]error{
		OperationDeviceManagement:  bacnet.ErrDeviceManagementDisabled,
		OperationNetworkManagement: ErrNetworkManagementDisabled,
	}
	invoke := func(t *testing.T, choice uint8, opts ...Option) (sent []apdu.PDU, err error) {
		synctest.Test(t, func(t *testing.T) {
			env := bubblePair(t, opts...)
			_, err = env.Client.InvokeConfirmed(context.Background(), env.Target, choice, nil, ConfirmedInvokeOptions{})
			sent = sentAPDUs(t, env.ClientTr, 0)
			env.Client.tx.mu.Lock()
			defer env.Client.tx.mu.Unlock()
			if len(sent) == 0 && (env.Client.tx.nextID != 0 || len(env.Client.tx.reserved) != 0) {
				t.Errorf("service %d: an invoke ID was taken", choice)
			}
		})
		return sent, err
	}
	requireSent := func(t *testing.T, choice uint8, sent []apdu.PDU, err error) {
		t.Helper()
		if !errors.Is(err, bacnet.ErrTimeout) || len(sent) != 1 || sent[0].ConfirmedRequest == nil || sent[0].ConfirmedRequest.ServiceChoice != choice {
			t.Errorf("service %d: %v, sent %+v; want one request and a timeout", choice, err, sent)
		}
	}
	gated := 0
	for i := range 256 {
		choice := uint8(i)
		policy, _ := ConfirmedServicePolicyFor(choice)
		refusal := refusals[policy.OperationClass]
		if refusal == nil {
			sent, err := invoke(t, choice)
			requireSent(t, choice, sent, err)
			continue
		}
		gated++
		for _, opts := range [][]Option{nil, {WithAllowedConfirmedServices(choice)}} {
			if sent, err := invoke(t, choice, opts...); !errors.Is(err, refusal) || len(sent) != 0 {
				t.Errorf("service %d without the opt-in: %v, sent %+v; want %v and nothing sent", choice, err, sent, refusal)
			}
		}
		sent, err := invoke(t, choice, WithDeviceManagementEnabled(DeviceManagementConfirm), WithNetworkManagementEnabled(NetworkManagementConfirm))
		requireSent(t, choice, sent, err)
	}
	if gated < 2 {
		t.Fatalf("%d gated services, want DeviceCommunicationControl and ReinitializeDevice at least", gated)
	}
}
