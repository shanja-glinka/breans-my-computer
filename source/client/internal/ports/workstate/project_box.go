package workstate

import (
	"context"
	"errors"
)

var (
	// ErrProjectBoxDirty reports an uncommitted change or an unfinished Git operation in a box.
	ErrProjectBoxDirty = errors.New("project box has changes outside its committed result")
	// ErrProjectBoxConflict reports that Git could not compose the committed trees cleanly.
	ErrProjectBoxConflict = errors.New("project box could not be composed")
	// ErrProjectSnapshotScope reports changes outside a project's approved paths or an unsupported file in those paths.
	ErrProjectSnapshotScope = errors.New("project snapshot includes changes outside the approved paths")
	// ErrProjectBoxUnmerged reports a child with commits absent from the Work branch.
	ErrProjectBoxUnmerged = errors.New("project box has commits outside the Work branch")
	// ErrProjectBoxExtras reports local data outside a child's tracked tree, including ignored files.
	ErrProjectBoxExtras = errors.New("project box has local data outside its tracked tree")
)

// ProjectBoxDisk opens registered worktrees for groups of project tasks and composes their local commits.
type ProjectBoxDisk interface {
	// ProjectBox returns the path of a registered child of a Work box. create permits allocating an absent box;
	// lookup alone never creates or deletes anything. Existing paths and refs must prove their ownership.
	ProjectBox(ctx context.Context, parent, key string, create bool) (string, error)
	// CleanProjectChildHead returns the starting commit of a clean and registered child worktree.
	CleanProjectChildHead(ctx context.Context, parent, key string) (string, error)
	// SnapshotProjectBox records scoped changes in the child branch only, using the configured Git identity. The
	// caller supplies the clean starting commit, approved paths and an opaque attempt key. admit revalidates the live attempt.
	SnapshotProjectBox(ctx context.Context, in ProjectSnapshot, admit func(context.Context) error) error
	// ComposeProjectBox integrates the committed child into the registered Work box. An already integrated commit
	// is accepted again. A conflict or a dirty tree is a refusal without checking out conflict files.
	// admit rechecks the live attempt immediately before the Work checkout would change.
	ComposeProjectBox(ctx context.Context, parent, key string, admit func(context.Context) error) error
	// CleanProjectHead returns the full commit of a clean and registered Work box.
	CleanProjectHead(ctx context.Context, parent string) (string, error)
	// TreeDigest identifies the checked-out project version with its local changes, without updating the checkout.
	TreeDigest(ctx context.Context, dir string) (string, error)
}

// ProjectBoxParent identifies the recorded physical parent checkout, including during release recovery after removal.
type ProjectBoxParent struct {
	Path, GitDir, Branch string
	RepoDev, RepoIno     uint64
	DirDev, DirIno       uint64
}

// ProjectBoxLifecycle is the Git lifecycle of all children owned by a recorded Work box.
type ProjectBoxLifecycle interface {
	// PreviewProjectBoxes describes registered children and their additional local files without changing Git or the disk.
	PreviewProjectBoxes(ctx context.Context, parent ProjectBoxParent, limit int) ([]BoxEntry, int, error)
	// ReleaseProjectBoxes removes only proven, clean, fully composed children. A lost answer can be retried.
	ReleaseProjectBoxes(ctx context.Context, parent ProjectBoxParent) error
}

// ProjectSnapshot is the scope the local work journal and the active host binding admit for a child commit.
type ProjectSnapshot struct {
	Parent, Box, Base, Attempt string
	Paths                      []string
}
