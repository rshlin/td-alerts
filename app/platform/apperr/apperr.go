// Package apperr defines the kinds of application errors. Domain errors wrap a kind; the web layer
// maps only kinds to HTTP status codes, so a new domain error needs no change there.
package apperr

import (
	"errors"
	"fmt"
)

// Kind classifies an error. Test for it with errors.Is(err, apperr.Invalid).
type Kind string

// The kinds the web layer understands.
const (
	// Invalid means the request is wrong; the message says what to fix (400).
	Invalid Kind = "invalid"
	// NotFound means the resource does not exist for this caller (404).
	NotFound Kind = "not found"
	// Unavailable means a dependency failed temporarily; retrying may help (503).
	Unavailable Kind = "unavailable"
)

// Error makes a Kind usable as an errors.Is target.
func (k Kind) Error() string { return string(k) }

// Error carries a kind and a message meant for the caller. Its text is the message alone, so it
// can be returned to clients as is.
type Error struct {
	kind Kind
	err  error
}

// New returns an error of the given kind with a fixed message.
func New(kind Kind, msg string) error {
	return &Error{kind: kind, err: errors.New(msg)}
}

// Errorf returns an error of the given kind; the format supports %w.
func Errorf(kind Kind, format string, args ...any) error {
	return &Error{kind: kind, err: fmt.Errorf(format, args...)}
}

func (e *Error) Error() string { return e.err.Error() }

// Unwrap exposes the wrapped cause.
func (e *Error) Unwrap() error { return e.err }

// Is reports whether target is this error's kind.
func (e *Error) Is(target error) bool {
	k, ok := target.(Kind)
	return ok && k == e.kind
}

// KindOf returns the kind of the first *Error in err's chain.
func KindOf(err error) (Kind, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e.kind, true
	}
	return "", false
}
