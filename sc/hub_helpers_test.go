// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"errors"
	"sync"
	"testing"

	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/internal/sctest"
)

// pipeListener is a Listener and Acceptor over sctest pipes: dial connects
// a test end to the hub. tls, when set, replaces the hub's configuration:
// a transport that ignores it.
type pipeListener struct {
	conns  chan *sctest.Conn
	closed chan struct{}
	once   sync.Once
	req    ListenRequest
	tls    *tls.Config
	fail   error
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan *sctest.Conn, 16), closed: make(chan struct{})}
}

func (l *pipeListener) Listen(r ListenRequest) (Acceptor, error) {
	if l.fail != nil {
		return nil, l.fail
	}
	l.req = r
	return l, nil
}

func (l *pipeListener) Accept(ctx context.Context) (Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, errors.New("closed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() string { return "pipe" }

// dial connects a client end with the configuration client and the
// subprotocol sub to the hub; the handshake error when it fails.
func (l *pipeListener) dial(client *tls.Config, sub string) (*sctest.Conn, error) {
	server := l.req.TLS
	if l.tls != nil {
		server = l.tls
	}
	max := l.req.MaxMessage
	if max < 0x10000 {
		max = 0x10000 // the test end reads anything; the hub its limit
	}
	pair, err := sctest.Pipe(context.Background(), client, server, sub, max)
	if err != nil {
		return nil, err
	}
	l.conns <- pair.Server
	return pair.Client, nil
}

// Dial makes the listener a Dialer for nodes: every connection goes to
// the hub.
func (l *pipeListener) Dial(ctx context.Context, r DialRequest) (Conn, error) {
	server := l.req.TLS
	if l.tls != nil {
		server = l.tls
	}
	pair, err := sctest.Pipe(ctx, r.TLS, server, r.Subprotocol, 0x10000)
	if err != nil {
		return nil, err
	}
	l.conns <- pair.Server
	return pair.Client, nil
}

// hubConfig returns a configuration for a hub of p on l.
func hubConfig(p pki, l *pipeListener, obs *facts) HubConfig {
	cfg := HubConfig{DeviceUUID: hubUUID, VMAC: hubVMAC, TLS: p.hubTLS(), Verify: p.verify(), Listener: l}
	if obs != nil {
		cfg.Observer = obs.observe
	}
	return cfg
}

func mustHub(t testing.TB, cfg HubConfig) *Hub {
	t.Helper()
	h, err := NewHub(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// nodeEnd is a test node on a hub connection: c, after its Connect-Request
// was answered.
type nodeEnd struct {
	c    *sctest.Conn
	vmac VMAC
	uuid DeviceUUID
}

// join opens a hub connection for the node vmac and uuid and sends its
// Connect-Request; it returns the answer.
func join(t testing.TB, l *pipeListener, p pki, vmac VMAC, uuid DeviceUUID) (nodeEnd, bvlcsc.Message) {
	t.Helper()
	cfg, _ := testTLS(p.nodeTLS())
	return joinWith(t, l, cfg, vmac, uuid)
}

// joinWith is join with the node's TLS configuration cfg.
func joinWith(t testing.TB, l *pipeListener, cfg *tls.Config, vmac VMAC, uuid DeviceUUID) (nodeEnd, bvlcsc.Message) {
	t.Helper()
	return joinLimits(t, l, cfg, vmac, uuid, 1600, 1497)
}

// joinLimits is joinWith with the Max-BVLC-Length and Max-NPDU-Length of
// the Connect-Request.
func joinLimits(t testing.TB, l *pipeListener, cfg *tls.Config, vmac VMAC, uuid DeviceUUID, maxBVLC, maxNPDU uint16) (nodeEnd, bvlcsc.Message) {
	t.Helper()
	c, err := l.dial(cfg, SubprotocolHub)
	if err != nil {
		t.Fatal(err)
	}
	write(t, c, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 0x7001,
		Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(vmac), DeviceUUID: uuid, MaxBVLCLength: maxBVLC, MaxNPDULength: maxNPDU}.Append(nil)})
	return nodeEnd{c: c, vmac: vmac, uuid: uuid}, read(t, c)
}

// mustJoin is join that requires a Connect-Accept.
func mustJoin(t testing.TB, l *pipeListener, p pki, vmac VMAC, uuid DeviceUUID) nodeEnd {
	t.Helper()
	n, m := join(t, l, p, vmac, uuid)
	if m.Function != bvlcsc.FunctionConnectAccept || m.MessageID != 0x7001 {
		t.Fatalf("answer %+v", m)
	}
	c, _ := bvlcsc.ParseConnect(m.Payload)
	if VMAC(c.VMAC) != hubVMAC || c.DeviceUUID != hubUUID {
		t.Fatalf("Connect-Accept %+v", c)
	}
	return n
}

// leave disconnects n from the hub (Disconnect-Request, Disconnect-ACK).
func (n nodeEnd) leave(t testing.TB) {
	t.Helper()
	write(t, n.c, bvlcsc.Message{Function: bvlcsc.FunctionDisconnectRequest, MessageID: 0x7002})
	if m := read(t, n.c); m.Function != bvlcsc.FunctionDisconnectACK || m.MessageID != 0x7002 {
		t.Fatalf("got %+v", m)
	}
	<-n.c.Closed()
}

// answerClose plays the node's side of the hub's Close: it answers the
// Disconnect-Request until the connection ends.
func (n nodeEnd) answerClose() <-chan struct{} { return respond(n.c) }

func uuidN(i byte) DeviceUUID {
	return DeviceUUID{0xA0, i, 0, 0, 0, 0, 0x40, 0, 0x80, 0, 0, 0, 0, 0, 0, i}
}
