package webpage

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// GroupCommand prepares a program that runs in its own process group: when ctx ends the whole group is killed, so no child of
// it survives. The environment is exactly env.
func GroupCommand(ctx context.Context, program string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // program is an executable of a toolset checked by its sha256 before the run
	cmd.Env = append([]string{}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return KillGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// CloseGently makes the end of the context ask the program to quit first, so that it saves its profile; the group is killed
// when it has not quit within the wait.
func CloseGently(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
}

// KillGroup kills the process group of a started command.
func KillGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
