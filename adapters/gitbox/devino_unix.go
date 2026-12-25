//go:build unix

package gitbox

import (
	"io/fs"
	"syscall"
)

// devIno returns the device and the inode of a file.
func devIno(info fs.FileInfo) (dev, ino uint64, ok bool) {
	st, isStat := info.Sys().(*syscall.Stat_t)
	if !isStat {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true //nolint:unconvert,gosec // the width of Dev differs by system; a device number is a bit pattern
}
