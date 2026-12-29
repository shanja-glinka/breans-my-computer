package variablerun

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const folderPrefix = "breans-variables-"

func runFolderName(name string) bool {
	suffix, match := strings.CutPrefix(name, folderPrefix)
	return match && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}

func removeTree(root string) error {
	if !runFolderName(filepath.Base(root)) {
		return fs.ErrInvalid
	}
	parent, err := os.OpenRoot(filepath.Dir(root))
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	name := filepath.Base(root)
	if parent.RemoveAll(name) == nil {
		return nil
	}
	// Permission repair must be confined to this run, even if a descendant
	// is still moving entries. Never follow a replacement into a sibling.
	info, err := parent.Lstat(name)
	if err != nil || !info.IsDir() {
		return fs.ErrInvalid
	}
	private, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer func() { _ = private.Close() }()
	if actual, err := private.Stat("."); err != nil || !os.SameFile(info, actual) {
		return fs.ErrInvalid
	}
	clearFolder(private)
	return parent.Remove(name)
}

func clearFolder(private *os.Root) {
	_ = private.Chmod(".", 0o700)
	entries, _ := fs.ReadDir(private.FS(), ".")
	for _, e := range entries {
		_ = removeFolder(private, e.Name())
	}
}

// removeFolder removes a private entry even when the command closed one of its
// subfolders. WalkDir visits a folder before it reads it and follows no links.
func removeFolder(parent *os.Root, name string) error {
	if parent.RemoveAll(name) == nil {
		return nil
	}
	_ = fs.WalkDir(parent.FS(), name, func(at string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = parent.Chmod(at, 0o700)
		}
		return nil
	})
	return parent.RemoveAll(name)
}

// sweepFolders removes what a run left when the computer lost power. No run
// lasts longer than its time limit, so an hour is never a live one.
func sweepFolders(temp string) {
	entries, _ := os.ReadDir(temp)
	for _, e := range entries {
		// MkdirTemp adds a decimal suffix. Never sweep an unrelated folder
		// that happens to start with the same words.
		if !e.IsDir() || !runFolderName(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = removeTree(filepath.Join(temp, e.Name()))
		}
	}
}
