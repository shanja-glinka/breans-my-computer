//go:build unix

package hostworker

import (
	"os"
	"syscall"
)

// ownerOf returns the user id that owns the file.
func ownerOf(info os.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
