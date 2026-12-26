//go:build !darwin

package projectkit

import "time"

// family is the processes of one command. On Linux they live in a space of their own, which the kernel ends with the command, so there
// is nobody to look for.
type family struct{}

func newFamily(string, int) *family { return &family{} }

func (*family) look() ([]int, bool) { return nil, true }

func (*family) end(time.Duration) bool { return true }

// sweepProcesses has nobody to end here.
func sweepProcesses(string) bool { return true }
