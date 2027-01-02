// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/service"
)

func TestReadRangeAllRejectsByTime(t *testing.T) {
	c := &Client{}
	_, err := c.ReadRangeAll(context.Background(), Target{}, service.ReadRangeRequest{
		Object:   bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeTrendLog, Instance: 1},
		Property: bacnet.PropertyReference{Identifier: bacnet.PropertyLogBuffer},
		By:       service.ReadRangeByTime,
	}, ReadRangePageOptions{})
	if err == nil {
		t.Fatal("expected unsupported")
	}
}

// A page without items is the end of the list, unless the device says that
// more items follow: then the result is Partial.
func TestReadRangeAllEmptyPage(t *testing.T) {
	for _, more := range []bool{false, true} {
		env := newVirtualPair(t)
		obj := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeTrendLog, Instance: 1}
		prop := bacnet.PropertyReference{Identifier: bacnet.PropertyLogBuffer}
		go serveComplexACK(t.Context(), env.PeerTr, env.Local, func(uint8) ([]byte, error) {
			return service.EncodeReadRangeACK(service.ReadRangeACK{Object: obj, Property: prop, ResultFlags: service.EncodeResultFlags(false, false, more)})
		})
		got, err := env.Client.ReadRangeAll(t.Context(), env.Target, service.ReadRangeRequest{
			Object: obj, Property: prop, By: service.ReadRangeByPosition, ReferenceIndex: 5, Count: 10,
		}, ReadRangePageOptions{})
		if err != nil || got.Partial != more || (got.StoppedReason == "empty page") != more || len(got.Pages) != 1 {
			t.Fatalf("more %v: %v %+v", more, err, got)
		}
	}
}
