//go:build !unix

package gitbox

import "os/exec"

// ownGroup does nothing where process groups are not available; git itself is stopped at the time limit.
func ownGroup(*exec.Cmd) {}
