package gitbox

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// hexName reports whether s is a commit name: 40 or 64 lower-case hexadecimal digits.
func hexName(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}

// CommonDir implements [workstate.RepoGit]: git rev-parse --path-format=absolute --git-common-dir, with the links of the answer resolved.
func (g *Git) CommonDir(ctx context.Context, dir string) (common string, ok bool, err error) {
	out, err := g.run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", false, notRepository(err)
	}
	common = line(out)
	if !filepath.IsAbs(common) {
		return "", false, nil
	}
	if resolved, err := filepath.EvalSymlinks(common); err == nil {
		common = resolved
	}
	return filepath.Clean(common), true, nil
}

// Head implements [workstate.RepoGit]: the branch HEAD names, by git symbolic-ref -q HEAD (empty when detached), and the commit of HEAD.
func (g *Git) Head(ctx context.Context, dir string) (ref, commit string, err error) {
	name, err := g.run(ctx, dir, "symbolic-ref", "-q", "HEAD")
	if err != nil && !errors.Is(err, ErrGit) {
		return "", "", err
	}
	if err != nil {
		name = ""
	}
	tip, err := g.run(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		if !errors.Is(err, ErrGit) {
			return "", "", err
		}
		return "", "", nil
	}
	return line(name), line(tip), nil
}

// ValidRef implements [workstate.RepoGit]: a name under refs/heads/ that git check-ref-format accepts.
func (g *Git) ValidRef(ctx context.Context, repo, ref string) (bool, error) {
	if !strings.HasPrefix(ref, "refs/heads/") || len(ref) > 200 || strings.ContainsAny(ref, "\x00\r\n") {
		return false, nil
	}
	if _, err := g.run(ctx, repo, "check-ref-format", ref); err != nil {
		return false, notRepository(err)
	}
	return true, nil
}

// ResolveRef implements [workstate.RepoGit]: git rev-parse --verify the commit of a branch; false when the branch does not exist.
func (g *Git) ResolveRef(ctx context.Context, repo, ref string) (commit string, ok bool, err error) {
	if !strings.HasPrefix(ref, "refs/heads/") {
		return "", false, nil
	}
	out, err := g.run(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", false, notRepository(err)
	}
	return line(out), true, nil
}

// IsAncestor implements [workstate.RepoGit]: git merge-base --is-ancestor ancestor descendant; both are commit names.
func (g *Git) IsAncestor(ctx context.Context, repo, ancestor, descendant string) (bool, error) {
	if !hexName(ancestor) || !hexName(descendant) {
		return false, nil
	}
	if _, err := g.run(ctx, repo, "merge-base", "--is-ancestor", ancestor, descendant); err != nil {
		return false, notRepository(err)
	}
	return true, nil
}
