//go:build linux

package processhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func sessionProcesses(ctx context.Context) ([]sessionProcess, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var processes []sessionProcess
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		p, err := sessionProcessByPID(pid)
		if errors.Is(err, fs.ErrPermission) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if p.pid > 0 {
			processes = append(processes, p)
		}
	}
	return processes, nil
}

func sessionProcessByPID(pid int) (sessionProcess, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	stat, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return sessionProcess{}, nil
	}
	if err != nil {
		return sessionProcess{}, err
	}
	raw, err := os.ReadFile(dir + "/stat")
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return sessionProcess{}, nil
	}
	if err != nil {
		return sessionProcess{}, err
	}
	parent, start, alive, err := parseProcessStat(raw)
	if err != nil || !alive {
		return sessionProcess{}, err
	}
	info := stat.Sys().(*syscall.Stat_t)
	return sessionProcess{
		pid: pid, parent: parent, owned: int(info.Uid) == os.Geteuid() && linuxSessionOwner(dir),
		identity: sessionIdentity{start: [2]int64{start}, inode: info.Ino},
	}, nil
}

// parseProcessStat reads the parent and the start time out of /proc/<pid>/stat; alive is false for a process that has ended.
//
// The listing covers every process of the machine, so a start time is taken as the kernel gives it, however odd. Zero is ordinary: the
// first processes of a container have it once the container has been restarted. A process older than the clock of its container is
// printed as a number wrapped below zero, and the signed form keeps it before every process of ours.
func parseProcessStat(raw []byte) (parent int, start int64, alive bool, err error) {
	// The name in parentheses can contain spaces and closing parentheses. The state follows its last parenthesis.
	nameEnd := bytes.LastIndexByte(raw, ')')
	fields := bytes.Fields(raw[nameEnd+1:])
	if nameEnd < 0 || len(fields) < 20 {
		return 0, 0, false, errors.New("short process stat")
	}
	if string(fields[0]) == "Z" || string(fields[0]) == "X" {
		return 0, 0, false, nil
	}
	parent, parentErr := strconv.Atoi(string(fields[1]))
	ticks, startErr := strconv.ParseUint(string(fields[19]), 10, 64)
	if parentErr != nil || startErr != nil {
		return 0, 0, false, errors.New("invalid parent or start time in process stat")
	}
	return parent, int64(ticks), true, nil //nolint:gosec // G115: the wrap is meant, see above
}

func linuxSessionOwner(dir string) bool {
	status, err := os.ReadFile(dir + "/status")
	if err != nil {
		return false
	}
	for line := range bytes.SplitSeq(status, []byte{'\n'}) {
		uids, ok := bytes.CutPrefix(line, []byte("Uid:"))
		if ok {
			fields := bytes.Fields(uids)
			return len(fields) >= 2 && string(fields[0]) == strconv.Itoa(os.Getuid()) &&
				string(fields[1]) == strconv.Itoa(os.Geteuid())
		}
	}
	return false
}

func signalSessionProcess(p sessionProcess, signal syscall.Signal) error {
	fd, openErr := unix.PidfdOpen(p.pid, 0)
	if openErr == nil {
		defer func() { _ = unix.Close(fd) }()
	} else if !errors.Is(openErr, unix.ENOSYS) && !errors.Is(openErr, unix.EPERM) {
		return openErr
	}
	current, err := sessionProcessByPID(p.pid)
	if err != nil || !current.owned || current.identity != p.identity {
		return err
	}
	if openErr != nil {
		// A kernel older than the call, or a container that closes it: the identity was read a moment ago, so only that moment is left to chance.
		return syscall.Kill(p.pid, signal)
	}
	return unix.PidfdSendSignal(fd, signal, nil, 0)
}

// bootID names this boot by its boot_id, which the kernel draws once per boot.
func bootID() (string, error) {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("read boot id: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// readProcessEnv returns the environment that process pid started with (/proc/<pid>/environ). A process that has exited
// returns errProcessGone.
func readProcessEnv(pid int) ([]string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errProcessGone
	}
	if err != nil {
		return nil, fmt.Errorf("read environment of process %d: %w", pid, err)
	}
	var env []string
	for _, kv := range bytes.Split(raw, []byte{0}) {
		if len(kv) > 0 {
			env = append(env, string(kv))
		}
	}
	return env, nil
}
