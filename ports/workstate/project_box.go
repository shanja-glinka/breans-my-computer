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
	// ErrProjectMergeLeft reports a merge the team has not finished: conflict markers or a second version of a file are still there.
	ErrProjectMergeLeft = errors.New("project merge has unresolved files")
)

// ProjectBoxConflict is an [ErrProjectBoxConflict] that names what a task of combining the two versions needs.
type ProjectBoxConflict struct {
	// PartHead is the commit of the child, OtherHead the one of the Work box.
	PartHead, OtherHead string
	// Files are the paths MergeIntoBox will leave to decide, the second versions it puts beside some of them included. It is empty when no
	// task can combine the versions: one of the files looks like a secret, which the team never reads.
	Files []string
}

// Error implements error.
func (e *ProjectBoxConflict) Error() string { return ErrProjectBoxConflict.Error() }

// Unwrap returns [ErrProjectBoxConflict].
func (e *ProjectBoxConflict) Unwrap() error { return ErrProjectBoxConflict }

// ProjectMergeLeft is an [ErrProjectMergeLeft] that names the files.
type ProjectMergeLeft struct{ Files []string }

// Error implements error.
func (e *ProjectMergeLeft) Error() string { return ErrProjectMergeLeft.Error() }

// Unwrap returns [ErrProjectMergeLeft].
func (e *ProjectMergeLeft) Unwrap() error { return ErrProjectMergeLeft }

// BoxMerge is a merge of another version into a box. It is read from the history of the box, so a repeat after a lost answer gives the same.
type BoxMerge struct {
	// PartHead is the commit the box had before the merge, OtherHead the commit that was merged into it.
	PartHead, OtherHead string
	// Files are the paths git could not decide, with the second versions put beside them. It is empty for a merge without a dispute.
	Files []string
	// Unresolved are the ones of Files that still hold conflict markers, and the second versions that are still there.
	Unresolved []string
}

// ProjectBoxDisk opens registered worktrees for groups of project tasks and composes their local commits.
type ProjectBoxDisk interface {
	// ProjectBox returns the path of a registered child of a Work box. create permits allocating an absent box;
	// lookup alone never creates or deletes anything. Existing paths and refs must prove their ownership.
	ProjectBox(ctx context.Context, parent, key string, create bool) (string, error)
	// CleanProjectChildHead returns the starting commit of a clean and registered child worktree.
	CleanProjectChildHead(ctx context.Context, parent, key string) (string, error)
	// ResumableChildHead returns the commit of a registered child whose previous attempt was cut off. The files that attempt left stay as they are
	// and are no longer staged, so the next attempt can hand them over. An unfinished Git operation is [ErrProjectBoxDirty]. The caller has proved
	// that the previous run ended.
	ResumableChildHead(ctx context.Context, parent, key string) (string, error)
	// MergeIntoBox merges other, a commit of the Work box, into the clean child. What git cannot decide stays in the files with conflict markers, or
	// as a second version beside the file where markers are impossible. An earlier merge that is not finished, or one of other itself, is returned as
	// it stands and nothing changes. admit rechecks the live attempt immediately before the child changes.
	MergeIntoBox(ctx context.Context, parent, key, other string, admit func(context.Context) error) (BoxMerge, error)
	// ProjectMerge returns the merge of other into the child with what is unresolved in its files now.
	ProjectMerge(ctx context.Context, parent, key, other string) (BoxMerge, error)
	// SnapshotProjectBox records scoped changes in the child branch only, using the configured Git identity. The
	// caller supplies the clean starting commit, approved paths and an opaque attempt key. admit revalidates the live attempt.
	// A merge that is not finished is a [ProjectMergeLeft].
	SnapshotProjectBox(ctx context.Context, in ProjectSnapshot, admit func(context.Context) error) error
	// ComposeProjectBox integrates the committed child into the registered Work box. An already integrated commit
	// is accepted again. A conflict is a [ProjectBoxConflict], an unfinished merge in the child a [ProjectMergeLeft]; neither they nor a dirty tree
	// check out any file.
	// admit rechecks the live attempt immediately before the Work checkout would change.
	ComposeProjectBox(ctx context.Context, parent, key string, admit func(context.Context) error) error
	// CleanProjectHead returns the full commit of a clean and registered Work box.
	CleanProjectHead(ctx context.Context, parent string) (string, error)
	// TreeDigest identifies the checked-out project version with its local changes, without updating the checkout.
	TreeDigest(ctx context.Context, dir string) (string, error)
}

// OwnerMerger brings the committed version of the owner's folder into the ordinary copy of a Work, so the team can combine both (D-245).
type OwnerMerger interface {
	// MergeOwnerIntoBox does it when the result of the Work and the folder are in conflict. The folder is only read. What the copy holds beside its last
	// commit is committed first, as a transfer does. word is a word of the domain (work.Result*) for a folder or a copy that cannot be merged now. A
	// merge that is not finished is returned as it stands. admit is asked immediately before the copy changes.
	MergeOwnerIntoBox(ctx context.Context, p ResultPlace, admit func(context.Context) error) (merge BoxMerge, word string, err error)
}

// ChangeReader describes what an attempt that was cut off left in its folder.
type ChangeReader interface {
	// ChangesSince lists the commits of the branch made since the moment and the files that are not committed, as short text for the next attempt; it
	// is empty when there is nothing. It only reads. A file that looks like a secret is not named.
	ChangesSince(ctx context.Context, dir string, sinceMs int64) (string, error)
}

// IndexLocks clears what a git that was killed leaves behind in a copy.
type IndexLocks interface {
	// ClearIndexLock removes the lock of the index of the copy. The caller has proved that no run of the team works there. A lock younger than a moment
	// belongs to a git that may still run: it stays and busy is true.
	ClearIndexLock(ctx context.Context, dir string) (busy bool, err error)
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
