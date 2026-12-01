//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The run's results, written as interop-result-v1
// (otfabric/engineering templates/interop/interop-result-v1.schema.json)
// when BACNET_SC_INTEROP_RESULTS names a file.

type resultImpl struct {
	Name        string `json:"name"`
	Upstream    string `json:"upstream,omitempty"`
	Version     string `json:"version"`
	Revision    string `json:"revision,omitempty"`
	Image       string `json:"image,omitempty"`
	License     string `json:"license,omitempty"`
	Independent bool   `json:"independent"`
}

type result struct {
	ID         string            `json:"id"`
	Title      string            `json:"title,omitempty"`
	Suite      string            `json:"suite"`
	Feature    string            `json:"feature,omitempty"`
	Roles      map[string]string `json:"roles"`
	Platform   string            `json:"platform,omitempty"`
	Outcome    string            `json:"outcome"`
	DurationMs int64             `json:"durationMs"`
	Reason     string            `json:"reason,omitempty"`
}

type resultRun struct {
	SchemaVersion   string         `json:"schemaVersion"`
	Repository      string         `json:"repository"`
	InteropVersion  string         `json:"interopVersion,omitempty"`
	ContractVersion string         `json:"contractVersion,omitempty"`
	GitSha          string         `json:"gitSha"`
	StartedAt       string         `json:"startedAt"`
	FinishedAt      string         `json:"finishedAt"`
	Gate            string         `json:"gate"`
	Host            map[string]any `json:"host"`
	Implementations []resultImpl   `json:"implementations"`
	Summary         map[string]int `json:"summary"`
	Reproduce       string         `json:"reproduce"`
	Results         []result       `json:"results"`
}

var run = struct {
	sync.Mutex
	started time.Time
	peer    *resultImpl
	results []result
}{started: time.Now()}

func recordPeer(image string, ev readyEvent) {
	run.Lock()
	defer run.Unlock()
	if run.peer != nil {
		return
	}
	digest := ""
	if i := strings.Index(image, "@sha256:"); i >= 0 {
		digest = image
	}
	run.peer = &resultImpl{
		Name:     peerName,
		Upstream: "bacnet-stack " + strings.TrimPrefix(ev.PeerVersion, "bacnet-stack-") + " apps/sc-hub and apps/server (BACDL=bsc), libwebsockets " + ev.LWSVersion,
		Version:  strings.TrimPrefix(ev.PeerVersion, "bacnet-stack-"),
		Revision: "adapter " + ev.Version,
		Image:    digest,
		License:  "GPL-2.0-or-later WITH GCC-exception-2.0",
		// An independent implementation (bacnet-interop versions.yaml).
		Independent: true,
	}
}

// scenario is one result: independent when a peer of the image takes
// part, regression when both sides are go-bacnet.
type scenario struct {
	id, title, feature string
	roles              map[string]string
	regression         bool
}

// sct is the running scenario.
type sct struct {
	*testing.T
	reason string
}

// notCovered records the scenario as unsupported by one side and skips
// it; it is not a missing prerequisite, so it never fails a required run.
func (s *sct) notCovered(reason string) {
	s.Helper()
	s.reason = reason
	s.Skip("not covered: " + reason)
}

// observe adds a note to the result (a capability or behaviour the
// scenario recorded).
func (s *sct) observe(format string, args ...any) {
	s.Helper()
	msg := fmt.Sprintf(format, args...)
	if s.reason != "" {
		s.reason += "; "
	}
	s.reason += msg
	s.Log(msg)
}

func (sc scenario) run(t *testing.T, f func(s *sct)) {
	t.Helper()
	t.Run(sc.id, func(t *testing.T) {
		s := &sct{T: t}
		start := time.Now()
		defer func() {
			r := result{ID: sc.id, Title: sc.title, Suite: "independent", Feature: sc.feature, Roles: sc.roles,
				Platform: runtime.GOOS + "/" + runtime.GOARCH, DurationMs: time.Since(start).Milliseconds(), Reason: s.reason}
			if sc.regression {
				r.Suite = "regression"
			}
			switch {
			case t.Failed():
				r.Outcome = "fail"
				if r.Reason == "" {
					r.Reason = "assertion failed; see the test log"
				}
			case t.Skipped():
				if s.reason != "" {
					r.Outcome = "unsupported"
				} else {
					r.Outcome, r.Reason = "not-tested", "prerequisite missing; see the test log"
				}
			default:
				r.Outcome = "pass"
			}
			run.Lock()
			run.results = append(run.results, r)
			run.Unlock()
		}()
		f(s)
	})
}

func gitSHA() string {
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "0000000"
	}
	return strings.TrimSpace(string(out))
}

// writeResults writes the run to path and reports whether the run passes
// the standard's rule: no fail, no infra-error, at least one pass.
func writeResults(path string) (bool, error) {
	run.Lock()
	defer run.Unlock()
	sort.Slice(run.results, func(i, j int) bool { return run.results[i].ID < run.results[j].ID })
	sum := map[string]int{"pass": 0, "fail": 0, "unsupported": 0, "not-tested": 0, "known-difference": 0, "infra-error": 0}
	for _, r := range run.results {
		sum[r.Outcome]++
	}
	ok := sum["pass"] > 0 && sum["fail"] == 0 && sum["infra-error"] == 0
	if path == "" {
		return ok, nil
	}
	impls := []resultImpl{{Name: ownName, Upstream: "github.com/otfabric/go-bacnet (sc) and github.com/otfabric/go-bacnet/scws",
		Version: "working tree", Revision: gitSHA(), License: "MIT", Independent: false}}
	if run.peer != nil {
		impls = append(impls, *run.peer)
	}
	out := resultRun{
		SchemaVersion:   "1.0",
		Repository:      "otfabric/go-bacnet",
		InteropVersion:  os.Getenv("BACNET_INTEROP_REF"),
		ContractVersion: "1.2",
		GitSha:          gitSHA(),
		StartedAt:       run.started.UTC().Format(time.RFC3339),
		FinishedAt:      time.Now().UTC().Format(time.RFC3339),
		Gate:            ownName,
		Host:            map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH},
		Implementations: impls,
		Summary:         sum,
		Reproduce:       "make interop-sc-pinned",
		Results:         run.results,
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return ok, err
	}
	return ok, os.WriteFile(path, append(b, '\n'), 0o644) //nolint:gosec // G306: a results file
}

func TestMain(m *testing.M) {
	code := m.Run()
	ok, err := writeResults(os.Getenv("BACNET_SC_INTEROP_RESULTS"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "results:", err)
		code = 1
	}
	if code == 0 && interopRequired() && !ok {
		fmt.Fprintln(os.Stderr, "interop: a required run needs at least one pass and no fail")
		code = 1
	}
	os.Exit(code)
}
