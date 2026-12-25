package ownerdesk

import (
	"os"
	"syscall"
)

// identity tells a directory from another one put at its path. The root of every volume has the same number, so the time it was made
// goes with it.
func identity(info os.FileInfo) (inode uint64, born int64) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}
	return st.Ino, st.Birthtimespec.Nano()
}
