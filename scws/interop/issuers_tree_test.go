//go:build interop && scws_tree

// SPDX-License-Identifier: MIT

package interop

import (
	"crypto/x509"

	"github.com/otfabric/go-bacnet/sc"
)

// nodeIssuers and hubIssuers configure the issuer certificate for the
// go-bacnet working tree (make interop-sc): the default verification of
// AB.7.4 needs it (sc.VerifyOptions.Issuers). See issuers_release_test.go.
func nodeIssuers(cfg *sc.NodeConfig, issuer *x509.Certificate) {
	cfg.Verify = sc.VerifyOptions{Issuers: []*x509.Certificate{issuer}}
}

func hubIssuers(cfg *sc.HubConfig, issuer *x509.Certificate) {
	cfg.Verify = sc.VerifyOptions{Issuers: []*x509.Certificate{issuer}}
}
