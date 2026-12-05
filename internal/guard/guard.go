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
	go func() {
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
	}()
	select {
	case <-done:
		return *r
	case <-stop:
		return Result{Abandoned: true}
	case <-deadline:
		return Result{Abandoned: true}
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
