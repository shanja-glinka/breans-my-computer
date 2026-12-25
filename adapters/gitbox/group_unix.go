//go:build unix

package gitbox

import (
	"os/exec"
	"syscall"
)

// ownGroup puts git in a process group of its own and makes the cancellation stop the whole group, so a hook or a helper that git
// started leaves nothing behind at the time limit.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
