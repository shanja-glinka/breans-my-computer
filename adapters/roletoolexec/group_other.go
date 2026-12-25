//go:build !unix

package roletoolexec

import (
	"os/exec"
	"time"
)

// ownGroup does nothing where process groups are not available; the program itself is stopped at the time limit.
func ownGroup(*exec.Cmd) {}

// stopGroup has no group to stop where process groups are not available.
func stopGroup(int, time.Duration) (bool, error) { return false, nil }

// groupEmptied has no group to look at where process groups are not available.
func groupEmptied(int, time.Duration) bool { return true }

// GroupAbsent proves nothing where process groups are not available: no group was ever made, and none can be looked for.
func GroupAbsent(int) bool { return false }

// termGroup has no group to stop where process groups are not available.
func termGroup(int) {}

// killGroup has no group to kill where process groups are not available.
func killGroup(int) {}
