//go:build linux

package roletoolexec

import (
	"errors"

	"golang.org/x/sys/unix"
)

// waitExited blocks until the process pid has ended, without collecting it (waitid with WNOWAIT): until Wait collects it, its
// PID, which is the id of its process group, is given to no other process or group, so a signal to the group reaches only
// what the program started (IMPL-072 A6.6).
func waitExited(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
