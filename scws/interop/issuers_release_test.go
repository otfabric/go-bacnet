//go:build interop && !scws_tree

// SPDX-License-Identifier: MIT

package interop

import (
	"crypto/x509"

	"github.com/otfabric/go-bacnet/sc"
)

// nodeIssuers and hubIssuers configure the issuer certificate. The go-bacnet
// release this module requires verifies against tls.Config.RootCAs alone;
// the working tree (make interop-sc, tag scws_tree) needs the issuer
// certificates (sc.VerifyOptions.Issuers, go-bacnet v0.20.0). This file goes
// when the module requires v0.20.0.
func nodeIssuers(*sc.NodeConfig, *x509.Certificate) {}

func hubIssuers(*sc.HubConfig, *x509.Certificate) {}
