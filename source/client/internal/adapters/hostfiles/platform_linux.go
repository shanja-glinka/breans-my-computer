//go:build linux

package hostfiles

import (
	"time"

	"golang.org/x/sys/unix"
)

func renameExcl(dirfd int, from, to string) error {
	return unix.Renameat2(dirfd, from, dirfd, to, unix.RENAME_NOREPLACE)
}

func statMtime(st *unix.Stat_t) time.Time { return time.Unix(st.Mtim.Unix()) }
