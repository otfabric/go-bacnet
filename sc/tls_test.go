// SPDX-License-Identifier: MIT

package sc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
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
	}
	for name, base := range cases {
		if _, err := TLSConfig(base); !errors.Is(err, ErrTLSConfig) {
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
	c, err := TLSConfig(base)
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
	hubCfg, err := TLSConfig(hub)
	if err != nil {
		t.Fatal(err)
	}
	nodeCfg, _ := TLSConfig(p.nodeTLS())
	if _, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0); !errors.Is(err, refuse) && err == nil {
		t.Fatalf("handshake: %v", err)
	}
	if len(order) != 2 || order[0] != "peer" || order[1] != "conn" {
		t.Fatalf("order %v", order)
	}
	// A refusal by the caller's VerifyPeerCertificate also ends it.
	hub.VerifyConnection = nil
	hub.VerifyPeerCertificate = func([][]byte, [][]*x509.Certificate) error { return refuse }
	hubCfg, _ = TLSConfig(hub)
	if _, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0); err == nil {
		t.Fatal("handshake succeeded")
	}
	// A rogue client is refused by the hub before any caller check.
	order = nil
	other := sctest.MustIssue(sctest.Template{Name: "other CA", CA: true}, nil)
	rogue, _ := TLSConfig(sctest.Config(sctest.MustIssue(sctest.Template{Name: "rogue"}, &other).TLS(), p.ca))
	hub.VerifyPeerCertificate = func([][]byte, [][]*x509.Certificate) error { order = append(order, "peer"); return nil }
	hubCfg, _ = TLSConfig(hub)
	if _, err := sctest.Pipe(context.Background(), rogue, hubCfg, SubprotocolHub, 0); err == nil {
		t.Fatal("rogue client accepted")
	}
	if len(order) != 0 {
		t.Fatalf("caller check ran for a refused peer: %v", order)
	}
	// No client certificate at all.
	noCert, _ := TLSConfig(&tls.Config{RootCAs: sctest.Pool(p.ca), GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		return &tls.Certificate{}, nil
	}})
	if _, err := sctest.Pipe(context.Background(), noCert, hubCfg, SubprotocolHub, 0); err == nil {
		t.Fatal("client without a certificate accepted")
	}
}

func TestVerifyState(t *testing.T) {
	p := newPKI(t)
	nodeCfg, _ := TLSConfig(p.nodeTLS())
	hubCfg, _ := TLSConfig(p.hubTLS())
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
	if _, err := VerifyState(cs, nil, time.Now()); !errors.Is(err, ErrPeerCertificate) {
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
	cs.Version = tls.VersionTLS12
	if _, err := VerifyState(cs, roots, time.Now()); !errors.Is(err, ErrTLSVersion) {
		t.Fatalf("TLS 1.2: %v", err)
	}
}

func TestTLSConfigTime(t *testing.T) {
	p := newPKI(t)
	base := p.nodeTLS()
	base.Time = func() time.Time { return time.Now().Add(72 * time.Hour) }
	nodeCfg, _ := TLSConfig(base)
	hubCfg, _ := TLSConfig(p.hubTLS())
	if _, err := sctest.Pipe(context.Background(), nodeCfg, hubCfg, SubprotocolHub, 0); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("handshake at a later time: %v", err)
	}
}
