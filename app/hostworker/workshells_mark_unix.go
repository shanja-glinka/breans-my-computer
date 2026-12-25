//go:build unix

package hostworker

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// killMarked signals every process of this user whose environment holds mark (Linux: /proc/<pid>/environ; macOS: the environment
// `ps -E` shows for the user's own processes).
func killMarked(mark string) (int, error) {
	var pids []int
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return 0, err
		}
		for _, e := range entries {
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid == os.Getpid() {
				continue
			}
			raw, err := os.ReadFile("/proc/" + e.Name() + "/environ")
			if err == nil && bytes.Contains(append([]byte{0}, raw...), append([]byte{0}, mark...)) {
				pids = append(pids, pid)
			}
		}
	} else {
		out, err := exec.CommandContext(context.Background(), "/bin/ps", "-E", "-ww", "-o", "pid=,command=", "-U", strconv.Itoa(os.Getuid())).Output() //nolint:gosec // fixed program, fixed arguments
		if err != nil {
			return 0, err
		}
		for line := range strings.SplitSeq(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 || !strings.Contains(line, " "+mark) {
				continue
			}
			if pid, err := strconv.Atoi(fields[0]); err == nil && pid != os.Getpid() {
				pids = append(pids, pid)
			}
		}
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	return len(pids), nil
}
