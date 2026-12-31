// SPDX-License-Identifier: MIT

// Package guard runs application code on a goroutine of its own, so that
// code that panics or calls runtime.Goexit ends neither the library
// goroutine that called it nor the process.
package guard

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
)

// Result is how a call ended.
type Result struct {
	// Returned is true when the function returned normally.
	Returned bool
	// Goexit is true when the function called runtime.Goexit.
	Goexit bool
	// Value is what the function panicked with.
	Value any
	// Stack is the stack the function ended on, when it did not return.
	Stack []byte
	// Abandoned is true when the caller stopped waiting for the function
	// (CallUntil), or did not start it. The function may still run; how
	// it ends is not reported.
	Abandoned bool
	// Skipped is true, besides Abandoned, when the function was not
	// started because the owner had stopped calling (package group).
	Skipped bool
}

// Call runs fn on a new goroutine and waits for it to end. The caller's
// goroutine goes on however fn ends.
func Call(fn func()) Result { return CallUntil(fn, nil) }

// CallUntil is Call that stops waiting when stop is closed: it then
// returns a Result with Abandoned set, and fn's goroutine ends when fn
// does, unaccounted here. A nil stop never closes.
func CallUntil(fn func(), stop <-chan struct{}) Result { return CallWithin(fn, stop, nil) }

// CallWithin is CallUntil that also stops waiting when deadline is closed.
// A nil deadline never closes.
func CallWithin(fn func(), stop, deadline <-chan struct{}) Result {
	r := new(Result)
	done := make(chan struct{})
	go callback(r, done, fn)
	select {
	case <-done:
		return *r
	case <-stop:
		return Result{Abandoned: true}
	case <-deadline:
		return Result{Abandoned: true}
	}
}

// callback is the goroutine of a call of CallWithin. OnCallback finds it
// on the stack, so it is never inlined.
//
//go:noinline
func callback(r *Result, done chan<- struct{}, fn func()) { contain(r, done, fn) }

// contain calls fn and records how it ended in r.
func contain(r *Result, done chan<- struct{}, fn func()) {
	defer close(done)
	defer func() {
		if r.Returned {
			return
		}
		r.Value = recover()
		r.Goexit = r.Value == nil
		r.Stack = debug.Stack()
	}()
	fn()
	r.Returned = true
}

// Release is Call for the Close of what a component holds, such as its
// transport, run by the component's own Close: it contains fn as Call
// does, but OnCallback does not find it. What it closes may be a component
// of the library too, whose Close was not called from the application's
// code and waits as usual.
func Release(fn func()) Result {
	r := new(Result)
	done := make(chan struct{})
	go release(r, done, fn)
	<-done
	return *r
}

// release is the goroutine of a call of Release. OnRelease finds it on the
// stack, so it is never inlined.
//
//go:noinline
func release(r *Result, done chan<- struct{}, fn func()) { contain(r, done, fn) }

// Inline runs fn, the application's code, on the calling goroutine.
// OnCallback finds it on the stack, so it is never inlined.
//
//go:noinline
func Inline(fn func()) { fn() }

// Entries of callback, Inline and release.
var (
	callbackEntry = reflect.ValueOf(callback).Pointer()
	inlineEntry   = reflect.ValueOf(Inline).Pointer()
	releaseEntry  = reflect.ValueOf(release).Pointer()
)

// OnCallback reports whether the calling goroutine runs the application's
// code that the library called: whether a call of CallWithin (Call,
// CallUntil) or of Inline is on its stack, at any depth. A goroutine that
// the application's code started is not one. A Close uses it so as not to
// wait for the code that called it. It reads the caller's stack
// (runtime.Callers, the whole stack) and compares the entry of each frame
// with those of callback and Inline, nothing else: call it once per Close,
// not per frame.
//
// It does not say whose call it is: a Close of one component called from
// the code another runs answers true as well. A miss is safe: the Close
// then waits as for a call from any other goroutine, within its bound, and
// counts what it abandons. The stack walk stays in this package.
func OnCallback() bool { return onStack(callbackEntry, inlineEntry) }

// OnRelease reports whether a call of Release is on the calling
// goroutine's stack, at any depth, as OnCallback does for the others.
func OnRelease() bool { return onStack(releaseEntry) }

// onStack reports whether a function with one of the entries is on the
// calling goroutine's stack.
func onStack(entries ...uintptr) bool {
	pcs := make([]uintptr, 64)
	for {
		n := runtime.Callers(1, pcs)
		if n < len(pcs) {
			pcs = pcs[:n]
			break
		}
		pcs = make([]uintptr, 2*len(pcs))
	}
	frames := runtime.CallersFrames(pcs)
	for {
		f, more := frames.Next()
		if slices.Contains(entries, f.Entry) {
			return true
		}
		if !more {
			return false
		}
	}
}

// String says how a call that did not return ended.
func (r Result) String() string {
	switch {
	case r.Returned:
		return "returned"
	case r.Abandoned:
		return "abandoned"
	case r.Goexit:
		return "runtime.Goexit"
	default:
		return Describe(r.Value)
	}
}

// Describe says what a panic value is without running the application's
// code: the value of a string, the text of an error the runtime or the
// standard library made (errors.New, fmt.Errorf), and otherwise the type.
// An Error or String method of the application's own type is not called,
// since it may block or fail on the library's goroutine that reports the
// panic.
func Describe(v any) string {
	switch x := v.(type) {
	case nil:
		return "<nil>"
	case string:
		return x
	case runtime.Error:
		if stdType(reflect.TypeOf(x)) {
			return x.Error()
		}
	case error:
		if t := reflect.TypeOf(x); t == errorString || t == wrapError || t == wrapErrors {
			return x.Error()
		}
	default:
	}
	return fmt.Sprintf("panic value of type %T", v)
}

var (
	errorString = reflect.TypeOf(errors.New(""))
	wrapError   = reflect.TypeOf(fmt.Errorf("%w", errors.New("")))
	wrapErrors  = reflect.TypeOf(fmt.Errorf("%w%w", errors.New(""), errors.New("")))
)

// stdType reports whether t, or what it points to, is a type of package
// runtime.
func stdType(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.PkgPath() == "runtime"
}
