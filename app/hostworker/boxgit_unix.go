//go:build unix

package hostworker

import (
	"io"
	"os"
	"syscall"
)

// readRegular reads a regular file of at most limit bytes and reports false for anything else. The file is opened without
// following a symbolic link and without waiting (a FIFO put in its place cannot hold the turn), and its kind and size are
// read from the open file, so what was checked is what is read.
func readRegular(path string, limit int64) ([]byte, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0) //nolint:gosec // a file of the box check
	if err != nil {
		return nil, false
	}
	defer f.Close() //nolint:errcheck // read only
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, false
	}
	return raw, true
}
