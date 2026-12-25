//go:build !linux && !darwin

package roletoolexec

import "errors"

// errUnproven is the answer of waitExited on a system where the end of a process cannot be awaited without collecting it.
var errUnproven = errors.New("roletoolexec: the end of a process cannot be awaited without collecting it here")

// waitExited cannot wait for the end of a process without collecting it on this system, so the group of a program is never
// signalled after its end: the result says that the stop of what it left is unproven (IMPL-072 A6.6).
func waitExited(int) error { return errUnproven }
