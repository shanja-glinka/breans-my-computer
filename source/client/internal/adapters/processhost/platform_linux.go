//go:build linux

package processhost

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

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
