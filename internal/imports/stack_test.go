// SPDX-License-Identifier: MIT

package imports_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// stackReads are the runtime functions that read a goroutine's stack.
var stackReads = regexp.MustCompile(`\bruntime\.(Stack|Callers|CallersFrames|FuncForPC)\(`)

// TestStackReadOnlyInGuard: the library tells no goroutine apart by an
// identifier: it reads no goroutine's stack, but for the frame entries of
// internal/guard's OnCallback, which recognises the application's code a
// Close is called from. internal/leak, test infrastructure, reads every
// goroutine's stack to find those left behind. Both modules are checked.
func TestStackReadOnlyInGuard(t *testing.T) {
	root := filepath.Join("..", "..")
	allowed := map[string]bool{
		filepath.Join("internal", "guard", "guard.go"): true,
		filepath.Join("internal", "leak", "leak.go"):   true,
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if allowed[rel] {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if stackReads.MatchString(line) {
				t.Errorf("%s:%d reads a goroutine's stack: %s", rel, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
