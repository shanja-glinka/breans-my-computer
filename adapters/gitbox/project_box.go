package gitbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.ProjectBoxDisk = (*Git)(nil)

const projectBoxMark = "breans-project-box-v1:"

var errProjectBoxUnsafe = errors.New("project box ownership could not be proven")

// CleanProjectHead implements [workstate.ProjectBoxDisk]. Its version is a complete commit from the registered branch.
func (g *Git) CleanProjectHead(ctx context.Context, parent string) (string, error) {
	id, err := g.projectIdentity(ctx, parent)
	if err != nil || !strings.HasPrefix(id.Head, "refs/heads/box/") {
		return "", errProjectBoxUnsafe
	}
	if err := g.projectBranchCheckout(ctx, id.CommonDir, id.Head, parent, true); err != nil {
		return "", err
	}
	if clean, err := g.cleanProjectTree(ctx, parent); err != nil || !clean {
		return "", workstate.ErrProjectBoxDirty
	}
	return g.projectHead(ctx, parent)
}

// ProjectBox implements [workstate.ProjectBoxDisk]. The child lives next to the Work box so its checkout cannot
// be written by a CLI whose permission covers the Work box. The registration's lock reason records its starting commit.
func (g *Git) ProjectBox(ctx context.Context, parent, key string, create bool) (string, error) {
	reg, err := g.projectRegistration(ctx, parent, key)
	if err != nil {
		return "", err
	}
	_, err = reg.childTip(ctx, g)
	if err == nil {
		return reg.path, nil
	}
	if !create {
		return "", err
	}
	if err := g.createProjectBox(ctx, reg); err != nil {
		return "", err
	}
	if _, err := reg.childTip(ctx, g); err != nil {
		return "", err
	}
	return reg.path, nil
}

type projectRegistration struct {
	parent, path, branch, key, owner string
	parentID                         workstate.BoxIdentity
	parentLink                       *projectParentLink
}

func (g *Git) projectRegistration(ctx context.Context, parent, key string) (projectRegistration, error) {
	if !hexName(key) || len(key) != 64 || filepath.Base(filepath.Dir(parent)) != ".breans-boxes" {
		return projectRegistration{}, errProjectBoxUnsafe
	}
	id, err := g.projectIdentity(ctx, parent)
	if err != nil || !strings.HasPrefix(id.Head, "refs/heads/box/") {
		return projectRegistration{}, errProjectBoxUnsafe
	}
	if err := g.projectBranchCheckout(ctx, id.CommonDir, id.Head, parent, true); err != nil {
		return projectRegistration{}, err
	}
	stamp, err := projectLinkIdentity(id.GitDir)
	if err != nil {
		return projectRegistration{}, errProjectBoxUnsafe
	}
	return projectRegistrationFor(parent, id, key, &stamp), nil
}

func (g *Git) projectIdentity(ctx context.Context, path string) (workstate.BoxIdentity, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return workstate.BoxIdentity{}, workstate.ErrBoxMissing
	}
	if !physicalPath(path) {
		return workstate.BoxIdentity{}, errProjectBoxUnsafe
	}
	id, err := g.Identify(ctx, path)
	if err != nil || !id.BackLinked || id.Head == "" || !physicalPath(id.GitDir) || !physicalPath(id.CommonDir) ||
		filepath.Dir(id.GitDir) != filepath.Join(id.CommonDir, "worktrees") {
		return workstate.BoxIdentity{}, errProjectBoxUnsafe
	}
	if err := g.projectConfig(ctx, path); err != nil {
		return workstate.BoxIdentity{}, err
	}
	top, err := g.runProject(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil || !sameDir(line(top), path) {
		return workstate.BoxIdentity{}, errProjectBoxUnsafe
	}
	ref, err := g.runProject(ctx, path, "rev-parse", "--symbolic-full-name", id.Head)
	if err != nil || line(ref) != id.Head {
		return workstate.BoxIdentity{}, errProjectBoxUnsafe
	}
	return id, nil
}

func physicalPath(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == path
}

func (r projectRegistration) childTip(ctx context.Context, g *Git) (string, error) {
	intent, err := r.intent()
	if err != nil || intent.Release != nil || !intent.Ready {
		return "", errProjectBoxUnsafe
	}
	return r.checkedChildTip(ctx, g, intent, false)
}

func (r projectRegistration) checkedChildTip(ctx context.Context, g *Git, intent projectBoxIntent, releasing bool) (string, error) {
	id, err := g.projectIdentity(ctx, r.path)
	if err != nil {
		return "", err
	}
	if id.RepoDev != r.parentID.RepoDev || id.RepoIno != r.parentID.RepoIno || id.Head != r.ref() || id.DirDev != intent.DirDev || id.DirIno != intent.DirIno ||
		id.GitDir != r.adminPath() || !matchingDirectoryID(id.GitDir, intent.AdminDev, intent.AdminIno) {
		return "", errProjectBoxUnsafe
	}
	if releasing && id.GitDir != intent.Release.Admin {
		return "", errProjectBoxUnsafe
	}
	if _, err := r.checkLock(id.GitDir, intent, releasing); err != nil {
		return "", errProjectBoxUnsafe
	}
	if err := g.projectBranchCheckout(ctx, r.parentID.CommonDir, r.ref(), r.path, true); err != nil {
		return "", err
	}
	branch, proof, err := g.projectRefs(ctx, r)
	if err != nil || proof != intent.Base {
		return "", errProjectBoxUnsafe
	}
	tip, err := g.projectHead(ctx, r.path)
	if err != nil || tip != branch {
		return "", errProjectBoxUnsafe
	}
	if descendant, err := g.IsAncestor(ctx, r.path, intent.Base, tip); err != nil || !descendant {
		return "", errProjectBoxUnsafe
	}
	return tip, nil
}

func (g *Git) projectBranchCheckout(ctx context.Context, common, branch, expected string, required bool) error {
	list, err := g.worktrees(ctx, common)
	if err != nil {
		return err
	}
	found := false
	for _, entry := range list {
		if entry.branch != branch {
			continue
		}
		if entry.path != expected || found {
			return errProjectBoxUnsafe
		}
		found = true
	}
	if required && !found {
		return errProjectBoxUnsafe
	}
	return nil
}

// ComposeProjectBox implements [workstate.ProjectBoxDisk]. Git computes the merge tree before writing the Work checkout.
// The merge parents keep the original commits and also make a retry after an acknowledged or lost reply idempotent.
func (g *Git) ComposeProjectBox(ctx context.Context, parent, key string, admit func(context.Context) error) error {
	reg, err := g.projectRegistration(ctx, parent, key)
	if err != nil {
		return err
	}
	child, err := reg.childTip(ctx, g)
	if err != nil {
		return err
	}
	for _, dir := range []string{parent, reg.path} {
		if clean, err := g.cleanProjectTree(ctx, dir); err != nil || !clean {
			return workstate.ErrProjectBoxDirty
		}
	}
	head, err := g.projectHead(ctx, parent)
	if err != nil {
		return err
	}
	if already, err := g.IsAncestor(ctx, parent, child, head); err != nil || already {
		return err
	}
	if err := g.projectMergeFinished(ctx, reg, child); err != nil {
		return err
	}
	commit, err := g.projectMergeCommit(ctx, reg, head, child)
	if err != nil {
		return err
	}
	if current, err := g.projectHead(ctx, parent); err != nil || current != head {
		return errProjectBoxUnsafe
	}
	if current, err := reg.childTip(ctx, g); err != nil || current != child {
		return errProjectBoxUnsafe
	}
	if err := admit(ctx); err != nil {
		return err
	}
	if id, err := g.projectIdentity(ctx, parent); err != nil || id != reg.parentID {
		return errProjectBoxUnsafe
	}
	if err := g.projectBranchCheckout(ctx, reg.parentID.CommonDir, reg.parentID.Head, parent, true); err != nil {
		return err
	}
	_, err = g.runProject(ctx, parent, "merge", "--ff-only", "--no-overwrite-ignore", "--no-autostash", "--no-edit", "--no-verify", commit)
	return err
}

// projectMergeCommit makes the commit that joins the child to the Work box. A conflict is told as MergeIntoBox would leave it in the child; a git that
// failed is an error of its own.
func (g *Git) projectMergeCommit(ctx context.Context, reg projectRegistration, head, child string) (string, error) {
	dir := reg.parent
	if fastForward, err := g.IsAncestor(ctx, dir, head, child); err != nil || fastForward {
		return child, err
	}
	r, err := g.openResult(ctx, workstate.ResultPlace{Folder: dir})
	if err != nil {
		return "", err
	}
	tree, conflict, err := r.merge(ctx, head, child)
	if err != nil {
		return "", err
	}
	if len(conflict) == 0 {
		return g.projectCommit(ctx, dir, tree, "Integrate project task", head, child)
	}
	told := &workstate.ProjectBoxConflict{PartHead: child, OtherHead: head}
	r.p.Folder = reg.path
	plan, err := r.combine(ctx, reg.path, child, head)
	if err != nil && !errors.Is(err, errSecretConflict) {
		return "", err
	}
	told.Files = plan.files
	return "", told
}

func (g *Git) projectCommit(ctx context.Context, dir, tree, message string, parents ...string) (string, error) {
	// Require explicit Git identity for automated commits and preserve every child's original authorship.
	for _, who := range []string{"GIT_AUTHOR_IDENT", "GIT_COMMITTER_IDENT"} {
		if _, err := g.runProject(ctx, dir, "-c", "user.useConfigOnly=true", "var", who); err != nil {
			return "", err
		}
	}
	args := []string{"-c", "user.useConfigOnly=true", "commit-tree", "--no-gpg-sign", tree}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	// The message goes through the input: it may name many files.
	out, err := g.runInput(ctx, dir, nil, strings.NewReader(message+"\n"), projectGitArgs(append(args, "-F", "-"))...)
	if err != nil {
		return "", err
	}
	if !hexName(line(out)) {
		return "", ErrGit
	}
	return line(out), nil
}

func (g *Git) projectHead(ctx context.Context, dir string) (string, error) {
	out, err := g.runProject(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || !hexName(line(out)) {
		return "", errProjectBoxUnsafe
	}
	return line(out), nil
}

func (g *Git) cleanProjectTree(ctx context.Context, dir string) (bool, error) {
	if clean, err := g.TreeClean(ctx, dir); err != nil || !clean {
		return clean, err
	}
	id, err := g.Identify(ctx, dir)
	if err != nil {
		return false, err
	}
	open, err := operationOpen(id.GitDir)
	return err == nil && !open, err
}

func (g *Git) projectConfig(ctx context.Context, dir string) error {
	return g.projectConfigWithEnv(ctx, dir, nil)
}

func (g *Git) projectConfigWithEnv(ctx context.Context, dir string, env []string) error {
	out, err := g.runProjectWithEnv(ctx, dir, env, "config", "--null", "--name-only", "--list")
	if err != nil {
		return errProjectBoxUnsafe
	}
	// The computer runs these automatic Git commands outside the CLI. Local configuration must not launch
	// converters or merge drivers declared by .gitattributes or redirect writes to another checkout.
	for raw := range strings.SplitSeq(out, "\x00") {
		key := strings.ToLower(raw)
		if strings.HasPrefix(key, "filter.") || (strings.HasPrefix(key, "merge.") && strings.HasSuffix(key, ".driver")) ||
			(strings.HasPrefix(key, "remote.") && strings.HasSuffix(key, ".promisor")) || key == "core.worktree" || key == "extensions.partialclone" {
			return errProjectBoxUnsafe
		}
	}
	return nil
}

func (g *Git) runProject(ctx context.Context, dir string, args ...string) (string, error) {
	return g.runProjectWithEnv(ctx, dir, nil, args...)
}

func (g *Git) runProjectWithEnv(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	return g.runWithEnv(ctx, dir, env, projectGitArgs(args)...)
}

func projectGitArgs(args []string) []string {
	config := append([]string{}, safeGitConfig...)
	config = append(config, "-c", "submodule.recurse=false", "-c", "protocol.allow=never", "-c", "maintenance.auto=false", "-c", "gc.auto=0")
	return append(config, args...)
}
