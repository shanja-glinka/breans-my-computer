//go:build unix

package roletoolexec

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

// ownGroup puts the program in a process group of its own, led by the program. Nothing signals the group but Run, while it holds the
// program uncollected (IMPL-072 A6.6).
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalGroup sends sig to the process group pgid; the tests replace it to see every signal Run sends.
var signalGroup = func(pgid int, sig syscall.Signal) error { return syscall.Kill(-pgid, sig) } //nolint:gochecknoglobals // a hook of the tests

// termGroup asks the process group pgid to stop (SIGTERM); groups 0 and 1 are never signalled.
func termGroup(pgid int) {
	if pgid > 1 {
		_ = signalGroup(pgid, syscall.SIGTERM)
	}
}

// killGroup kills the process group pgid at once; groups 0 and 1 are never signalled.
func killGroup(pgid int) {
	if pgid > 1 {
		_ = signalGroup(pgid, syscall.SIGKILL)
	}
}

// groupEmptied waits up to wait for the process group pgid to have no process at all, which kill(-pgid, 0) answers with ESRCH. It
// sends no signal; Run asks it after the program was collected, so a group that still answers is no proof of an empty group.
func groupEmptied(pgid int, wait time.Duration) bool {
	if pgid <= 1 {
		return true
	}
	deadline := time.Now().Add(wait)
	for {
		if errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(groupPoll)
	}
}

// GroupAbsent reports that the process group pgid has no process at all: kill(-pgid, 0) answers ESRCH. Any other answer, a group
// that stands or one this program may not signal, proves nothing, and so do the numbers 0 and 1 that name no group of a program.
func GroupAbsent(pgid int) bool {
	return pgid > 1 && errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH)
}

// groupPoll is how often stopGroup looks whether the group is gone.
const groupPoll = 20 * time.Millisecond

// stopGroup stops what is left of the process group pgid that Run created for its program (IMPL-072 A6.6, T17, T20): SIGTERM to
// the group, SIGKILL after grace, and an error when the group still stands after that. left reports that some process of the
// group outlived the program. The group is named by its id, never a single process by its PID: Setpgid made the program the
// leader of a new group whose id is its PID, and Run calls it only while that leader has ended and is not collected yet, so the number is given to no
// other process or group and a signal to the group reaches only what the program started. Groups 0 and 1 are never signalled.
func stopGroup(pgid int, grace time.Duration) (left bool, err error) {
	if pgid <= 1 {
		return false, nil
	}
	if n, err := liveMembers(pgid); err != nil || n == 0 {
		return false, err
	}
	_ = signalGroup(pgid, syscall.SIGTERM)
	if groupGone(pgid, grace) {
		return true, nil
	}
	_ = signalGroup(pgid, syscall.SIGKILL)
	if groupGone(pgid, grace) {
		return true, nil
	}
	return true, fmt.Errorf("the process group %d still has a running process after SIGKILL", pgid)
}

// groupGone waits up to wait for the group to have no running process but its ended leader.
func groupGone(pgid int, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if n, err := liveMembers(pgid); err == nil && n == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(groupPoll)
	}
}
