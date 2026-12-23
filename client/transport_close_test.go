// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/virtual"
)

// stuckTransport is a transport whose Close waits for gate first.
type stuckTransport struct {
	Transport
	gate chan struct{}
}

func (s stuckTransport) Close() error {
	<-s.gate
	return errors.Join(s.Transport.Close(), errTransportClose)
}

var errTransportClose = errors.New("the transport's own error")

// Close waits for the transport's Close within the close timeout. One that
// does not return is abandoned, and Close says so; one that does gives
// Close its error.
func TestCloseBoundsTheTransportsClose(t *testing.T) {
	for _, returns := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			gate := make(chan struct{})
			tr := AdaptVirtual(virtual.New(bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808")), nil, 8))
			c, err := New(WithTransport(stuckTransport{tr, gate}), WithCloseTimeout(2*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if returns {
				time.AfterFunc(time.Second, func() { close(gate) })
			}
			start := time.Now()
			done := make(chan error, 1)
			go func() { done <- c.Close() }()
			select {
			case err = <-done:
			case <-time.After(time.Hour):
				t.Errorf("Close has not returned after an hour")
				close(gate)
				t.Logf("Close once released: %v", <-done)
				return
			}
			took, a := time.Since(start), c.Abandoned()
			if returns {
				if took != time.Second || !errors.Is(err, errTransportClose) || a.Total != 0 {
					t.Fatalf("Close: %v after %v, abandoned %+v", err, took, a)
				}
				return
			}
			if took != 2*time.Second || !errors.Is(err, context.DeadlineExceeded) || a.Running != 1 {
				t.Fatalf("Close: %v after %v, abandoned %+v", err, took, a)
			}
			close(gate)
			synctest.Wait()
			if a := c.Abandoned(); a.Running != 0 {
				t.Fatalf("abandoned %+v once it returned", a)
			}
		})
	}
}
