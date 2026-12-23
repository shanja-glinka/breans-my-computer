package workstate

import (
	"context"
	"time"
)

// NoteStatus is what became of the writing of the note of a work (IMPL-071 step Z7): the sequence of the journal the last note rests on
// and when it was written, and the last failure with its time. A failure is a word of the platform and never a path.
type NoteStatus struct {
	WrittenSeq, WrittenAtMs int64
	Error                   string
	ErrorAtMs               int64
}

// NoteStatusStore keeps the NoteStatus of the works of this computer.
type NoteStatusStore interface {
	// RecordNote stores that the note of the work was written from the journal up to seq at atMs, and clears the last failure.
	RecordNote(ctx context.Context, workID string, seq, atMs int64) error
	// RecordNoteFailure stores the last failure of the writing and its time; what was written before stays.
	RecordNoteFailure(ctx context.Context, workID, reason string, atMs int64) error
	// NoteStatus returns the status of the work; the zero value when no note was tried.
	NoteStatus(ctx context.Context, workID string) (NoteStatus, error)
}

// RepoGit is what the note of a work asks of git, read only: where the repository of a folder keeps its common directory, what its HEAD is,
// and whether a branch of a note is a real branch whose commit is still reachable. The adapter runs the git program of this computer with
// the hooks turned off; its output never leaves the computer.
type RepoGit interface {
	// CommonDir returns the absolute common git directory of the work tree that holds dir, and true; false when dir is in no repository.
	CommonDir(ctx context.Context, dir string) (string, bool, error)
	// Head returns the full name of the branch HEAD of dir names (empty when HEAD is detached or names an unborn branch) and the commit
	// of HEAD (empty when there is none).
	Head(ctx context.Context, dir string) (ref, commit string, err error)
	// ValidRef reports whether ref is a full branch name (refs/heads/...) that git check-ref-format accepts.
	ValidRef(ctx context.Context, repo, ref string) (bool, error)
	// ResolveRef returns the commit the branch ref names, and false when it does not exist.
	ResolveRef(ctx context.Context, repo, ref string) (string, bool, error)
	// IsAncestor reports whether commit ancestor is the commit descendant or one of its ancestors.
	IsAncestor(ctx context.Context, repo, ancestor, descendant string) (bool, error)
}

// BoxStarter is the part of the box adapter that makes the worktree of a box on a new branch that starts at a given commit instead of at
// the HEAD of the repository (IMPL-071 step Z7: a work that continues the note of an earlier one starts from its branch).
type BoxStarter interface {
	// AddWorktreeFrom is AddWorktree of BoxGit with the commit the new branch starts at; start is a commit name (hexadecimal digits).
	AddWorktreeFrom(ctx context.Context, repo, path, branch, start string) error
}

// Words of the state of the branch a note names, as the check by git found it.
const (
	// NoteBranchNone: the note names no branch.
	NoteBranchNone = "none"
	// NoteBranchOK: the branch exists and the commit of the note is its tip or lies behind it.
	NoteBranchOK = "ok"
	// NoteBranchMissing: the branch does not exist in the repository of the folder.
	NoteBranchMissing = "missing"
	// NoteBranchInvalid: the name is not a valid branch name, or the commit of the note is not reachable from the tip.
	NoteBranchInvalid = "invalid"
)

// NoteCandidate is a note of an earlier work found in a folder: what its header says, checked, and what git says of its branch. Tip is the commit
// of the tip of the branch when BranchState is NoteBranchOK. ContinuedBy is the work that continued the note, from the hint file; empty when none.
type NoteCandidate struct {
	ID, Title, State, Ref, Commit string
	UpdatedAt                     time.Time
	LastSeq                       int64
	Tasks                         int
	BranchState, Tip, ContinuedBy string
}

// NoteBook is the notes of the works kept in the folders of this computer: the reading of the notes of earlier works, which is the reading of
// untrusted data, and the record of the continuation. adapters/worknote implements it.
type NoteBook interface {
	// Candidates lists the notes of earlier works in the folder, newest first, at most five, without the note of the work exclude.
	Candidates(ctx context.Context, folder, exclude string) ([]NoteCandidate, error)
	// Read returns one note, checked as a candidate is, with its whole text.
	Read(ctx context.Context, folder, workID string) (NoteCandidate, string, error)
	// RecordContinuation notes that the work to continued the note of the work from.
	RecordContinuation(ctx context.Context, folder, from, to string) error
}
