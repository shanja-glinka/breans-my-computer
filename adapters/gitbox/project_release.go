package gitbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.ProjectBoxLifecycle = (*Git)(nil)

type ownedProjectBox struct {
	reg    projectRegistration
	intent projectBoxIntent
}

// PreviewProjectBoxes implements [workstate.ProjectBoxLifecycle]. Children appear even when their tracked trees are clean.
func (g *Git) PreviewProjectBoxes(ctx context.Context, parent workstate.ProjectBoxParent, limit int) ([]workstate.BoxEntry, int, error) {
	children, err := g.ownedProjectBoxes(ctx, parent)
	if err != nil {
		return nil, 0, err
	}
	limit = max(limit, 0)
	entries := make([]workstate.BoxEntry, 0, limit)
	total := len(children)
	for _, child := range children {
		if _, err := child.reg.projectAdminPresent(child.intent); err != nil {
			return nil, 0, err
		}
		name := filepath.Base(child.reg.path)
		if len(entries) < limit {
			entries = append(entries, workstate.BoxEntry{Name: name, Dir: true})
		}
		if _, err := os.Lstat(child.reg.path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !matchingDirectory(child.reg.path, child.intent) {
			return nil, 0, errProjectBoxUnsafe
		}
		if !child.intent.Ready && child.intent.Release == nil {
			continue
		}
		if _, err := child.reg.checkedChildTip(ctx, g, child.intent, child.intent.Release != nil); err != nil {
			return nil, 0, err
		}
		remaining := limit - len(entries)
		files, count, err := g.Untracked(ctx, child.reg.path, max(remaining, 1))
		if err != nil {
			return nil, 0, err
		}
		for _, file := range files[:min(remaining, len(files))] {
			file.Name = name + "/" + file.Name
			entries = append(entries, file)
		}
		total += count
	}
	return entries, total, nil
}

// ReleaseProjectBoxes implements [workstate.ProjectBoxLifecycle]. All children are checked before the first removal.
func (g *Git) ReleaseProjectBoxes(ctx context.Context, parent workstate.ProjectBoxParent) error {
	children, err := g.ownedProjectBoxes(ctx, parent)
	if err != nil || len(children) == 0 {
		return err
	}
	for n := range children {
		child := &children[n]
		if err := g.finishProjectCreationForRelease(ctx, child); err != nil {
			return err
		}
		info, err := g.releasableProjectBox(ctx, child.reg, child.intent)
		if err != nil {
			return err
		}
		child.intent.Release = &info
	}
	for _, child := range children {
		if err := g.releaseProjectBox(ctx, child.reg, child.intent); err != nil {
			return err
		}
	}
	return nil
}

func (g *Git) finishProjectCreationForRelease(ctx context.Context, child *ownedProjectBox) error {
	i := child.intent
	if !i.Registering || i.Ready || i.Release != nil {
		return nil
	}
	r := child.reg
	published, err := r.projectAdminPresent(i)
	if err != nil {
		return err
	}
	known, err := g.Registered(ctx, r.parentID.CommonDir, r.path)
	if err != nil || known.Registered && (!published || known.Admin != r.adminPath()) {
		return errProjectBoxUnsafe
	}
	if !published {
		return nil
	}
	if _, err := g.composedProjectParent(ctx, r, i.Base); err != nil {
		return err
	}
	if err := g.resumeProjectCheckout(ctx, r, i, r.adminPath()); err != nil {
		return err
	}
	child.intent, err = r.intent()
	return err
}

func (g *Git) ownedProjectBoxes(ctx context.Context, parent workstate.ProjectBoxParent) ([]ownedProjectBox, error) {
	common := filepath.Dir(filepath.Dir(parent.GitDir))
	if !filepath.IsAbs(parent.Path) || filepath.Base(filepath.Dir(parent.Path)) != ".breans-boxes" ||
		filepath.Dir(parent.GitDir) != filepath.Join(common, "worktrees") || !strings.HasPrefix(parent.Branch, "box/") {
		return nil, nil
	}
	if !physicalPath(common) {
		return nil, errProjectBoxUnsafe
	}
	dev, ino, err := g.RepoIdentity(ctx, common)
	if err != nil || dev != parent.RepoDev || ino != parent.RepoIno {
		return nil, errProjectBoxUnsafe
	}
	id := workstate.BoxIdentity{
		CommonDir: common, GitDir: parent.GitDir, Head: "refs/heads/" + parent.Branch,
		RepoDev: dev, RepoIno: ino, DirDev: parent.DirDev, DirIno: parent.DirIno,
	}
	if valid, err := g.ValidRef(ctx, common, id.Head); err != nil || !valid {
		return nil, errProjectBoxUnsafe
	}
	_, err = os.Lstat(parent.Path)
	missing := errors.Is(err, os.ErrNotExist)
	if !missing {
		actual, err := g.Identify(ctx, parent.Path)
		if err != nil || !actual.BackLinked || actual.Head != id.Head || actual.GitDir != id.GitDir || actual.CommonDir != common ||
			actual.DirDev != id.DirDev || actual.DirIno != id.DirIno || !physicalPath(parent.Path) || !physicalPath(actual.GitDir) {
			return nil, errProjectBoxUnsafe
		}
		id.Op = actual.Op
	}
	stamp, err := projectLinkIdentity(id.GitDir)
	var parentLink *projectParentLink
	if err == nil {
		parentLink = &stamp
	} else if !missing || !errors.Is(err, os.ErrNotExist) {
		return nil, errProjectBoxUnsafe
	}
	reg := projectRegistrationFor(parent.Path, id, "", parentLink)
	files, err := os.ReadDir(reg.registry())
	if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && !physicalPath(reg.registry()) {
		return nil, errProjectBoxUnsafe
	}
	var children []ownedProjectBox
	known := make(map[string]bool, len(files))
	for _, f := range files {
		key, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || len(key) != 64 || !hexName(key) {
			continue
		}
		child := projectRegistrationFor(parent.Path, id, key, parentLink)
		intent, err := child.intent()
		if err != nil {
			return nil, err
		}
		known[key] = true
		children = append(children, ownedProjectBox{reg: child, intent: intent})
	}
	if err := g.checkProjectInventory(ctx, reg, known); err != nil {
		return nil, err
	}
	return children, nil
}

func (g *Git) checkProjectInventory(ctx context.Context, reg projectRegistration, known map[string]bool) error {
	prefix := "refs/breans-project-boxes/" + reg.owner + "/"
	out, err := g.runCommon(ctx, reg.parentID.CommonDir, "for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return err
	}
	for ref := range strings.SplitSeq(out, "\n") {
		if key, ok := strings.CutPrefix(ref, prefix); ok && !known[key] {
			return errProjectBoxUnsafe
		}
	}
	admin := filepath.Join(reg.parentID.CommonDir, "worktrees")
	dirs, err := os.ReadDir(admin)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errProjectBoxUnsafe
	}
	for _, dir := range dirs {
		mark := filepath.Join(admin, dir.Name(), "locked")
		if info, err := os.Lstat(mark); err != nil || !info.Mode().IsRegular() || info.Size() > projectLockMax || !physicalPath(mark) {
			continue
		}
		text, err := readSmall(mark)
		if err != nil {
			return errProjectBoxUnsafe
		}
		if tail, ok := strings.CutPrefix(strings.TrimSpace(text), projectBoxMark+reg.owner+":"); ok {
			key, _, _ := strings.Cut(tail, ":")
			if !known[key] {
				return errProjectBoxUnsafe
			}
		}
	}
	return nil
}

func (g *Git) releasableProjectBox(ctx context.Context, reg projectRegistration, intent projectBoxIntent) (projectBoxRelease, error) {
	if intent.Release != nil {
		return *intent.Release, g.checkProjectRelease(ctx, reg, intent)
	}
	info := projectBoxRelease{Tip: intent.Base}
	if _, err := os.Lstat(reg.path); err == nil && !emptyProjectDir(reg.path) {
		tip, err := reg.checkedChildTip(ctx, g, intent, false)
		if err != nil {
			return info, err
		}
		id, err := g.Identify(ctx, reg.path)
		if err != nil {
			return info, errProjectBoxUnsafe
		}
		files, err := reg.projectAdminFiles(ctx, intent)
		if err != nil {
			return info, err
		}
		info = projectBoxRelease{Tip: tip, Admin: id.GitDir, AdminFiles: files}
	}
	intent.Release = &info
	return info, g.checkProjectRelease(ctx, reg, intent)
}

func (g *Git) checkProjectRelease(ctx context.Context, reg projectRegistration, intent projectBoxIntent) error {
	if err := g.projectBranchCheckout(ctx, reg.parentID.CommonDir, reg.ref(), reg.path, false); err != nil {
		return err
	}
	tip, proof, err := g.projectRefs(ctx, reg)
	if err != nil || (tip != "" || proof != "") && (tip != intent.Release.Tip || proof != intent.Base) {
		return errProjectBoxUnsafe
	}
	if _, err := g.composedProjectParent(ctx, reg, intent.Release.Tip); err != nil {
		return err
	}
	admin, err := reg.projectAdminPresent(intent)
	if err != nil {
		return err
	}
	registered, err := g.Registered(ctx, reg.parentID.CommonDir, reg.path)
	if err != nil || registered.Registered && (!admin || registered.Admin != intent.Release.Admin) {
		return errProjectBoxUnsafe
	}
	if admin {
		files, err := reg.checkedProjectAdminFiles(ctx, intent)
		if err != nil {
			return err
		}
		if !registered.Registered {
			if _, err := os.Lstat(reg.path); !errors.Is(err, os.ErrNotExist) || files["gitdir"].Ino != 0 {
				return errProjectBoxUnsafe
			}
		}
	}
	stage := filepath.Join(reg.registry(), intent.Stage)
	if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) && (!matchingDirectory(stage, intent) || !emptyProjectDir(stage)) {
		return errProjectBoxUnsafe
	}
	adminStage := reg.adminStage(intent)
	if _, err := os.Lstat(adminStage); !errors.Is(err, os.ErrNotExist) && (!matchingDirectoryID(adminStage, intent.AdminDev, intent.AdminIno) || !emptyProjectDir(adminStage)) {
		return errProjectBoxUnsafe
	}
	if _, err := os.Lstat(reg.path); errors.Is(err, os.ErrNotExist) {
		if registered.Registered {
			_, err := reg.checkLock(registered.Admin, intent, true)
			return err
		}
		return nil
	}
	if intent.Release.Admin == "" {
		if !matchingDirectory(reg.path, intent) || !emptyProjectDir(reg.path) {
			return errProjectBoxUnsafe
		}
		return nil
	}
	if got, err := reg.checkedChildTip(ctx, g, intent, true); err != nil || got != tip {
		return errProjectBoxUnsafe
	}
	if clean, err := g.cleanProjectTree(ctx, reg.path); err != nil || !clean {
		return workstate.ErrProjectBoxDirty
	}
	status, err := g.runProject(ctx, reg.path, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--ignored=matching", "--untracked-files=normal")
	if err != nil {
		return workstate.ErrProjectBoxExtras
	}
	installed := projectdeps.Folders(reg.path)
	for rec := range strings.SplitSeq(status, "\x00") {
		if rec != "" && (len(rec) < 4 || !projectdeps.Holds(installed, rec[3:])) {
			return workstate.ErrProjectBoxExtras
		}
	}
	return nil
}

func (g *Git) composedProjectParent(ctx context.Context, reg projectRegistration, child string) (string, error) {
	if err := g.projectBranchCheckout(ctx, reg.parentID.CommonDir, reg.parentID.Head, reg.parent, false); err != nil {
		return "", err
	}
	parent, found, err := g.ResolveRef(ctx, reg.parentID.CommonDir, reg.parentID.Head)
	if err != nil || !found || !hexName(parent) {
		return "", errProjectBoxUnsafe
	}
	if yes, err := g.IsAncestor(ctx, reg.parentID.CommonDir, child, parent); err != nil || !yes {
		return "", workstate.ErrProjectBoxUnmerged
	}
	return parent, nil
}

func (g *Git) releaseProjectBox(ctx context.Context, reg projectRegistration, intent projectBoxIntent) error {
	if err := g.checkProjectRelease(ctx, reg, intent); err != nil {
		return err
	}
	// Persist the exact tip and registration before unlock or removal. A restart can distinguish an interrupted removal
	// from an empty or unlocked worktree that someone else put at this path.
	if err := reg.saveIntent(intent, false); err != nil {
		return err
	}
	if intent.Release.Admin != "" {
		if err := g.removeProjectWorktree(ctx, reg, intent); err != nil {
			return err
		}
	} else if err := removeProjectReservation(reg.path, intent.DirDev, intent.DirIno); err != nil {
		return err
	}
	if err := removeProjectReservation(filepath.Join(reg.registry(), intent.Stage), intent.DirDev, intent.DirIno); err != nil {
		return err
	}
	if err := removeProjectReservation(reg.adminStage(intent), intent.AdminDev, intent.AdminIno); err != nil {
		return err
	}
	if err := g.removeProjectRefs(ctx, reg, intent); err != nil {
		return err
	}
	if err := os.Remove(reg.intentPath()); err != nil {
		return errProjectBoxUnsafe
	}
	return syncProjectDir(reg.registry())
}

func (g *Git) removeProjectWorktree(ctx context.Context, reg projectRegistration, intent projectBoxIntent) error {
	common := reg.parentID.CommonDir
	known, err := g.Registered(ctx, common, reg.path)
	if err != nil {
		return err
	}
	if !known.Registered {
		if _, err := os.Lstat(reg.path); !errors.Is(err, os.ErrNotExist) {
			return errProjectBoxUnsafe
		}
		return reg.removeProjectAdminResidue(ctx, intent)
	}
	if known.Admin != intent.Release.Admin || !physicalPath(known.Admin) {
		return errProjectBoxUnsafe
	}
	locked, err := reg.checkLock(known.Admin, intent, true)
	if err != nil {
		return err
	}
	if locked {
		if _, err := g.runCommon(ctx, common, "worktree", "unlock", reg.path); err != nil {
			return err
		}
	}
	if err := g.checkProjectRelease(ctx, reg, intent); err != nil {
		return err
	}
	return g.Release(ctx, common, reg.path)
}

func removeProjectReservation(dir string, dev, ino uint64) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !matchingDirectoryID(dir, dev, ino) || !emptyProjectDir(dir) || os.Remove(dir) != nil {
		return errProjectBoxUnsafe
	}
	return syncProjectDir(filepath.Dir(dir))
}

func (g *Git) removeProjectRefs(ctx context.Context, reg projectRegistration, intent projectBoxIntent) error {
	tip, proof, err := g.projectRefs(ctx, reg)
	if err != nil || tip == "" && proof == "" {
		return err
	}
	if tip != intent.Release.Tip || proof != intent.Base {
		return errProjectBoxUnsafe
	}
	if err := g.projectBranchCheckout(ctx, reg.parentID.CommonDir, reg.ref(), "", false); err != nil {
		return err
	}
	parent, err := g.composedProjectParent(ctx, reg, tip)
	if err != nil {
		return err
	}
	commands := fmt.Sprintf("verify %s %s\ndelete %s %s\ndelete %s %s\n", reg.parentID.Head, parent, reg.ref(), tip, reg.proofRef(), proof)
	return g.updateProjectRefs(ctx, reg, commands)
}
