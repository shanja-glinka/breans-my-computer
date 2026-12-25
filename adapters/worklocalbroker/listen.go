package worklocalbroker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Socket layout of the local lane: the directory and the socket file are private to the owner.
const (
	socketName         = "workcore.sock"
	maxSocketPathBytes = 100
	dirPerm            = 0o700
	socketPerm         = 0o600
	probeTimeout       = time.Second
)

// Listen opens the local socket in dir for the Host (IMPL-083 phase 4 §4.2). A missing dir is created with mode 0700;
// an existing one must be a directory of this uid with mode exactly 0700. A stale socket of a process that is gone
// is removed. A live socket is refused with ErrSocketInUse, and a path that holds a file that is not a socket is
// refused with ErrNotSocket and kept. The socket is restricted to 0600. Listen returns the listener and the socket
// path, which is at most 100 bytes long.
func Listen(dir string) (net.Listener, string, error) {
	if !peerCredSupported {
		return nil, "", errPeerUnsupported
	}
	path := filepath.Join(dir, socketName)
	if len(path) > maxSocketPathBytes {
		return nil, "", ErrPathTooLong
	}
	if err := ensureDir(dir); err != nil {
		return nil, "", err
	}
	if err := removeStale(path); err != nil {
		return nil, "", err
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", path)
	if err != nil {
		return nil, "", fmt.Errorf("worklocalbroker: listen on local socket: %w", err)
	}
	if err := os.Chmod(path, socketPerm); err != nil {
		_ = ln.Close()
		return nil, "", fmt.Errorf("worklocalbroker: restrict local socket: %w", err)
	}
	return ln, path, nil
}

// ensureDir creates dir with mode 0700, or checks that an existing dir is a private directory of this uid.
func ensureDir(dir string) error {
	err := os.Mkdir(dir, dirPerm)
	switch {
	case err == nil:
		if err := os.Chmod(dir, dirPerm); err != nil {
			return fmt.Errorf("worklocalbroker: restrict socket directory: %w", err)
		}
	case !errors.Is(err, fs.ErrExist):
		return fmt.Errorf("worklocalbroker: create socket directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("worklocalbroker: inspect socket directory: %w", err)
	}
	// Lstat keeps a symlink out, and the exact mode comparison refuses group, other and special bits.
	if info.Mode() != fs.ModeDir|dirPerm {
		return ErrInsecureDir
	}
	owner, ok := fileOwner(info)
	if !ok || owner != ownUID() {
		return ErrInsecureDir
	}
	return nil
}

// removeStale deletes the socket file of a process that is gone. A live socket is never removed, and a path that is
// not a socket is refused and kept.
func removeStale(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("worklocalbroker: inspect local socket: %w", err)
	}
	if info.Mode()&fs.ModeSocket == 0 {
		return ErrNotSocket
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err == nil {
		_ = conn.Close()
		return ErrSocketInUse
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("worklocalbroker: probe local socket: %w", err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("worklocalbroker: remove stale local socket: %w", err)
	}
	return nil
}

// ownUID returns the uid of this process, the only owner that the lane accepts.
func ownUID() uint32 {
	return uint32(os.Getuid()) //nolint:gosec // G115: a process uid is never negative.
}
