// SPDX-License-Identifier: MIT

package guard

import (
	"runtime"
	"testing"
)

func TestCall(t *testing.T) {
	ran := false
	if r := Call(func() { ran = true }); !r.Returned || r.Goexit || r.Value != nil || r.Stack != nil || !ran || r.String() != "returned" {
		t.Fatalf("returning call: %+v ran=%v", r, ran)
	}
	r := Call(func() { panic("boom") })
	if r.Returned || r.Goexit || r.Value != "boom" || len(r.Stack) == 0 || r.String() != "boom" {
		t.Fatalf("panicking call: %+v", r)
	}
	r = Call(func() { runtime.Goexit() })
	if r.Returned || !r.Goexit || r.Value != nil || len(r.Stack) == 0 || r.String() != "runtime.Goexit" {
		t.Fatalf("Goexit call: %+v", r)
	}
	// panic(nil) is a *runtime.PanicNilError since Go 1.21, not a Goexit.
	r = Call(func() { panic(nil) })
	if r.Returned || r.Goexit || r.Value == nil {
		t.Fatalf("panic(nil): %+v", r)
	}
}
