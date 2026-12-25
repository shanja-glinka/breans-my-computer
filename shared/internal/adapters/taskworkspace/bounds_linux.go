//go:build linux

package taskworkspace

import (
	"strconv"

	"golang.org/x/sys/unix"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
)

func boundRuntime(dir string, bounds task.Bounds) error {
	// A private per-task tmpfs has hard byte/inode bounds before any tool runs.
	options := "size=" + strconv.FormatInt(bounds.MaxWorkspaceBytes, 10) + ",nr_inodes=" + strconv.Itoa(bounds.MaxFiles+8192) + ",mode=0700"
	if err := unix.Mount("tmpfs", dir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, options); err != nil {
		return task.ErrUnsupported
	}
	return nil
}

func releaseRuntime(dir string) error { return unix.Unmount(dir, 0) }
func runtimeBounded() bool            { return true }
