// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
)

const (
	primaryURI  = "wss://primary.example:4443/hub"
	failoverURI = "wss://failover.example:4443/hub"
)

var (
	nodeUUID = DeviceUUID{0x6f, 0x1c, 0x2d, 0x3e, 0x4f, 0x50, 0x41, 0x72, 0x83, 0x94, 0xa5, 0xb6, 0xc7, 0xd8, 0xe9, 0xfa}
	hubUUID  = DeviceUUID{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x47, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x01}
	hubVMAC  = VMAC{0x02, 0x00, 0x00, 0x00, 0x00, 0x01}
)

// pki is a CA with a node and a hub certificate signed by it. It is
// created inside a synctest bubble when the test uses one, so that the
// certificates are valid at the bubble's time.
type pki struct {
	ca, node, hub sctest.Cert
}

func newPKI(t testing.TB) pki {
	t.Helper()
	ca := sctest.MustIssue(sctest.Template{Name: "site CA", CA: true}, nil)
	return pki{
		ca:   ca,
		node: sctest.MustIssue(sctest.Template{Name: "node"}, &ca),
		hub:  sctest.MustIssue(sctest.Template{Name: "hub"}, &ca),
	}
}

func (p pki) nodeTLS() *tls.Config { return sctest.Config(p.node.TLS(), p.ca) }
func (p pki) hubTLS() *tls.Config  { return sctest.Config(p.hub.TLS(), p.ca) }

// verify is the default verification with p's CA as the issuer.
func (p pki) verify() VerifyOptions { return VerifyOptions{Issuers: []*x509.Certificate{p.ca.Cert}} }

// testTLS is TLSConfigWith with StrictX509Validation from base.RootCAs.
func testTLS(base *tls.Config) (*tls.Config, error) {
	return TLSConfigWith(base, VerifyOptions{Mode: StrictX509Validation})
}

// pipeDialer is a Dialer over sctest pipes. TLS, when set, replaces the
// configuration the node asks for: a transport that ignores it.
type pipeDialer struct {
	d   *sctest.Dialer
	tls *tls.Config
}

func (p pipeDialer) Dial(ctx context.Context, r DialRequest) (Conn, error) {
	cfg := r.TLS
	if p.tls != nil {
		cfg = p.tls
	}
	c, err := p.d.Dial(ctx, r.URI, r.Subprotocol, cfg, r.MaxMessage)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// accepted is one connection the scripted hub accepted.
type accepted struct {
	uri  string
	conn *sctest.Conn
}

// script is a scripted hub: every connection the node opens arrives on
// conns, and the test plays the accepting peer.
type script struct {
	t     testing.TB
	conns chan accepted
	fail  sync.Map // uri -> error
}

func newScript(t testing.TB, hubTLS *tls.Config) (*script, pipeDialer) {
	t.Helper()
	s := &script{t: t, conns: make(chan accepted, 16)}
	cfg, err := testTLS(hubTLS)
	if err != nil {
		t.Fatal(err)
	}
	d := &sctest.Dialer{
		Server: cfg,
		Accept: func(uri string, c *sctest.Conn) { s.conns <- accepted{uri, c} },
		Fail: func(uri string) error {
			if err, ok := s.fail.Load(uri); ok {
				return err.(error)
			}
			return nil
		},
	}
	return s, pipeDialer{d: d}
}

func (s *script) next() accepted {
	s.t.Helper()
	select {
	case a := <-s.conns:
		return a
	case <-time.After(time.Hour):
		s.t.Fatal("no connection")
		return accepted{}
	}
}

func read(t testing.TB, c *sctest.Conn) bvlcsc.Message {
	t.Helper()
	b, err := c.ReadMessage(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
	if err != nil {
		t.Fatalf("parse % X: %v", b, err)
	}
	return m
}

func write(t testing.TB, c *sctest.Conn, m bvlcsc.Message) {
	t.Helper()
	b, err := bvlcsc.Append(nil, m)
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	writeRaw(t, c, b)
}

func writeRaw(t testing.TB, c *sctest.Conn, b []byte) {
	t.Helper()
	if err := c.WriteMessage(context.Background(), b); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// accept plays the hub's side of the connection establishment: it reads
// the Connect-Request and answers Connect-Accept.
func accept(t testing.TB, c *sctest.Conn) bvlcsc.Connect {
	t.Helper()
	return acceptLimits(t, c, 1600, 1497)
}

// acceptLimits is accept with the Max-BVLC-Length and Max-NPDU-Length of
// the Connect-Accept.
func acceptLimits(t testing.TB, c *sctest.Conn, maxBVLC, maxNPDU uint16) bvlcsc.Connect {
	t.Helper()
	m := read(t, c)
	if m.Function != bvlcsc.FunctionConnectRequest {
		t.Fatalf("got %v, want Connect-Request", m.Function)
	}
	req, err := bvlcsc.ParseConnect(m.Payload)
	if err != nil {
		t.Fatal(err)
	}
	write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionConnectAccept, MessageID: m.MessageID,
		Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(hubVMAC), DeviceUUID: hubUUID, MaxBVLCLength: maxBVLC, MaxNPDULength: maxNPDU}.Append(nil)})
	return req
}

// facts records the facts of an observer.
type facts struct {
	mu sync.Mutex
	l  []Fact
}

func (f *facts) observe(x Fact) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.l = append(f.l, x)
}

func (f *facts) of(k FactKind) []Fact {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Fact
	for _, x := range f.l {
		if x.Kind == k {
			out = append(out, x)
		}
	}
	return out
}

func (f *facts) has(k FactKind, target error) bool {
	for _, x := range f.of(k) {
		if target == nil || errors.Is(x.Err, target) {
			return true
		}
	}
	return false
}

// nodeConfig returns a configuration for a node of p dialing through d.
func nodeConfig(p pki, d Dialer, obs *facts) NodeConfig {
	cfg := NodeConfig{
		DeviceUUID:    nodeUUID,
		PrimaryHubURI: primaryURI,
		TLS:           p.nodeTLS(),
		Verify:        p.verify(),
		Dialer:        d,
		Reconnect:     2 * time.Second,
		Heartbeat:     30 * time.Second,
	}
	if obs != nil {
		cfg.Observer = obs.observe
	}
	return cfg
}

func mustNode(t testing.TB, cfg NodeConfig) *Node {
	t.Helper()
	n, err := NewNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// respond plays a hub that answers Heartbeat-Request and Disconnect-Request
// on c until the connection ends, when the channel it returns is closed.
func respond(c *sctest.Conn) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			b, err := c.ReadMessage(context.Background())
			if err != nil {
				return
			}
			m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
			var ack bvlcsc.Function
			switch {
			case err != nil:
				continue
			case m.Function == bvlcsc.FunctionDisconnectRequest:
				ack = bvlcsc.FunctionDisconnectACK
			case m.Function == bvlcsc.FunctionHeartbeatRequest:
				ack = bvlcsc.FunctionHeartbeatACK
			default:
				continue
			}
			b, _ = bvlcsc.Append(nil, bvlcsc.Message{Function: ack, MessageID: m.MessageID})
			_ = c.WriteMessage(context.Background(), b)
		}
	}()
	return done
}

// closeNode closes n while the hub end c answers its Disconnect-Request.
func closeNode(t testing.TB, n *Node, c *sctest.Conn) {
	t.Helper()
	done := respond(c)
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	c.Abort()
	<-done
}
