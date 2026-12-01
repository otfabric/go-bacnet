// SPDX-License-Identifier: MIT

// Package interop holds the BACnet/SC peer assertions, gated by
// -tags=interop: go-bacnet's node and hub function (package sc over the
// scws transport) against the bacnet-stack BACnet/SC image of
// github.com/otfabric/bacnet-interop (adapters/bacnet-stack-sc, upstream
// bacnet-stack 1.7.0 with libwebsockets).
//
//	make interop-sc-pinned  # pull the image pinned in bacnet-interop-sc-pin.json and run
//	make interop-sc         # run against the image BACNET_STACK_SC_IMAGE names
//
// Both targets build this package against the working tree of both modules
// (a temporary go.work), not against the go-bacnet release scws requires.
//
// The suite lives in the scws module because the core module has no
// dependency outside the standard library (docs/adr/0001): a BACnet/SC
// connection needs a WebSocket.
//
// Each test starts its own containers and certificates (a throwaway PKI
// issued per test). The containers publish their port on 127.0.0.1, and a
// container reaches a hub function of this process at host.docker.internal
// (--add-host host.docker.internal:host-gateway), so the suite runs the
// same way on Linux and on Docker Desktop.
//
// Environment (all optional):
//
//	BACNET_INTEROP_ROOT          bacnet-interop checkout (default ../../../bacnet-interop)
//	BACNET_STACK_SC_IMAGE        default bacnet-interop-bacnet-stack-sc:local
//	BACNET_INTEROP_REQUIRED      if non-empty (or CI is), a missing image, fixture or Docker fails instead of skipping
//	BACNET_SC_INTEROP_RESULTS    write the run's results (interop-result-v1) to this file
//
// Scenarios between go-bacnet and go-bacnet are regression tests
// (suite "regression" in the results), never interoperability evidence.
//
// See INTEROP.md.
package interop
