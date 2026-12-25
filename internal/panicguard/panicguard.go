// Package panicguard describes a recovered panic without its value. A panic
// value can quote a credential or provider response, so only its type and the
// stack are kept. A Go stack trace prints strings, slices and pointers as
// addresses, but numbers and small arrays passed by value as their contents,
// so never pass key material by value in an array.
package panicguard

import (
	"fmt"
	"runtime/debug"
)

// Error is a panic contained to one unit of work.
type Error struct {
	// Work names what panicked, such as "adapter call".
	Work string
	// Kind is the Go type of the panic value.
	Kind string
	// Stack is the panicking goroutine's stack.
	Stack string
}

func (e *Error) Error() string { return e.Work + " panicked (" + e.Kind + ")" }

// New describes the panic value cause, as returned by recover. Call it from
// the deferred function that recovered, so Stack includes the failing frame.
func New(work string, cause any) *Error {
	return &Error{Work: work, Kind: fmt.Sprintf("%T", cause), Stack: string(debug.Stack())}
}
