//go:build interop && scws_tree

// SPDX-License-Identifier: MIT

package interop

import (
	"crypto/x509"

	"github.com/otfabric/go-bacnet/sc"
)

// nodeTree and hubTree configure a node and a hub function of the
// go-bacnet working tree (make interop-sc). See release_test.go.
//
//   - The default verification of AB.7.4 needs the issuer certificate
//     (sc.VerifyOptions.Issuers).
//   - bacnet-stack 1.7.0 predates the Hello header option (protocol
//     revision 29), so the go-bacnet peers run in the legacy compatibility
//     mode, which omits it (LegacyHello, LIMITATIONS.md). The default, the
//     Hello option in every Connect-Request and Connect-Accept, is tested
//     between go-bacnet's own node and hub (package sc) only.
func nodeTree(cfg *sc.NodeConfig, issuer *x509.Certificate) {
	cfg.Verify = sc.VerifyOptions{Issuers: []*x509.Certificate{issuer}}
	cfg.LegacyHello = true
}

func hubTree(cfg *sc.HubConfig, issuer *x509.Certificate) {
	cfg.Verify = sc.VerifyOptions{Issuers: []*x509.Certificate{issuer}}
	cfg.LegacyHello = true
}
