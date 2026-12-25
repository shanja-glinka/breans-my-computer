//go:build darwin || linux

package hostfiles

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Root is a directory pinned once as a descriptor: the work folder or the session of a turn. Everything done under it is
// relative to the descriptor, so a rename or a symlink put in place of a component after the descriptor was opened
// changes nothing for an operation that already holds it. A Root is safe for concurrent use; Close it after the turn.
type Root struct {
	fd   int
	path string

	// hook runs in tests between two steps of an operation (after a component or the attachments directory is
	// opened); nil in production.
	hook func(step string)
}

// OpenRoot pins the directory at path. The path is the host's own checked real path of a folder; a symlink as its last
// component is refused (the components above it are the host's, not the agent's).
func OpenRoot(path string) (*Root, error) {
	fd, err := openat(unix.AT_FDCWD, path, dirFlags, 0)
	if err != nil {
		cerr := classify(unix.AT_FDCWD, path, "the root", err)
		if e, ok := errors.AsType[*Error](cerr); ok {
			e.Internal = path + ": " + e.Internal
		}
		return nil, cerr
	}
	return &Root{fd: fd, path: path}, nil
}

// Path is the path the root was pinned under, for messages; no operation resolves it again.
func (r *Root) Path() string { return r.path }

// Close releases the pinned descriptor.
func (r *Root) Close() error { return unix.Close(r.fd) }

func (r *Root) step(name string) {
	if r.hook != nil {
		r.hook(name)
	}
}

// OpenSource opens the regular file relPath under the root for reading. The path is relative (an absolute path and ".."
// are refused); the export filter is applied to every component, case-insensitively, before the filesystem is touched;
// then each component is opened with openat relative to the descriptor of its parent with O_NOFOLLOW, so no symlink is
// followed anywhere. The final file is opened without following and without waiting, and then checked ON THE OPEN
// DESCRIPTOR: a regular file, one link (a hard link made to a file outside the roots is refused), a size within limit.
func (r *Root) OpenSource(relPath string, f Filter, limit int64) (*os.File, error) {
	comps, err := splitRel(relPath)
	if err != nil {
		return nil, err
	}
	if err := f.Check(comps); err != nil {
		return nil, err
	}
	cur := r.fd
	owned := false
	closeCur := func() {
		if owned {
			_ = unix.Close(cur)
		}
	}
	for _, c := range comps[:len(comps)-1] {
		fd, err := openat(cur, c, dirFlags, 0)
		if err != nil {
			// Classify while the parent descriptor is still open: the lookup of the entry needs it.
			cerr := classify(cur, c, c, err)
			closeCur()
			return nil, cerr
		}
		closeCur()
		cur, owned = fd, true
		r.step("component:" + c)
	}
	last := comps[len(comps)-1]
	fd, err := openat(cur, last, readFlags, 0)
	if err != nil {
		cerr := classify(cur, last, last, err)
		closeCur()
		return nil, cerr
	}
	closeCur()
	r.step("file:" + last)
	st, err := fstat(fd)
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	switch {
	case !isRegular(&st):
		_ = unix.Close(fd)
		return nil, refuse(ReasonNotRegularFile, "%q is not a regular file", last)
	case linkCount(&st) != 1:
		_ = unix.Close(fd)
		return nil, refuse(ReasonNotRegularFile, "%q has more than one link", last)
	case st.Size > limit:
		_ = unix.Close(fd)
		return nil, refuse(ReasonTooLarge, "%q is larger than %d bytes", last, limit)
	}
	return file(fd, last)
}
