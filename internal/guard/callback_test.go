// SPDX-License-Identifier: MIT

package guard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"runtime"
	"testing"
)

func nested(depth int) bool {
	if depth == 0 {
		return OnCallback()
	}
	return nested(depth - 1)
}

// TestOnCallback: true inside a call of CallWithin and of Inline, at any
// depth; false on the caller's goroutine and on a goroutine the call
// started. Run it with -gcflags=all=-l as well (make frames).
func TestOnCallback(t *testing.T) {
	if OnCallback() {
		t.Fatal("true on the test's goroutine")
	}
	var direct, deep, spawned, inline, inlineDeep bool
	r := Call(func() {
		direct = OnCallback()
		deep = nested(200) // past the first buffer of frames
		done := make(chan bool)
		go func() { done <- OnCallback() }()
		spawned = <-done
	})
	if !r.Returned {
		t.Fatalf("Call: %+v", r)
	}
	if !direct || !deep {
		t.Errorf("inside the call: %v, deep inside: %v; want true", direct, deep)
	}
	if spawned {
		t.Error("true on a goroutine the call started")
	}
	Inline(func() {
		inline = OnCallback()
		inlineDeep = nested(100)
	})
	if !inline || !inlineDeep {
		t.Errorf("inside Inline: %v, deep inside: %v; want true", inline, inlineDeep)
	}
	var released, onRelease bool
	r = Release(func() { released, onRelease = OnCallback(), OnRelease() })
	if !r.Returned || released || !onRelease {
		t.Errorf("inside Release: %v, OnRelease %v, %+v; want false, true", released, onRelease, r)
	}
	if OnCallback() || OnRelease() {
		t.Fatal("true on the test's goroutine after Inline and Release returned")
	}
}

// Release contains a panic and runtime.Goexit as Call does.
func TestReleaseContains(t *testing.T) {
	if r := Release(func() { panic("x") }); r.Returned || r.Goexit || r.Value != "x" || len(r.Stack) == 0 {
		t.Errorf("panic: %+v", r)
	}
	if r := Release(runtime.Goexit); r.Returned || !r.Goexit {
		t.Errorf("Goexit: %+v", r)
	}
}

// TestFramesNotInlined pins the //go:noinline directives of callback,
// Inline and release: OnCallback and OnRelease compare frame entries with
// theirs, which an inlined function would not have.
func TestFramesNotInlined(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "guard.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"callback": false, "Inline": false, "release": false}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		if _, ok := want[fn.Name.Name]; !ok || fn.Doc == nil {
			continue
		}
		for _, c := range fn.Doc.List {
			if c.Text == "//go:noinline" {
				want[fn.Name.Name] = true
			}
		}
	}
	for name, ok := range want {
		if !ok {
			t.Errorf("func %s has no //go:noinline directive", name)
		}
	}
}
