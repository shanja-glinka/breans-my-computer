package codexcli

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// batchHome separates native global instructions from automatic product turns.
// Only the pinned native File-store login is linked; its refresh writes retain
// the owner's original inode. No credential bytes are read or copied here.
type batchHome struct {
	// keep marks the persistent home of a task session (IMPL-072 A1): close leaves its tree, which holds the native sessions the next turn goes on in.
	keep        bool
	path        string
	sourceHome  string
	sourceAlias string
	name        string
	parent      *os.Root
	root        *os.Root
	identity    os.FileInfo
}

func prepareBatchHome(home string, env []string) (_ *batchHome, err error) {
	return prepareHome(home, env, ".codex-batch-"+rand.Text(), false)
}

// taskHomeName is the persistent private Codex home of a task session in the session home of the turn.
const taskHomeName = ".codex-task"

// prepareTaskHome is the private login home of a task session (IMPL-072 A1, D-148): the batch home made once in the persistent session home and kept,
// so the native sessions the CLI writes in it stay for the next turn of the task. The login link is checked again at every turn and made anew when
// the owner's File-store login was replaced; nothing else of the owner's home is in it.
func prepareTaskHome(home string, env []string) (*batchHome, error) {
	return prepareHome(home, env, taskHomeName, true)
}

func prepareHome(home string, env []string, name string, keep bool) (_ *batchHome, err error) {
	if !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return nil, errors.New("private Codex batch home required")
	}
	sourceHome, ownerHome := "", ""
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok && key == "CODEX_HOME" {
			sourceHome = value
		}
		if ok && key == "HOME" {
			ownerHome = value
		}
	}
	if sourceHome == "" {
		sourceHome = filepath.Join(ownerHome, ".codex")
	}
	if !filepath.IsAbs(sourceHome) {
		return nil, errors.New("owned Codex File-store home required")
	}
	sourceAlias := sourceHome
	sourceHome, err = filepath.EvalSymlinks(sourceHome)
	if err != nil {
		return nil, errors.New("owned Codex File-store home unavailable")
	}
	source, err := os.OpenRoot(sourceHome)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, source.Close()) }()
	directory, err := source.Stat(".")
	if err != nil || !ownedBatchEntry(directory, true) {
		return nil, errors.New("unsafe Codex File-store directory")
	}
	before, err := source.Lstat("auth.json")
	if err != nil || !ownedBatchEntry(before, false) {
		return nil, errors.New("owned private Codex File-store login required")
	}
	// Holding the original file guards link creation without parsing credentials.
	file, err := source.OpenFile("auth.json", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	held, err := file.Stat()
	if err != nil || !ownedBatchEntry(held, false) || !os.SameFile(before, held) {
		return nil, errors.New("codex File-store identity changed")
	}
	parent, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	b := &batchHome{sourceHome: sourceHome, sourceAlias: sourceAlias, parent: parent, name: name, keep: keep}
	committed := false
	defer func() {
		if !committed {
			err = errors.Join(err, b.close())
		}
	}()
	parentInfo, err := parent.Stat(".")
	if err != nil || !ownedBatchEntry(parentInfo, true) {
		return nil, errors.New("unsafe private Codex batch parent")
	}
	if err := parent.Mkdir(b.name, 0o700); err != nil && (!keep || !errors.Is(err, os.ErrExist)) {
		return nil, err
	}
	b.path = filepath.Join(home, b.name)
	b.identity, err = parent.Lstat(b.name)
	if err != nil || !ownedBatchEntry(b.identity, true) || b.identity.Mode().Perm() != 0o700 {
		return nil, errors.New("unsafe private Codex batch directory")
	}
	b.root, err = parent.OpenRoot(b.name)
	if err != nil {
		return nil, err
	}
	privateInfo, err := b.root.Stat(".")
	if err != nil || !ownedBatchEntry(privateInfo, true) || !os.SameFile(b.identity, privateInfo) {
		return nil, errors.New("unsafe private Codex batch directory")
	}
	// Native FileAuthStorage uses in-place open/truncate/write, not rename.
	// A copy would fork rotating refresh tokens. Cross-filesystem/unsupported
	// links refuse rather than reusing a home containing global instructions.
	if keep {
		// A kept home holds the link of an earlier turn: the same login is kept, a replaced one is linked anew.
		if prior, err := b.root.Lstat("auth.json"); err == nil {
			if !os.SameFile(held, prior) {
				if !ownedBatchEntry(prior, false) || b.root.Remove("auth.json") != nil {
					return nil, errors.New("codex task login link cannot be renewed")
				}
			}
		}
	}
	if linked, err := b.root.Lstat("auth.json"); err != nil || !os.SameFile(held, linked) {
		if err := os.Link(filepath.Join(sourceHome, "auth.json"), filepath.Join(b.path, "auth.json")); err != nil {
			return nil, errors.New("codex File-store link unavailable")
		}
	}
	linked, err := b.root.Lstat("auth.json")
	if err != nil || !ownedBatchEntry(linked, false) || !os.SameFile(held, linked) {
		return nil, errors.New("codex batch login link identity differs")
	}
	current, err := source.Lstat("auth.json")
	if err != nil || !ownedBatchEntry(current, false) || !os.SameFile(held, current) {
		return nil, errors.New("codex File-store source identity changed")
	}
	committed = true
	return b, nil
}

// ownedBatchEntry accepts setgid only on directories: the session layout's
// directories inherit it, while the login file keeps its strict mode.
func ownedBatchEntry(info os.FileInfo, directory bool) bool {
	special := os.ModeSymlink | os.ModeSetuid | os.ModeSticky
	if !directory {
		special |= os.ModeSetgid
	}
	if info == nil || info.Mode()&special != 0 {
		return false
	}
	if directory {
		if !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
			return false
		}
	} else if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) //nolint:gosec // Unix effective UID is nonnegative and fits uid_t
}

// close cleans only the held private tree; leaf links are unlinked, never
// traversed. A replaced parent entry is preserved and reported as a refusal.
func (b *batchHome) close() (err error) {
	if b.keep {
		// The home of a task session stays: only the handles are closed.
		if b.root != nil {
			err = errors.Join(err, b.root.Close())
		}
		if b.parent != nil {
			err = errors.Join(err, b.parent.Close())
		}
		return err
	}
	if b.root != nil {
		f, openErr := b.root.Open(".")
		err = errors.Join(err, openErr)
		if openErr == nil {
			entries, readErr := f.ReadDir(-1)
			err = errors.Join(err, readErr, f.Close())
			for _, entry := range entries {
				err = errors.Join(err, b.root.RemoveAll(entry.Name()))
			}
		}
		err = errors.Join(err, b.root.Close())
	}
	if b.parent != nil {
		if b.identity != nil {
			current, statErr := b.parent.Lstat(b.name)
			if statErr != nil || !os.SameFile(b.identity, current) {
				err = errors.Join(err, errors.New("codex batch directory identity changed during cleanup"))
			} else {
				err = errors.Join(err, b.parent.Remove(b.name))
			}
		}
		err = errors.Join(err, b.parent.Close())
	}
	return err
}
