//go:build darwin

package gitbox

import (
	"io/fs"
	"syscall"
)

// changeTime returns the time of the last change of the inode in nanoseconds: every write, rename or change of mode moves it, and no
// program can set it back.
func changeTime(info fs.FileInfo) (int64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Ctimespec.Nano(), true
}
