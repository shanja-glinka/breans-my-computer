package gitbox

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

type projectAdminFile struct {
	Dev, Ino      uint64
	Size, Changed int64
}

func (r projectRegistration) projectAdminFiles(ctx context.Context, intent projectBoxIntent) (map[string]projectAdminFile, error) {
	root, err := r.openProjectAdmin(intent)
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck // closing a directory used only for validation
	files := make(map[string]projectAdminFile)
	err = fs.WalkDir(root.FS(), ".", func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return errProjectBoxUnsafe
		}
		if path == "." {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		file, err := identifyProjectAdminFile(root, path)
		if err == nil {
			files[path] = file
		}
		return err
	})
	return files, err
}

func (r projectRegistration) openProjectAdmin(intent projectBoxIntent) (*os.Root, error) {
	path := r.adminPath()
	if !matchingDirectoryID(path, intent.AdminDev, intent.AdminIno) {
		return nil, errProjectBoxUnsafe
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, errProjectBoxUnsafe
	}
	if info, err := root.Stat("."); err == nil {
		if dev, ino, ok := devIno(info); ok && dev == intent.AdminDev && ino == intent.AdminIno {
			return root, nil
		}
	}
	_ = root.Close()
	return nil, errProjectBoxUnsafe
}

func identifyProjectAdminFile(root *os.Root, path string) (projectAdminFile, error) {
	info, err := root.Lstat(path)
	if err != nil {
		return projectAdminFile{}, errProjectBoxUnsafe
	}
	dev, ino, ok := devIno(info)
	if !ok || ino == 0 {
		return projectAdminFile{}, errProjectBoxUnsafe
	}
	file := projectAdminFile{Dev: dev, Ino: ino}
	switch path {
	case "logs", "refs":
		if info.IsDir() {
			return file, nil
		}
	case "HEAD", "commondir", "gitdir", "locked", "index", "ORIG_HEAD", "COMMIT_EDITMSG", "logs/HEAD", projectdeps.File:
		if changed, ok := changeTime(info); ok && info.Mode().IsRegular() {
			file.Changed, file.Size = changed, info.Size()
			return file, nil
		}
	}
	return projectAdminFile{}, errProjectBoxUnsafe
}

func (r projectRegistration) checkedProjectAdminFiles(ctx context.Context, intent projectBoxIntent) (map[string]projectAdminFile, error) {
	if intent.Release == nil || intent.Release.Admin != r.adminPath() || intent.Release.AdminFiles["gitdir"].Ino == 0 {
		return nil, errProjectBoxUnsafe
	}
	files, err := r.projectAdminFiles(ctx, intent)
	if err != nil {
		return nil, err
	}
	for path, file := range files {
		if file != intent.Release.AdminFiles[path] {
			return nil, errProjectBoxUnsafe
		}
	}
	return files, nil
}

// removeProjectAdminResidue resumes the tail of Git's non-atomic removal. The release already proved a
// clean checkout and recorded the administrative entries. Names absent on a repeat are expected.
func (r projectRegistration) removeProjectAdminResidue(ctx context.Context, intent projectBoxIntent) error {
	present, err := r.projectAdminPresent(intent)
	if err != nil || !present {
		return err
	}
	if _, err := os.Lstat(r.path); !errors.Is(err, os.ErrNotExist) {
		return errProjectBoxUnsafe
	}
	files, err := r.checkedProjectAdminFiles(ctx, intent)
	if err != nil {
		return err
	}
	if files["gitdir"].Ino != 0 {
		return errProjectBoxUnsafe
	}
	root, err := r.openProjectAdmin(intent)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // closing a directory used only for verified unlink operations
	for _, path := range slices.Backward(slices.Sorted(maps.Keys(files))) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if file, err := identifyProjectAdminFile(root, path); err != nil || file != files[path] {
			return errProjectBoxUnsafe
		}
		if err := root.Remove(path); err != nil {
			return errProjectBoxUnsafe
		}
	}
	return removeProjectReservation(r.adminPath(), intent.AdminDev, intent.AdminIno)
}
