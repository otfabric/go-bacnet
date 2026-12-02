// SPDX-License-Identifier: MIT

// Package sctest is test infrastructure for package sc: a PKI of test
// certificates, and BACnet/SC transport connections that run real TLS
// over net.Pipe and carry each message with a four-octet length instead of
// a WebSocket frame. It is not a WebSocket: the WebSocket adapter is the
// module scws, with tests of its own.
package sctest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"sync"
	"time"
)

// Cert is a certificate with its key, signed by its issuer.
type Cert struct {
	Cert *x509.Certificate
	Key  *ecdsa.PrivateKey
}

// TLS returns the tls.Certificate of c with the chain certificates after
// it, as a peer presents them.
func (c Cert) TLS(chain ...Cert) tls.Certificate {
	tc := tls.Certificate{Certificate: [][]byte{c.Cert.Raw}, PrivateKey: c.Key, Leaf: c.Cert}
	for _, x := range chain {
		tc.Certificate = append(tc.Certificate, x.Cert.Raw)
	}
	return tc
}

// Template describes a certificate to issue.
type Template struct {
	Name      string
	CA        bool
	NotBefore time.Time
	NotAfter  time.Time
	// KeyUsage, when not zero, replaces the key usage (digital signature,
	// and certificate signing for a CA).
	KeyUsage x509.KeyUsage
	// DNSNames are Subject Alternative Names; PermittedDNSDomains name
	// constraints of a CA.
	DNSNames, PermittedDNSDomains []string
	// SignatureAlgorithm, when not zero, is the issuer's signature
	// algorithm.
	SignatureAlgorithm x509.SignatureAlgorithm
}

var serial struct {
	sync.Mutex
	n int64
}

func nextSerial() *big.Int {
	serial.Lock()
	defer serial.Unlock()
	serial.n++
	return big.NewInt(serial.n)
}

// Issue creates a certificate for t, signed by issuer, or self-signed when
// issuer is nil. A zero validity period is one hour before to one day
// after now.
func Issue(t Template, issuer *Cert) (Cert, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Cert{}, err
	}
	if t.NotBefore.IsZero() {
		t.NotBefore = time.Now().Add(-time.Hour)
	}
	if t.NotAfter.IsZero() {
		t.NotAfter = time.Now().Add(24 * time.Hour)
	}
	tmpl := &x509.Certificate{
		SerialNumber: nextSerial(),
		Subject:      pkix.Name{CommonName: t.Name},
		NotBefore:    t.NotBefore,
		NotAfter:     t.NotAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	if t.CA {
		tmpl.IsCA, tmpl.BasicConstraintsValid = true, true
		tmpl.KeyUsage |= x509.KeyUsageCertSign
	}
	if t.KeyUsage != 0 {
		tmpl.KeyUsage = t.KeyUsage
	}
	tmpl.DNSNames, tmpl.PermittedDNSDomains = t.DNSNames, t.PermittedDNSDomains
	tmpl.SignatureAlgorithm = t.SignatureAlgorithm
	parent, signer := tmpl, key
	if issuer != nil {
		parent, signer = issuer.Cert, issuer.Key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		return Cert{}, err
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return Cert{}, err
	}
	return Cert{Cert: c, Key: key}, nil
}

// MustIssue is Issue that panics on an error.
func MustIssue(t Template, issuer *Cert) Cert {
	c, err := Issue(t, issuer)
	if err != nil {
		panic(err)
	}
	return c
}

// Pool returns a pool of the certificates.
func Pool(cs ...Cert) *x509.CertPool {
	p := x509.NewCertPool()
	for _, c := range cs {
		p.AddCert(c.Cert)
	}
	return p
}

// Config returns a base configuration with cert (and its chain) as the
// operational certificate and cas as the CA certificate store.
func Config(cert tls.Certificate, cas ...Cert) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: Pool(cas...)}
}

// Conn is one end of a pipe: TLS over net.Pipe, messages framed by a
// four-octet length. It implements sc.Conn.
type Conn struct {
	raw         net.Conn
	tls         *tls.Conn
	subprotocol string
	remote      string
	max         int

	closeOnce sync.Once
}

// ErrTooLong is a message longer than the connection's limit.
var ErrTooLong = errors.New("sctest: message too long")

// ReadMessage implements sc.Conn.
func (c *Conn) ReadMessage(ctx context.Context) ([]byte, error) {
	stop := context.AfterFunc(ctx, c.Abort)
	defer stop()
	var hdr [4]byte
	if _, err := io.ReadFull(c.tls, hdr[:]); err != nil {
		return nil, c.cause(ctx, err)
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if c.max > 0 && int64(n) > int64(c.max) {
		c.Abort()
		return nil, ErrTooLong
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.tls, b); err != nil {
		return nil, c.cause(ctx, err)
	}
	return b, nil
}

// WriteMessage implements sc.Conn.
func (c *Conn) WriteMessage(ctx context.Context, p []byte) error {
	stop := context.AfterFunc(ctx, c.Abort)
	defer stop()
	b := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(p)), uint32(len(p)))
	if _, err := c.tls.Write(append(b, p...)); err != nil {
		return c.cause(ctx, err)
	}
	return nil
}

func (c *Conn) cause(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", err, ctx.Err())
	}
	return err
}

// Close implements sc.Conn. There is no closing handshake: the pipe is
// closed.
func (c *Conn) Close() error {
	c.Abort()
	return nil
}

// Abort implements sc.Conn.
func (c *Conn) Abort() {
	c.closeOnce.Do(func() { _ = c.raw.Close() })
}

// Closed is closed once either end closed the pipe.
func (c *Conn) Closed() <-chan struct{} { return c.raw.(*pipeConn).done }

// Subprotocol implements sc.Conn.
func (c *Conn) Subprotocol() string { return c.subprotocol }

// ConnectionState implements sc.Conn.
func (c *Conn) ConnectionState() tls.ConnectionState { return c.tls.ConnectionState() }

// RemoteAddr implements sc.Conn.
func (c *Conn) RemoteAddr() string { return c.remote }

// Pair is the two ends of a pipe.
type Pair struct {
	// Client is the initiating end, Server the accepting end.
	Client, Server *Conn
}

// Pipe connects a client with client TLS configuration to a server with
// server TLS configuration and runs both handshakes. subprotocol is what
// both ends report. max limits the messages each end reads (0: none). A
// handshake that fails returns the client's error, or the server's.
func Pipe(ctx context.Context, client, server *tls.Config, subprotocol string, max int) (Pair, error) {
	a, b := pipe()
	cc, sc := tls.Client(a, client), tls.Server(b, server)
	errc := make(chan error, 1)
	go func() { errc <- sc.HandshakeContext(ctx) }()
	cerr := cc.HandshakeContext(ctx)
	if cerr != nil {
		_ = a.Close()
		_ = b.Close()
	}
	serr := <-errc
	if cerr == nil && serr != nil {
		_ = a.Close()
		_ = b.Close()
	}
	switch {
	case cerr != nil:
		return Pair{}, cerr
	case serr != nil:
		return Pair{}, serr
	}
	return Pair{
		Client: &Conn{raw: a, tls: cc, subprotocol: subprotocol, remote: "pipe-server", max: max},
		Server: &Conn{raw: b, tls: sc, subprotocol: subprotocol, remote: "pipe-client", max: max},
	}, nil
}

// Dialer is an sc.Dialer whose connections are pipes to a test peer. For
// each Dial it calls Accept with the server end; Accept owns it. Dial uses
// the request's TLS configuration on the client end and Server on the
// other.
type Dialer struct {
	// Server is the server end's TLS configuration.
	Server *tls.Config
	// Subprotocol overrides what both ends report; empty reports the
	// requested one.
	Subprotocol string
	// Accept receives the server end of each pipe, with the request.
	Accept func(uri string, server *Conn)
	// Fail, when set, fails the Dial of a URI it returns an error for.
	Fail func(uri string) error
}

// Dial implements sc.Dialer.
func (d *Dialer) Dial(ctx context.Context, uri, subprotocol string, client *tls.Config, max int) (*Conn, error) {
	if d.Fail != nil {
		if err := d.Fail(uri); err != nil {
			return nil, err
		}
	}
	if d.Subprotocol != "" {
		subprotocol = d.Subprotocol
	}
	pair, err := Pipe(ctx, client, d.Server, subprotocol, max)
	if err != nil {
		return nil, err
	}
	go d.Accept(uri, pair.Server)
	return pair.Client, nil
}
