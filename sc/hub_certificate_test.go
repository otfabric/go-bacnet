// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"errors"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/internal/sctest"
)

// certHub runs f with a hub that connects at most limit nodes with one
// certificate, and the TLS configurations of two certificates of its CA.
func certHub(t *testing.T, limit int, set func(*HubConfig), f func(l *pipeListener, h *Hub, obs *facts, one, two *tls.Config)) {
	synctest.Test(t, func(t *testing.T) {
		p := newPKI(t)
		l := newPipeListener()
		var obs facts
		cfg := hubConfig(p, l, &obs)
		cfg.MaxConnectionsPerCertificate = limit
		if set != nil {
			set(&cfg)
		}
		h := mustHub(t, cfg)
		defer func() { _ = h.Close() }()
		other := p
		other.node = sctest.MustIssue(sctest.Template{Name: "other node"}, &p.ca)
		one, _ := testTLS(p.nodeTLS())
		two, _ := testTLS(other.nodeTLS())
		f(l, h, &obs, one, two)
	})
}

func certVMAC(i byte) VMAC { return VMAC{0x52, 0, 0, 0, 0, i} }

// connectNode connects node i with the certificate of cfg and answers for it.
func connectNode(t *testing.T, l *pipeListener, cfg *tls.Config, i byte) *sctest.Conn {
	t.Helper()
	n, _ := joinWith(t, l, cfg, certVMAC(i), uuidN(i))
	respond(n.c)
	return n.c
}

// request opens a connection for node i without waiting for an answer.
func request(t *testing.T, l *pipeListener, cfg *tls.Config, i byte) *sctest.Conn {
	t.Helper()
	c, err := l.dial(cfg, SubprotocolHub)
	if err != nil {
		t.Fatal(err)
	}
	write(t, c, connectRequest(certVMAC(i), uuidN(i)))
	synctest.Wait()
	return c
}

func ended(c *sctest.Conn) bool {
	select {
	case <-c.Closed():
		return true
	default:
		return false
	}
}

func wantConnected(t *testing.T, h *Hub, n int) {
	t.Helper()
	synctest.Wait()
	if got := len(h.Connections()); got != n {
		t.Errorf("%d connections, want %d", got, n)
	}
}

func overCertificate(obs *facts) (n int) {
	for _, f := range obs.of(FactLimit) {
		if errors.Is(f.Err, ErrTooManyPerCertificate) {
			n++
		}
	}
	return n
}

// The limit counts each certificate apart: one more node with a certificate
// at its limit is closed without an answer, another certificate connects,
// and a place is free again once a connection ended.
func TestHubCertificateLimit(t *testing.T) {
	certHub(t, 2, nil, func(l *pipeListener, h *Hub, obs *facts, one, two *tls.Config) {
		first := connectNode(t, l, one, 1)
		connectNode(t, l, one, 2)
		wantConnected(t, h, 2)
		if n := overCertificate(obs); n != 0 {
			t.Fatalf("%d refused at the limit", n)
		}
		over := request(t, l, one, 3)
		if !ended(over) || overCertificate(obs) != 1 {
			t.Fatalf("over the limit: ended %v, %d facts", ended(over), overCertificate(obs))
		}
		if c := obs.of(FactLimit)[0].Conn; c.PeerUUID != uuidN(3) || c.PeerCertificate == nil {
			t.Errorf("fact of %+v", c)
		}
		connectNode(t, l, two, 4)
		wantConnected(t, h, 3)
		first.Abort()
		wantConnected(t, h, 2)
		connectNode(t, l, one, 3)
		wantConnected(t, h, 3)
	})
}

// Zero sets no limit, and the largest limit does not overflow.
func TestHubCertificateLimitOff(t *testing.T) {
	for _, limit := range []int{0, math.MaxInt} {
		certHub(t, limit, nil, func(l *pipeListener, h *Hub, obs *facts, one, _ *tls.Config) {
			for i := range byte(8) {
				connectNode(t, l, one, i+1)
			}
			wantConnected(t, h, 8)
			if n := overCertificate(obs); n != 0 {
				t.Errorf("limit %d: %d refused", limit, n)
			}
		})
	}
}

// A device whose connection was lost without a sign connects again at the
// limit (AB.6.2.3): its own earlier connection is not counted. Another
// device, and the device with another certificate at its limit, are refused
// and leave the connection as it was.
func TestHubCertificateLimitReplacement(t *testing.T) {
	certHub(t, 1, nil, func(l *pipeListener, h *Hub, obs *facts, one, two *tls.Config) {
		connectNode(t, l, one, 1)
		connectNode(t, l, two, 2)
		for range 5 {
			connectNode(t, l, one, 1)
			wantConnected(t, h, 2)
		}
		if n := overCertificate(obs); n != 0 {
			t.Fatalf("%d replacements refused", n)
		}
		replaced := len(obs.of(FactClosed))
		if c := request(t, l, two, 1); !ended(c) || overCertificate(obs) != 1 {
			t.Errorf("another certificate at its limit took the place of a device")
		}
		wantConnected(t, h, 2)
		if n := len(obs.of(FactClosed)); n != replaced {
			t.Errorf("a refused connection ended %d others", n-replaced)
		}
	})
}

// Connections that send no Connect-Request, and replaced ones that do not
// answer their Disconnect-Request, are bounded too: twice the limit are open
// at most, and another certificate still connects.
func TestHubCertificateLimitOpen(t *testing.T) {
	t.Run("waiting", func(t *testing.T) {
		certHub(t, 2, func(c *HubConfig) { c.MaxConnections = 5 }, func(l *pipeListener, h *Hub, obs *facts, one, two *tls.Config) {
			for i := range 8 {
				c, err := l.dial(one, SubprotocolHub)
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if ended(c) != (i >= 4) {
					t.Errorf("waiting connection %d: ended %v", i, ended(c))
				}
			}
			if n := overCertificate(obs); n != 4 {
				t.Errorf("%d refused, want 4", n)
			}
			connectNode(t, l, two, 9)
			wantConnected(t, h, 1)
			time.Sleep(DefaultConnectWait + time.Second)
			connectNode(t, l, one, 1)
			wantConnected(t, h, 2)
		})
	})
	t.Run("replaced", func(t *testing.T) {
		certHub(t, 1, nil, func(l *pipeListener, h *Hub, obs *facts, one, _ *tls.Config) {
			request(t, l, one, 1)
			request(t, l, one, 1) // the first is asked to disconnect
			if c := request(t, l, one, 1); !ended(c) || overCertificate(obs) != 1 {
				t.Errorf("a third open connection: ended %v, %d facts", ended(c), overCertificate(obs))
			}
			wantConnected(t, h, 1)
			time.Sleep(DefaultDisconnectWait + time.Second)
			connectNode(t, l, one, 1)
			wantConnected(t, h, 1)
			if n := overCertificate(obs); n != 1 {
				t.Errorf("%d refused, want 1", n)
			}
		})
	})
}

// Every way a connection ends gives its place back.
func TestHubCertificateLimitRelease(t *testing.T) {
	refuse := true
	set := func(c *HubConfig) {
		c.Admit = func(context.Context, ConnInfo) error {
			if refuse {
				return errors.New("not now")
			}
			return nil
		}
	}
	certHub(t, 1, set, func(l *pipeListener, h *Hub, obs *facts, one, _ *tls.Config) {
		for range 3 {
			request(t, l, one, 1) // refused by Admit
		}
		refuse = false
		for range 3 {
			c, err := l.dial(one, SubprotocolHub)
			if err != nil {
				t.Fatal(err)
			}
			write(t, c, connectRequest(VMAC{}, uuidN(1))) // refused with a NAK
			synctest.Wait()
			c.Abort()
			synctest.Wait()
		}
		for range 3 {
			c := connectNode(t, l, one, 1)
			synctest.Wait()
			c.Abort()
			synctest.Wait()
		}
		for range 3 {
			connectNode(t, l, one, 1)
			synctest.Wait()
			time.Sleep(DefaultIdleTimeout + time.Second) // ErrHeartbeat
			synctest.Wait()
		}
		if n := overCertificate(obs); n != 0 {
			t.Errorf("%d refused", n)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.open) != 0 {
			t.Errorf("places not given back: %v", h.open)
		}
	})
}

func TestHubCertificateLimitNegative(t *testing.T) {
	cfg := hubConfig(newPKI(t), newPipeListener(), nil)
	cfg.MaxConnectionsPerCertificate = -1
	if h, err := NewHub(cfg); err == nil {
		_ = h.Close()
		t.Fatal("a negative limit was accepted")
	}
}
