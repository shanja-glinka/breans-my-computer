package gitbox

import "context"

// InitProject makes the empty directory dir a repository with one empty commit on the branch main (D-224 item 3). Nothing of the owner is
// used: no configuration of the user or of the system, no template, no hook and no signature, and the commit is signed by the product.
func (g *Git) InitProject(ctx context.Context, dir string) error {
	env := []string{
		"HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Breans", "GIT_AUTHOR_EMAIL=noreply@breans.local", "GIT_COMMITTER_NAME=Breans", "GIT_COMMITTER_EMAIL=noreply@breans.local",
	}
	if _, err := g.runWithEnv(ctx, dir, env, "init", "--quiet", "--template="); err != nil {
		return err
	}
	// The branch is named after the start: git before 2.28 (Debian 10 has 2.20) does not know --initial-branch.
	if _, err := g.runWithEnv(ctx, dir, env, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
		return err
	}
	_, err := g.runWithEnv(ctx, dir, env, "commit", "--quiet", "--allow-empty", "--no-verify", "--no-gpg-sign", "-m", "New project")
	return err
}
