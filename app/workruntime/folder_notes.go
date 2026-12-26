package workruntime

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// noteStateRunning is the word of a note header for a work that has not finished.
const noteStateRunning = "running"

// msTime is the time of a stored millisecond count.
func msTime(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

// WithNotes lets the scenario serve the notes of earlier works (IMPL-071 step Z7): a listing carries the notes of its directory, a note question
// answers how the writing of the note of the work stands, and a choose of a box that names a note starts the box at the branch the note names, which
// git confirms. book reads the notes (untrusted data), status keeps how their writing stands, works tells which works this computer knows (a note of
// a known work that has not finished is a work that runs here) and starter makes the worktree at a given commit. Without it a listing has no notes
// and the other two requests are refused (note_unavailable, failed). It returns the receiver.
func (uc *FolderRequests) WithNotes(book workstate.NoteBook, status workstate.NoteStatusStore, works workstate.Store, starter workstate.BoxStarter) *FolderRequests {
	uc.book, uc.noteStatus, uc.works, uc.starter = book, status, works, starter
	return uc
}

// notesOf lists the notes of earlier works of the directory a listing describes, for the owner's window. A directory that may not be a folder of a
// work has none to offer, and a failure of reading is a listing without notes: the notes are an offer, never a reason to refuse a listing.
func (uc *FolderRequests) notesOf(ctx context.Context, dir, workID string, current BrowseEntry) []workstate.FolderNote {
	if uc.book == nil || current.Reason != "" {
		return nil
	}
	cands, err := uc.book.Candidates(ctx, dir, workID)
	if err != nil {
		return nil
	}
	out := make([]workstate.FolderNote, 0, len(cands))
	for _, c := range cands {
		n := workstate.FolderNote{
			WorkID: c.ID, Title: noteTitle(c.Title), UpdatedAt: c.UpdatedAt.UTC(), Tasks: max(c.Tasks, 0),
			Branch: shortBranch(c.Ref), BranchOK: c.BranchState == workstate.NoteBranchOK && shortBranch(c.Ref) != "", ContinuedBy: c.ContinuedBy,
		}
		n.Running = c.State == noteStateRunning && uc.knownHere(ctx, c.ID)
		if len(out) < workbridgev1.MaxFolderNotes {
			out = append(out, n)
		}
	}
	return out
}

// knownHere reports whether this computer holds the work: a work of a note that is not running here is one that was stopped or finished, or that
// belongs to another computer or to a copy of the folder.
func (uc *FolderRequests) knownHere(ctx context.Context, workID string) bool {
	if uc.works == nil {
		return false
	}
	_, err := uc.works.Load(ctx, workID)
	return err == nil || !errors.Is(err, workstate.ErrUnknownWork)
}

// shortBranch is the name of a branch without refs/heads/, empty for anything that is not a branch name.
func shortBranch(ref string) string {
	name, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || len(name) > workbridgev1.MaxFolderNoteBranchBytes || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	return name
}

// noteTitle makes a title of a note a text to show: control characters become spaces and the text is cut at a character boundary within its bound.
func noteTitle(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.TrimSpace(s)
	for len(s) > workbridgev1.MaxFolderNoteTitleBytes {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return strings.TrimSpace(s)
}

// noteStatusOf answers a note question: when the note of the work was last written and the last failure that no later writing cleared. A work whose
// note was never tried has the empty status, which is an answer.
func (uc *FolderRequests) noteStatusOf(ctx context.Context, ans workstate.FolderAnswer) workstate.FolderAnswer {
	if uc.noteStatus == nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	st, err := uc.noteStatus.NoteStatus(ctx, ans.WorkID)
	if err != nil {
		return refuseWord(ans, workbridgev1.FolderReasonFailed)
	}
	out := &workstate.FolderNoteStatus{Error: st.Error}
	if st.WrittenAtMs > 0 {
		out.WrittenAt = msTime(st.WrittenAtMs)
	}
	if st.Error != "" {
		out.ErrorAt = msTime(st.ErrorAtMs)
	}
	ans.Outcome, ans.Note = workstate.FolderOK, out
	return ans
}

// boxStart decides where the box of a choose starts. An empty continuation starts at the HEAD of the repository, as a box always did. A note to
// continue is read with the checks of reading untrusted data, and the box starts at the commit of the tip of the branch git confirmed for it; a note
// whose branch git does not confirm refuses the choose as note_branch_missing before anything is made, unless the owner said in so many words to start from
// the current branch. A note that cannot be read is note_unavailable. A scenario built without notes refuses a note: it never starts from the HEAD in silence.
// The second result is the refusal word, empty when the box may be made.
func (uc *FolderRequests) boxStart(ctx context.Context, folder string, c boxContinue) (start, refusal string) {
	if c.start != "" {
		return c.start, ""
	}
	if c.from == "" {
		return "HEAD", ""
	}
	if uc.book == nil || uc.starter == nil {
		return "", workbridgev1.FolderReasonNoteUnavailable
	}
	cand, _, err := uc.book.Read(ctx, folder, c.from)
	if err != nil || cand.ID != c.from {
		return "", workbridgev1.FolderReasonNoteUnavailable
	}
	if cand.BranchState == workstate.NoteBranchOK && cand.Tip != "" {
		return uc.boxStartAt(ctx, folder, c.from, cand.Tip)
	}
	if c.startFromCurrent {
		return "HEAD", ""
	}
	return "", workbridgev1.FolderReasonNoteBranchMissing
}

// boxContinue is the note a choose of a box continues: its work and the owner's word to start from the current branch when the branch of the note is missing.
type boxContinue struct {
	from             string
	start            string
	startFromCurrent bool
}

// boxStartAt pins the exact revision before reserving a copy. An applied result may have been squashed into the project.
func (uc *FolderRequests) boxStartAt(ctx context.Context, folder, from, tip string) (commit, reason string) {
	git, ok := uc.starter.(workstate.RepoGit)
	if !ok {
		return "", workbridgev1.FolderReasonBoxFailed
	}
	_, head, err := git.Head(ctx, folder)
	if err != nil || !work.ValidNoteCommit(head) {
		return "", workbridgev1.FolderReasonBoxFailed
	}
	branch := PlanBox(folder, from).Branch
	if uc.works != nil {
		st, err := uc.works.Load(ctx, from)
		if err != nil && !errors.Is(err, workstate.ErrUnknownWork) {
			return "", workbridgev1.FolderReasonBoxFailed
		}
		if err == nil && st.Trial.Active() {
			return head, ""
		}
		if err == nil && st.Resource != nil {
			if st.Resource.Result.State == work.ResultApplied {
				return head, ""
			}
			if workbridgev1.ValidBoxBranch(st.Resource.Facts.Branch) {
				branch = st.Resource.Facts.Branch
			}
		}
	}
	if tip == "" {
		ref := "refs/heads/" + branch
		if c, exists, e := git.ResolveRef(ctx, folder, ref); e == nil && exists && work.ValidNoteCommit(c) {
			tip = c
		}
	}
	if work.ValidNoteCommit(tip) {
		ancestor, err := git.IsAncestor(ctx, folder, tip, head)
		if err == nil {
			if ancestor {
				return head, ""
			}
			return tip, ""
		}
	}
	if uc.log != nil {
		uc.log.WarnContext(ctx, "previous project revision unconfirmed, starting at the current commit", slog.String("work", from))
	}
	return head, ""
}
