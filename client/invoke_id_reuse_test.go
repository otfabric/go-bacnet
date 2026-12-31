// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
)

// The raw call repeats only a request that its policy says is safe to repeat,
// whatever WithTransactionOptions and the options say: RetransmitEnabled is
// the zero value, so it is no proof that the caller chose it.
func TestInvokeConfirmedRepeatsOnlyWhatIsSafe(t *testing.T) {
	const read, write = apdu.ServiceReadProperty, apdu.ServiceWriteProperty
	for _, tc := range []struct {
		name    string
		service uint8
		opts    ConfirmedInvokeOptions
		want    int
	}{
		{"read", read, ConfirmedInvokeOptions{}, 4},
		{"read, disabled", read, ConfirmedInvokeOptions{Retransmit: RetransmitDisabled}, 1},
		{"read, side-effecting", read, ConfirmedInvokeOptions{SideEffecting: true}, 1},
		{"write", write, ConfirmedInvokeOptions{}, 1},
		{"write, enabled", write, ConfirmedInvokeOptions{Retransmit: RetransmitEnabled}, 1},
		{"no policy", unregisteredService, ConfirmedInvokeOptions{}, 1},
		{"no policy, side-effecting", unregisteredService, ConfirmedInvokeOptions{SideEffecting: true}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := bubblePair(t, WithTransactionOptions(time.Second, 3, time.Second))
				_, err := env.Client.InvokeConfirmed(context.Background(), env.Target, tc.service, []byte{1}, tc.opts)
				if !errors.Is(err, bacnet.ErrTimeout) {
					t.Errorf("got %v, want ErrTimeout", err)
				}
				if n := len(env.ClientTr.Outbox()); n != tc.want {
					t.Errorf("sent %d times, want %d", n, tc.want)
				}
			})
		})
	}
}

// The numbers of the policies stay as they were in v0.27.0: an application
// can have stored them.
func TestRetransmitPolicyNumbers(t *testing.T) {
	if RetransmitEnabled != 0 || RetransmitDisabled != 1 {
		t.Fatalf("enabled %d, disabled %d", RetransmitEnabled, RetransmitDisabled)
	}
}

// failAfterSend is a transport that sends each datagram and, while fail is
// set, reports an error for it.
type failAfterSend struct {
	Transport
	fail bool
}

func (f *failAfterSend) Send(ctx context.Context, p OutboundPacket) error {
	err := f.Transport.Send(ctx, p)
	if f.fail {
		return errors.New("send failed")
	}
	return err
}

// A Send that failed may have sent the request, so its answer may still
// arrive: the invoke ID is held back as after a timeout, and the answer does
// not complete the next write.
func TestInvokeIDHeldAfterSendError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var tr *failAfterSend
		env := bubblePair(t, func(c *config) {
			tr = &failAfterSend{Transport: c.transport}
			c.transport = tr
		})
		c := env.Client
		c.tx.mu.Lock()
		for i := 1; i < 256; i++ { // ID 0 is the only one free
			c.tx.quarantine[uint8(i)] = time.Now().Add(time.Hour)
		}
		c.tx.mu.Unlock()
		write := func(o bacnet.ObjectIdentifier) error {
			return c.WriteProperty(context.Background(), env.Target, o, contractProperty, bacnet.RealValue(1), nil)
		}
		tr.fail = true
		requireOutcomeUnknown(t, write(contractObject), "WriteProperty", nil)
		tr.fail = false
		other := contractObject
		other.Instance++
		errCh := make(chan error, 1)
		go func() { errCh <- write(other) }()
		time.Sleep(time.Millisecond)
		synctest.Wait()
		injectUnicastNPDU(t, env.ClientTr, env.Peer, time.Now(),
			apdu.AppendSimpleACK(nil, apdu.SimpleACK{InvokeID: 0, ServiceChoice: apdu.ServiceWriteProperty}))
		if err := <-errCh; !errors.Is(err, bacnet.ErrTimeout) {
			t.Errorf("the write that was not answered returned %v", err)
		}
		if n := len(env.ClientTr.Outbox()); n != 2 {
			t.Errorf("%d requests sent, want 2", n)
		}
	})
}
