// Package taskworkspace restores and captures bounded task files without archives.
package taskworkspace

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
)

// Store opens fresh workspaces under one private supervisor-owned directory.
// It is safe for concurrent restores; each lease exclusively owns its tree.
type Store struct {
	root *os.Root
	path string
	mu   sync.Mutex
}

var _ ports.Workspace = (*Store)(nil)

// New refuses symlink ancestors and nonprivate runtime roots. Credential HOME
// directories must be configured separately and cannot be passed as task roots.
func New(dir string) (*Store, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, task.ErrIntegrity
	}
	root, err := os.OpenRoot(string(filepath.Separator))
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(dir, string(filepath.Separator)), string(filepath.Separator)) {
		info, statErr := root.Lstat(part)
		if statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			_ = root.Close()
			return nil, task.ErrIntegrity
		}
		next, openErr := root.OpenRoot(part)
		_ = root.Close()
		if openErr != nil {
			return nil, task.ErrIntegrity
		}
		root = next
	}
	info, err := root.Stat(".")
	if err != nil || info.Mode().Perm() != 0o700 {
		_ = root.Close()
		return nil, task.ErrIntegrity
	}
	return &Store{root: root, path: dir}, nil
}

// Close closes the supervisor root after all owned leases have been closed.
func (s *Store) Close() error { s.mu.Lock(); defer s.mu.Unlock(); return s.root.Close() }

// Restore authenticates the complete snapshot before writing into an exclusive,
// unpredictable new directory. Failed restores remove their incomplete tree.
func (s *Store) Restore(ctx context.Context, accepted task.Task) (ports.WorkspaceLease, error) {
	if err := accepted.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	name := "task-" + rand.Text()
	if err := s.root.Mkdir(name, 0o700); err != nil {
		return nil, err
	}
	runtimePath := filepath.Join(s.path, name)
	if err := boundRuntime(runtimePath, accepted.Bounds); err != nil {
		_ = s.root.RemoveAll(name)
		return nil, err
	}
	root, err := s.root.OpenRoot(name)
	if err != nil {
		_ = releaseRuntime(runtimePath)
		_ = s.root.RemoveAll(name)
		return nil, err
	}
	lease := &workspace{root: root, parent: s.root, name: name, path: filepath.Join(s.path, name), accepted: accepted}
	if err := restoreFiles(ctx, root, accepted); err != nil {
		return nil, errors.Join(err, lease.Close())
	}
	return lease, nil
}

// restoreFiles writes every snapshot file and accepted scope directory. Any
// failure, including cancellation, is returned so the caller removes the tree.
func restoreFiles(ctx context.Context, root *os.Root, accepted task.Task) error {
	for _, file := range accepted.Workspace.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := root.MkdirAll(path.Dir(file.Path), 0o700); err != nil {
			return err
		}
		mode := fs.FileMode(0o600)
		if file.Executable {
			mode = 0o700
		}
		f, err := root.OpenFile(file.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
		if err != nil {
			return err
		}
		_, writeErr := f.Write(file.Data)
		if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
			return err
		}
	}
	// An absent accepted subtree becomes an isolated directory; exact file
	// scopes already present in the baseline remain files.
	for _, allowed := range accepted.Scope.Paths {
		_, err := root.Lstat(allowed)
		if errors.Is(err, fs.ErrNotExist) {
			err = root.MkdirAll(allowed, 0o700)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type workspace struct {
	mu           sync.Mutex
	root, parent *os.Root
	name, path   string
	accepted     task.Task
	closed       bool
}

func (w *workspace) Path() string          { return w.path }
func (w *workspace) ResourceBounded() bool { return runtimeBounded() }

func (w *workspace) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if err := errors.Join(w.root.Close(), releaseRuntime(w.path)); err != nil {
		return err
	}
	return w.parent.RemoveAll(w.name)
}

func (w *workspace) Capture(ctx context.Context) (task.Snapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return task.Snapshot{}, task.ErrIntegrity
	}
	next := task.Snapshot{TaskID: w.accepted.ID, OwnerID: w.accepted.Scope.OwnerID, ProjectID: w.accepted.Scope.ProjectID, BaselineRevision: w.accepted.BaselineRevision, ParentDigest: w.accepted.Workspace.Digest}
	var total int64
	err := fs.WalkDir(w.root.FS(), ".", func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return task.ErrIntegrity
		}
		if entry.IsDir() {
			if !task.SafePath(p) {
				return task.ErrIntegrity
			}
			return nil
		}
		if !w.accepted.Scope.ContainsPath(p) || len(next.Files) >= w.accepted.Bounds.MaxFiles {
			return task.ErrIntegrity
		}
		// A FIFO or device left by the tool must not block capture: refuse
		// non-regular entries before opening, never wait for a writer, and
		// recheck the opened descriptor below.
		if info, err := w.root.Lstat(p); err != nil || !info.Mode().IsRegular() {
			return task.ErrIntegrity
		}
		f, err := w.root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return task.ErrIntegrity
		}
		info, statErr := f.Stat()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() > w.accepted.Bounds.MaxWorkspaceBytes-total {
			_ = f.Close()
			return task.ErrIntegrity
		}
		data, readErr := io.ReadAll(io.LimitReader(f, w.accepted.Bounds.MaxWorkspaceBytes-total+1))
		err = errors.Join(readErr, f.Close())
		if err != nil || int64(len(data)) > w.accepted.Bounds.MaxWorkspaceBytes-total {
			return task.ErrIntegrity
		}
		total += int64(len(data))
		next.Files = append(next.Files, task.File{Path: p, Digest: task.Digest(data), Data: data, Executable: info.Mode()&0o111 != 0})
		return nil
	})
	if err != nil {
		return task.Snapshot{}, err
	}
	if err := next.Seal(); err != nil {
		return task.Snapshot{}, err
	}
	return next, next.Validate(w.accepted)
}
