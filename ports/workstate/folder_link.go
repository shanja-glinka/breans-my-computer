package workstate

import (
	"context"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// Outcomes of an answer to a folder request.
const (
	FolderOK      = "ok"
	FolderRefused = "refused"
)

// FolderRequest is a question from the owner about a work folder or a project selected for a team.
type FolderRequest struct {
	ID, WorkID, Kind                string
	Input, Parent, Name, Path, Mode string
	// Box asks, with the kind choose only, for a work in a box: a git worktree of the chosen repository (IMPL-071 step P4).
	Box bool
	// ContinueFrom is, with Box, the work whose note the box starts from, and StartFromCurrent the owner's word to start from the current branch when
	// the branch of that note is missing (IMPL-071 step Z7).
	ContinueFrom     string
	StartFromCurrent bool
	// WantStack asks for the project stack in the answer.
	WantStack bool
	// Trial asks for the runs of the trial copy alone.
	Trial bool
}

// FolderEntry is one directory of a listing: Reason is empty when it may be the folder of a work, Repo tells a git repository
// and Docs names the instruction files at its root.
type FolderEntry struct {
	Name, Reason string
	Repo         bool
	Docs         []string
	Stack        *workbridgev1.FolderStack
}

// FolderListing is the listing of a directory: Dir is the directory listed, Current describes it, Prefix is the start of a
// name the typed path ended with, and More tells that other entries matched.
type FolderListing struct {
	Dir     string
	Current FolderEntry
	Prefix  string
	Entries []FolderEntry
	More    bool
	// Notes are the notes of earlier works in Dir itself, newest first (IMPL-071 step Z7).
	Notes []FolderNote
}

// FolderNote is one note of an earlier work in the listed directory as the computer read it (workbridgev1.FolderNote): Branch is the short name of the
// branch it names and BranchOK tells that git confirmed it, Running that the work is known to this computer and has not finished, ContinuedBy the work
// that continued it by the hint file.
type FolderNote struct {
	WorkID, Title     string
	UpdatedAt         time.Time
	Tasks             int
	Branch            string
	BranchOK, Running bool
	ContinuedBy       string
}

// FolderNoteStatus is how the writing of the note of a work stands: the time of the last note (zero when none), and the last failure, a fixed word, with
// its time.
type FolderNoteStatus struct {
	WrittenAt time.Time
	Error     string
	ErrorAt   time.Time
}

// FolderChoice is the folder set for a work, without its path: the display name and the mode. BoxBranch is the branch of the
// box the work was bound to, empty when the work works in the folder itself; the path of the box is never in it.
type FolderChoice struct {
	Name, Mode    string
	Repo          bool
	Docs          []string
	BoxBranch     string
	RepositoryKey string
	Stack         *workbridgev1.FolderStack
}

// FolderToolState is a tool of a role of a work as this computer holds it, without its command (IMPL-070 B5b, D-129): the role
// key, the tool name, whether it changes state, the decision of the owner (ToolAllowed or ToolRefused, D-137) and the first
// characters of the fingerprint the owner names to allow it in the terminal.
type FolderToolState struct {
	Role, Name   string
	ChangesState bool
	State        string
	Digest       string
}

// FolderBoxEntry is one top-level entry of a copy that git does not track or ignores, as the warning before a release names it: the name
// inside the copy, never a path.
type FolderBoxEntry struct {
	Name    string
	Bytes   int64
	Dir     bool
	Ignored bool
}

// FolderBoxPreview is the answer to a box request (IMPL-071, D-143): up to twenty entries, how many there are in all, and the state of the
// terminal of the work (none, starting, open or unknown).
type FolderBoxPreview struct {
	Entries  []FolderBoxEntry
	Total    int
	Terminal string
}

// FolderAnswer is the answer to one request: ok with a Listing (list, create), a Folder (choose, dialog), Tools (tools; the
// pointer to an empty list is an answer too) or a Box preview (box), or refused with a Reason that is a fixed word and never a path.
type FolderAnswer struct {
	ID, WorkID, Outcome, Reason string
	Listing                     *FolderListing
	Folder                      *FolderChoice
	Tools                       *[]FolderToolState
	Note                        *FolderNoteStatus
	Box                         *FolderBoxPreview
	Result                      *ResultChanges
	Shot                        *ResultShot
	Project                     *workbridgev1.ProjectBrief
}

// FolderPoll is what one poll returned: the waiting requests, each handed out once, and Active, which says that an owner's site
// is waiting now, so the caller polls faster.
type FolderPoll struct {
	Requests []FolderRequest
	Active   bool
}

// FolderLink is the link of the local core to Core for the folder requests (IMPL-070). It is a sibling of Projector, not part
// of it, so the fakes of the projection stay as they are. Every call is made as this host.
type FolderLink interface {
	// PollFolders fetches up to limit requests waiting for this host.
	PollFolders(ctx context.Context, limit int) (FolderPoll, error)
	// AnswerFolder delivers the answer to one request. Core drops an answer nobody waits for without saying so.
	AnswerFolder(ctx context.Context, answer FolderAnswer) error
}
