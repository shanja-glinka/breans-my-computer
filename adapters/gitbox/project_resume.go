package gitbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// The registered Git directory holds the backlink, worktree HEAD and lock before checkout starts.
// A child cannot receive a Work turn until its intent says that checkout finished. Recovery completes only that
// parent's reserved path and Git branch, and never overwrites a file in the checkout.
func (g *Git) resumeProjectCheckout(ctx context.Context, r projectRegistration, i projectBoxIntent, admin string) error {
	if !i.Registering || i.Ready || i.Release != nil || admin != r.adminPath() || !matchingDirectoryID(admin, i.AdminDev, i.AdminIno) || !matchingDirectory(r.path, i) {
		return errProjectBoxUnsafe
	}
	branch, proof, err := g.projectRefs(ctx, r)
	if err != nil || branch != i.Base || proof != i.Base {
		return errProjectBoxUnsafe
	}
	if err := r.resumeProjectMetadata(i, admin); err != nil {
		return err
	}
	if tip, err := r.checkedChildTip(ctx, g, i, false); err != nil || tip != i.Base {
		return errProjectBoxUnsafe
	}
	if err := g.populateProjectCheckout(ctx, r, i.Base); err != nil {
		return err
	}
	if tip, err := r.checkedChildTip(ctx, g, i, false); err != nil || tip != i.Base {
		return errProjectBoxUnsafe
	}
	i.Ready = true
	return r.saveIntent(i, false)
}

// resumeProjectMetadata completes the two physically reserved directories with the conventional Git worktree
// pointers, HEAD and lock. The Git backlink is published last. A mismatched field or extra file stops recovery.
func (r projectRegistration) resumeProjectMetadata(i projectBoxIntent, admin string) error {
	entries, err := os.ReadDir(admin)
	if err != nil {
		return errProjectBoxUnsafe
	}
	var backlink, index bool
	for _, entry := range entries {
		switch entry.Name() {
		case "commondir", "HEAD", "locked":
		case "gitdir":
			backlink = true
		case "index":
			index = true
		default:
			return errProjectBoxUnsafe
		}
	}
	if index && !backlink {
		return errProjectBoxUnsafe
	}
	files := []struct{ path, value, alternate string }{
		{filepath.Join(admin, "commondir"), "../..\n", r.parentID.CommonDir + "\n"},
		{filepath.Join(admin, "HEAD"), "ref: " + r.ref() + "\n", ""},
		{filepath.Join(admin, "locked"), r.mark(i) + "\n", ""},
		{filepath.Join(r.path, ".git"), "gitdir: " + admin + "\n", ""},
		{filepath.Join(admin, "gitdir"), filepath.Join(r.path, ".git") + "\n", ""},
	}
	var missing []int
	for n, file := range files {
		value, err := projectMetadata(file.path)
		if err != nil || value != "" && value != file.value && value != file.alternate {
			return errProjectBoxUnsafe
		}
		if value == "" {
			missing = append(missing, n)
		}
	}
	for _, n := range missing {
		file := files[n]
		if err := saveProjectMetadata(r.registry(), file.path, file.value); err != nil {
			return err
		}
	}
	return nil
}

func projectMetadata(file string) (string, error) {
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 4096 || !physicalPath(file) {
		return "", errProjectBoxUnsafe
	}
	return readSmall(file)
}

func saveProjectMetadata(scratch, path, value string) error {
	file, err := os.CreateTemp(scratch, ".bootstrap-")
	if err != nil {
		return errProjectBoxUnsafe
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.WriteString(value)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return errProjectBoxUnsafe
	}
	if err := os.Link(file.Name(), path); err != nil {
		return errProjectBoxUnsafe
	}
	return syncProjectDir(filepath.Dir(path))
}

func (g *Git) populateProjectCheckout(ctx context.Context, r projectRegistration, base string) error {
	dir := r.path
	index := filepath.Join(r.adminPath(), "index")
	info, err := os.Lstat(index)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := g.createProjectIndex(ctx, r, index, base); err != nil {
			return err
		}
	case err != nil || !info.Mode().IsRegular() || !physicalPath(index):
		return errProjectBoxUnsafe
	}
	staged, err := g.runProject(ctx, dir, "--no-optional-locks", "diff", "--cached", "--name-only", "-z", base, "--")
	if err != nil || staged != "" {
		return workstate.ErrProjectBoxDirty
	}
	status, err := g.projectCheckoutStatus(ctx, dir)
	if err != nil {
		return err
	}
	var missing strings.Builder
	for entry := range strings.SplitSeq(status, "\x00") {
		if entry == "" {
			continue
		}
		path, deleted := strings.CutPrefix(entry, " D ")
		if !deleted {
			return workstate.ErrProjectBoxDirty
		}
		missing.WriteString(path)
		missing.WriteByte(0)
	}
	if missing.Len() > 0 {
		// checkout-index without --force leaves every existing file alone, including a file written after status.
		args := projectGitArgs([]string{"checkout-index", "-z", "--stdin"})
		if _, err := g.runInput(ctx, dir, nil, strings.NewReader(missing.String()), args...); err != nil {
			return err
		}
	}
	if status, err := g.projectCheckoutStatus(ctx, dir); err != nil || status != "" {
		return workstate.ErrProjectBoxDirty
	}
	if clean, err := g.cleanProjectTree(ctx, dir); err != nil || !clean {
		return workstate.ErrProjectBoxDirty
	}
	return nil
}

func (g *Git) createProjectIndex(ctx context.Context, r projectRegistration, index, base string) error {
	if _, err := os.Lstat(index + ".lock"); !errors.Is(err, os.ErrNotExist) {
		return errProjectBoxUnsafe
	}
	// An interrupted read-tree leaves only a private scratch index. The official index has no partial write or
	// lock to claim on the next attempt, and an owner's intervening index cannot be replaced.
	scratch, err := os.MkdirTemp(r.registry(), ".bootstrap-index-")
	if err != nil {
		return errProjectBoxUnsafe
	}
	tempIndex := filepath.Join(scratch, "index")
	defer func() {
		_ = os.Remove(tempIndex)
		_ = os.Remove(scratch)
	}()
	if _, err := g.runProjectWithEnv(ctx, r.path, []string{"GIT_INDEX_FILE=" + tempIndex}, "read-tree", base); err != nil {
		return err
	}
	info, err := os.Lstat(tempIndex)
	if err != nil || !info.Mode().IsRegular() || !physicalPath(tempIndex) {
		return errProjectBoxUnsafe
	}
	file, err := os.Open(tempIndex) //nolint:gosec // Git produced this file in the private directory just reserved above
	if err != nil {
		return errProjectBoxUnsafe
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return errProjectBoxUnsafe
	}
	if _, err := os.Lstat(index + ".lock"); !errors.Is(err, os.ErrNotExist) || os.Link(tempIndex, index) != nil {
		return errProjectBoxUnsafe
	}
	return syncProjectDir(filepath.Dir(index))
}

func (g *Git) projectCheckoutStatus(ctx context.Context, dir string) (string, error) {
	return g.runProject(ctx, dir, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--ignored=matching", "--untracked-files=all", "--no-renames", "--ignore-submodules=none")
}
