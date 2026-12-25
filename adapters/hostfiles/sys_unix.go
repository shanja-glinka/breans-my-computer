//go:build darwin || linux

package hostfiles

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// Open flags. Every open is relative to a held descriptor and never follows a link; a source is opened without waiting,
// so a FIFO planted in its place cannot hold the host.
const (
	dirFlags    = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	readFlags   = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	createFlags = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC
)

func openat(dirfd int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, flags, mode)
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

func fstat(fd int) (unix.Stat_t, error) {
	var st unix.Stat_t
	for {
		err := unix.Fstat(fd, &st)
		if !errors.Is(err, unix.EINTR) {
			return st, err
		}
	}
}

// fstatat reads the entry itself, a symlink included, never its target.
func fstatat(dirfd int, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	for {
		err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if !errors.Is(err, unix.EINTR) {
			return st, err
		}
	}
}

func unlinkat(dirfd int, name string) error {
	for {
		err := unix.Unlinkat(dirfd, name, 0)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func isRegular(st *unix.Stat_t) bool { return st.Mode&unix.S_IFMT == unix.S_IFREG }

func linkCount(st *unix.Stat_t) uint64 { return uint64(st.Nlink) }

// file wraps a regular file descriptor for reading and writing. The descriptor is made blocking first: a regular file is
// never pollable, and a source opened with O_NONBLOCK must not hand a non-blocking file to io.Copy.
func file(fd int, name string) (*os.File, error) {
	if err := unix.SetNonblock(fd, false); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func syncDir(fd int) error {
	for {
		err := unix.Fsync(fd)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// publishOutcome is the result of making a staged file visible under its id.
type publishOutcome struct {
	// published is true as soon as the id names the file, whatever happened to the old name.
	published bool
	// cleanup is the failure to remove the old name after a successful link (the fallback): a publication with a leftover
	// second name, not a failure.
	cleanup error
	// err is the refusal when nothing was published (EEXIST: the id is taken).
	err error
}

// publishNoReplace makes the file from visible as to inside the directory dirfd and fails with EEXIST when to exists. A
// filesystem without a no-replace rename falls back to link then unlink.
func publishNoReplace(dirfd int, from, to string) publishOutcome {
	err := renameExcl(dirfd, from, to)
	if !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOSYS) {
		return publishOutcome{published: err == nil, err: err}
	}
	return linkPublish(dirfd, from, to)
}

// linkPublish is the fallback of publishNoReplace: link(2) never replaces, so EEXIST is the refusal.
func linkPublish(dirfd int, from, to string) publishOutcome {
	if err := unix.Linkat(dirfd, from, dirfd, to, 0); err != nil {
		return publishOutcome{err: err}
	}
	return publishOutcome{published: true, cleanup: unlinkat(dirfd, from)}
}

func futimesNow(fd int, now time.Time) error {
	tv := unix.NsecToTimeval(now.UnixNano())
	for {
		err := unix.Futimes(fd, []unix.Timeval{tv, tv})
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// classify turns a failed no-follow open of name inside dirfd into a typed refusal. The caller passes the descriptor that
// was used for the open and still holds it. label is what the refusal may call the entry (a component the agent named, or
// "the root"); no host path goes into a reason. Only the errors that mean "not what was expected" become a statement about
// the file; any other failure (EMFILE, EIO, EACCES) is a technical io_error with the cause kept apart.
func classify(dirfd int, name, label string, err error) error {
	switch {
	case errors.Is(err, unix.ENOENT):
		return refuse(ReasonNotFound, "%s does not exist", label)
	case errors.Is(err, unix.ELOOP):
		return refuse(ReasonSymlinkInPath, "%s is a symbolic link", label)
	case errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.EISDIR), errors.Is(err, unix.ENXIO):
		// Linux answers ENOTDIR for a symlink opened with O_DIRECTORY|O_NOFOLLOW: look at the entry itself.
		if st, serr := fstatat(dirfd, name); serr == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return refuse(ReasonSymlinkInPath, "%s is a symbolic link", label)
		}
		return refuse(ReasonNotRegularFile, "%s is not of the expected kind", label)
	}
	return &Error{Reason: ReasonIOError, Detail: label + " could not be opened", Internal: err.Error()}
}

func mtime(st *unix.Stat_t) time.Time { return statMtime(st) }
