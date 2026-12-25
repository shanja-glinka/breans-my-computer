//go:build !darwin

package ownerdesk

import (
	"os"
	"syscall"
)

// identity tells a directory from another one put at its path by its number; the time it was made is not in this answer of the system.
func identity(info os.FileInfo) (inode uint64, born int64) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}
	return st.Ino, 0
}
