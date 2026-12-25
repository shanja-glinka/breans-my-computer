//go:build linux

package gitbox

import "golang.org/x/sys/unix"

func moveProjectDirectory(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
}
