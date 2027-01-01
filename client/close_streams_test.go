// SPDX-License-Identifier: MIT

package client

import (
	"errors"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/bip"
	"github.com/otfabric/go-bacnet/internal/virtual"
	"github.com/otfabric/go-bacnet/service"
)

// Close ends the open event and audit streams: what was queued is still
// read, then the Closed event, then the channel is closed. A stream opened
// afterwards has ended already.
func TestCloseEndsStreams(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := bubblePair(t)
		// read collects a stream's events; it reports false when the
		// stream has not ended.
		read := func() (events, audits int, ended bool) {
			es, as := env.Client.OpenEventStream(4), env.Client.OpenAuditStream(4)
			env.Client.deliverEventNotification(service.EventNotification{}, false, packetSource{})
			env.Client.deliverAuditNotification(service.AuditNotification{}, false)
			if err := env.Client.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				var last EventStreamEvent
				for last = range es.Events() {
					events++
				}
				var lastAudit AuditStreamEvent
				for lastAudit = range as.Events() {
					audits++
				}
				if !last.Closed || !lastAudit.Closed {
					t.Errorf("last events %+v, %+v: not Closed", last, lastAudit)
				}
			}()
			synctest.Wait()
			select {
			case <-done:
				return events, audits, true
			default:
				es.Close()
				as.Close()
				<-done
				return 0, 0, false
			}
		}
		if e, a, ended := read(); !ended || e != 2 || a != 2 {
			t.Errorf("open at Close: ended %v, %d events and %d audits, want 2 and 2", ended, e, a)
		}
		if e, a, ended := read(); !ended || e != 1 || a != 1 {
			t.Errorf("opened after Close: ended %v, %d events and %d audits, want 1 and 1", ended, e, a)
		}
	})
}

// A call of Close while another closes the client returns with it, not
// before the transport is closed.
func TestConcurrentCloseWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		tr := AdaptVirtual(virtual.New(bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808")), nil, 8))
		c, err := New(WithTransport(stuckTransport{tr, gate}), WithCloseTimeout(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(time.Second, func() { close(gate) })
		first := make(chan error, 1)
		go func() { first <- c.Close() }()
		synctest.Wait()
		start := time.Now()
		if err := c.Close(); err != nil {
			t.Errorf("second Close: %v", err)
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("second Close returned after %v, want 1s", d)
		}
		if err := <-first; !errors.Is(err, errTransportClose) {
			t.Errorf("first Close: %v", err)
		}
		if err := c.Close(); err != nil {
			t.Errorf("Close of a closed client: %v", err)
		}
	})
}

// reentrantTransport is a transport whose Close closes the client.
type reentrantTransport struct {
	Transport
	close func() error
}

func (r *reentrantTransport) Close() error { return errors.Join(r.close(), r.Transport.Close()) }

// A Close called from the transport's Close, or from a callback, while
// another call closes the client does not wait for that call, which waits
// for it.
func TestNestedCloseDoesNotWait(t *testing.T) {
	t.Run("transport", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			tr := &reentrantTransport{Transport: AdaptVirtual(virtual.New(bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808")), nil, 8))}
			c, err := New(WithTransport(tr))
			if err != nil {
				t.Fatal(err)
			}
			tr.close = c.Close
			start := time.Now()
			if err := c.Close(); err != nil || time.Since(start) != 0 {
				t.Fatalf("Close: %v after %v", err, time.Since(start))
			}
		})
	})
	t.Run("callback", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			gate, tGate := make(chan struct{}), make(chan struct{})
			entered, nested := make(chan struct{}), make(chan time.Duration, 1)
			var c *Client
			tr := AdaptVirtual(virtual.New(bip.NewEndpoint(netip.MustParseAddrPort("10.0.0.1:47808")), nil, 8))
			c, err := New(WithTransport(stuckTransport{tr, tGate}), WithEventNotificationHandler(func(EventNotificationDelivery) {
				close(entered)
				<-gate
				start := time.Now()
				_ = c.Close()
				nested <- time.Since(start)
			}))
			if err != nil {
				t.Fatal(err)
			}
			c.deliverEventNotification(service.EventNotification{}, false, packetSource{})
			<-entered
			closed := make(chan struct{})
			go func() { _ = c.Close(); close(closed) }()
			synctest.Wait()
			close(gate)
			time.AfterFunc(time.Second, func() { close(tGate) })
			if d := <-nested; d != 0 {
				t.Errorf("Close called from the handler returned after %v, want at once", d)
			}
			<-closed
		})
	})
}
