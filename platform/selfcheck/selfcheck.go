// Package selfcheck tells the verdict of a check the program makes of its own computer from a check that did not run to its end.
package selfcheck

import (
	"errors"
	"slices"
)

// Unfinished marks err as the error of a check that did not run to its end: a program that did not start in time, a computer that stood
// still, a deadline. It says nothing about what was checked, so the check is worth repeating. A nil error stays nil.
func Unfinished(err error) error {
	if err == nil {
		return nil
	}
	return unfinished{err}
}

type unfinished struct{ error }

// Unwrap keeps the cause readable to errors.Is and errors.As.
func (u unfinished) Unwrap() error { return u.error }

// Finding marks err as a finding wherever it is met. A refusal of the launcher reaches a check through the same calls as a program that did
// not start in time, and those calls are marked unfinished as a whole.
func Finding(err error) error { return finding{err} }

type finding struct{ error }

// Unwrap keeps the cause readable to errors.Is and errors.As.
func (f finding) Unwrap() error { return f.error }

// Verdict reports whether err holds a finding of the check itself, however many unfinished steps are joined to it. The same check would
// find it again.
func Verdict(err error) bool {
	switch e := err.(type) { //nolint:errorlint // the tree is walked here, node by node
	case nil:
		return false
	case unfinished:
		return errors.As(e.error, new(finding))
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), Verdict)
	case interface{ Unwrap() error }:
		if child := e.Unwrap(); child != nil {
			return Verdict(child)
		}
	}
	return true
}
