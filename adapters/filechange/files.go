package filechange

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/officedoc"
)

type identity struct {
	Device, Inode uint64
}

type stamp struct {
	ID     identity
	SHA    [sha256.Size]byte
	Opaque bool
}

type target struct {
	root       *os.Root
	dir        *os.File
	base, real string
	folder     Folder
}

func (t target) close() {
	_ = t.dir.Close()
	_ = t.root.Close()
}

func relative(path string) bool {
	return path != "" && path != "." && len(path) <= 4096 && utf8.ValidString(path) && filepath.IsLocal(path) &&
		filepath.Clean(path) == path && !strings.ContainsRune(path, '\\') && strings.IndexFunc(path, unicode.IsControl) < 0
}

func cloudPlaceholder(name string) bool {
	return strings.HasPrefix(name, ".") && strings.HasSuffix(strings.ToLower(name), ".icloud")
}

func hasCloudPlaceholder(dir *os.File, name string) bool {
	_, err := statAt(dir, "."+name+".icloud")
	return err == nil
}

func inFolder(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && relative(rel)
}

func (s *Store) resolve(folder Folder, path string, create bool) (target, error) {
	if !relative(path) || folder.Holds == nil || !filepath.IsAbs(folder.Path) {
		return target{}, &Fault{Problem: FileProtected}
	}
	full := filepath.Join(folder.Path, path)
	if err := s.checkName(folder.Path, full); err != nil {
		return target{}, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(full))
	if err != nil {
		return target{}, filesystemFault(err)
	}
	canonical := filepath.Join(parent, filepath.Base(full))
	if !create {
		resolved, err := filepath.EvalSymlinks(full)
		if err == nil {
			canonical = resolved
		} else if !errors.Is(err, os.ErrNotExist) {
			return target{}, filesystemFault(err)
		}
	}
	rel, ok := inFolder(folder.Path, canonical)
	if !ok {
		return target{}, &Fault{Problem: FileProtected}
	}
	if err := s.checkName(folder.Path, canonical); err != nil {
		return target{}, err
	}
	root, err := os.OpenRoot(folder.Path)
	if err != nil {
		return target{}, filesystemFault(err)
	}
	opened, err := root.Stat(".")
	if err != nil || !folder.Holds(opened) {
		_ = root.Close()
		return target{}, &Fault{Problem: FolderMoved}
	}
	dir, err := root.Open(filepath.Dir(rel))
	if err != nil {
		_ = root.Close()
		return target{}, filesystemFault(err)
	}
	t := target{root: root, dir: dir, base: filepath.Base(canonical), real: canonical, folder: folder}
	if err := t.stillThere(); err != nil {
		t.close()
		return target{}, err
	}
	return t, nil
}

func (s *Store) checkName(root, path string) error {
	base := strings.ToLower(filepath.Base(path))
	if strings.HasPrefix(base, ".breans-") || strings.HasPrefix(base, "~$") || strings.HasPrefix(base, ".~lock.") {
		return &Fault{Problem: FileProtected}
	}
	if cloudPlaceholder(base) {
		return &Fault{Problem: NotDownloaded}
	}
	if err := s.opt.CheckName(root, path); err != nil {
		return &Fault{Problem: FileProtected}
	}
	return nil
}

func (t target) stillThere() error {
	seen, err := os.Lstat(t.folder.Path)
	if err != nil || !seen.IsDir() || !t.folder.Holds(seen) {
		return &Fault{Problem: FolderMoved}
	}
	parent := filepath.Dir(t.real)
	canonical, err := filepath.EvalSymlinks(parent)
	if err != nil || canonical != parent {
		return &Fault{Problem: FolderMoved}
	}
	info, err := os.Stat(parent)
	pinned, pinErr := t.dir.Stat()
	if err != nil || pinErr != nil || !pinned.IsDir() || !os.SameFile(info, pinned) {
		return &Fault{Problem: FolderMoved}
	}
	return nil
}

func (t target) editorOpen(now func() time.Time) bool {
	name := t.base
	names := []string{"~$" + name, ".~lock." + name + "#"}
	runes := []rune(name)
	for _, n := range []int{1, 2} {
		if len(runes) > n {
			names = append(names, "~$"+string(runes[n:]))
		}
	}
	boot := bootTime(now)
	for _, name := range names {
		info, err := statAt(t.dir, name)
		if err == nil && !info.mod.Before(boot) {
			return true
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

func snapshot(dir *os.File, name string, owner bool) ([]byte, stamp, error) {
	meta, err := statAt(dir, name)
	if owner && errors.Is(err, os.ErrNotExist) && hasCloudPlaceholder(dir, name) {
		return nil, stamp{}, &Fault{Problem: NotDownloaded}
	}

	if err != nil {
		return nil, stamp{}, err
	}
	if !meta.regular || meta.links != 1 || (owner && meta.protected) {
		return nil, stamp{}, &Fault{Problem: FileProtected}
	}
	if meta.dataless {
		return nil, stamp{}, &Fault{Problem: NotDownloaded}
	}
	f, err := openAt(dir, name, false, 0)
	if err != nil {
		return nil, stamp{}, err
	}
	defer func() { _ = f.Close() }()
	first, err := f.Stat()
	if err != nil {
		return nil, stamp{}, err
	}
	if identityOf(first) != meta.id || !first.Mode().IsRegular() {
		return nil, stamp{}, &Fault{Problem: FileChanged}
	}
	data, err := io.ReadAll(io.LimitReader(f, officedoc.MaxFileBytes+1))
	if err != nil {
		return nil, stamp{}, err
	}
	if len(data) > officedoc.MaxFileBytes {
		return nil, stamp{}, inputFault("Файл больше 25 МБ. Подготовь меньший файл.")
	}
	last, err := statAt(dir, name)
	if err != nil || last != meta {
		return nil, stamp{}, &Fault{Problem: FileChanged}
	}
	return data, stamp{ID: meta.id, SHA: sha256.Sum256(data)}, nil
}

func observed(dir *os.File, name string) (stamp, error) {
	info, err := statAt(dir, name)
	if errors.Is(err, os.ErrNotExist) {
		return stamp{}, nil
	}
	if err != nil {
		return stamp{}, err
	}
	if !info.regular || info.links != 1 || info.dataless || info.size > officedoc.MaxFileBytes {
		// A raced-in symlink or protected object can be moved back without opening it.
		return stamp{ID: info.id, Opaque: true}, nil
	}
	_, state, err := snapshot(dir, name, false)
	return state, err
}

func stageFile(ctx context.Context, t target, name string, data []byte, expected stamp, opened func(identity) error) (stamp, error) {
	var source *os.File
	if expected != (stamp{}) {
		var err error
		source, err = openAt(t.dir, t.base, false, 0)
		if err != nil {
			return stamp{}, err
		}
		defer func() { _ = source.Close() }()
		info, err := source.Stat()
		if err != nil || identityOf(info) != expected.ID {
			return stamp{}, &Fault{Problem: FileChanged}
		}
	}
	f, err := stageOpen(ctx, t, name, source)
	if err != nil {
		return stamp{}, err
	}
	defer func() { _ = f.Close() }()
	initial, err := f.Stat()
	if err != nil {
		return stamp{}, err
	}
	if err := opened(identityOf(initial)); err != nil {
		return stamp{}, err
	}
	if err := f.Truncate(0); err != nil {
		return stamp{}, err
	}
	if _, err := f.Write(data); err != nil {
		return stamp{}, err
	}
	if err := finishMetadata(t, name, f, source); err != nil {
		return stamp{}, err
	}
	if err := f.Sync(); err != nil {
		return stamp{}, err
	}
	info, err := f.Stat()
	if err != nil {
		return stamp{}, err
	}
	return stamp{ID: identityOf(info), SHA: sha256.Sum256(data)}, syncDirectory(t.dir)
}

func filesystemFault(err error) error {
	if _, ok := errors.AsType[*Fault](err); ok {
		return err
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return &Fault{Problem: FileMissing}
	case errors.Is(err, os.ErrExist):
		return &Fault{Problem: FileChanged}
	case noSpace(err):
		return &Fault{Problem: NoSpace}
	default:
		return &Fault{Problem: SystemDenied}
	}
}
