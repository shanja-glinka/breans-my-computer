package main

import (
	"fmt"
	"os"
	"syscall"
	"time"
)

// rootOnly returns what the kernel knows of a file that belongs to root and that nobody else may write, and when it last changed.
func rootOnly(info os.FileInfo) (string, time.Time, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return "", time.Time{}, false
	}
	return fmt.Sprintf("%d:%d:%d:%d.%d:%d.%d", st.Dev, st.Ino, st.Size, st.Mtim.Sec, st.Mtim.Nsec, st.Ctim.Sec, st.Ctim.Nsec), time.Unix(st.Ctim.Unix()), true
}
