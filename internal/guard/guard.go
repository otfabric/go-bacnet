// SPDX-License-Identifier: MIT

// Package guard runs application code on a goroutine of its own, so that
// code that panics or calls runtime.Goexit ends neither the library
// goroutine that called it nor the process.
package guard

import (
	"fmt"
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
}

// Call runs fn on a new goroutine and waits for it to end. The caller's
// goroutine goes on however fn ends.
func Call(fn func()) Result {
	var r Result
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
	<-done
	return r
}

// String says how a call that did not return ended.
func (r Result) String() string {
	switch {
	case r.Returned:
		return "returned"
	case r.Goexit:
		return "runtime.Goexit"
	default:
		return fmt.Sprint(r.Value)
	}
}
