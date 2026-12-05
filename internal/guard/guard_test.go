// SPDX-License-Identifier: MIT

package guard

import (
	"errors"
	"fmt"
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

// CallUntil stops waiting when stop is closed.
func TestCallUntilAbandons(t *testing.T) {
	stop := make(chan struct{})
	gate := make(chan struct{})
	close(stop)
	r := CallUntil(func() { <-gate }, stop)
	close(gate)
	if !r.Abandoned || r.Returned || r.String() != "abandoned" {
		t.Fatalf("abandoned call: %+v", r)
	}
}

type appStringer struct{}

func (appStringer) String() string { panic("must not be called") }

type appError struct{}

func (appError) Error() string { panic("must not be called") }

type appRuntimeError struct{ appError }

func (appRuntimeError) RuntimeError() {}

// Describe does not call the application's methods.
func TestDescribe(t *testing.T) {
	// A runtime error of a value type (an index out of range) and of a
	// pointer type (a failed type assertion).
	var rt, rtp error
	func() {
		defer func() { rt = recover().(error) }()
		var s []int
		i := 1
		_ = s[i]
	}()
	func() {
		defer func() { rtp = recover().(error) }()
		var x any = 1
		_ = x.(string)
	}()
	for _, c := range []struct {
		v    any
		want string
	}{
		{nil, "<nil>"},
		{"boom", "boom"},
		{errors.New("e"), "e"},
		{fmt.Errorf("w: %w", errors.New("e")), "w: e"},
		{fmt.Errorf("%w %w", errors.New("a"), errors.New("b")), "a b"},
		{rt, rt.Error()},
		{rtp, rtp.Error()},
		{appStringer{}, "panic value of type guard.appStringer"},
		{appError{}, "panic value of type guard.appError"},
		{appRuntimeError{}, "panic value of type guard.appRuntimeError"},
		{42, "panic value of type int"},
	} {
		if got := Describe(c.v); got != c.want {
			t.Errorf("Describe(%T) = %q, want %q", c.v, got, c.want)
		}
	}
}

// CallWithin stops waiting when deadline is closed, and a nil deadline
// never closes.
func TestCallWithin(t *testing.T) {
	deadline := make(chan struct{})
	gate := make(chan struct{})
	close(deadline)
	r := CallWithin(func() { <-gate }, nil, deadline)
	close(gate)
	if !r.Abandoned || r.Returned {
		t.Fatalf("call past its deadline: %+v", r)
	}
	if r := CallWithin(func() {}, nil, nil); !r.Returned {
		t.Fatalf("call without a deadline: %+v", r)
	}
}
