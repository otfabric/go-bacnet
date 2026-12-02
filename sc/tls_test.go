// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet/internal/sctest"
)

func TestTLSConfigRejects(t *testing.T) {
	p := newPKI(t)
	cert := p.node.TLS()
	pool := sctest.Pool(p.ca)
	cases := map[string]*tls.Config{
		"nil":              nil,
		"no certificate":   {RootCAs: pool},
		"no CA store":      {Certificates: []tls.Certificate{cert}},
		"other ClientCAs":  {Certificates: []tls.Certificate{cert}, RootCAs: pool, ClientCAs: sctest.Pool(p.hub)},
		"TLS 1.2 at most":  {Certificates: []tls.Certificate{cert}, RootCAs: pool, MaxVersion: tls.VersionTLS12},
		"system roots nil": {GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &cert, nil }},
		"no secp256r1":     {Certificates: []tls.Certificate{cert}, RootCAs: pool, CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP384}},
	}
	for name, base := range cases {
		if _, err := testTLS(base); !errors.Is(err, ErrTLSConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTLSConfigEnforces(t *testing.T) {
	p := newPKI(t)
	pool := sctest.Pool(p.ca)
	base := &tls.Config{
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { c := p.node.TLS(); return &c, nil },
		RootCAs:              pool,
		ClientCAs:            pool,
		MinVersion:           tls.VersionTLS10,
		MaxVersion:           tls.VersionTLS13,
		ClientAuth:           tls.NoClientCert,
		ServerName:           "hub.example",
		NextProtos:           []string{"h2"},
		ClientSessionCache:   tls.NewLRUClientSessionCache(1),
	}
	c, err := testTLS(base)
	if err != nil {
		t.Fatal(err)
	}
	if c == base || c.MinVersion != tls.VersionTLS13 || c.ClientAuth != tls.RequireAnyClientCert || !c.InsecureSkipVerify ||
		!c.SessionTicketsDisabled || c.ClientSessionCache != nil || len(c.NextProtos) != 1 || c.NextProtos[0] != "http/1.1" ||
		c.VerifyConnection == nil || c.VerifyPeerCertificate != nil || c.ClientCAs != pool || c.ServerName != "hub.example" {
		t.Fatalf("config %+v", c)
	}
	if base.MinVersion != tls.VersionTLS10 || base.ClientAuth != tls.NoClientCert || base.VerifyConnection != nil {
		t.Fatal("base changed")
	}
}

func TestTLSConfigCallerChecksRunAfter(t *testing.T) {
	p := newPKI(t)
	var order []string
	refuse := errors.New("installation check")
	hub := p.hubTLS()
	hub.VerifyPeerCertificate = func(raw [][]byte, chains [][]*x509.Certificate) error {
		order = append(order, "peer")
		if len(raw) != 1 || chains != nil {
			t.Errorf("raw %d chains %v", len(raw), chains)
		}
		return nil
	}
	hub.VerifyConnection = func(cs tls.ConnectionState) error {
		order = append(order, "conn")
		if cs.PeerCertificates[0].Subject.CommonName == "node" {
			return refuse
		}
		return nil
	}
	hubCfg, err := testTLS(hub)
	if err != nil {
		t.Fatal(err)
	}
	nodeCfg, _ := testTLS(p.nodeTLS())
	if _, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0); !errors.Is(err, refuse) && err == nil {
		t.Fatalf("handshake: %v", err)
	}
	if len(order) != 2 || order[0] != "peer" || order[1] != "conn" {
		t.Fatalf("order %v", order)
	}
	// A refusal by the caller's VerifyPeerCertificate also ends it.
	hub.VerifyConnection = nil
	hub.VerifyPeerCertificate = func([][]byte, [][]*x509.Certificate) error { return refuse }
	hubCfg, _ = testTLS(hub)
	if _, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0); err == nil {
		t.Fatal("handshake succeeded")
	}
	// A rogue client is refused by the hub before any caller check.
	order = nil
	other := sctest.MustIssue(sctest.Template{Name: "other CA", CA: true}, nil)
	rogue, _ := testTLS(sctest.Config(sctest.MustIssue(sctest.Template{Name: "rogue"}, &other).TLS(), p.ca))
	hub.VerifyPeerCertificate = func([][]byte, [][]*x509.Certificate) error { order = append(order, "peer"); return nil }
	hubCfg, _ = testTLS(hub)
	if _, err := sctest.Pipe(context.Background(), rogue, hubCfg, SubprotocolHub, 0); err == nil {
		t.Fatal("rogue client accepted")
	}
	if len(order) != 0 {
		t.Fatalf("caller check ran for a refused peer: %v", order)
	}
	// No client certificate at all.
	noCert, _ := testTLS(&tls.Config{RootCAs: sctest.Pool(p.ca), GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		return &tls.Certificate{}, nil
	}})
	if _, err := sctest.Pipe(context.Background(), noCert, hubCfg, SubprotocolHub, 0); err == nil {
		t.Fatal("client without a certificate accepted")
	}
}

func TestVerifyState(t *testing.T) {
	p := newPKI(t)
	nodeCfg, _ := testTLS(p.nodeTLS())
	hubCfg, _ := testTLS(p.hubTLS())
	pair, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pair.Client.Abort()
	cs := pair.Client.ConnectionState()
	roots := sctest.Pool(p.ca)
	if c, err := VerifyState(cs, roots, time.Now()); err != nil || c.Subject.CommonName != "hub" {
		t.Fatalf("%v %v", c, err)
	}
	if _, err := VerifyState(cs, roots, time.Now().Add(48*time.Hour)); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("expired: %v", err)
	}
	if _, err := VerifyState(cs, nil, time.Now()); !errors.Is(err, ErrTLSConfig) {
		t.Fatalf("no roots: %v", err)
	}
	// The peer's own certificate as a CA: a chain of one, not signed by a
	// configured CA.
	if _, err := VerifyState(cs, sctest.Pool(p.hub), time.Now()); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("self in roots: %v", err)
	}
	self := sctest.MustIssue(sctest.Template{Name: "self-signed", CA: true}, nil)
	selfState := tls.ConnectionState{Version: tls.VersionTLS13, PeerCertificates: []*x509.Certificate{self.Cert}}
	if _, err := VerifyState(selfState, sctest.Pool(self), time.Now()); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("self-signed: %v", err)
	}
	if _, err := VerifyState(tls.ConnectionState{Version: tls.VersionTLS13}, roots, time.Now()); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("no certificate: %v", err)
	}
	// The fallback without issuer certificates (RootCAs alone) is Go's
	// chain validation: it also refuses a peer whose CA certificate is
	// outside its own validity period (LIMITATIONS.md).
	oldCA := sctest.MustIssue(sctest.Template{Name: "expired CA", CA: true,
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(-24 * time.Hour)}, nil)
	leaf := sctest.MustIssue(sctest.Template{Name: "hub"}, &oldCA)
	leafState := tls.ConnectionState{Version: tls.VersionTLS13, PeerCertificates: []*x509.Certificate{leaf.Cert}}
	if _, err := VerifyState(leafState, sctest.Pool(oldCA), time.Now()); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("expired CA: %v", err)
	}
	cs.Version = tls.VersionTLS12
	if _, err := VerifyState(cs, roots, time.Now()); !errors.Is(err, ErrTLSVersion) {
		t.Fatalf("TLS 1.2: %v", err)
	}
}

func TestTLSConfigTime(t *testing.T) {
	p := newPKI(t)
	base := p.nodeTLS()
	base.Time = func() time.Time { return time.Now().Add(72 * time.Hour) }
	nodeCfg, _ := testTLS(base)
	hubCfg, _ := testTLS(p.hubTLS())
	if _, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("handshake at a later time: %v", err)
	}
}

// The cipher suite application profile of AB.7.4 (135-2020cd): key
// exchange with secp256r1 is kept whatever else base prefers, and a
// connection of two peers that offer nothing else negotiates it.
func TestTLSConfigProfile(t *testing.T) {
	p := newPKI(t)
	node := p.nodeTLS()
	node.CurvePreferences = []tls.CurveID{tls.CurveP256}
	hub := p.hubTLS()
	hub.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256}
	nodeCfg, err := testTLS(node)
	if err != nil {
		t.Fatal(err)
	}
	hubCfg, err := testTLS(hub)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hubCfg.CurvePreferences, hub.CurvePreferences) {
		t.Fatalf("curves %v", hubCfg.CurvePreferences)
	}
	pair, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pair.Client.Abort()
	cs := pair.Client.ConnectionState()
	if cs.Version != tls.VersionTLS13 || cs.CurveID != tls.CurveP256 {
		t.Fatalf("version 0x%04X curve %v", cs.Version, cs.CurveID)
	}
	// The operational certificates are ECDSA P-256 signed with SHA-256: the
	// signature of the profile.
	if c := cs.PeerCertificates[0]; c.SignatureAlgorithm != x509.ECDSAWithSHA256 || c.PublicKeyAlgorithm != x509.ECDSA {
		t.Fatalf("certificate %v %v", c.SignatureAlgorithm, c.PublicKeyAlgorithm)
	}
}

// A configuration the server selects per connection is enforced as the
// base one is.
func TestTLSConfigForClient(t *testing.T) {
	p := newPKI(t)
	weak := &tls.Config{
		Certificates: []tls.Certificate{p.hub.TLS()},
		RootCAs:      sctest.Pool(p.ca),
		ClientAuth:   tls.NoClientCert,
		MinVersion:   tls.VersionTLS12,
	}
	var chosen *tls.Config
	var fail error
	hub := p.hubTLS()
	hub.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return chosen, fail }
	hubCfg, err := testTLS(hub)
	if err != nil {
		t.Fatal(err)
	}
	nodeCfg, _ := testTLS(p.nodeTLS())
	noCert, _ := testTLS(&tls.Config{RootCAs: sctest.Pool(p.ca), GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		return &tls.Certificate{}, nil
	}})
	for _, c := range []*tls.Config{nil, weak} {
		chosen = c
		if _, err := sctest.Pipe(context.Background(), noCert, hubCfg, SubprotocolHub, 0); err == nil {
			t.Fatalf("chosen %v: client without a certificate accepted", c != nil)
		}
		pair, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0)
		if err != nil {
			t.Fatalf("chosen %v: %v", c != nil, err)
		}
		if v := pair.Server.ConnectionState().Version; v != tls.VersionTLS13 {
			t.Fatalf("chosen %v: version 0x%04X", c != nil, v)
		}
		pair.Client.Abort()
	}
	if weak.ClientAuth != tls.NoClientCert || weak.VerifyConnection != nil {
		t.Fatal("chosen configuration changed")
	}
	// One TLSConfig refuses ends the handshake.
	chosen = &tls.Config{Certificates: []tls.Certificate{p.hub.TLS()}}
	if _, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0); err == nil {
		t.Fatal("handshake with a configuration without a CA store")
	}
	// So does the callback's own error.
	chosen, fail = weak, errors.New("no configuration")
	if _, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0); err == nil {
		t.Fatal("handshake after an error")
	}
}
