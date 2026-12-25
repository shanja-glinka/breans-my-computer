package gitbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

// ErrNotTree reports a directory whose version cannot be fixed: it is not the top of a git work tree.
var ErrNotTree = errors.New("gitbox: not the top of a git work tree")

// ErrSubmodule reports a tree with a submodule: neither the digest nor the witness follows what happens inside a submodule, so such a
// tree has no version to fix, even when the submodule is at the commit HEAD names (a conservative limit of IMPL-072 A6.3).
var ErrSubmodule = errors.New("gitbox: the tree has a submodule, whose content the version does not follow, so the version of the tree cannot be fixed")

// statusArgs are the arguments of the git status the digest reads; --no-optional-locks keeps it from refreshing the index, so it
// never competes with a git command of an agent.
func statusArgs() []string {
	return append(append([]string{"--no-optional-locks"}, safeGitConfig...), "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=none")
}

// TreeDigest fixes the version of the work tree dir for the checks of a batch (IMPL-072 A6.3, A7): the hex SHA-256 of the commit
// HEAD names, of what git status says of every path that differs from it (tracked changes, staged or not, and untracked files) and
// of the bytes of each such path that is still there. It creates no commit and changes nothing, not even the index; the ignored files (dependencies,
// caches, data of a database) are not part of the version. Two calls on a tree nobody touched give the same digest, and any change
// of a file of the version gives another one. A tree with no commit yet has the empty HEAD. A directory that is not the top of a
// work tree is [ErrNotTree]; a tree with a submodule is [ErrSubmodule].
func (g *Git) TreeDigest(ctx context.Context, dir string) (string, error) {
	projectdeps.Shield(dir)
	top, err := g.run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		if errors.Is(err, ErrGit) {
			return "", ErrNotTree
		}
		return "", err
	}
	if !sameDir(line(top), dir) {
		return "", ErrNotTree
	}
	head, err := g.run(ctx, dir, "--no-optional-locks", "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil && !errors.Is(err, ErrGit) {
		return "", err
	}
	if err := g.refuseSubmodules(ctx, dir); err != nil {
		return "", err
	}
	status, err := g.run(ctx, dir, statusArgs()...)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	_, _ = fmt.Fprintf(sum, "head\x00%s\x00status\x00%s\x00", line(head), status)
	for rec := range strings.SplitSeq(status, "\x00") {
		if len(rec) < 4 {
			continue
		}
		path := rec[3:]
		if err := hashPath(ctx, sum, dir, path); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// hashPath adds the path and its bytes to the digest: the target of a symbolic link, the content of a regular file, and nothing for
// a path that is gone or that is no regular file, and [ErrSubmodule] for a directory, a repository inside the tree.
func hashPath(ctx context.Context, w io.Writer, dir, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	full := filepath.Join(dir, filepath.FromSlash(path))
	_, _ = fmt.Fprintf(w, "path\x00%s\x00", path)
	info, err := os.Lstat(full)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		_, _ = io.WriteString(w, "gone\x00")
		return nil
	case err != nil:
		return err
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(full)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(w, "link\x00%s\x00", target)
		return nil
	case info.IsDir():
		// A path git status names that is a directory is a repository of its own inside the tree.
		return ErrSubmodule
	case !info.Mode().IsRegular():
		_, _ = io.WriteString(w, "other\x00")
		return nil
	}
	f, err := os.Open(full) //nolint:gosec // a path git status named inside the work tree the caller gave
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintf(w, "file\x00%d\x00", info.Size())
	_, err = io.Copy(w, f)
	return err
}

// refuseSubmodules returns [ErrSubmodule] when the index of the tree holds a submodule (a gitlink, mode 160000).
func (g *Git) refuseSubmodules(ctx context.Context, dir string) error {
	staged, err := g.run(ctx, dir, "--no-optional-locks", "ls-files", "-z", "--stage")
	if err != nil {
		return err
	}
	for rec := range strings.SplitSeq(staged, "\x00") {
		if strings.HasPrefix(rec, "160000 ") {
			return ErrSubmodule
		}
	}
	return nil
}

// TreeWitness is what proves that nobody wrote the tree between two moments (IMPL-072 A6.3): the hex SHA-256 of the path, the inode,
// the size, the mode, the time of modification and the time of the change of the inode of every file of the tree git does not ignore
// as the file system has it now; the directories of git (.git) and what git ignores (dependencies,
// caches, data of a database) are not walked. A write moves the change time of the inode even when it puts the same bytes back, so a
// tree written from A to B and back to A has the digest of A again but another witness. A directory has no line of its own: the
// witness is the files git does not ignore, each with its path, so a new file, a removed file and a renamed one move it, and an
// entry git ignores (a log, a cache file) created or removed in any directory of the tree moves nothing: a check that writes one every
// run would otherwise never be trusted. The limit that follows: a file git does not ignore, created and removed again between the two
// moments of the witness, is seen by neither, and the witness stays; no version is wrong for it, because the digest holds every file
// there is at its moment. Where the system gives no change time, the time of modification stands for it. A tree with a submodule is
// [ErrSubmodule], as for the digest.
func (g *Git) TreeWitness(ctx context.Context, dir string) (string, error) {
	if err := g.refuseSubmodules(ctx, dir); err != nil {
		if errors.Is(err, ErrGit) {
			return "", ErrNotTree
		}
		return "", err
	}
	list, err := g.run(ctx, dir, "--no-optional-locks", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return "", err
	}
	ignored := map[string]bool{}
	for path := range strings.SplitSeq(list, "\x00") {
		if path != "" {
			ignored[path] = true
		}
	}
	sum := sha256.New()
	err = filepath.WalkDir(dir, func(full string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, full)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) {
				_, _ = fmt.Fprintf(sum, "%s\x00gone\x00", rel)
				return nil
			}
			return walkErr
		}
		switch {
		case rel != "." && d.Name() == ".git":
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case d.IsDir() && rel != "." && ignored[rel+"/"]:
			return filepath.SkipDir
		case !d.IsDir() && ignored[rel]:
			return nil
		}
		if d.IsDir() {
			// A directory is its files: it has no line of its own, so what happens to an entry git ignores, or to a directory that
			// holds nothing git lists, moves nothing (git itself reports a directory with only ignored files as one ignored directory).
			return nil
		}
		return witnessPath(ctx, sum, dir, rel)
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// witnessPath adds the path and the inode, the size, the mode and the two times of the file or link it names now to the witness, or
// that it is gone.
func witnessPath(ctx context.Context, w io.Writer, dir, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(path)))
	if errors.Is(err, fs.ErrNotExist) {
		_, _ = fmt.Fprintf(w, "%s\x00gone\x00", path)
		return nil
	}
	if err != nil {
		return err
	}
	var ino uint64
	if _, i, ok := devIno(info); ok {
		ino = i
	}
	changed, _ := changeTime(info)
	_, _ = fmt.Fprintf(w, "%s\x00%d\x00%d\x00%o\x00%d\x00%d\x00", path, ino, info.Size(), info.Mode(), info.ModTime().UnixNano(), changed)
	return nil
}
