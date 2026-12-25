package codexcatalogfile

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// Launch holds one private batch catalog and its descriptor-confined cleanup.
// Its caller owns it until Close; it is not shared between concurrent turns.
type Launch struct {
	// File is the absolute private catalog path used only in a CLI setting.
	File string
	// Directory is the private parent denied to the model's filesystem tools.
	Directory string
	name      string
	parent    *os.Root
	root      *os.Root
	identity  os.FileInfo
}

// Prepare validates source and creates one owned 0700/0600 batch payload.
// Empty source selects the exact bundled Luna catalog; nonempty source always
// wins and never falls back. No model or credentials are read. On failure it
// removes only its held private tree, preserving a replaced parent entry.
func Prepare(source, home, model string) (_ *Launch, err error) {
	if !validPath(home) {
		return nil, errors.New("private Codex catalog home required")
	}
	var data []byte
	switch {
	case source == "":
		data, err = bundledData(model)
	case !validPath(source):
		err = errors.New("invalid Codex model catalog source")
	default:
		data, err = read(source)
		if err == nil {
			err = validate(data, model)
		}
	}
	if err != nil {
		return nil, err
	}
	parent, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	l := &Launch{parent: parent, name: ".codex-catalog-" + rand.Text()}
	committed := false
	defer func() {
		if !committed {
			err = errors.Join(err, l.Close())
		}
	}()
	info, err := parent.Stat(".")
	if err != nil || !ownedDirectory(info) {
		return nil, errors.New("unsafe private Codex catalog parent")
	}
	if err := parent.Mkdir(l.name, 0o700); err != nil {
		return nil, err
	}
	l.Directory = filepath.Join(home, l.name)
	l.identity, err = parent.Lstat(l.name)
	if err != nil || !ownedDirectory(l.identity) || l.identity.Mode().Perm() != 0o700 {
		return nil, errors.New("private Codex catalog identity differs")
	}
	l.root, err = parent.OpenRoot(l.name)
	if err != nil {
		return nil, err
	}
	held, err := l.root.Stat(".")
	if err != nil || !os.SameFile(held, l.identity) {
		return nil, errors.New("private Codex catalog identity changed")
	}
	if err := l.root.Mkdir("models", 0o700); err != nil {
		return nil, err
	}
	models, err := l.root.OpenRoot("models")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, models.Close()) }()
	f, err := models.OpenFile("catalog.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(data)
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return nil, err
	}
	l.File = filepath.Join(l.Directory, "models", "catalog.json")
	committed = true
	return l, nil
}

// ownedDirectory accepts the session layout, whose directories carry setgid:
// children inherit that bit from their parent, so it is not a foreign mode.
func ownedDirectory(info os.FileInfo) bool {
	if info == nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 || info.Mode()&(os.ModeSymlink|os.ModeSetuid|os.ModeSticky) != 0 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) //nolint:gosec // Unix effective UID fits uid_t
}

// Close removes entries through the held root without following leaf links.
// It preserves and reports a foreign replacement of the original parent name.
// Identity checks are bounded; no atomic protection against same-UID races is claimed.
func (l *Launch) Close() (err error) {
	if l.root != nil {
		f, openErr := l.root.Open(".")
		err = errors.Join(err, openErr)
		if openErr == nil {
			entries, readErr := f.ReadDir(-1)
			err = errors.Join(err, readErr, f.Close())
			for _, entry := range entries {
				err = errors.Join(err, l.root.RemoveAll(entry.Name()))
			}
		}
		err = errors.Join(err, l.root.Close())
	}
	if l.parent != nil {
		if l.identity != nil {
			current, statErr := l.parent.Lstat(l.name)
			if statErr != nil || !os.SameFile(current, l.identity) {
				err = errors.Join(err, errors.New("codex catalog directory changed during cleanup"))
			} else {
				err = errors.Join(err, l.parent.Remove(l.name))
			}
		}
		err = errors.Join(err, l.parent.Close())
	}
	return err
}
