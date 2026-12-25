// Package safefile writes turn files into directories that a less trusted
// process (the host worker's isolated CLI user) can also reach.
package safefile

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// Write replaces path with data. An existing entry, a planted symlink
// included, is removed first and the new file is created exclusively
// without following a final symlink, so the write never lands on another
// file. Directory components are the caller's responsibility.
func Write(path string, data []byte, perm fs.FileMode) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, perm) //nolint:gosec // path is built by the caller inside its own workdir
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
