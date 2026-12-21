//go:build darwin

package processhost

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// bootID names this boot by the boot time that the kernel reports (kern.boottime: seconds and microseconds).
func bootID() (string, error) {
	raw, err := unix.SysctlRaw("kern.boottime")
	if err != nil {
		return "", fmt.Errorf("read boot time: %w", err)
	}
	if len(raw) < 12 {
		return "", errors.New("read boot time: short value")
	}
	sec := binary.NativeEndian.Uint64(raw[0:8])
	usec := binary.NativeEndian.Uint32(raw[8:12])
	return fmt.Sprintf("%d.%d", sec, usec), nil
}

// readProcessEnv returns the environment that process pid started with, as KERN_PROCARGS2 holds it for the processes of
// this user. A process that has exited returns errProcessGone.
func readProcessEnv(pid int) ([]string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) || syscall.Kill(pid, 0) == syscall.ESRCH {
			return nil, errProcessGone
		}
		return nil, fmt.Errorf("read environment of process %d: %w", pid, err)
	}
	return parseProcArgs2(raw)
}

// parseProcArgs2 reads the environment out of a KERN_PROCARGS2 value: argc, the executable path, NUL padding, argc
// arguments, and then the environment strings, each NUL-terminated.
func parseProcArgs2(raw []byte) ([]string, error) {
	if len(raw) < 4 {
		return nil, errors.New("read environment: short value")
	}
	argc := int(binary.NativeEndian.Uint32(raw[:4]))
	rest := raw[4:]
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return nil, errors.New("read environment: no executable path")
	}
	rest = bytes.TrimLeft(rest[i:], "\x00")
	for range argc {
		i = bytes.IndexByte(rest, 0)
		if i < 0 {
			return nil, errors.New("read environment: truncated arguments")
		}
		rest = rest[i+1:]
	}
	var env []string
	for len(rest) > 0 {
		i = bytes.IndexByte(rest, 0)
		if i < 0 {
			break
		}
		if i > 0 {
			env = append(env, string(rest[:i]))
		}
		rest = rest[i+1:]
	}
	return env, nil
}
