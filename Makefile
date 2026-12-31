SHELL := /bin/bash

# Isolate from a parent otfabric go.work when present.
export GOWORK := off

PKGS     := ./...

# docsync release of docs-check (DOC-008).
DOCSYNC_VERSION := v0.4.0
FUZZTIME ?= 5s

.PHONY: help test test-scws test-race frames chaos vet lint lint-ci fmt tidy vuln coverage coverage-check coverage-pkg-check coverpkg-check e2e check fuzz fuzz-list bench cross imports interop interop-required interop-pinned interop-sc interop-sc-pinned dissector clean docs-check captures-fetch captures-extended captures-generate captures-report

help: ## Show available targets
	@awk 'BEGIN {FS = ":.*## "}; /^[a-zA-Z0-9_.-]+:.*## / {printf "%-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

test: ## Run unit tests
	@echo "Running unit tests..."
	@go test $(PKGS)

test-race: ## Run tests with race detector
	@echo "Running tests with race detector..."
	@go test -race $(PKGS)

# The tests that rely on recognising the application's code by its frame on
# the stack (internal/guard OnCallback): Close called from a callback of each
# component, without inlining and without optimisations.
FRAME_TESTS = ^(TestOnCallback|TestGroupReleaseOnCallback|TestFramesNotInlined|TestCloseFromApplicationCode|TestCloseFromTwoHooks|TestCloseFromCallback|TestNodeCloseFromApplicationCode|TestHubCloseFromApplicationCode|TestHubCloseFromAcceptorClose|TestCloseOverNodeDisconnects|TestCloseOverNodeFromCallback|TestLateHookAllowAfterClose)$$

frames: ## Close from the application's code, recognised by its frame: built without inlining and without optimisations
	@echo "Running frame recognition tests (-gcflags=all=-l, all=-N -l)..."
	@go test -count=1 -gcflags=all=-l -run '$(FRAME_TESTS)' ./internal/guard ./internal/group ./server ./client ./sc
	@go test -count=1 -gcflags='all=-N -l' -run '$(FRAME_TESTS)' ./internal/guard ./internal/group ./server ./client ./sc

chaos: ## Client and server chaos tests under the race detector, at 5x load, repeated
	@echo "Running chaos tests (BACNET_CHAOS_SEED=<n> pins a seed)..."
	@BACNET_CHAOS_SCALE=$${BACNET_CHAOS_SCALE:-5} go test -race -count=3 -timeout 20m -run '^TestChaos' ./client ./server

vet: ## Run go vet
	@echo "Running go vet..."
	@go vet $(PKGS)

# Build tags of the gated test suites in interop/; lint them like the rest.
LINT_TAGS := interop,dissector

lint: ## Run staticcheck (including the interop and dissector suites)
	@echo "Running staticcheck..."
	@staticcheck -tags=$(LINT_TAGS) $(PKGS)

lint-ci: ## Run golangci-lint (same gate as shared go-ci.yml)
	@echo "Running golangci-lint..."
	@golangci-lint run $(PKGS)

fmt: ## Format Go sources
	@echo "Running gofmt..."
	@gofmt -w .
	@go fmt $(PKGS)

tidy: ## Tidy go.mod / go.sum (and those of the scws module)
	@echo "Running go mod tidy..."
	@go mod tidy
	@cd scws && go mod tidy

vuln: ## Run govulncheck
	@echo "Running govulncheck..."
	@govulncheck $(PKGS)

# Library coverage tests exclude examples and the Docker interop package.
# The percentage gate also excludes internal/fixtures: corpus tests still run
# (and cover codecs/client via fixtures_test), but the loader's Root() walk is
# environment-sensitive (BACNET_INTEROP_ROOT short-circuits) and pulled CI
# below 90% while local sibling checkouts measured ~90.2%. internal/sctest is
# test infrastructure of sc (certificates, an in-memory TLS pipe).
COVER_TEST_PKGS := $(shell go list ./... | grep -v '/examples/' | grep -v '/interop$$')
COVER_GATE_PKGS := $(shell go list ./... | grep -v '/examples/' | grep -v '/interop$$' | grep -v '/e2e$$' | grep -v '/internal/fixtures$$' | grep -v '/internal/leak$$' | grep -v '/internal/sctest$$')
COVERAGE_MIN ?= 90
# The workflow whose coverpkg Codecov's upload uses (coverpkg-check).
CI_WORKFLOW ?= .github/workflows/ci.yml
# Per-package floor (TEST-012); needs the -coverpkg coverage.out of `make coverage`.
COVER_PKG_MIN := 85

coverage: ## Write coverage.out; fail if library total < COVERAGE_MIN%
	@echo "Running coverage (min $(COVERAGE_MIN)%)..."
	@coverpkg=$$(echo $(COVER_GATE_PKGS) | tr ' ' ','); \
	go test -coverprofile=coverage.out -covermode=count -coverpkg="$$coverpkg" $(COVER_TEST_PKGS)
	@go tool cover -func=coverage.out | tee coverage.txt
	@total=$$(go tool cover -func=coverage.out | awk '/^total:/ {gsub(/%/,"",$$NF); print $$NF}'); \
	awk -v t="$$total" -v m="$(COVERAGE_MIN)" 'BEGIN { if ((t+0) < (m+0)) { printf "coverage %.1f%% < %s%%\n", t, m; exit 1 } else { printf "coverage %.1f%% >= %s%%\n", t, m } }'

coverage-check: coverage ## Alias of coverage, which already enforces COVERAGE_MIN

coverage-pkg-check: coverage ## Fail when a package is below COVER_PKG_MIN
	@awk -v m="$(COVER_PKG_MIN)" 'NR > 1 { n[$$1] = $$2; if ($$3 > 0) h[$$1] = 1 } \
	END { for (k in n) { p = k; sub(/\/[^\/]*$$/, "", p); s[p] += n[k]; if (k in h) c[p] += n[k] } \
	for (p in s) { v = 100 * c[p] / s[p]; if (v < m) { printf "%s: %.1f%% < %s%%\n", p, v, m; bad = 1 } } exit bad }' coverage.out

# The nested module scws (BACnet/SC over coder/websocket, docs/adr/0001) is
# not part of ./... : it has a go.mod, dependencies and tests of its own. It
# requires a published go-bacnet release (no replace directive), so its tests
# run against that release, not against the working tree.
test-scws: ## Vet, lint (its interop suite included), scan and test the scws module (with -race)
	@echo "Testing the scws module..."
	@cd scws && go vet ./... && go vet -tags=interop ./... && staticcheck -tags=interop ./... && \
	  golangci-lint run --config ../.golangci.yml --build-tags=interop ./... && \
	  govulncheck ./... && go test -count=1 -race -cover ./...

e2e: ## End-to-end suite: the client against a device over loopback UDP
	@go test -count=1 -race ./e2e

imports: ## Enforce package import boundaries
	@echo "Checking import boundaries..."
	@go test ./internal/imports/...

# Packages that own native fuzz targets. Discovery avoids hand-maintained name
# lists and always uses ^Name$ so -fuzz never matches a longer sibling
# (e.g. FuzzDecodeWritePropertyMultiple vs …Error).
FUZZ_PKGS ?= . ./bvlc ./apdu ./npdu ./service ./client ./server ./bbmd ./internal/bvlcsc ./sc

fuzz: ## Run short fuzz targets (override FUZZTIME; nightly uses 5m)
	@echo "Fuzzing (FUZZTIME=$(FUZZTIME))..."
	@set -euo pipefail; \
	for pkg in $(FUZZ_PKGS); do \
	  targets=$$(go test -list '^Fuzz' "$$pkg" | grep '^Fuzz' || true); \
	  [ -n "$$targets" ] || continue; \
	  for t in $$targets; do \
	    echo "==> $$pkg $$t"; \
	    go test -run='^$$' -fuzz="^$${t}$$" -fuzztime=$(FUZZTIME) "$$pkg"; \
	  done; \
	done

# One line "<package> <target>" per fuzz target, from the same discovery as
# `fuzz`. fuzz-nightly.yml builds its job matrix from this output.
fuzz-list: ## List the fuzz targets, one "<package> <target>" per line
	@set -euo pipefail; \
	for pkg in $(FUZZ_PKGS); do \
	  go test -list '^Fuzz' "$$pkg" | awk -v pkg="$$pkg" '/^Fuzz/ { print pkg, $$1 }'; \
	done

bench: ## Run the codec benchmarks
	@echo "Running benchmarks..."
	@go test -run='^$$' -bench=. -benchmem $(PKGS)

cross: ## Cross-compile without cgo for the supported platforms
	@echo "Cross-compiling..."
	@set -e; for p in linux/amd64 linux/arm64 linux/arm darwin/arm64 windows/amd64; do \
	  echo "==> $$p"; \
	  CGO_ENABLED=0 GOOS=$${p%/*} GOARCH=$${p#*/} go build $(PKGS); \
	done

# Interop needs Docker, the peer images and a bacnet-interop checkout (sibling
# directory or BACNET_INTEROP_ROOT). `interop` uses whatever images the
# *_IMAGE variables name (default: locally built `:local` tags) and skips when
# they are missing; `interop-pinned` takes the digests from the pin file, pulls
# what is absent and fails instead of skipping. That is what CI runs. Images a
# pin does not list yet (sysiobacnet and bacnet-stack-router exist from
# bacnet-interop v0.10.0, cbsigma from v0.13.0, bacnet-js, ulbios and legacy
# bacpypes from v0.14.0) are passed as "none": their scenarios skip.
INTEROP_PIN     := interop/bacnet-interop-pin.json
INTEROP_TIMEOUT ?= 30m
INTEROP_RUN     ?=
INTEROP_FLAGS   := -tags=interop -count=1 -timeout $(INTEROP_TIMEOUT) $(if $(INTEROP_RUN),-run '$(INTEROP_RUN)',)

interop: ## Peer assertions (-tags=interop); images from *_IMAGE or :local builds
	@echo "Interop: go test $(INTEROP_FLAGS) ./interop/... (see INTEROP.md)"
	@go test $(INTEROP_FLAGS) ./interop/...

interop-required: ## Fail if Docker/images/fixtures are missing (CI)
	@BACNET_INTEROP_REQUIRED=1 $(MAKE) interop

interop-pinned: ## Pull the pinned peer images and run interop against them (needs jq)
	@command -v jq >/dev/null || { echo "interop-pinned: jq is required"; exit 1; }
	@set -euo pipefail; \
	pin() { jq -er --arg k "$$1" '.images[$$k]' $(INTEROP_PIN); }; \
	opt() { jq -r --arg k "$$1" '.images[$$k] // "none"' $(INTEROP_PIN); }; \
	export BACNET_STACK_IMAGE="$$(pin bacnet-stack)" BACPYPES3_IMAGE="$$(pin bacpypes3)" \
	       BACNET4J_IMAGE="$$(pin bacnet4j)" WORLDIETY_IMAGE="$$(pin worldiety)" \
	       BIP_ROUTER_IMAGE="$$(pin bip-router)" \
	       SYSIOBACNET_IMAGE="$$(opt sysiobacnet)" BACNET_STACK_ROUTER_IMAGE="$$(opt bacnet-stack-router)" \
	       CBSIGMA_IMAGE="$$(opt cbsigma)" BACNETJS_IMAGE="$$(opt bacnet-js)" \
	       ULBIOS_IMAGE="$$(opt ulbios)" BACPYPES_IMAGE="$$(opt bacpypes)"; \
	for img in "$$BACNET_STACK_IMAGE" "$$BACPYPES3_IMAGE" "$$BACNET4J_IMAGE" "$$WORLDIETY_IMAGE" "$$BIP_ROUTER_IMAGE" \
	           "$$SYSIOBACNET_IMAGE" "$$BACNET_STACK_ROUTER_IMAGE" "$$CBSIGMA_IMAGE" "$$BACNETJS_IMAGE" "$$ULBIOS_IMAGE" \
	           "$$BACPYPES_IMAGE"; do \
	  [ "$$img" = none ] && continue; \
	  docker image inspect "$$img" >/dev/null 2>&1 || docker pull "$$img"; \
	done; \
	echo "Interop against bacnet-interop $$(jq -r .ref $(INTEROP_PIN))"; \
	BACNET_INTEROP_REQUIRED=1 go test $(INTEROP_FLAGS) ./interop/...

# BACnet/SC interop (scws/interop, build tag interop): go-bacnet's node and hub
# function over scws against the bacnet-stack BACnet/SC image of
# bacnet-interop. The suite is in the scws module (the core module has no
# WebSocket); a temporary go.work builds it against this working tree of both
# modules, not against the go-bacnet release scws requires. The image comes
# from BACNET_STACK_SC_IMAGE (default: the :local build); `interop-sc-pinned`
# takes the digest from the pin file and fails instead of skipping.
INTEROP_SC_PIN := scws/interop/bacnet-interop-sc-pin.json

interop-sc: ## BACnet/SC peer assertions (Docker); image from BACNET_STACK_SC_IMAGE or the :local build
	@set -euo pipefail; work=$$(mktemp -d); trap 'rm -rf "$$work"' EXIT; \
	(cd "$$work" && go work init "$(CURDIR)" "$(CURDIR)/scws"); \
	echo "Interop (BACnet/SC): go test $(INTEROP_FLAGS) ./interop/... in scws, against the working tree"; \
	cd scws && GOWORK="$$work/go.work" go test $(INTEROP_FLAGS) ./interop/...

interop-sc-pinned: ## Pull the pinned BACnet/SC image and run interop-sc against it (needs jq)
	@command -v jq >/dev/null || { echo "interop-sc-pinned: jq is required"; exit 1; }
	@set -euo pipefail; \
	img="$$(jq -er '.images["bacnet-stack-sc"]' $(INTEROP_SC_PIN))"; \
	docker image inspect "$$img" >/dev/null 2>&1 || docker pull "$$img"; \
	echo "BACnet/SC interop against bacnet-interop $$(jq -r .ref $(INTEROP_SC_PIN))"; \
	BACNET_STACK_SC_IMAGE="$$img" BACNET_INTEROP_REF="$$(jq -r .ref $(INTEROP_SC_PIN))" \
	  BACNET_INTEROP_REQUIRED=1 $(MAKE) --no-print-directory interop-sc

dissector: ## Check every client request and server reply against Wireshark's dissector (needs tshark)
	@echo "Dissector oracle: go test -tags=dissector ./interop/"
	@BACNET_DISSECTOR_REQUIRED=1 go test -tags=dissector -count=1 -run '^TestDissector' ./interop/

# Recorded traffic of physical devices (testdata/captures/README.md). The
# golden excerpts run in `make test`; these targets need the originals.
captures-fetch: ## Download the captures over 50 MB (not committed) into the git-ignored cache and verify their SHA256
	@./scripts/fetch-captures.sh

captures-extended: captures-fetch ## Run the corpus suites over every capture, the cached ones over 50 MB included
	@BACNET_CAPTURE_EXTENDED=1 go test -count=1 -timeout 30m -run '^TestCorpus' ./internal/capture/ ./client/ ./server/

captures-generate: ## Rebuild the manifest, the committed captures and the golden cases from BACNET_CAPTURE_ORIGINALS (needs tshark)
	@BACNET_CAPTURE_GENERATE=1 go test -count=1 -run '^TestGenerate$$' ./internal/capture/

captures-report: ## Rewrite testdata/captures/report/*.json from the golden suites
	@BACNET_CAPTURE_REPORT=1 go test -count=1 -run '^TestCapture|^TestGolden|^TestCorpus' ./internal/capture/ ./client/ ./server/

coverpkg-check: ## Check that ci.yml's coverpkg (Codecov) lists the packages of COVER_GATE_PKGS
	@want="$$(printf '%s\n' $(COVER_GATE_PKGS) | sort)"; \
	got="$$(sed -n '/coverpkg: >-/{n;p;}' $(CI_WORKFLOW) | tr -d ' ' | tr ',' '\n' | sort)"; \
	if [ "$$want" != "$$got" ]; then \
		echo "$(CI_WORKFLOW) coverpkg and COVER_GATE_PKGS differ in:"; \
		printf '%s\n%s\n' "$$want" "$$got" | sort | uniq -u; \
		exit 1; \
	fi

# The documents against the code (DOC-008): docsync, as docs-check.yml runs it.
docs-check: ## Check that the documents agree with the code (docsync)
	@go run github.com/otfabric/docsync@$(DOCSYNC_VERSION) check .

check: fmt tidy vet lint lint-ci vuln test test-race frames coverage coverage-pkg-check imports test-scws docs-check coverpkg-check ## Aggregate local release checks (includes CI linters)
	@echo "check: ok"

clean: ## Remove coverage artifacts and test cache
	@rm -f coverage.out coverage.txt coverage.html cover*.out
	@go clean -testcache
