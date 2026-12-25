//go:build darwin

package hostfiles

import (
	"time"

	"golang.org/x/sys/unix"
)

func renameExcl(dirfd int, from, to string) error {
	return unix.RenameatxNp(dirfd, from, dirfd, to, unix.RENAME_EXCL)
}

func statMtime(st *unix.Stat_t) time.Time { return time.Unix(st.Mtim.Unix()) }
