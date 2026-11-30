// SPDX-License-Identifier: MIT

package imports_test

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Enforces the dependency direction of ARCHITECTURE.md.
func TestImportBoundaries(t *testing.T) {
	root := filepath.Join("..", "..")
	forbidden := map[string][]string{
		".": {"github.com/otfabric/go-bacnet/bvlc", "github.com/otfabric/go-bacnet/npdu",
			"github.com/otfabric/go-bacnet/apdu", "github.com/otfabric/go-bacnet/service",
			"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/bip"},
		"bvlc": {"github.com/otfabric/go-bacnet/npdu", "github.com/otfabric/go-bacnet/apdu",
			"github.com/otfabric/go-bacnet/service", "github.com/otfabric/go-bacnet/client"},
		"npdu": {"github.com/otfabric/go-bacnet/bvlc", "github.com/otfabric/go-bacnet/apdu",
			"github.com/otfabric/go-bacnet/service", "github.com/otfabric/go-bacnet/client"},
		"apdu": {"github.com/otfabric/go-bacnet/bvlc", "github.com/otfabric/go-bacnet/npdu",
			"github.com/otfabric/go-bacnet/service", "github.com/otfabric/go-bacnet/client"},
		"service": {"github.com/otfabric/go-bacnet/bvlc", "github.com/otfabric/go-bacnet/npdu",
			"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/bip",
			"github.com/otfabric/go-bacnet/server", "github.com/otfabric/go-bacnet/bbmd"},
		"bip": {"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/server",
			"github.com/otfabric/go-bacnet/bbmd", "github.com/otfabric/go-bacnet/service",
			"github.com/otfabric/go-bacnet/apdu", "github.com/otfabric/go-bacnet/npdu"},
		// The client and the server are peers: neither imports the other.
		"client": {"github.com/otfabric/go-bacnet/server", "github.com/otfabric/go-bacnet/server/object",
			"github.com/otfabric/go-bacnet/bbmd"},
		"server": {"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/device",
			"github.com/otfabric/go-bacnet/bbmd"},
		"server/object": {"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/server",
			"github.com/otfabric/go-bacnet/bip", "github.com/otfabric/go-bacnet/bvlc",
			"github.com/otfabric/go-bacnet/npdu", "github.com/otfabric/go-bacnet/apdu",
			"github.com/otfabric/go-bacnet/bbmd"},
		// The BBMD works at the BVLL: no NPDU/APDU decoding, no client or server.
		"bbmd": {"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/server",
			"github.com/otfabric/go-bacnet/server/object", "github.com/otfabric/go-bacnet/service",
			"github.com/otfabric/go-bacnet/apdu", "github.com/otfabric/go-bacnet/npdu"},
		// Shared by the client and the server: neither may depend on either
		// role. internal/segment is pure arithmetic (stdlib only);
		// internal/link frames below the APDU.
		"internal/segment": {"github.com/otfabric/go-bacnet", "github.com/otfabric/go-bacnet/bip",
			"github.com/otfabric/go-bacnet/bvlc", "github.com/otfabric/go-bacnet/npdu",
			"github.com/otfabric/go-bacnet/apdu", "github.com/otfabric/go-bacnet/service",
			"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/server",
			"github.com/otfabric/go-bacnet/server/object", "github.com/otfabric/go-bacnet/bbmd"},
		// Test infrastructure for recorded traffic: decodes with the codecs,
		// so that the client and server suites can use it.
		"internal/capture": {"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/server",
			"github.com/otfabric/go-bacnet/server/object", "github.com/otfabric/go-bacnet/bbmd",
			"github.com/otfabric/go-bacnet/device", "github.com/otfabric/go-bacnet/bip"},
		// The BVLC-SC wire codec: the root package only, no other layer.
		"internal/bvlcsc": {"github.com/otfabric/go-bacnet/bvlc", "github.com/otfabric/go-bacnet/npdu",
			"github.com/otfabric/go-bacnet/apdu", "github.com/otfabric/go-bacnet/service",
			"github.com/otfabric/go-bacnet/bip", "github.com/otfabric/go-bacnet/client",
			"github.com/otfabric/go-bacnet/server", "github.com/otfabric/go-bacnet/server/object",
			"github.com/otfabric/go-bacnet/bbmd", "github.com/otfabric/go-bacnet/device"},
		// The BACnet/SC datalink (docs/adr/0001): Annex J frames in and
		// out, nothing above the BVLL, no WebSocket library and no test
		// infrastructure.
		"sc": {"github.com/otfabric/go-bacnet/npdu", "github.com/otfabric/go-bacnet/apdu",
			"github.com/otfabric/go-bacnet/service", "github.com/otfabric/go-bacnet/client",
			"github.com/otfabric/go-bacnet/server", "github.com/otfabric/go-bacnet/server/object",
			"github.com/otfabric/go-bacnet/bbmd", "github.com/otfabric/go-bacnet/device",
			"github.com/otfabric/go-bacnet/internal/sctest", "github.com/coder/websocket"},
		// Test infrastructure of sc: the standard library only.
		"internal/sctest": {"github.com/otfabric/go-bacnet", "github.com/otfabric/go-bacnet/sc",
			"github.com/otfabric/go-bacnet/bip", "github.com/otfabric/go-bacnet/internal/bvlcsc"},
		"internal/link": {"github.com/otfabric/go-bacnet/apdu", "github.com/otfabric/go-bacnet/service",
			"github.com/otfabric/go-bacnet/client", "github.com/otfabric/go-bacnet/server",
			"github.com/otfabric/go-bacnet/server/object", "github.com/otfabric/go-bacnet/bbmd"},
	}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			base := info.Name()
			if base == "testdata" || base == ".git" || base == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		pkg := filepath.Dir(rel)
		if pkg == "." {
			pkg = "."
		}
		rules, ok := forbidden[pkg]
		if !ok {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		inImport := false
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "import (") {
				inImport = true
				continue
			}
			if inImport && line == ")" {
				inImport = false
				continue
			}
			check := line
			if after, ok0 := strings.CutPrefix(line, "import "); ok0 {
				check = after
			} else if !inImport {
				continue
			}
			for _, bad := range rules {
				if strings.Contains(check, `"`+bad+`"`) {
					t.Errorf("%s imports forbidden %s", rel, bad)
				}
			}
		}
		return sc.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
}
