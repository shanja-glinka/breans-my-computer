//go:build darwin || linux

package filechange

import (
	"errors"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type metadata struct {
	id                           identity
	links                        uint64
	regular, protected, dataless bool
	mod, changed                 time.Time
	size                         int64
}

func statAt(dir *os.File, name string) (metadata, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return metadata{}, err
	}
	return metadata{
		id:        identity{uint64(st.Dev), st.Ino}, //nolint:gosec // Darwin dev_t is signed. Keep its opaque bits for equality with identityOf.
		links:     uint64(st.Nlink),
		regular:   st.Mode&unix.S_IFMT == unix.S_IFREG,
		protected: int(st.Uid) != os.Getuid() || st.Mode&0o200 == 0 || protectedFlags(dir, name, st),
		dataless:  dataless(st), mod: time.Unix(st.Mtim.Unix()), changed: time.Unix(st.Ctim.Unix()), size: st.Size,
	}, nil
}

func identityOf(info os.FileInfo) identity {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return identity{}
	}
	return identity{uint64(st.Dev), st.Ino} //nolint:gosec // Same opaque device identifier as statAt, including signed Darwin dev_t.
}

func openAt(dir *os.File, name string, create bool, mode uint32) (*os.File, error) {
	flags := unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if create {
		flags |= unix.O_RDWR | unix.O_EXCL | unix.O_CREAT
	}
	fd, err := unix.Openat(int(dir.Fd()), name, flags, mode)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func unlink(dir *os.File, name string) error { return unix.Unlinkat(int(dir.Fd()), name, 0) }

func noSpace(err error) bool { return errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) }

func noExchange(err error) bool {
	return errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EXDEV)
}

func syncDirectory(dir *os.File) error {
	err := dir.Sync()
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	return err
}
