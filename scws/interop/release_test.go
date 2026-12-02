//go:build interop && !scws_tree

// SPDX-License-Identifier: MIT

package interop

import (
	"crypto/x509"

	"github.com/otfabric/go-bacnet/sc"
)

// nodeTree and hubTree configure a node and a hub function. The go-bacnet
// release this module requires verifies against tls.Config.RootCAs alone
// and sends no Hello header option; the working tree (make interop-sc, tag
// scws_tree) needs the issuer certificates (sc.VerifyOptions.Issuers) and
// the legacy compatibility mode for bacnet-stack 1.7.0 (LegacyHello), both
// go-bacnet v0.20.0. This file goes when the module requires v0.20.0.
func nodeTree(*sc.NodeConfig, *x509.Certificate) {}

func hubTree(*sc.HubConfig, *x509.Certificate) {}
