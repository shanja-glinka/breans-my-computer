// Package gitbox runs the git program of the owner's computer for the box of a work (IMPL-071 step P4): the worktree on its own
// branch the work core makes so the agents never work in the owner's own checkout. Git is started without a shell, with the hooks of
// the repository turned off, in a process group of its own, with a time limit that also bounds the wait for what a child keeps open,
// and with the environment the composition root gives it; what git prints is never returned, because it can name paths.
package gitbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// Limits of one git command.
const (
	// DefaultTimeout is how long one git command may run.
	DefaultTimeout = 60 * time.Second
	// pipeWait is how long the wait for the output of git lasts after git was stopped or ended: a child that keeps the pipe open
	// cannot hold the caller longer.
	pipeWait = 2 * time.Second
)

// ErrGit reports a git command that did not succeed. It names the sub-command only, never an argument or an output.
var ErrGit = errors.New("gitbox: git refused")

// Git is the git program of this computer. The zero value is not usable; use New.
type Git struct {
	bin     string
	env     []string
	timeout time.Duration
	// secret is the rule WithSecrets adds to the names this adapter keeps to itself.
	secret func(path string) bool
}

var (
	_ workstate.BoxGit     = (*Git)(nil)
	_ workstate.BoxStarter = (*Git)(nil)
	_ workstate.RepoGit    = (*Git)(nil)
)

// New returns the adapter for the git program found on PATH, with the default time limit. env is the whole environment of every git
// command (platform/config.GitEnvironment builds it: PATH, HOME, LANG and the switch that turns a credential prompt into a failure);
// the adapter reads no environment itself. The program is looked up at the first use, so a computer without git still starts and
// refuses a box with an error.
func New(env []string) *Git {
	return &Git{bin: "git", env: append([]string(nil), env...), timeout: DefaultTimeout}
}

// WithTimeout sets the time limit of one git command; a value of zero or less keeps the default. It returns the receiver.
func (g *Git) WithTimeout(d time.Duration) *Git {
	if d > 0 {
		g.timeout = d
	}
	return g
}

// WithProgram sets the git program to run, as a path or a name looked up on PATH; an empty value keeps "git". It returns the receiver.
func (g *Git) WithProgram(bin string) *Git {
	if bin != "" {
		g.bin = bin
	}
	return g
}

// run starts git with args in dir and returns its standard output. The hooks of the repository are turned off for every command
// (core.hooksPath points at nothing), so no program of the repository runs. The error is [ErrGit] with the sub-command, or the
// failure to start the program; the output of a failed command is dropped.
func (g *Git) run(ctx context.Context, dir string, args ...string) (string, error) {
	return g.runWithEnv(ctx, dir, nil, args...)
}

func (g *Git) runWithEnv(ctx context.Context, dir string, extra []string, args ...string) (string, error) {
	return g.runInput(ctx, dir, extra, nil, args...)
}

func (g *Git) runInput(ctx context.Context, dir string, extra []string, input io.Reader, args ...string) (string, error) {
	out, code, err := g.runCode(ctx, dir, extra, input, 0, args...)
	if err == nil && code != 0 {
		return "", fmt.Errorf("%w: %s", ErrGit, args[0])
	}
	return out, err
}

// runCode is runInput for a caller that reads what a git which ended with another code than zero printed. limit, when positive, bounds the
// bytes that are kept of the output; the rest is dropped.
func (g *Git) runCode(ctx context.Context, dir string, extra []string, input io.Reader, limit int, args ...string) (output string, code int, err error) {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	full := append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null"}, args...)
	cmd := exec.CommandContext(ctx, g.bin, full...) //nolint:gosec // no shell; arguments are separate words and the program is fixed
	cmd.Env = append(slices.Clone(g.env), extra...)
	cmd.Stdin = input
	out := cappedOutput{limit: limit}
	cmd.Stdout = &out
	cmd.Stderr = nil
	cmd.WaitDelay = pipeWait
	ownGroup(cmd)
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", 0, fmt.Errorf("gitbox: git %s stopped: %w", args[0], ctxErr)
		}
		if exit, isExit := errors.AsType[*exec.ExitError](err); isExit {
			return out.String(), exit.ExitCode(), nil
		}
		return "", 0, errors.New("gitbox: git could not be run")
	}
	return out.String(), 0, nil
}

// cappedOutput keeps the first limit bytes written to it, or all of them when limit is zero. It never refuses a write, so git runs to its end.
type cappedOutput struct {
	bytes.Buffer
	limit int
}

// Write implements [io.Writer].
func (o *cappedOutput) Write(p []byte) (int, error) {
	keep := p
	if o.limit > 0 {
		keep = p[:min(len(p), max(o.limit-o.Len(), 0))]
	}
	_, _ = o.Buffer.Write(keep)
	return len(p), nil
}

// line returns what git printed as one value: the single newline that ends the output is taken off and nothing else, so the spaces of
// a path stay.
func line(out string) string { return strings.TrimSuffix(out, "\n") }

// HasCommit implements [workstate.BoxGit]: dir must be the top of a work tree (not a directory inside one) and HEAD must name a commit.
func (g *Git) HasCommit(ctx context.Context, dir string) (bool, error) {
	top, err := g.run(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return false, notRepository(err)
	}
	if !sameDir(line(top), dir) {
		return false, nil
	}
	if _, err := g.run(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		return false, notRepository(err)
	}
	return true, nil
}

// HasBranch implements [workstate.BoxGit]: git rev-parse --verify refs/heads/branch.
func (g *Git) HasBranch(ctx context.Context, repo, branch string) (bool, error) {
	if _, err := g.run(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
		return false, notRepository(err)
	}
	return true, nil
}

// notRepository turns a refusal of git into "no" and keeps a failure to run git as an error.
func notRepository(err error) error {
	if errors.Is(err, ErrGit) {
		return nil
	}
	return err
}

// sameDir reports whether two paths name the same directory once their symbolic links are resolved; a path that cannot be resolved (a
// worktree whose directory is gone) is compared as it is written.
func sameDir(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return filepath.Clean(ra) == filepath.Clean(rb)
}

// AddWorktree implements [workstate.BoxGit] in two steps, so that what this call owns is proven and not guessed. The owner's
// git configuration is never written: the branch is made with --no-track (no upstream section, whatever branch.autoSetupMerge
// says), and a branch of this call is taken back by deleting its ref alone (git update-ref -d), which leaves every
// branch.<name> section of the configuration as it was. First git
// branch creates the branch at HEAD: git refuses a branch that exists, so success proves the branch is this call's own. Then git
// worktree add checks that branch out into the empty directory the caller reserved. When the second step fails, the call takes
// back what it owns before it returns the failure: the worktree registered at path on its own branch, when git got that far (a
// hook cannot run, but a full disk can stop it midway), and the branch. A failure of the first step made nothing, and a branch
// of that name that exists is someone else's and stays.
func (g *Git) AddWorktree(ctx context.Context, repo, path, branch string) error {
	return g.AddWorktreeFrom(ctx, repo, path, branch, "HEAD")
}

// AddWorktreeFrom implements [workstate.BoxStarter]: AddWorktree whose new branch starts at the commit start (the commit name of the tip
// of a branch of a note) and not at HEAD. start must be a commit name of hexadecimal digits or "HEAD"; anything else is refused before git runs.
func (g *Git) AddWorktreeFrom(ctx context.Context, repo, path, branch, start string) error {
	if start != "HEAD" && !hexName(start) {
		return fmt.Errorf("%w: start of a box", ErrGit)
	}
	if _, err := g.run(ctx, repo, "branch", "--no-track", "--", branch, start); err != nil {
		return err
	}
	_, err := g.run(ctx, repo, "worktree", "add", path, branch)
	if err == nil {
		return nil
	}
	// The cleanup is the call's own duty and runs whatever became of the caller's context.
	clean := context.WithoutCancel(ctx)
	if list, lerr := g.worktrees(clean, repo); lerr == nil {
		for _, w := range list {
			if sameDir(w.path, path) && w.branch == "refs/heads/"+branch {
				_, _ = g.run(clean, repo, "worktree", "remove", "--force", "--force", path)
			}
		}
	}
	if derr := g.dropOwnBranch(clean, repo, path, branch); derr != nil {
		return errors.Join(err, fmt.Errorf("the branch of the box could not be taken back: %w", derr))
	}
	return err
}

// WorktreeWhole reports whether the worktree of the branch at path is there and git finished it. git keeps the worktree it is making locked until
// its files are written, so one a stop left half made is taken away; its branch stays for [Git.CheckOutWorktree]. The caller knows that nobody
// worked in it. A branch checked out in another place, or another branch at path, is somebody's and is an error.
func (g *Git) WorktreeWhole(ctx context.Context, repo, path, branch string) (bool, error) {
	list, err := g.worktrees(ctx, repo)
	if err != nil {
		return false, err
	}
	for _, w := range list {
		here := sameDir(w.path, path)
		if !here && w.branch != "refs/heads/"+branch {
			continue
		}
		if !here || w.branch != "refs/heads/"+branch {
			return false, errors.New("the branch or the place of the box belongs to another worktree")
		}
		if _, statErr := os.Lstat(path); w.locked || errors.Is(statErr, os.ErrNotExist) {
			_, err := g.run(ctx, repo, "worktree", "remove", "--force", "--force", path)
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// CheckOutWorktree makes the worktree of a branch that is there already in the empty directory the caller reserved. A failure leaves the branch.
func (g *Git) CheckOutWorktree(ctx context.Context, repo, path, branch string) error {
	_, err := g.run(ctx, repo, "worktree", "add", path, branch)
	return err
}

// dropOwnBranch deletes the ref of a branch this call made, and nothing else. It refuses while the branch is checked out in a
// worktree other than the box at path (another process may have switched the owner's checkout to it meanwhile: deleting it
// would break that HEAD), and it deletes the ref itself without following it (--no-deref), so a branch someone replaced by a
// symbolic ref never takes the branch it points at with it. The configuration of the repository is not touched.
func (g *Git) dropOwnBranch(ctx context.Context, repo, path, branch string) error {
	list, err := g.worktrees(ctx, repo)
	if err != nil {
		return err
	}
	for _, w := range list {
		if w.branch == "refs/heads/"+branch && !sameDir(w.path, path) {
			return fmt.Errorf("the branch of the box is checked out in another worktree and is left alone")
		}
	}
	_, err = g.run(ctx, repo, "update-ref", "--no-deref", "-d", "refs/heads/"+branch)
	return err
}

// worktree is one worktree of a repository as git lists it: its path, the full name of the branch checked out there and whether it is locked.
type worktree struct {
	path, branch string
	locked       bool
}

// worktrees lists the worktrees of the repository with git worktree list --porcelain -z, read by its NUL separators, so a path
// that holds a line feed is read whole.
func (g *Git) worktrees(ctx context.Context, repo string) ([]worktree, error) {
	out, err := g.run(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var list []worktree
	for field := range strings.SplitSeq(out, "\x00") {
		if p, ok := strings.CutPrefix(field, "worktree "); ok {
			list = append(list, worktree{path: p})
		} else if b, ok := strings.CutPrefix(field, "branch "); ok && len(list) > 0 {
			list[len(list)-1].branch = b
		} else if (field == "locked" || strings.HasPrefix(field, "locked ")) && len(list) > 0 {
			list[len(list)-1].locked = true
		}
	}
	return list, nil
}

// RemoveWorktree implements [workstate.BoxGit]. It takes back only what this call provably made, and the one proof is created:
// AddWorktree of this call succeeded, so the worktree at path and the branch are its own. Then it runs git worktree remove
// --force --force of path (the second force takes a locked one too) and git branch -D of the branch, each step tried even when
// the other failed, the first failure returned; a worktree or a branch that is already gone is not a failure. When created is
// false the add failed, and whatever stands at path or under the branch name now may be another process's (it could have made
// a worktree in the reserved directory, or the branch, between the reservation and the add): nothing of the repository is
// touched, and the caller only removes the directory it reserved while that directory is still empty. No general prune, no
// other worktree, ever.
func (g *Git) RemoveWorktree(ctx context.Context, repo, path, branch string, created bool) error {
	if !created {
		return nil
	}
	var first error
	registered := true
	if list, err := g.worktrees(ctx, repo); err != nil {
		// The list could not be read: the removal is still tried, since the worktree is this call's.
		first = err
	} else {
		registered = slices.ContainsFunc(list, func(w worktree) bool { return sameDir(w.path, path) })
	}
	if registered {
		if _, err := g.run(ctx, repo, "worktree", "remove", "--force", "--force", path); err != nil && first == nil {
			first = err
		}
	}
	if has, err := g.HasBranch(ctx, repo, branch); err != nil {
		if first == nil {
			first = err
		}
	} else if has {
		if err := g.dropOwnBranch(ctx, repo, path, branch); err != nil && first == nil {
			first = err
		}
	}
	return first
}
