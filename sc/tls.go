// SPDX-License-Identifier: MIT

package sc

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/otfabric/go-bacnet/internal/guard"
)

// Errors of TLSConfig and of the verification of a peer (AB.7.4).
var (
	// ErrTLSConfig is a *tls.Config, or VerifyOptions, that cannot be made
	// a BACnet/SC configuration.
	ErrTLSConfig = errors.New("sc: TLS configuration")
	// ErrPeerCertificate is a peer whose operational certificate the
	// verification refuses (VerifyOptions): absent, not valid at the
	// current time, signed with an algorithm that is not accepted, not
	// directly signed by a configured issuer certificate, revoked, or, with
	// StrictX509Validation, refused by Go's chain validation.
	ErrPeerCertificate = errors.New("sc: peer certificate refused")
	// ErrTLSVersion is a connection that did not negotiate TLS 1.3.
	ErrTLSVersion = errors.New("sc: TLS version other than 1.3")
)

// ValidationMode selects how a peer's operational certificate is
// verified.
type ValidationMode int

const (
	// BACnetSCValidation is the verification of ANSI/ASHRAE 135-2024,
	// AB.7.4 (printed pp. 1488-1489), and the default: the peer's
	// operational certificate is well formed, valid at the current time,
	// not revoked when that is known, and directly signed by one of the
	// configured issuer certificates (VerifyOptions.Issuers): its signature
	// validates with that certificate's public key. Nothing else is
	// checked of either certificate.
	BACnetSCValidation ValidationMode = iota
	// StrictX509Validation is hardening an installation enables (AB.7.4
	// permits additional checks only when specifically enabled): every
	// check of BACnetSCValidation, and in addition Go's chain validation
	// (x509.Certificate.Verify) of a chain of the peer's certificate and
	// one issuer certificate: the issuer certificate's validity period,
	// its basic constraints (a CA) and key usage (certificate signing),
	// name constraints and unhandled critical extensions of both. It never
	// accepts what BACnetSCValidation refuses. It is the only mode that
	// works from a RootCAs pool alone, and the verification of go-bacnet
	// v0.19.0 and earlier.
	StrictX509Validation
)

// String returns the name of the mode.
func (m ValidationMode) String() string {
	switch m {
	case BACnetSCValidation:
		return "BACnetSCValidation"
	case StrictX509Validation:
		return "StrictX509Validation"
	}
	return fmt.Sprintf("ValidationMode(%d)", int(m))
}

// VerifyOptions configure the verification of a peer's operational
// certificate, in the TLS handshake (TLSConfigWith) and after it
// (VerifyStateWith, the node, the hub).
//
// The verification, in both modes, of the peer's operational certificate:
//
//   - well formed (AB.7.4 (a)): crypto/x509 parsed it (DER, the
//     certificate structure of RFC 5280, the same signature algorithm
//     inside and outside the signed part), which the TLS stack did;
//   - valid at the current time (b): not before NotBefore, not after
//     NotAfter;
//   - signed with an accepted algorithm: ECDSA or RSA (PKCS #1 v1.5 or
//     PSS) with SHA-256, SHA-384 or SHA-512, or Ed25519. An MD5 or SHA-1
//     signature is refused, and the handshake aborted with bad_certificate,
//     as TLS 1.3, which AB.7.4 requires, has it: RFC 8446, 4.4.2.4 requires
//     that for MD5 and recommends it for SHA-1. Only the signatures the
//     verification validates are restricted: an issuer certificate's own
//     signature, whatever its algorithm, is never validated, since its
//     public key is the trust anchor;
//   - directly signed by one of Issuers (d): its signature validates with
//     the issuer certificate's public key (x509.Certificate.CheckSignature).
//     The certificates the peer sends after its own are never used;
//   - not revoked (c): Revoked, when set, reports it.
//
// StrictX509Validation adds Go's chain validation.
type VerifyOptions struct {
	// Issuers are the locally configured issuer certificates (AB.7.4 (d),
	// the CA certificates of the operational credentials): the only source
	// of trust, never the peer's certificates or the system roots. More
	// than one is allowed, for a rotation. Required, unless Mode is
	// StrictX509Validation and the tls.Config has RootCAs. TLSConfigWith
	// uses them as RootCAs and ClientCAs when the tls.Config has none;
	// when it has RootCAs, it must hold exactly these certificates.
	// TLSConfigWith, the node and the hub keep their own copy.
	Issuers []*x509.Certificate
	// Mode is the verification; BACnetSCValidation by default.
	Mode ValidationMode
	// Revoked reports whether the peer's operational certificate, directly
	// signed by issuer, is known to be revoked (AB.7.4 (c); how the
	// installation knows is a local matter). A revoked certificate is
	// refused; a panic or runtime.Goexit in Revoked refuses it too, and
	// the node or hub goes on as after any refusal. Nil: no revocation
	// information. It is called during the handshake and after it, on a
	// goroutine of its own, with copies of the certificates, and must
	// return at once. One that does not is waited for until a bound, then
	// refuses the connection and is counted in the node's or hub's
	// Abandoned until it returns: after the handshake, the connect wait
	// timeout (ConnectWait); in the node's handshake, the same, since the
	// whole opening of the connection is bounded by it; in the hub's
	// handshake, the listener's handshake timeout (scws HandshakeTimeout),
	// which counts it in the listener's statistics.
	Revoked func(peer, issuer *x509.Certificate) bool
}

// TLSConfig is TLSConfigWith(base, VerifyOptions{}). The default
// verification needs the issuer certificates, which a tls.Config cannot
// carry, so it always fails with ErrTLSConfig, saying how to supply them.
//
// Deprecated: Use TLSConfigWith with VerifyOptions.Issuers, or with
// StrictX509Validation to verify against base.RootCAs as v0.19.0 did.
func TLSConfig(base *tls.Config) (*tls.Config, error) {
	return TLSConfigWith(base, VerifyOptions{})
}

// TLSConfigWith returns the configuration of both peers of a BACnet/SC
// connection (AB.7.4): a clone of base with the requirements of Annex AB
// enforced, and the peer verified as opts says. Nothing set in base can
// weaken them.
//
// base must hold the operational certificate with its private key
// (Certificates, GetCertificate or GetClientCertificate; AB.7.4.1.1).
// opts must hold the issuer certificates (VerifyOptions.Issuers); with
// StrictX509Validation, base.RootCAs alone will do. A configuration with
// RootCAs and no Issuers in BACnetSCValidation is refused: an
// x509.CertPool cannot list its certificates, so the direct signature
// cannot be verified from it. With both, RootCAs must hold exactly
// Issuers; ClientCAs, when set, must be the same store. A MaxVersion below
// TLS 1.3 is an error, and so is a CurvePreferences that leaves out
// tls.CurveP256: the TLS V1.3 cipher suite application profile of AB.7.4
// requires key exchange with secp256r1. Its cipher suite
// TLS_AES_128_GCM_SHA256 and its signature ecdsa_secp256r1_sha256 are
// always enabled by crypto/tls in TLS 1.3.
//
// The result, whatever base held:
//
//   - negotiates TLS 1.3 only (MinVersion);
//   - asks for and requires the peer's certificate in both directions
//     (ClientAuth RequireAnyClientCert, mutual authentication);
//   - verifies the peer's operational certificate itself, in
//     VerifyConnection, which crypto/tls calls on every handshake, as
//     VerifyStateWith does with opts. No host name, subject, Subject
//     Alternative Name or extended key usage is checked: AB.7.4 makes none
//     of them a connection criterion. crypto/tls's own verification is
//     therefore off (InsecureSkipVerify, ClientAuth without verification);
//     this replaces it, it never leaves a connection unverified;
//   - runs base's VerifyPeerCertificate and VerifyConnection after that
//     verification, so that they can refuse a connection it accepts and
//     never accept one it refuses: that is where an installation adds
//     identity checks. They are called only for a peer that passed; the
//     verifiedChains and VerifiedChains they get are empty, since
//     crypto/tls built no chain;
//   - disables session resumption (every connection presents and verifies
//     a certificate) and offers http/1.1 as the only ALPN protocol
//     (RFC 6455);
//   - passes the configuration base's GetConfigForClient returns through
//     TLSConfigWith with the same opts too, so that a server cannot select
//     a weaker one for a connection; one TLSConfigWith refuses fails that
//     handshake.
//
// The node and the hub verify every connection's state again after the
// handshake (VerifyStateWith, with NodeConfig.Verify or HubConfig.Verify,
// the options their handshake uses), so a transport that ignored this
// configuration cannot connect an unverified peer.
func TLSConfigWith(base *tls.Config, opts VerifyOptions) (*tls.Config, error) {
	if base == nil {
		return nil, fmt.Errorf("%w: nil", ErrTLSConfig)
	}
	if len(base.Certificates) == 0 && base.GetCertificate == nil && base.GetClientCertificate == nil {
		return nil, fmt.Errorf("%w: no operational certificate", ErrTLSConfig)
	}
	opts, roots, err := trust(opts, base.RootCAs)
	if err != nil {
		return nil, err
	}
	if base.ClientCAs != nil && !base.ClientCAs.Equal(roots) {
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
			return TLSConfigWith(chosen, opts)
		}
	}
	now := c.Time
	verifyPeer, verifyConn := c.VerifyPeerCertificate, c.VerifyConnection
	c.MinVersion = tls.VersionTLS13
	c.RootCAs = roots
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
		if err := verifyState(cs, roots, clock(now), opts, nil); err != nil {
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

// trust checks opts and returns them with their own copy of Issuers, and
// the store of issuer certificates: a pool of Issuers, or roots with
// StrictX509Validation and no Issuers.
func trust(opts VerifyOptions, roots *x509.CertPool) (VerifyOptions, *x509.CertPool, error) {
	if opts.Mode != BACnetSCValidation && opts.Mode != StrictX509Validation {
		return opts, nil, fmt.Errorf("%w: unknown %s", ErrTLSConfig, opts.Mode)
	}
	if slices.Contains(opts.Issuers, nil) {
		return opts, nil, fmt.Errorf("%w: a nil issuer certificate", ErrTLSConfig)
	}
	opts.Issuers = slices.Clone(opts.Issuers)
	if len(opts.Issuers) == 0 {
		switch {
		case roots == nil:
			return opts, nil, fmt.Errorf("%w: no issuer certificates: set VerifyOptions.Issuers (NodeConfig.Verify, HubConfig.Verify) to the CA certificates", ErrTLSConfig)
		case opts.Mode != StrictX509Validation:
			return opts, nil, fmt.Errorf("%w: RootCAs without VerifyOptions.Issuers: set Issuers to the CA certificates, which BACnetSCValidation (AB.7.4) needs, or select StrictX509Validation to verify against RootCAs", ErrTLSConfig)
		}
		return opts, roots, nil
	}
	pool := x509.NewCertPool()
	for _, c := range opts.Issuers {
		pool.AddCert(c)
	}
	if roots != nil && !roots.Equal(pool) {
		return opts, nil, fmt.Errorf("%w: RootCAs differs from VerifyOptions.Issuers", ErrTLSConfig)
	}
	return opts, pool, nil
}

func clock(now func() time.Time) func() time.Time {
	if now == nil {
		return time.Now
	}
	return now
}

// VerifyState is VerifyStateWith(cs, roots, now, VerifyOptions{Mode:
// StrictX509Validation}): the verification against a pool alone, as in
// v0.19.0 and earlier. VerifyStateWith with the issuer certificates
// verifies as AB.7.4 asks.
func VerifyState(cs tls.ConnectionState, roots *x509.CertPool, now time.Time) (*x509.Certificate, error) {
	return VerifyStateWith(cs, roots, now, VerifyOptions{Mode: StrictX509Validation})
}

// VerifyStateWith verifies an established TLS connection: TLS 1.3, and the
// peer's operational certificate as opts says (VerifyOptions) at now. The
// issuer certificates are opts.Issuers; roots is used only with
// StrictX509Validation and no Issuers, and must otherwise be nil or hold
// exactly Issuers. Options TLSConfigWith refuses are an ErrTLSConfig. It
// returns the verified peer certificate. The node and the hub call it on
// every connection after the handshake, with the options of the
// handshake; it is exported for transports and tests.
func VerifyStateWith(cs tls.ConnectionState, roots *x509.CertPool, now time.Time, opts VerifyOptions) (*x509.Certificate, error) {
	opts, roots, err := trust(opts, roots)
	if err != nil {
		return nil, err
	}
	if err := verifyState(cs, roots, func() time.Time { return now }, opts, nil); err != nil {
		return nil, err
	}
	return cs.PeerCertificates[0], nil
}

// verifyState verifies cs with opts and roots as trust returned them. call
// runs opts.Revoked, the application's code: guard.Call when nil.
func verifyState(cs tls.ConnectionState, roots *x509.CertPool, now func() time.Time, opts VerifyOptions, call func(func()) guard.Result) error {
	if cs.Version != tls.VersionTLS13 {
		return fmt.Errorf("%w (0x%04X)", ErrTLSVersion, cs.Version)
	}
	if len(cs.PeerCertificates) == 0 {
		return fmt.Errorf("%w: no certificate", ErrPeerCertificate)
	}
	peer, at := cs.PeerCertificates[0], now()
	// (b)
	if at.Before(peer.NotBefore) || at.After(peer.NotAfter) {
		return fmt.Errorf("%w: not valid at %s (valid %s to %s)", ErrPeerCertificate, at.UTC().Format(time.RFC3339),
			peer.NotBefore.UTC().Format(time.RFC3339), peer.NotAfter.UTC().Format(time.RFC3339))
	}
	if !slices.Contains(signatureAlgorithms, peer.SignatureAlgorithm) {
		return fmt.Errorf("%w: signature algorithm %s not accepted", ErrPeerCertificate, peer.SignatureAlgorithm)
	}
	// (d)
	var issuer *x509.Certificate
	for _, c := range opts.Issuers {
		if c.CheckSignature(peer.SignatureAlgorithm, peer.RawTBSCertificate, peer.Signature) == nil {
			issuer = c
			break
		}
	}
	if issuer == nil && (len(opts.Issuers) > 0 || opts.Mode != StrictX509Validation) {
		return fmt.Errorf("%w: not signed directly by a configured issuer certificate", ErrPeerCertificate)
	}
	if opts.Mode == StrictX509Validation {
		if roots == nil {
			// Never the system roots.
			return fmt.Errorf("%w: no CA certificate store", ErrPeerCertificate)
		}
		ca, err := verifyChain(peer, roots, at)
		if err != nil {
			return err
		}
		if issuer == nil {
			issuer = ca // a pool alone
		}
	}
	// (c)
	if opts.Revoked != nil {
		return revoked(call, opts.Revoked, peer, issuer)
	}
	return nil
}

// signatureAlgorithms are the signature algorithms accepted for a peer's
// operational certificate, the one signature the default verification
// validates: no MD5 or SHA-1 (RFC 8446, 4.4.2.4).
var signatureAlgorithms = []x509.SignatureAlgorithm{
	x509.ECDSAWithSHA256, x509.ECDSAWithSHA384, x509.ECDSAWithSHA512,
	x509.SHA256WithRSA, x509.SHA384WithRSA, x509.SHA512WithRSA,
	x509.SHA256WithRSAPSS, x509.SHA384WithRSAPSS, x509.SHA512WithRSAPSS,
	x509.PureEd25519,
}

// revoked calls f through call (guard.Call when nil), with copies of the
// certificates: a change f makes to them changes nothing the caller holds.
// It returns an ErrPeerCertificate when f reports the certificate revoked
// or does not return (a panic, runtime.Goexit, or a call the caller stopped
// waiting for): the connection is refused.
func revoked(call func(func()) guard.Result, f func(peer, issuer *x509.Certificate) bool, peer, issuer *x509.Certificate) error {
	if call == nil {
		call = guard.Call
	}
	var r bool
	p, i := copyCertificate(peer), copyCertificate(issuer)
	res := call(func() { r = f(p, i) })
	switch {
	case !res.Returned:
		return fmt.Errorf("%w: revoked: the revocation check did not return: %s", ErrPeerCertificate, res)
	case r:
		return fmt.Errorf("%w: revoked", ErrPeerCertificate)
	}
	return nil
}

// verifyChain is Go's chain validation of peer against roots at now: a
// chain of peer and one certificate of roots, whose last certificate it
// returns.
func verifyChain(peer *x509.Certificate, roots *x509.CertPool, now time.Time) (*x509.Certificate, error) {
	chains, err := peer.Verify(x509.VerifyOptions{
		Roots:       roots,
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPeerCertificate, err)
	}
	for _, chain := range chains {
		// Intermediates is empty, so a chain is the peer's certificate,
		// possibly nothing else when it is itself in roots, or one CA.
		if len(chain) == 2 {
			return chain[1], nil
		}
	}
	return nil, fmt.Errorf("%w: not signed directly by a configured CA certificate", ErrPeerCertificate)
}
