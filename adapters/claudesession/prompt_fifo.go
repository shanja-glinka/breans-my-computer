package claudesession

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A systemd unit inherits stdin, not an extra descriptor. Its CLI opens this
// one-use pipe in a session directory the unit cannot modify. Wait for the
// reader before requesting the short write grant. No prompt bytes are spooled.
func (s *server) promptFIFO(id string) (string, error) {
	path := filepath.Join(s.privDir, "prompt-"+id)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o640); err != nil { //nolint:gosec // the isolated agent must read its pipe
		return "", errors.Join(err, os.Remove(path))
	}
	return path, nil
}

func waitPromptReader(ctx context.Context, done <-chan struct{}, path string) (*os.File, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // existing worker-owned FIFO in the isolated unit
		if !errors.Is(err, syscall.ENXIO) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
			return nil, errProcessExited
		case <-tick.C:
		}
	}
}
