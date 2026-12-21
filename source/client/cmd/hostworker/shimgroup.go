package main

import (
	"os"
	"syscall"
)

// shimEnv is set by bin/breans (projects/ops/personal/shim.sh) for the worker it starts.
const shimEnv = "BREANS_SHIM"

// startedByShim is true when the shim started this process: only then does exit status 75 mean «start again», so only then
// the program restarts itself to apply a change of its providers (D-173 item 7).
//
//nolint:gochecknoglobals // set once by leadShimGroup before anything else runs
var startedByShim bool

// leadShimGroup makes this process the leader of a process group of its own when the shim started it (IMPL-059 B15b).
// The shim ends the worker by its group after the worker exits, and a shell without a terminal gives its background
// jobs no groups, so the worker asks for one itself before anything else runs. The variable is removed, so that no
// process the worker starts inherits it.
func leadShimGroup() error {
	if os.Getenv(shimEnv) != "1" {
		return nil
	}
	startedByShim = true
	_ = os.Unsetenv(shimEnv)
	return syscall.Setpgid(0, 0)
}
