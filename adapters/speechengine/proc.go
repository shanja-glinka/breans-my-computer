package speechengine

import (
	"os/exec"
	"strconv"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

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
		_ = webpage.KillGroup(cmd)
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
