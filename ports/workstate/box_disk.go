package workstate

import (
	"context"
	"errors"
)

// Errors of the disk checks of a box (IMPL-071, D-143).
var (
	// ErrBoxMissing reports a directory that does not exist.
	ErrBoxMissing = errors.New("box directory is missing")
	// ErrBoxNotRepository reports a directory that is neither a git repository nor a worktree of one.
	ErrBoxNotRepository = errors.New("directory is not in a git repository")
)

// BoxIdentity is what the disk says about a directory that is, or claims to be, the copy of a project: the device and the inode of the common
// git directory of its repository and of the directory itself, the administrative directory of its worktree (empty for a main checkout),
// and the full name of the branch HEAD names (empty when HEAD is detached).
type BoxIdentity struct {
	RepoDev, RepoIno uint64
	DirDev, DirIno   uint64
	// CommonDir is the common git directory of the repository; GitDir is the administrative directory of the worktree under it.
	CommonDir, GitDir string
	// Head is refs/heads/<branch>, or empty when HEAD names no branch.
	Head string
	// BackLinked tells that the administrative directory names this directory as its worktree (the file gitdir of it).
	BackLinked bool
	// Op is the operation id the administrative directory carries in its file breans-op; empty when none.
	Op string
}

// BoxEntry is one top-level entry of a copy that git does not track, for the warning before a release: its name, the bytes it holds, whether
// it is a directory, and whether git ignores it (otherwise it is untracked).
type BoxEntry struct {
	Name    string
	Bytes   int64
	Dir     bool
	Ignored bool
}

// BoxRegistration is what git of a repository keeps for a worktree path: whether it lists one, its administrative directory and the operation
// id that directory carries.
type BoxRegistration struct {
	Registered bool
	Admin, Op  string
}

// BoxDisk is what the work core asks of the disk and of git to take a copy away and to make it again (D-143, the computer's checks at the
// moment of the action). It never returns what git prints, because that can name paths. A failure to run git is an error; a refusal of git is
// the answer the method names.
type BoxDisk interface {
	// Identify reads the identity of dir. A missing directory is ErrBoxMissing, a directory outside a repository ErrBoxNotRepository.
	Identify(ctx context.Context, dir string) (BoxIdentity, error)
	// RepoIdentity returns the device and the inode of the common git directory of the repository dir lies in.
	RepoIdentity(ctx context.Context, dir string) (dev, ino uint64, err error)
	// HasBranch reports whether the repository dir lies in has the local branch, with a commit.
	HasBranch(ctx context.Context, dir, branch string) (bool, error)
	// TreeClean reports whether git sees no change in dir: no modified or untracked file (an ignored file does not count), and no file marked
	// assume-unchanged or skip-worktree. The settings of the repository that could hide a change are overridden.
	TreeClean(ctx context.Context, dir string) (bool, error)
	// Untracked returns up to limit top-level entries of dir that git does not track or ignores, largest first, with the number of entries.
	Untracked(ctx context.Context, dir string, limit int) ([]BoxEntry, int, error)
	// Registered reports whether git of the repository (commonDir) lists a worktree at path, and the operation id of its administrative
	// directory. A registration whose directory is gone is found as well.
	Registered(ctx context.Context, commonDir, path string) (BoxRegistration, error)
	// Release removes the worktree at path with git worktree remove, no force; the branch stays. The core.fsmonitor setting is off.
	Release(ctx context.Context, commonDir, path string) error
	// Open makes the worktree at path on the existing branch and writes opID into the file breans-op of its administrative directory.
	Open(ctx context.Context, commonDir, path, branch, opID string) error
	// DropRegistration removes the registration of the worktree at path, a directory that is gone: git worktree remove --force of that path
	// alone. It never prunes.
	DropRegistration(ctx context.Context, commonDir, path string) error
	// Commit returns the commit the branch names.
	Commit(ctx context.Context, dir, branch string) (string, error)
}
