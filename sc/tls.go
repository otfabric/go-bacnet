// SPDX-License-Identifier: MIT

package sc

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Errors of TLSConfig and of the verification of a peer (AB.7.4).
var (
	// ErrTLSConfig is a *tls.Config that cannot be made a BACnet/SC
	// configuration.
	ErrTLSConfig = errors.New("sc: TLS configuration")
	// ErrPeerCertificate is a peer whose operational certificate does not
	// pass AB.7.4: absent, not valid at the current time, or not directly
	// signed by a configured CA certificate.
	ErrPeerCertificate = errors.New("sc: peer certificate refused")
	// ErrTLSVersion is a connection that did not negotiate TLS 1.3.
	ErrTLSVersion = errors.New("sc: TLS version other than 1.3")
)

// TLSConfig returns the configuration of both peers of a BACnet/SC
// connection (AB.7.4): a clone of base with the requirements of Annex AB
// enforced. Nothing set in base can weaken them.
//
// base must hold the operational credentials (AB.7.4.1.1): the operational
// certificate with its private key (Certificates, GetCertificate or
// GetClientCertificate) and the CA certificate store (RootCAs). ClientCAs,
// when set, must be the same pool as RootCAs: Annex AB has one store. A
// MaxVersion below TLS 1.3 is an error, and so is a CurvePreferences that
// leaves out tls.CurveP256: the cipher suite application profile of AB.7.4
// (Addendum 135-2020cd) requires key exchange with secp256r1. Its cipher
// suite TLS_AES_128_GCM_SHA256 and its signature ecdsa_secp256r1_sha256
// are always enabled by crypto/tls in TLS 1.3.
//
// The result, whatever base held:
//
//   - negotiates TLS 1.3 only (MinVersion);
//   - asks for and requires the peer's certificate in both directions
//     (ClientAuth RequireAnyClientCert, mutual authentication);
//   - verifies the peer's operational certificate itself, in
//     VerifyConnection: it is valid at the current time, and it is signed
//     directly by a certificate of RootCAs (a chain of the peer's
//     certificate and one CA certificate, built from RootCAs alone: the
//     intermediates the peer sends are not used). Go's chain validation
//     also checks the CA certificate's own validity period and
//     constraints. No host name, subject, Subject Alternative Name or
//     extended key usage is checked (AB.7.4: no additional checks by
//     default). Go's own verification is therefore off
//     (InsecureSkipVerify, ClientAuth without verification): this
//     replaces it, it never leaves a connection unverified;
//   - runs base's VerifyPeerCertificate and VerifyConnection after that
//     verification, so that they can refuse a connection it accepts and
//     never accept one it refuses. That is where an installation enables
//     additional checks and revocation (AB.7.4 (c), a local matter);
//   - disables session resumption (every connection presents and verifies
//     a certificate) and offers http/1.1 as the only ALPN protocol
//     (RFC 6455);
//   - passes the configuration base's GetConfigForClient returns through
//     TLSConfig too, so that a server cannot select a weaker one for a
//     connection; one TLSConfig refuses fails that handshake.
//
// The node and the hub verify every connection's state again after the
// handshake (VerifyState), so a transport that ignored this configuration
// cannot connect an unverified peer.
func TLSConfig(base *tls.Config) (*tls.Config, error) {
	if base == nil {
		return nil, fmt.Errorf("%w: nil", ErrTLSConfig)
	}
	if len(base.Certificates) == 0 && base.GetCertificate == nil && base.GetClientCertificate == nil {
		return nil, fmt.Errorf("%w: no operational certificate", ErrTLSConfig)
	}
	if base.RootCAs == nil {
		return nil, fmt.Errorf("%w: no CA certificate store (RootCAs)", ErrTLSConfig)
	}
	if base.ClientCAs != nil && !base.ClientCAs.Equal(base.RootCAs) {
		return nil, fmt.Errorf("%w: ClientCAs differs from RootCAs", ErrTLSConfig)
	}
	if base.MaxVersion != 0 && base.MaxVersion < tls.VersionTLS13 {
		return nil, fmt.Errorf("%w: MaxVersion below TLS 1.3", ErrTLSConfig)
	}
	if len(base.CurvePreferences) > 0 && !slices.Contains(base.CurvePreferences, tls.CurveP256) {
		return nil, fmt.Errorf("%w: CurvePreferences without secp256r1 (P-256)", ErrTLSConfig)
	}
	c := base.Clone()
	if forClient := c.GetConfigForClient; forClient != nil {
		c.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			chosen, err := forClient(hello)
			if err != nil || chosen == nil {
				return chosen, err
			}
			return TLSConfig(chosen)
		}
	}
	roots := c.RootCAs
	now := c.Time
	verifyPeer, verifyConn := c.VerifyPeerCertificate, c.VerifyConnection
	c.MinVersion = tls.VersionTLS13
	c.ClientCAs = roots
	c.ClientAuth = tls.RequireAnyClientCert
	// Go's verification checks the host name and the extended key usage,
	// which AB.7.4 forbids by default; VerifyConnection below verifies the
	// peer instead, on every connection, resumed or not.
	c.InsecureSkipVerify = true //nolint:gosec // G402: verified in VerifyConnection (AB.7.4)
	// base's VerifyPeerCertificate runs inside VerifyConnection, after the
	// AB.7.4 verification; Go would call it before.
	c.VerifyPeerCertificate = nil
	c.VerifyConnection = func(cs tls.ConnectionState) error {
		if err := verifyState(cs, roots, clock(now)); err != nil {
			return err
		}
		if verifyPeer != nil {
			raw := make([][]byte, len(cs.PeerCertificates))
			for i, cert := range cs.PeerCertificates {
				raw[i] = cert.Raw
			}
			if err := verifyPeer(raw, nil); err != nil {
				return err
			}
		}
		if verifyConn != nil {
			return verifyConn(cs)
		}
		return nil
	}
	c.SessionTicketsDisabled = true
	c.ClientSessionCache = nil
	c.NextProtos = []string{"http/1.1"}
	return c, nil
}

func clock(now func() time.Time) func() time.Time {
	if now == nil {
		return time.Now
	}
	return now
}

// VerifyState verifies an established TLS connection as AB.7.4 asks: TLS
// 1.3, and the peer's operational certificate valid at now and signed
// directly by a certificate of roots. It returns the verified peer
// certificate. The node and the hub call it on every connection after the
// handshake; it is exported for transports and tests.
func VerifyState(cs tls.ConnectionState, roots *x509.CertPool, now time.Time) (*x509.Certificate, error) {
	if err := verifyState(cs, roots, func() time.Time { return now }); err != nil {
		return nil, err
	}
	return cs.PeerCertificates[0], nil
}

func verifyState(cs tls.ConnectionState, roots *x509.CertPool, now func() time.Time) error {
	if cs.Version != tls.VersionTLS13 {
		return fmt.Errorf("%w (0x%04X)", ErrTLSVersion, cs.Version)
	}
	if len(cs.PeerCertificates) == 0 {
		return fmt.Errorf("%w: no certificate", ErrPeerCertificate)
	}
	if roots == nil {
		return fmt.Errorf("%w: no CA certificate store", ErrPeerCertificate)
	}
	leaf := cs.PeerCertificates[0]
	chains, err := leaf.Verify(x509.VerifyOptions{
		Roots:       roots,
		CurrentTime: now(),
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPeerCertificate, err)
	}
	for _, chain := range chains {
		// Intermediates is empty, so a chain is the peer's certificate,
		// possibly nothing else when it is itself in roots, or one CA.
		if len(chain) == 2 {
			return nil
		}
	}
	return fmt.Errorf("%w: not signed directly by a configured CA certificate", ErrPeerCertificate)
}
