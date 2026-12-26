package filechange

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func exchange(dir *os.File, first, second string) error {
	fd := int(dir.Fd())
	return unix.Renameat2(fd, first, fd, second, unix.RENAME_EXCHANGE)
}

func renameNew(dir *os.File, first, second string) error {
	fd := int(dir.Fd())
	return unix.Renameat2(fd, first, fd, second, unix.RENAME_NOREPLACE)
}

func protectedFlags(dir *os.File, name string, st unix.Stat_t) bool {
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return false
	}
	file, err := openAt(dir, name, false, 0)
	if err != nil {
		return true
	}
	defer func() { _ = file.Close() }()
	flags, err := unix.IoctlGetInt(int(file.Fd()), unix.FS_IOC_GETFLAGS)
	// Linux leaves ioctl flags unavailable on some filesystems.
	if err != nil {
		return !errors.Is(err, unix.ENOTTY) && !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EINVAL)
	}
	const immutable, appendOnly = 0x10, 0x20
	return flags&(immutable|appendOnly) != 0
}

func dataless(_ unix.Stat_t) bool { return false }

func bootTime(now func() time.Time) time.Time {
	var info unix.Sysinfo_t
	if unix.Sysinfo(&info) != nil {
		return time.Time{}
	}
	return now().Add(-time.Duration(info.Uptime) * time.Second)
}

func stageOpen(_ context.Context, t target, name string, _ *os.File) (*os.File, error) {
	return openAt(t.dir, name, true, 0o600)
}

func finishMetadata(_ target, _ string, f, source *os.File) error {
	if source == nil {
		return f.Chmod(0o644)
	}
	info, err := source.Stat()
	if err != nil {
		return err
	}
	if err := f.Chmod(info.Mode()); err != nil {
		return err
	}
	return copyXattrs(source, f)
}

func copyXattrs(src, dst *os.File) error {
	from, to := int(src.Fd()), int(dst.Fd())
	n, err := unix.Flistxattr(from, nil)
	if errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	if err != nil || n == 0 {
		return err
	}
	names := make([]byte, n)
	n, err = unix.Flistxattr(from, names)
	if err != nil {
		return err
	}
	for name := range strings.SplitSeq(string(names[:n]), "\x00") {
		if name == "" {
			continue
		}
		size, err := unix.Fgetxattr(from, name, nil)
		if err != nil {
			return err
		}
		data := make([]byte, size)
		size, err = unix.Fgetxattr(from, name, data)
		if err != nil {
			return err
		}
		if err := unix.Fsetxattr(to, name, data[:size], 0); err != nil {
			return err
		}
	}
	return nil
}
