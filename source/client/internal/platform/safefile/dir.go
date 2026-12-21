package safefile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrNotDirectory reports a folder that is missing, not a directory, or a symlink.
var ErrNotDirectory = errors.New("safefile: folder is not a plain directory")

// ErrNotRegular reports an entry that is not a plain regular file (a link included).
var ErrNotRegular = errors.New("safefile: entry is not a plain regular file")

// ErrChanged reports an entry or folder replaced between its check and its use.
var ErrChanged = errors.New("safefile: entry changed while it was used")

// Dir is an open folder. Every operation runs relative to its handle through
// an os.Root, so no component of a name can leave the folder, and a symlink
// planted under a name is never followed for writes or reads.
type Dir struct {
	root *os.Root
	file *os.File
	path string
	// afterCheck runs between the no-follow check of an entry and its open. It is nil in
	// production; a test sets it to swap the entry at the moment a hostile folder owner would.
	afterCheck func(name string)
}

// Open opens the plain directory at path. A symlink at path, or a path that is
// swapped for one after the check, is refused: the opened handle must be the
// directory that the path named when it was checked.
func Open(ctx context.Context, path string) (*Dir, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return nil, ErrNotDirectory
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	handle, err := root.Stat(".")
	if err != nil || !os.SameFile(info, handle) {
		_ = root.Close()
		return nil, ErrNotDirectory
	}
	file, err := root.Open(".")
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return &Dir{root: root, file: file, path: path}, nil
}

// Path returns the path the folder was opened under, for building the names of its entries.
func (d *Dir) Path() string { return d.path }

// Subdir opens the existing plain directory name inside d. A symlink, a file, or a
// directory swapped for one after the check is refused, as in Open.
func (d *Dir) Subdir(ctx context.Context, name string) (*Dir, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !localName(name) {
		return nil, ErrNotDirectory
	}
	info, err := d.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return nil, ErrNotDirectory
	}
	child, err := d.root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	handle, err := child.Stat(".")
	if err != nil || !os.SameFile(info, handle) {
		_ = child.Close()
		return nil, ErrNotDirectory
	}
	file, err := child.Open(".")
	if err != nil {
		_ = child.Close()
		return nil, err
	}
	return &Dir{root: child, file: file, path: filepath.Join(d.path, name)}, nil
}

// Mkdir creates the directory name inside d at exactly mode and sets that mode on
// the new folder's open handle, so the umask cannot change it. The setgid and sticky
// bits of mode are set by that second step (a mkdir call carries permission bits only).
// An existing entry is an error; the caller checks for it first when that is expected.
func (d *Dir) Mkdir(ctx context.Context, name string, mode fs.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !localName(name) {
		return ErrNotDirectory
	}
	if err := d.root.Mkdir(name, mode.Perm()); err != nil {
		return err
	}
	child, err := d.Subdir(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = child.Close() }()
	return child.Chmod(ctx, mode)
}

// Chmod sets the mode of the folder d itself, through its open handle. A caller that
// changes a folder whose setgid or sticky bit matters passes those bits again: a plain
// permission mode clears them.
func (d *Dir) Chmod(ctx context.Context, mode fs.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return d.file.Chmod(mode)
}

// Names lists the entries of the folder d, without following any of them.
func (d *Dir) Names(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d.file.Readdirnames(-1)
}

// RemoveAll removes the entry name inside d and, for a directory, everything under
// it. Nothing is followed: a symlink is unlinked and its target left alone, and a
// directory is walked through its own handle. An absent entry is not an error.
func (d *Dir) RemoveAll(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !localName(name) {
		return ErrNotRegular
	}
	info, err := d.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return d.Remove(ctx, name)
	}
	child, err := d.Subdir(ctx, name)
	if err != nil {
		return err
	}
	names, err := child.Names(ctx)
	if err != nil {
		_ = child.Close()
		return err
	}
	for _, n := range names {
		if err := child.RemoveAll(ctx, n); err != nil {
			_ = child.Close()
			return err
		}
	}
	if err := child.Close(); err != nil {
		return err
	}
	return d.root.Remove(name)
}

// Close releases the folder handle.
func (d *Dir) Close() error {
	return errors.Join(d.file.Close(), d.root.Close())
}

// localName reports whether name is one path element inside the folder.
func localName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\\x00")
}

// Read returns the content of the plain regular file name, at most limit bytes.
// The entry is checked without following it and then opened without following it and
// without blocking: a FIFO swapped in after the check opens at once instead of waiting
// for a writer (which a context cancel could not interrupt). The opened object must be
// a regular file and the very one that was checked.
func (d *Dir) Read(ctx context.Context, name string, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !localName(name) {
		return nil, ErrNotRegular
	}
	info, err := d.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, ErrNotRegular
	}
	if d.afterCheck != nil {
		d.afterCheck(name)
	}
	// O_NONBLOCK has no effect on reading a regular file, so the descriptor stays as
	// it was opened.
	f, err := d.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	if !os.SameFile(info, opened) {
		return nil, ErrChanged
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, ErrNotRegular
	}
	return raw, nil
}

// Exists reports whether name is present in the folder, without following it.
func (d *Dir) Exists(ctx context.Context, name string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !localName(name) {
		return false, ErrNotRegular
	}
	_, err := d.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Remove deletes the entry name, a symlink included, without following it. An
// absent entry is not an error.
func (d *Dir) Remove(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !localName(name) {
		return ErrNotRegular
	}
	if err := d.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Replace atomically replaces the regular file name with data at exactly mode.
// The content goes to a temporary name created exclusively inside the folder
// (any entry planted at that name is removed first and is never written through),
// its mode is set on the open handle (so the umask cannot change it), it is synced,
// and then renamed over name within the folder. A failure leaves name as it was
// or absent, never half written; the temporary file is removed on failure.
func (d *Dir) Replace(ctx context.Context, name string, data []byte, mode fs.FileMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !localName(name) {
		return ErrNotRegular
	}
	tmp := "." + name + ".tmp"
	if err := d.Remove(ctx, tmp); err != nil {
		return err
	}
	f, err := d.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return errors.Join(err, d.Remove(ctx, tmp))
	}
	if err := d.root.Rename(tmp, name); err != nil {
		return errors.Join(err, d.Remove(ctx, tmp))
	}
	if err := d.file.Sync(); err != nil {
		return fmt.Errorf("safefile: folder not synced: %w", err)
	}
	return nil
}
