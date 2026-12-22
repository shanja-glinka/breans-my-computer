package meetingengine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// groupCommand prepares a program that runs in its own process group: when ctx ends the whole group is killed, so no child of
// it survives. The environment is exactly env.
func groupCommand(ctx context.Context, program string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // program is an executable of a toolset checked by its sha256 before the run
	cmd.Env = append([]string{}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// closeGently makes the end of the context ask the program to quit first, so that it saves its profile; the group is killed
// when it has not quit within the wait.
func closeGently(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
}

// startGuarded starts cmd with a guard that kills its group if this process dies first: a program that reads nothing from its
// parent (recognition, decoding) would otherwise work on alone. The guard is a shell waiting on a pipe of this process; a
// line means the command has ended, the end of the pipe without one means that the engine is gone. It returns cmd.Wait.
func startGuarded(cmd *exec.Cmd) (wait func() error, err error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	guard := exec.Command("/bin/sh", "-c", `read -r _ || kill -9 -"$1"`, "sh", strconv.Itoa(cmd.Process.Pid)) //nolint:gosec,noctx // a fixed script with a number; it must outlive every context
	guard.Env = []string{}
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // the group of the engine may be killed as a whole
	line, err := guard.StdinPipe()
	if err == nil {
		err = guard.Start()
	}
	if err != nil {
		_ = killGroup(cmd)
		_ = cmd.Wait()
		return nil, err
	}
	return func() error {
		err := cmd.Wait()
		_, _ = line.Write([]byte("\n"))
		_ = line.Close()
		_ = guard.Wait()
		return err
	}, nil
}

// killGroup kills the process group of a started command.
func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
