package gitbox

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// CleanProjectChildHead implements [workstate.ProjectBoxDisk]. A build attempt may only snapshot a child it took clean.
func (g *Git) CleanProjectChildHead(ctx context.Context, parent, key string) (string, error) {
	reg, err := g.projectRegistration(ctx, parent, key)
	if err != nil {
		return "", err
	}
	commit, err := reg.childTip(ctx, g)
	if err != nil {
		return "", err
	}
	if clean, err := g.cleanProjectTree(ctx, reg.path); err != nil || !clean {
		return "", workstate.ErrProjectBoxDirty
	}
	return commit, nil
}

// SnapshotProjectBox implements [workstate.ProjectBoxDisk]. All preparation uses a private index and an unreachable
// commit object. Only the registered child ref is advanced, with its expected old value, before its index is aligned.
func (g *Git) SnapshotProjectBox(ctx context.Context, in workstate.ProjectSnapshot, admit func(context.Context) error) error {
	if !hexName(in.Base) || !hexName(in.Attempt) || len(in.Paths) == 0 {
		return workstate.ErrProjectSnapshotScope
	}
	reg, err := g.projectRegistration(ctx, in.Parent, in.Box)
	if err != nil {
		return err
	}
	head, err := reg.childTip(ctx, g)
	if err != nil {
		return err
	}
	baseTree, err := g.runProject(ctx, reg.path, "rev-parse", "--verify", in.Base+"^{tree}")
	if err != nil || !hexName(line(baseTree)) {
		return errProjectBoxUnsafe
	}
	message := "Record project task changes\n\nBreans-Work-Attempt: " + in.Attempt
	if head != in.Base {
		return g.resumeSnapshot(ctx, reg.path, head, in.Base, line(baseTree), message, admit)
	}
	if index, err := g.runProject(ctx, reg.path, "write-tree"); err != nil || index != baseTree {
		return workstate.ErrProjectBoxDirty
	}
	// Even an attempt that changed nothing does not hand over a merge it left unfinished.
	if err := g.projectMergeFinished(ctx, reg, head); err != nil {
		return err
	}
	files, err := g.projectSnapshotChanges(ctx, reg.path, in)
	if err != nil || len(files) == 0 {
		return err
	}
	version, err := g.TreeDigest(ctx, reg.path)
	if err != nil {
		return workstate.ErrProjectBoxDirty
	}
	commit, err := g.makeProjectSnapshot(ctx, reg.path, in.Base, files, message)
	if err != nil {
		return err
	}
	if current, err := reg.childTip(ctx, g); err != nil || current != in.Base {
		return errProjectBoxUnsafe
	}
	if current, err := g.projectSnapshotChanges(ctx, reg.path, in); err != nil || !slices.Equal(current, files) {
		return workstate.ErrProjectSnapshotScope
	}
	if current, err := g.TreeDigest(ctx, reg.path); err != nil || current != version {
		return workstate.ErrProjectBoxDirty
	}
	if err := admit(ctx); err != nil {
		return err
	}
	ref := "refs/heads/" + reg.branch
	if _, err := g.runProject(ctx, reg.path, "update-ref", "--no-deref", ref, commit, in.Base); err != nil {
		return err
	}
	return g.finishProjectSnapshot(ctx, reg.path, commit)
}

func (g *Git) projectSnapshotChanges(ctx context.Context, dir string, in workstate.ProjectSnapshot) ([]string, error) {
	tracked, err := g.runProject(ctx, dir, "--no-optional-locks", "diff", "--name-only", "--no-renames", "-z", in.Base, "--")
	if err != nil {
		return nil, err
	}
	projectdeps.Shield(dir) // the dependencies this computer installed are no result (D-223 item 5)
	newFiles, err := g.runProject(ctx, dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range []struct {
		paths string
		fresh bool
	}{{tracked, false}, {newFiles, true}} {
		for file := range strings.SplitSeq(entry.paths, "\x00") {
			if file == "" {
				continue
			}
			if !snapshotFileAllowed(file, in.Paths, entry.fresh) || !snapshotFileSafe(dir, file, entry.fresh) {
				return nil, workstate.ErrProjectSnapshotScope
			}
			files = append(files, file)
		}
	}
	if len(strings.Join(files, "\x00")) > 64<<10 {
		return nil, workstate.ErrProjectSnapshotScope
	}
	return files, nil
}

func snapshotFileAllowed(file string, paths []string, fresh bool) bool {
	if file == "." || file == ".." || file != path.Clean(file) || path.IsAbs(file) || strings.HasPrefix(file, "../") || strings.ContainsAny(file, "\\:\r\n") {
		return false
	}
	for segment := range strings.SplitSeq(strings.ToLower(file), "/") {
		if privateSegment(segment) {
			return false
		}
	}
	return slices.ContainsFunc(paths, func(p string) bool { return file == p || !fresh && strings.HasPrefix(file, p+"/") })
}

// privateSegment reports a lower-case name of a file or a directory that never goes into a commit by itself: a secret, the files of git and of
// this program.
func privateSegment(segment string) bool {
	return segment == ".git" || segment == ".breans" || strings.HasPrefix(segment, ".breans-") || strings.HasPrefix(segment, ".env") ||
		slices.Contains([]string{".ssh", ".gnupg", ".aws", ".kube", ".docker", ".npmrc", ".pypirc", "auth.json", "credentials.json", "secrets.json"}, segment) ||
		strings.HasSuffix(segment, ".pem") || strings.HasSuffix(segment, ".key") || strings.HasSuffix(segment, ".p12")
}

func snapshotFileSafe(dir, relative string, fresh bool) bool {
	file := filepath.Join(dir, filepath.FromSlash(relative))
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return !fresh // tracked deletion; git records the removal without reading through an ancestor.
	}
	return err == nil && info.Mode().IsRegular() && (!fresh || info.Size() <= 16<<20) && physicalPath(file)
}

func (g *Git) makeProjectSnapshot(ctx context.Context, dir, base string, files []string, message string) (string, error) {
	id, err := g.projectIdentity(ctx, dir)
	if err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(id.GitDir, "breans-index-")
	if err != nil {
		return "", errProjectBoxUnsafe
	}
	index := filepath.Join(temp, "index")
	defer func() {
		_ = os.Remove(index)
		_ = os.Remove(temp)
	}()
	env := []string{"GIT_INDEX_FILE=" + index}
	if _, err := g.runProjectWithEnv(ctx, dir, env, "read-tree", base); err != nil {
		return "", err
	}
	if _, err := g.runProjectWithEnv(ctx, dir, env, append([]string{"--literal-pathspecs", "add", "--all", "--"}, files...)...); err != nil {
		return "", err
	}
	tree, err := g.runProjectWithEnv(ctx, dir, env, "write-tree")
	if err != nil || !hexName(line(tree)) {
		return "", errProjectBoxUnsafe
	}
	return g.projectCommit(ctx, dir, line(tree), message, base)
}

func (g *Git) resumeSnapshot(ctx context.Context, dir, head, base, baseTree, message string, admit func(context.Context) error) error {
	proof, err := g.runProject(ctx, dir, "show", "-s", "--format=%P%n%B", head)
	if err != nil || strings.TrimSpace(proof) != base+"\n"+message {
		return errProjectBoxUnsafe
	}
	index, err := g.runProject(ctx, dir, "write-tree")
	if err != nil {
		return err
	}
	headTree, err := g.runProject(ctx, dir, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return err
	}
	if index == headTree {
		if clean, err := g.cleanProjectTree(ctx, dir); err != nil || !clean {
			return workstate.ErrProjectBoxDirty
		}
		return nil
	}
	if line(index) != baseTree {
		return workstate.ErrProjectBoxDirty
	}
	if err := admit(ctx); err != nil {
		return err
	}
	return g.finishProjectSnapshot(ctx, dir, head)
}

func (g *Git) finishProjectSnapshot(ctx context.Context, dir, commit string) error {
	// This only updates the index of the task worktree. The files the author wrote are already in place.
	if _, err := g.runProject(ctx, dir, "read-tree", commit); err != nil {
		return err
	}
	if clean, err := g.cleanProjectTree(ctx, dir); err != nil || !clean {
		return workstate.ErrProjectBoxDirty
	}
	return nil
}
