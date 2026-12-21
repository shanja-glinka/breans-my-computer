//go:build darwin

package roletoolexec

import (
	"time"

	"golang.org/x/sys/unix"
)

// darwinZombie is the state of a process that has ended and waits to be collected (SZOMB of sys/proc.h).
const darwinZombie = 5

// waitPoll is how often waitExited looks at the state of the process.
const waitPoll = 25 * time.Millisecond

// waitExited blocks until the process pid has ended, without collecting it: the kernel shows an ended process that nobody
// collected as a zombie, and Run collects it only after the group is stopped. Until then its PID, which is the id of its
// process group, is given to no other process or group, so a signal to the group reaches only what the program started
// (IMPL-072 A6.6).
func waitExited(pid int) error {
	for {
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil {
			return err
		}
		if kp.Proc.P_stat == darwinZombie {
			return nil
		}
		time.Sleep(waitPoll)
	}
}
