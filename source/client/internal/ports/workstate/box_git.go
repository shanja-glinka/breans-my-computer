package workstate

import "context"

// BoxGit is what the work core asks of git to work in a box: a separate git worktree of the repository the owner chose, on a
// branch of its own, so the owner's checkout is never touched (IMPL-071 step П4). The adapter runs the git program of this computer
// with the hooks of the repository turned off; its output and its error text never leave the computer, because they can name paths.
type BoxGit interface {
	// HasCommit reports whether dir is the root of a git repository with at least one commit. A directory that is not one, a
	// directory inside another repository and a repository with no commit answer false and no error; an error is git that could not be run.
	HasCommit(ctx context.Context, dir string) (bool, error)
	// HasBranch reports whether the repository has a local branch of that name.
	HasBranch(ctx context.Context, repo, branch string) (bool, error)
	// AddWorktree makes the worktree at path on the new branch, which starts at the current commit of repo. The path is an empty
	// directory the caller reserved; the branch must not exist. It changes nothing of repo's checkout: its files, its HEAD and its
	// branches other than the new one.
	AddWorktree(ctx context.Context, repo, path, branch string) error
	// RemoveWorktree takes back what AddWorktree made, and only that: the worktree registered at path, even with changes in it, and
	// the branch when it is provably this call's. created tells that AddWorktree of this call succeeded, which makes the branch this
	// call's; when it is false the branch is deleted only if git shows the worktree at path registered on it, and otherwise it is left
	// alone, because another process may have made it. A step that finds nothing to remove is not an error; the first failure is
	// returned and the other step is still tried.
	RemoveWorktree(ctx context.Context, repo, path, branch string, created bool) error
}
