// SPDX-License-Identifier: MIT

package guard

import (
	"go/ast"
	"go/parser"
	"go/token"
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
	if OnCallback() {
		t.Fatal("true on the test's goroutine after Inline returned")
	}
}

// TestFramesNotInlined pins the //go:noinline directives of callback and
// Inline: OnCallback compares frame entries with theirs, which an inlined
// function would not have.
func TestFramesNotInlined(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "guard.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"callback": false, "Inline": false}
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
