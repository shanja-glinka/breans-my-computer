package gitbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.BoxDisk = (*Git)(nil)

// opMarkFile is the file of the administrative directory of a worktree that holds the id of the operation that opened it (D-143): the proof
// that a directory is the one an open operation of the work made.
const opMarkFile = "breans-op"

// opMarkMax bounds what is read of a mark.
const opMarkMax = 256

// safeGitConfig turns off what can run a program of the repository or hide a change: the hooks, the file system monitor.
var safeGitConfig = []string{"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "core.hooksPath=/dev/null"} //nolint:gochecknoglobals // a constant list of switches, never written

// runCommon runs git with the common directory of a repository as its git directory, so the call needs no checkout.
func (g *Git) runCommon(ctx context.Context, commonDir string, args ...string) (string, error) {
	return g.run(ctx, commonDir, append(append([]string{}, safeGitConfig...), args...)...)
}

// statDirID returns the device and the inode of a directory.
func statDirID(path string) (dev, ino uint64, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	dev, ino, ok := devIno(info)
	if !ok {
		return 0, 0, errors.New("gitbox: the identity of a directory is not available")
	}
	return dev, ino, nil
}

// Identify implements [workstate.BoxDisk]. Everything is read from the files of git, no git program runs: the file .git of dir points at
// the administrative directory of the worktree, its file commondir at the common directory, its file gitdir back at dir/.git, and its file
// HEAD names the branch.
func (g *Git) Identify(_ context.Context, dir string) (workstate.BoxIdentity, error) {
	var id workstate.BoxIdentity
	dev, ino, err := statDirID(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return id, workstate.ErrBoxMissing
	}
	if err != nil {
		return id, err
	}
	id.DirDev, id.DirIno = dev, ino
	dotGit := filepath.Join(dir, ".git")
	info, err := os.Lstat(dotGit)
	if errors.Is(err, fs.ErrNotExist) {
		return id, workstate.ErrBoxNotRepository
	}
	if err != nil {
		return id, err
	}
	switch {
	case info.IsDir():
		id.CommonDir, id.GitDir, id.BackLinked = dotGit, dotGit, true
	case info.Mode().IsRegular():
		raw, err := readSmall(dotGit)
		if err != nil {
			return id, err
		}
		target, ok := strings.CutPrefix(strings.TrimSpace(raw), "gitdir: ")
		if !ok || target == "" {
			return id, workstate.ErrBoxNotRepository
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		id.GitDir = filepath.Clean(target)
		common, err := readSmall(filepath.Join(id.GitDir, "commondir"))
		if err != nil {
			return id, workstate.ErrBoxNotRepository
		}
		common = strings.TrimSpace(common)
		if !filepath.IsAbs(common) {
			common = filepath.Join(id.GitDir, common)
		}
		id.CommonDir = filepath.Clean(common)
		back, err := readSmall(filepath.Join(id.GitDir, "gitdir"))
		id.BackLinked = err == nil && sameDir(strings.TrimSpace(back), dotGit) || (err == nil && filepath.Clean(strings.TrimSpace(back)) == dotGit)
		if op, err := readSmall(filepath.Join(id.GitDir, opMarkFile)); err == nil {
			id.Op = strings.TrimSpace(op)
		}
	default:
		return id, workstate.ErrBoxNotRepository
	}
	if id.RepoDev, id.RepoIno, err = statDirID(id.CommonDir); err != nil {
		return id, workstate.ErrBoxNotRepository
	}
	head, err := readSmall(filepath.Join(id.GitDir, "HEAD"))
	if err != nil {
		return id, workstate.ErrBoxNotRepository
	}
	if ref, ok := strings.CutPrefix(strings.TrimSpace(head), "ref: "); ok && strings.HasPrefix(ref, "refs/heads/") {
		id.Head = ref
	}
	return id, nil
}

// readSmall reads a small text file of git.
func readSmall(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // the path is a file of git inside a directory the caller named
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 4096)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return "", err
	}
	return string(buf[:n]), nil
}

// RepoIdentity implements [workstate.BoxDisk].
func (g *Git) RepoIdentity(ctx context.Context, dir string) (dev, ino uint64, err error) {
	id, err := g.Identify(ctx, dir)
	if errors.Is(err, workstate.ErrBoxNotRepository) {
		// A common git directory itself, which has no .git inside.
		_, headErr := os.Stat(filepath.Join(dir, "HEAD"))
		_, objErr := os.Stat(filepath.Join(dir, "objects"))
		if headErr == nil && objErr == nil {
			return statDirID(dir)
		}
	}
	if err != nil {
		return 0, 0, err
	}
	return id.RepoDev, id.RepoIno, nil
}

// Commit implements [workstate.BoxDisk].
func (g *Git) Commit(ctx context.Context, dir, branch string) (string, error) {
	out, err := g.run(ctx, dir, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return "", err
	}
	return line(out), nil
}

// TreeClean implements [workstate.BoxDisk].
func (g *Git) TreeClean(ctx context.Context, dir string) (bool, error) {
	projectdeps.Shield(dir)
	out, err := g.run(ctx, dir, append(append([]string{}, safeGitConfig...), "--no-optional-locks", "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=none")...)
	if err != nil {
		return false, err
	}
	if out != "" {
		return false, nil
	}
	// A file marked assume-unchanged (a lower-case tag) or skip-worktree (S or s) can hide a change from status.
	tags, err := g.run(ctx, dir, append(append([]string{}, safeGitConfig...), "ls-files", "-v", "-z")...)
	if err != nil {
		return false, err
	}
	for entry := range strings.SplitSeq(tags, "\x00") {
		if entry == "" {
			continue
		}
		if c := entry[0]; (c >= 'a' && c <= 'z') || c == 'S' {
			return false, nil
		}
	}
	return true, nil
}

// Untracked implements [workstate.BoxDisk]. The dependencies this computer installed are no data of anyone (D-223 item 5).
func (g *Git) Untracked(ctx context.Context, dir string, limit int) ([]workstate.BoxEntry, int, error) {
	installed := projectdeps.Folders(dir)
	out, err := g.run(ctx, dir, append(append([]string{}, safeGitConfig...), "status", "--porcelain=v1", "-z", "--ignored=matching", "--untracked-files=normal", "--no-renames")...)
	if err != nil {
		return nil, 0, err
	}
	seen := map[string]*workstate.BoxEntry{}
	var order []string
	for rec := range strings.SplitSeq(out, "\x00") {
		if len(rec) < 4 || (rec[:2] != "??" && rec[:2] != "!!") || projectdeps.Holds(installed, rec[3:]) {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimSuffix(rec[3:], "/"), "/")
		if e, ok := seen[name]; ok {
			e.Ignored = e.Ignored && rec[:2] == "!!"
			continue
		}
		seen[name] = &workstate.BoxEntry{Name: name, Ignored: rec[:2] == "!!"}
		order = append(order, name)
	}
	entries := make([]workstate.BoxEntry, 0, len(order))
	for _, name := range order {
		e := seen[name]
		e.Bytes, e.Dir = measure(ctx, filepath.Join(dir, name))
		entries = append(entries, *e)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Bytes > entries[j].Bytes })
	total := len(entries)
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	return entries, total, nil
}

// measure returns the bytes a path holds, links not followed, and whether it is a directory; the walk is bounded.
func measure(ctx context.Context, path string) (int64, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, false
	}
	if !info.IsDir() {
		return info.Size(), false
	}
	var total int64
	count := 0
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil || count > 200000 {
			return fs.SkipAll
		}
		count++
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total, true
}

// adminFor finds the administrative directory under the common directory whose file gitdir names path/.git.
func adminFor(commonDir, path string) (string, bool) {
	entries, err := os.ReadDir(filepath.Join(commonDir, "worktrees"))
	if err != nil {
		return "", false
	}
	want := filepath.Join(path, ".git")
	for _, e := range entries {
		admin := filepath.Join(commonDir, "worktrees", e.Name())
		back, err := readSmall(filepath.Join(admin, "gitdir"))
		if err == nil && filepath.Clean(strings.TrimSpace(back)) == want {
			return admin, true
		}
	}
	return "", false
}

// Registered implements [workstate.BoxDisk]: it reads the administrative directories, so a registration whose directory is gone is found.
func (g *Git) Registered(_ context.Context, commonDir, path string) (workstate.BoxRegistration, error) {
	admin, ok := adminFor(commonDir, path)
	if !ok {
		return workstate.BoxRegistration{}, nil
	}
	op, err := readSmall(filepath.Join(admin, opMarkFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return workstate.BoxRegistration{Registered: true, Admin: admin}, err
	}
	return workstate.BoxRegistration{Registered: true, Admin: admin, Op: strings.TrimSpace(op)}, nil
}

// Release implements [workstate.BoxDisk]: git worktree remove without --force refuses a copy with a change, a lock or a submodule.
// The dependencies this computer installed go first (D-223 item 5).
func (g *Git) Release(ctx context.Context, commonDir, path string) error {
	if err := projectdeps.Remove(path); err != nil {
		return err
	}
	_, err := g.runCommon(ctx, commonDir, "worktree", "remove", path)
	return err
}

// Open implements [workstate.BoxDisk].
func (g *Git) Open(ctx context.Context, commonDir, path, branch, opID string) error {
	if opID == "" || len(opID) > opMarkMax {
		return errors.New("gitbox: an open needs an operation id")
	}
	if _, err := g.runCommon(ctx, commonDir, "worktree", "add", path, branch); err != nil {
		return err
	}
	admin, ok := adminFor(commonDir, path)
	if !ok {
		return fmt.Errorf("%w: worktree add", ErrGit)
	}
	return os.WriteFile(filepath.Join(admin, opMarkFile), []byte(opID+"\n"), 0o600)
}

// DropRegistration implements [workstate.BoxDisk].
func (g *Git) DropRegistration(ctx context.Context, commonDir, path string) error {
	_, err := g.runCommon(ctx, commonDir, "worktree", "remove", "--force", path)
	return err
}
