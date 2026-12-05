// SPDX-License-Identifier: MIT

package sc

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5" //nolint:gosec // G501: an MD5 signature under test
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-bacnet/internal/sctest"
)

// The verification of a peer's operational certificate (ANSI/ASHRAE
// 135-2024, AB.7.4, printed pp. 1488-1489): BACnetSCValidation by default,
// StrictX509Validation as opt-in hardening.

const day = 24 * time.Hour

// issueAt issues a certificate of t valid from now+from to now+to.
func issueAt(t sctest.Template, from, to time.Duration, issuer *sctest.Cert) sctest.Cert {
	now := time.Now()
	t.NotBefore, t.NotAfter = now.Add(from), now.Add(to)
	return sctest.MustIssue(t, issuer)
}

// leafOf issues an operational certificate valid from now+from to now+to.
func leafOf(name string, from, to time.Duration, issuer *sctest.Cert) sctest.Cert {
	return issueAt(sctest.Template{Name: name}, from, to, issuer)
}

// siteCA is a CA certificate valid for three days either side of now.
func siteCA() sctest.Cert {
	return issueAt(sctest.Template{Name: "site CA", CA: true}, -3*day, 3*day, nil)
}

// sha1Issuer is a site CA certificate self-signed with ECDSA-SHA1: its own
// signature is never validated, so it serves as an issuer like any other.
func sha1Issuer() sctest.Cert {
	return issueAt(sctest.Template{Name: "site CA, SHA-1", CA: true, SignatureAlgorithm: x509.ECDSAWithSHA1}, -3*day, 3*day, nil)
}

// md5Issuer is a site CA certificate with an ECDSA P-256 key, signed with
// MD5WithRSA by an RSA key. It is not self-signed, as asked for SHA-1:
// there is no ECDSA signature algorithm with MD5, and the operational
// certificates it signs are ECDSA-SHA256. crypto/x509 refuses to sign
// with MD5, so the certificate is signed with SHA1WithRSA, its algorithm
// identifiers rewritten to MD5WithRSA, and its signature replaced by a
// PKCS #1 v1.5 MD5 signature of the rewritten TBSCertificate. signer is the
// RSA root that signed it.
func md5Issuer() (ca sctest.Cert, signer *x509.Certificate) {
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "RSA root"},
		NotBefore: now.Add(-4 * day), NotAfter: now.Add(4 * day), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "site CA, MD5"},
		NotBefore: now.Add(-3 * day), NotAfter: now.Add(3 * day), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, SignatureAlgorithm: x509.SHA1WithRSA}
	rootDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &rk.PublicKey, rk)
	must(err)
	root, err := x509.ParseCertificate(rootDER)
	must(err)
	der, err := x509.CreateCertificate(rand.Reader, caTmpl, root, &ek.PublicKey, rk)
	must(err)
	// The DER of the OIDs sha1WithRSAEncryption and md5WithRSAEncryption
	// (RFC 8017, A.2.4): same length, the last arc differs.
	sha1OID := []byte{0x06, 0x09, 0x2A, 0x86, 0x48, 0x86, 0xF7, 0x0D, 0x01, 0x01, 0x05}
	md5OID := []byte{0x06, 0x09, 0x2A, 0x86, 0x48, 0x86, 0xF7, 0x0D, 0x01, 0x01, 0x04}
	if bytes.Count(der, sha1OID) != 2 {
		panic("sha1WithRSAEncryption is not in the certificate twice")
	}
	der = bytes.ReplaceAll(der, sha1OID, md5OID)
	c, err := x509.ParseCertificate(der)
	must(err)
	sum := md5.Sum(c.RawTBSCertificate) //nolint:gosec // G401: the MD5 signature under test
	sig, err := rsa.SignPKCS1v15(nil, rk, crypto.MD5, sum[:])
	must(err)
	copy(der[len(der)-len(sig):], sig)
	c, err = x509.ParseCertificate(der)
	must(err)
	if c.SignatureAlgorithm != x509.MD5WithRSA || !bytes.Equal(c.Signature, sig) {
		panic("not an MD5WithRSA certificate")
	}
	return sctest.Cert{Cert: c, Key: ek}, root
}

// corrupt returns c with its signature altered: well formed, but not
// signed by its issuer.
func corrupt(c sctest.Cert) sctest.Cert {
	raw := slices.Clone(c.Cert.Raw)
	raw[len(raw)-1] ^= 0x01 // the last octet of the signature
	parsed, err := x509.ParseCertificate(raw)
	if err != nil {
		panic(err)
	}
	return sctest.Cert{Cert: parsed, Key: c.Key}
}

// base is a configuration with cert, and chain after it, as the
// operational certificate and no RootCAs.
func base(cert sctest.Cert, chain ...sctest.Cert) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{cert.TLS(chain...)}}
}

func issuers(cs ...sctest.Cert) []*x509.Certificate {
	out := make([]*x509.Certificate, len(cs))
	for i, c := range cs {
		out[i] = c.Cert
	}
	return out
}

var errHook = errors.New("the application's hook refuses")

// errAny is a refusal for any reason.
var errAny = errors.New("any")

// certCase is one row of the release-gate matrix: the subject is the peer
// whose certificate the other side, the verifier, checks.
type certCase struct {
	name string
	// build returns the subject's operational certificate, the chain it
	// sends after it, and the verifier's issuer certificates; good is a
	// valid site CA that signs the verifier's certificate.
	build   func(good sctest.Cert) (subject sctest.Cert, chain []sctest.Cert, iss []sctest.Cert)
	revoked bool // the verifier knows the subject's certificate is revoked
	hook    bool // the verifier's VerifyConnection refuses
	missing bool // the subject's certificate does not reach the verifier
	// def and strict: nil accepted, else the error of the refusal.
	def, strict error
}

var certCases = []certCase{
	{name: "valid direct", build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		return leafOf("subject", -time.Hour, day, &g), nil, []sctest.Cert{g}
	}},
	{name: "expired issuer", strict: ErrPeerCertificate, build: func(sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		ca := issueAt(sctest.Template{Name: "site CA", CA: true}, -3*day, -day, nil)
		return leafOf("subject", -2*day, day, &ca), nil, []sctest.Cert{ca}
	}},
	{name: "issuer without CA flag", strict: ErrPeerCertificate, build: func(sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		ca := issueAt(sctest.Template{Name: "not a CA"}, -3*day, 3*day, nil)
		return leafOf("subject", -time.Hour, day, &ca), nil, []sctest.Cert{ca}
	}},
	{name: "issuer without certSign", strict: ErrPeerCertificate, build: func(sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		ca := issueAt(sctest.Template{Name: "site CA", CA: true, KeyUsage: x509.KeyUsageDigitalSignature}, -3*day, 3*day, nil)
		return leafOf("subject", -time.Hour, day, &ca), nil, []sctest.Cert{ca}
	}},
	{name: "issuer name constraints exclude the subject", strict: ErrPeerCertificate, build: func(sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		ca := issueAt(sctest.Template{Name: "site CA", CA: true, PermittedDNSDomains: []string{"site.example"}}, -3*day, 3*day, nil)
		return issueAt(sctest.Template{Name: "subject", DNSNames: []string{"hub.other.example"}}, -time.Hour, day, &ca), nil, []sctest.Cert{ca}
	}},
	{name: "expired operational certificate", def: ErrPeerCertificate, strict: ErrPeerCertificate, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		return leafOf("subject", -2*day, -time.Hour, &g), nil, []sctest.Cert{g}
	}},
	{name: "operational certificate not yet valid", def: ErrPeerCertificate, strict: ErrPeerCertificate, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		return leafOf("subject", time.Hour, day, &g), nil, []sctest.Cert{g}
	}},
	{name: "revoked", revoked: true, def: ErrPeerCertificate, strict: ErrPeerCertificate, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		return leafOf("subject", -time.Hour, day, &g), nil, []sctest.Cert{g}
	}},
	{name: "unknown issuer", def: ErrPeerCertificate, strict: ErrPeerCertificate, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		other := siteCA()
		return leafOf("subject", -time.Hour, day, &other), []sctest.Cert{other}, []sctest.Cert{g}
	}},
	{name: "invalid signature", def: ErrPeerCertificate, strict: ErrPeerCertificate, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		return corrupt(leafOf("subject", -time.Hour, day, &g)), nil, []sctest.Cert{g}
	}},
	{name: "only indirectly signed", def: ErrPeerCertificate, strict: ErrPeerCertificate, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		inter := issueAt(sctest.Template{Name: "intermediate", CA: true}, -3*day, 3*day, &g)
		return leafOf("subject", -time.Hour, day, &inter), []sctest.Cert{inter}, []sctest.Cert{g}
	}},
	{name: "missing peer certificate", missing: true, def: errAny, strict: errAny, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		return leafOf("subject", -time.Hour, day, &g), nil, []sctest.Cert{g}
	}},
	{name: "issuer self-signed with SHA-1", build: func(sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		ca := sha1Issuer()
		return leafOf("subject", -time.Hour, day, &ca), nil, []sctest.Cert{ca}
	}},
	{name: "issuer signed with MD5", build: func(sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		ca, _ := md5Issuer()
		return leafOf("subject", -time.Hour, day, &ca), nil, []sctest.Cert{ca}
	}},
	{name: "operational certificate signed with SHA-1", def: ErrPeerCertificate, strict: ErrPeerCertificate, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		return issueAt(sctest.Template{Name: "subject", SignatureAlgorithm: x509.ECDSAWithSHA1}, -time.Hour, day, &g), nil, []sctest.Cert{g}
	}},
	{name: "application hook refuses", hook: true, def: errHook, strict: errHook, build: func(g sctest.Cert) (sctest.Cert, []sctest.Cert, []sctest.Cert) {
		return leafOf("subject", -time.Hour, day, &g), nil, []sctest.Cert{g}
	}},
}

// stripping is a Dialer to the hub on l whose connections report no peer
// certificate: a transport that lost it.
type stripping struct{ l *pipeListener }

func (d stripping) Dial(ctx context.Context, r DialRequest) (Conn, error) {
	c, err := d.l.Dial(ctx, r)
	if err != nil {
		return nil, err
	}
	return strippedConn{c}, nil
}

type strippedConn struct{ Conn }

func (c strippedConn) ConnectionState() tls.ConnectionState {
	cs := c.Conn.ConnectionState()
	cs.PeerCertificates = nil
	return cs
}

// ignoring is a Dialer to the hub on l whose transport ignores the node's
// TLS configuration and uses tls instead.
type ignoring struct {
	l   *pipeListener
	tls *tls.Config
}

func (d ignoring) Dial(ctx context.Context, r DialRequest) (Conn, error) {
	r.TLS = d.tls
	return d.l.Dial(ctx, r)
}

// TestCertificateMatrix is the release gate of the verification: a node
// and a hub function over mutual TLS 1.3, the subject's certificate
// checked by the node (it initiates; the hub is the subject) and by the
// hub (it accepts; the node is the subject), with BACnetSCValidation and
// with StrictX509Validation.
func TestCertificateMatrix(t *testing.T) {
	for _, row := range certCases {
		for _, mode := range []ValidationMode{BACnetSCValidation, StrictX509Validation} {
			for _, role := range []string{"node verifies", "hub verifies"} {
				want := row.def
				if mode == StrictX509Validation {
					want = row.strict
				}
				t.Run(row.name+"/"+mode.String()+"/"+role, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) { matrixRun(t, row, mode, role == "node verifies", want) })
				})
			}
		}
	}
}

func matrixRun(t *testing.T, row certCase, mode ValidationMode, nodeVerifies bool, want error) {
	good := siteCA()
	subject, chain, iss := row.build(good)
	verifierTLS := base(leafOf("verifier", -time.Hour, day, &good))
	if row.hook {
		verifierTLS.VerifyConnection = func(tls.ConnectionState) error { return errHook }
	}
	verifierOpts := VerifyOptions{Issuers: issuers(iss...), Mode: mode}
	if row.revoked {
		verifierOpts.Revoked = func(peer, issuer *x509.Certificate) bool {
			return peer.Equal(subject.Cert) && issuer != nil
		}
	}
	subjectTLS, subjectOpts := base(subject, chain...), VerifyOptions{Issuers: issuers(good)}

	hubTLS, hubOpts, nodeTLS, nodeOpts := subjectTLS, subjectOpts, verifierTLS, verifierOpts
	if !nodeVerifies {
		hubTLS, hubOpts, nodeTLS, nodeOpts = verifierTLS, verifierOpts, subjectTLS, subjectOpts
	}
	l := newPipeListener()
	var hf, nf facts
	h := mustHub(t, HubConfig{DeviceUUID: hubUUID, VMAC: hubVMAC, TLS: hubTLS, Verify: hubOpts, Listener: l, Observer: hf.observe})
	cfg := NodeConfig{DeviceUUID: nodeUUID, PrimaryHubURI: primaryURI, TLS: nodeTLS, Verify: nodeOpts, Dialer: l,
		Reconnect: 2 * time.Second, Observer: nf.observe}
	if row.missing {
		if nodeVerifies {
			cfg.Dialer = stripping{l}
		} else {
			cfg.Dialer = ignoring{l: l, tls: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true}} //nolint:gosec // G402: a node without a certificate
		}
	}
	n := mustNode(t, cfg)
	for len(nf.of(FactAdmitted))+len(nf.of(FactRefused)) == 0 {
		time.Sleep(time.Second)
	}
	_ = n.Close()
	_ = h.Close()
	synctest.Wait()
	if want == nil {
		if len(nf.of(FactAdmitted)) == 0 || len(hf.of(FactAdmitted)) == 0 {
			t.Fatalf("refused: node %+v hub %+v", nf.of(FactRefused), hf.of(FactRefused))
		}
		return
	}
	r := nf.of(FactRefused)
	if len(r) == 0 || len(nf.of(FactAdmitted)) != 0 || len(hf.of(FactAdmitted)) != 0 {
		t.Fatalf("not refused: node %+v hub %+v", nf.l, hf.l)
	}
	if want != errAny && !errors.Is(r[0].Err, want) {
		t.Fatalf("refused with %v, want %v", r[0].Err, want)
	}
}

// The verifier on its own, for what the matrix does not reach: the
// signature algorithms, a panicking revocation hook, two issuers, a
// self-signed issuer, and the fallback of VerifyState.
func TestVerifyStateWith(t *testing.T) {
	type tc struct {
		sent         []sctest.Cert // the peer's certificate first
		iss          []sctest.Cert
		revoked      func(peer, issuer *x509.Certificate) bool
		def, chained bool // accepted with BACnetSCValidation, StrictX509Validation
	}
	cases := map[string]func() tc{
		"valid issuer": func() tc {
			c := siteCA()
			return tc{sent: []sctest.Cert{leafOf("hub", -time.Hour, day, &c)}, iss: []sctest.Cert{c}, def: true, chained: true}
		},
		"second of two issuers": func() tc {
			c := siteCA()
			return tc{sent: []sctest.Cert{leafOf("hub", -time.Hour, day, &c)}, iss: []sctest.Cert{siteCA(), c}, def: true, chained: true}
		},
		"expired issuer, no overlap with the peer certificate": func() tc {
			c := issueAt(sctest.Template{Name: "site CA", CA: true}, -3*day, -2*day, nil)
			return tc{sent: []sctest.Cert{leafOf("hub", -time.Hour, day, &c)}, iss: []sctest.Cert{c}, def: true}
		},
		"issuer not yet valid": func() tc {
			c := issueAt(sctest.Template{Name: "site CA", CA: true}, time.Hour, 3*day, nil)
			return tc{sent: []sctest.Cert{leafOf("hub", -time.Hour, day, &c)}, iss: []sctest.Cert{c}, def: true}
		},
		"self-signed peer configured as an issuer": func() tc {
			self := issueAt(sctest.Template{Name: "self-signed", CA: true}, -time.Hour, day, nil)
			return tc{sent: []sctest.Cert{self}, iss: []sctest.Cert{self}, def: true}
		},
		"SHA-1 signature": func() tc {
			c := siteCA()
			return tc{sent: []sctest.Cert{issueAt(sctest.Template{Name: "hub", SignatureAlgorithm: x509.ECDSAWithSHA1}, -time.Hour, day, &c)}, iss: []sctest.Cert{c}}
		},
		"MD5 signature": func() tc {
			c, root := md5Issuer()
			return tc{sent: []sctest.Cert{c}, iss: []sctest.Cert{{Cert: root}}}
		},
		"revocation hook panics": func() tc {
			c := siteCA()
			return tc{sent: []sctest.Cert{leafOf("hub", -time.Hour, day, &c)}, iss: []sctest.Cert{c},
				revoked: func(*x509.Certificate, *x509.Certificate) bool { panic("no") }}
		},
		"revocation hook: not revoked": func() tc {
			c := siteCA()
			return tc{sent: []sctest.Cert{leafOf("hub", -time.Hour, day, &c)}, iss: []sctest.Cert{c},
				revoked: func(*x509.Certificate, *x509.Certificate) bool { return false }, def: true, chained: true}
		},
		"self-signed peer not configured": func() tc {
			self := issueAt(sctest.Template{Name: "self-signed", CA: true}, -time.Hour, day, nil)
			return tc{sent: []sctest.Cert{self}, iss: []sctest.Cert{siteCA()}}
		},
		"signed by an expired intermediate not configured": func() tc {
			c := siteCA()
			inter := issueAt(sctest.Template{Name: "intermediate", CA: true}, -3*day, -day, &c)
			return tc{sent: []sctest.Cert{leafOf("hub", -2*day, day, &inter), inter}, iss: []sctest.Cert{c}}
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			c := mk()
			var sent []*x509.Certificate
			for _, x := range c.sent {
				sent = append(sent, x.Cert)
			}
			cs := tls.ConnectionState{Version: tls.VersionTLS13, PeerCertificates: sent}
			check := func(what string, want bool, got *x509.Certificate, err error) {
				t.Helper()
				switch {
				case want && (err != nil || got != sent[0]):
					t.Errorf("%s: refused: %v", what, err)
				case !want && !errors.Is(err, ErrPeerCertificate):
					t.Errorf("%s: accepted (%v)", what, err)
				}
			}
			iss := issuers(c.iss...)
			got, err := VerifyStateWith(cs, nil, time.Now(), VerifyOptions{Issuers: iss, Revoked: c.revoked})
			check("BACnetSCValidation", c.def, got, err)
			got, err = VerifyStateWith(cs, sctest.Pool(c.iss...), time.Now(), VerifyOptions{Issuers: iss, Mode: StrictX509Validation, Revoked: c.revoked})
			check("StrictX509Validation", c.chained, got, err)
			// From a pool alone, with the revocation hook.
			got, err = VerifyStateWith(cs, sctest.Pool(c.iss...), time.Now(), VerifyOptions{Mode: StrictX509Validation, Revoked: c.revoked})
			check("StrictX509Validation, RootCAs alone", c.chained, got, err)
			if c.revoked == nil {
				got, err = VerifyState(cs, sctest.Pool(c.iss...), time.Now())
				check("VerifyState", c.chained, got, err)
			}
		})
	}
}

func TestVerifyStateWithErrors(t *testing.T) {
	p := newPKI(t)
	cs := tls.ConnectionState{Version: tls.VersionTLS13, PeerCertificates: []*x509.Certificate{p.hub.Cert}}
	for name, c := range map[string]struct {
		roots *x509.CertPool
		opts  VerifyOptions
	}{
		"no issuers, no roots": {nil, VerifyOptions{}},
		"roots alone":          {sctest.Pool(p.ca), VerifyOptions{}},
		"a nil issuer":         {nil, VerifyOptions{Issuers: []*x509.Certificate{nil}}},
		"roots differ":         {sctest.Pool(siteCA()), p.verify()},
		"unknown mode":         {nil, VerifyOptions{Issuers: issuers(p.ca), Mode: 7}},
	} {
		if _, err := VerifyStateWith(cs, c.roots, time.Now(), c.opts); !errors.Is(err, ErrTLSConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := VerifyStateWith(tls.ConnectionState{Version: tls.VersionTLS13}, nil, time.Now(), p.verify()); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("no certificate: %v", err)
	}
	cs.Version = tls.VersionTLS12
	if _, err := VerifyStateWith(cs, nil, time.Now(), p.verify()); !errors.Is(err, ErrTLSVersion) {
		t.Fatalf("TLS 1.2: %v", err)
	}
	// Options trust never returns: no issuer and no store is refused,
	// never verified against the system roots.
	cs.Version = tls.VersionTLS13
	now := func() time.Time { return time.Now() }
	if err := verifyState(cs, nil, now, VerifyOptions{}, nil); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("no issuers: %v", err)
	}
	if err := verifyState(cs, nil, now, VerifyOptions{Mode: StrictX509Validation}, nil); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("no store: %v", err)
	}
	if s := ValidationMode(7).String(); s != "ValidationMode(7)" {
		t.Fatal(s)
	}
}

func TestTLSConfigWithRejects(t *testing.T) {
	p := newPKI(t)
	other := siteCA()
	for name, c := range map[string]struct {
		base *tls.Config
		opts VerifyOptions
		says string
	}{
		"no issuer certificates": {base(p.node), VerifyOptions{}, "VerifyOptions.Issuers"},
		"RootCAs alone":          {p.nodeTLS(), VerifyOptions{}, "StrictX509Validation"},
		"a nil issuer":           {base(p.node), VerifyOptions{Issuers: []*x509.Certificate{p.ca.Cert, nil}}, "nil"},
		"RootCAs differs":        {sctest.Config(p.node.TLS(), other), p.verify(), "differs"},
		"ClientCAs differs":      {&tls.Config{Certificates: []tls.Certificate{p.node.TLS()}, ClientCAs: sctest.Pool(other)}, p.verify(), "ClientCAs"},
		"unknown mode":           {base(p.node), VerifyOptions{Issuers: issuers(p.ca), Mode: -1}, "ValidationMode(-1)"},
	} {
		if _, err := TLSConfigWith(c.base, c.opts); !errors.Is(err, ErrTLSConfig) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := TLSConfig(p.nodeTLS()); !errors.Is(err, ErrTLSConfig) { //nolint:staticcheck // SA1019: the deprecated function fails
		t.Fatalf("TLSConfig: %v", err)
	}
	// RootCAs that hold exactly Issuers; the stores are Issuers when base
	// has none; StrictX509Validation from RootCAs alone.
	if _, err := TLSConfigWith(p.nodeTLS(), p.verify()); err != nil {
		t.Fatalf("RootCAs equal to Issuers: %v", err)
	}
	c, err := TLSConfigWith(base(p.node), p.verify())
	if err != nil || !c.RootCAs.Equal(sctest.Pool(p.ca)) || !c.ClientCAs.Equal(c.RootCAs) {
		t.Fatalf("stores %v", err)
	}
	if _, err := TLSConfigWith(p.nodeTLS(), VerifyOptions{Mode: StrictX509Validation}); err != nil {
		t.Fatalf("StrictX509Validation from RootCAs: %v", err)
	}
}

// The handshake through GetConfigForClient gets the same options, and
// TLSConfigWith, the node and the hub keep their own copy of Issuers.
func TestTLSConfigWithOptions(t *testing.T) {
	p := newPKI(t)
	expired := issueAt(sctest.Template{Name: "site CA", CA: true}, -3*day, -day, nil)
	node, hubCert := leafOf("node", -2*day, day, &expired), leafOf("hub", -2*day, day, &expired)
	def := VerifyOptions{Issuers: issuers(expired)}
	strict := VerifyOptions{Issuers: def.Issuers, Mode: StrictX509Validation}
	cfg := func(b *tls.Config, opts VerifyOptions) *tls.Config {
		t.Helper()
		c, err := TLSConfigWith(b, opts)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	pipe := func(n, h *tls.Config) error {
		pair, err := sctest.Pipe(context.Background(), n, h, SubprotocolHub, 0)
		if err == nil {
			pair.Client.Abort()
			pair.Server.Abort()
		}
		return err
	}
	hub := base(hubCert)
	hub.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return base(hubCert), nil }
	if err := pipe(cfg(base(node), def), cfg(hub, strict)); !errors.Is(err, ErrPeerCertificate) {
		t.Fatalf("selected configuration, StrictX509Validation: %v", err)
	}
	if err := pipe(cfg(base(node), def), cfg(hub, def)); err != nil {
		t.Fatalf("selected configuration, BACnetSCValidation: %v", err)
	}
	iss := issuers(expired)
	n := cfg(base(node), VerifyOptions{Issuers: iss})
	iss[0] = p.ca.Cert
	if err := pipe(n, cfg(base(hubCert), def)); err != nil {
		t.Fatalf("after the slice changed: %v", err)
	}
	// The node: its handshake and its check after it use its copy.
	synctest.Test(t, func(t *testing.T) {
		ca := siteCA()
		q := pki{ca: ca, node: leafOf("node", -time.Hour, day, &ca), hub: leafOf("hub", -time.Hour, day, &ca)}
		l := newPipeListener()
		h := mustHub(t, hubConfig(q, l, nil))
		var f facts
		cfg := nodeConfig(q, l, &f)
		cfg.Dialer = ignoring{l: l, tls: &tls.Config{Certificates: []tls.Certificate{q.node.TLS()}, MinVersion: tls.VersionTLS13,
			InsecureSkipVerify: true}} //nolint:gosec // G402: the node's own check
		n := mustNode(t, cfg)
		cfg.Verify.Issuers[0] = siteCA().Cert
		_ = n.WaitConnected(context.Background())
		_ = n.Close()
		_ = h.Close()
		if len(f.of(FactAdmitted)) == 0 {
			t.Fatalf("refused %+v", f.of(FactRefused))
		}
	})
}
