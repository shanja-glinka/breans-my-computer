package filechange

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func exchange(dir *os.File, first, second string) error {
	fd := int(dir.Fd())
	return unix.RenameatxNp(fd, first, fd, second, unix.RENAME_SWAP)
}

func renameNew(dir *os.File, first, second string) error {
	fd := int(dir.Fd())
	return unix.RenameatxNp(fd, first, fd, second, unix.RENAME_EXCL)
}

func protectedFlags(_ *os.File, _ string, st unix.Stat_t) bool {
	return st.Flags&(unix.UF_IMMUTABLE|unix.UF_APPEND|unix.SF_IMMUTABLE|unix.SF_APPEND|unix.SF_NOUNLINK) != 0
}

func dataless(st unix.Stat_t) bool { return st.Flags&unix.SF_DATALESS != 0 }

func bootTime(_ func() time.Time) time.Time {
	boot, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return time.Time{}
	}
	return time.Unix(boot.Unix())
}

func stageOpen(_ context.Context, t target, name string, source *os.File) (*os.File, error) {
	if source == nil {
		return openAt(t.dir, name, true, 0o600)
	}
	// Fclonefileat copies the metadata and ACL using the pinned source descriptor.
	err := unix.Fclonefileat(int(source.Fd()), int(t.dir.Fd()), name, 0)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Openat(int(t.dir.Fd()), name, unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDWR|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func finishMetadata(t target, name string, f, source *os.File) error {
	if source == nil {
		return f.Chmod(0o644)
	}
	info, err := source.Stat()
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return &Fault{Problem: SystemDenied}
	}
	if err := f.Chmod(info.Mode()); err != nil {
		return err
	}
	if err := unix.Fchflags(int(f.Fd()), int(st.Flags)); err != nil {
		return err
	}
	attr := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_CRTIME}
	set, err := binary.Append(nil, binary.NativeEndian, st.Birthtimespec)
	if err != nil {
		return err
	}
	if err := t.stillThere(); err != nil {
		return err
	}
	path := filepath.Join(filepath.Dir(t.real), name)
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	named, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, named) {
		return &Fault{Problem: FileChanged}
	}
	err = unix.Setattrlist(path, &attr, set, unix.FSOPT_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return &Fault{Problem: FolderMoved}
	}
	return err
}
