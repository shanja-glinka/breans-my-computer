package telegramclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/gotd/td/session"
)

// sessionAAD binds the sealed session file to its purpose, so a sealed value of another file does not open here.
const sessionAAD = "breans-telegram-session-v1"

// maxSessionBytes caps the session file read; a real session is a few hundred bytes.
const maxSessionBytes = 1 << 20

// sessionStorage keeps the gotd session as one sealed file. It implements session.Storage.
type sessionStorage struct {
	dir    string // the telegram folder of the host state directory
	path   string // dir/session.sealed
	sealer Sealer
	log    *slog.Logger
}

// LoadSession returns the decrypted session. A missing, unreadable, linked or tampered file is
// reported as session.ErrNotFound, so the client starts logged out. The reason is logged; the content is not.
func (s *sessionStorage) LoadSession(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sealed, err := readPrivateFile(s.path, maxSessionBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, session.ErrNotFound
	}
	if err != nil {
		s.log.ErrorContext(ctx, "telegram session file is unreadable; treated as logged out", slog.Any("error", err))
		return nil, session.ErrNotFound
	}
	plain, err := s.sealer.Open(sealed, []byte(sessionAAD))
	if err != nil {
		s.log.ErrorContext(ctx, "telegram session file cannot be opened; treated as logged out", slog.Any("error", err))
		return nil, session.ErrNotFound
	}
	return plain, nil
}

// StoreSession seals the session and replaces the file atomically.
func (s *sessionStorage) StoreSession(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sealed, err := s.sealer.Seal(data, []byte(sessionAAD))
	if err != nil {
		return fmt.Errorf("seal telegram session: %w", err)
	}
	return writeAtomic(s.dir, s.path, sealed)
}

// remove deletes the session file; a missing file is not an error.
func (s *sessionStorage) remove() error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// readPrivateFile reads a regular file and refuses a symbolic link at its last element where the platform can.
func readPrivateFile(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|openNoFollow, 0) //nolint:gosec // a fixed file of the host state directory; a link is refused
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only handle
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("telegram session file is too large")
	}
	return data, nil
}

// writeAtomic writes data to a new file in dir and renames it over path. The folder is private (0700)
// and the file is 0600; a temporary file that did not finish is removed.
func writeAtomic(dir, path string, data []byte) (rerr error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".session-*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if rerr != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
