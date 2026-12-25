package gitbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worknote"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Ids of earlier works, in the form of the file name of a note.
const (
	earlierA = "0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee1"
	earlierB = "0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee2"
)

// noteText makes the text of a note of the work id with the branch ref and the commit, as the writer of notes composes it.
func noteText(t *testing.T, id string, at time.Time, ref, commit string) string {
	t.Helper()
	s, _, _, err := work.State{}.RegisterWork(work.RegisterWorkInput{
		CommandRef: "r", Origin: threadcore.OriginSystem,
		Work: work.Work{ID: id, OwnerID: "o", Participants: []work.Participant{{ID: "alice", AgentID: "a"}}, RepresentativeID: "alice", ConfigRevision: "rev", Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return work.ComposeNote(work.NoteInput{State: s, UpdatedAtMs: at.UnixMilli(), Ref: ref, Commit: commit})
}

// withNotes lets the scenario of the rig serve the notes on the real git program and the real store.
func (r *rig) withNotes(t *testing.T) *worknote.Notes {
	t.Helper()
	g := gitbox.New(config.GitEnvironment())
	book := worknote.New(g, func() time.Time { return time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC) })
	r.uc.WithNotes(book, r.store, r.store, g)
	return book
}

// register makes the work known to the store of this computer.
func (r *rig) register(t *testing.T, id string) {
	t.Helper()
	if _, _, err := r.store.Apply(t.Context(), id, "r", "fp", func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return work.State{}.RegisterWork(work.RegisterWorkInput{
			CommandRef: "r", Origin: threadcore.OriginSystem,
			Work: work.Work{ID: id, OwnerID: "o", Participants: []work.Participant{{ID: "alice", AgentID: "a"}}, RepresentativeID: "alice", ConfigRevision: "rev", Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1}},
		})
	}); err != nil {
		t.Fatal(err)
	}
}

// listing serves a list request for the directory and returns its answer.
func (r *rig) listing(t *testing.T, dir string) workstate.FolderAnswer {
	t.Helper()
	return r.ask(t, workstate.FolderRequest{ID: "l-1", WorkID: "w-new", Kind: workbridgev1.FolderKindList, Input: dir + "/"})
}

// noted makes a repository with a branch feature/x one commit ahead of main and the note of an earlier work that names it; it returns the
// repository, the tip of the branch and the commit main was at.
func (r *rig) noted(t *testing.T, book *worknote.Notes) (repo, tip, mainAt string) {
	t.Helper()
	repo = r.repo(t, "shop", true)
	mainAt = git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "branch", "feature/x")
	wt := filepath.Join(filepath.Dir(repo), "shop-feature")
	git(t, repo, "worktree", "add", "-q", wt, "feature/x")
	must(t, os.WriteFile(filepath.Join(wt, "feature.txt"), []byte("work of the earlier run\n"), 0o600))
	git(t, wt, "add", "feature.txt")
	git(t, wt, "commit", "-q", "-m", "earlier run")
	tip = git(t, wt, "rev-parse", "HEAD")
	git(t, repo, "worktree", "remove", "--force", wt)
	must(t, book.Write(t.Context(), repo, earlierA, noteText(t, earlierA, time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC), "refs/heads/feature/x", tip)))
	return repo, tip, mainAt
}

// The listing of a folder carries the notes of earlier works kept in it: the id, the title, the time, the number of tasks, the short name of the
// branch that git confirmed, and that the work does not run on this computer (IMPL-071 step Z7).
func TestListingOfAFolderCarriesTheNotesOfEarlierWorks(t *testing.T) {
	r := newRig(t)
	book := r.withNotes(t)
	repo, _, _ := r.noted(t, book)

	ans := r.listing(t, repo)
	if ans.Outcome != workstate.FolderOK || ans.Listing == nil || len(ans.Listing.Notes) != 1 {
		t.Fatalf("answer %+v", ans)
	}
	n := ans.Listing.Notes[0]
	if n.WorkID != earlierA || n.Branch != "feature/x" || !n.BranchOK || n.Running || n.ContinuedBy != "" || !n.UpdatedAt.Equal(time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("note %+v", n)
	}
	if strings.Contains(n.Title+n.Branch, r.home) {
		t.Fatal("a note names a path")
	}

	plain := r.repo(t, "plain", true)
	if ans := r.listing(t, plain); ans.Listing == nil || len(ans.Listing.Notes) != 0 {
		t.Fatalf("a folder without a note lists %+v", ans.Listing)
	}
}

// A work that this computer holds and that has not finished is marked running, so the window does not offer it by default; a work this
// computer does not know is not.
func TestAListedNoteOfAWorkThatRunsHereIsMarkedRunning(t *testing.T) {
	r := newRig(t)
	book := r.withNotes(t)
	repo, _, _ := r.noted(t, book)
	// Registered in the store of this computer, as the work of the note.
	r.register(t, earlierA)
	if n := r.listing(t, repo).Listing.Notes; len(n) != 1 || !n[0].Running {
		t.Fatalf("a running work is listed as %+v", n)
	}
}

// A box that continues a note starts at the tip of the branch the note names: the new branch is on that commit, the work is bound to the box,
// and the checkout of the owner stays as it was.
func TestChooseBoxContinuingANoteStartsAtTheBranchOfTheNote(t *testing.T) {
	r := newRig(t)
	book := r.withNotes(t)
	repo, tip, mainAt := r.noted(t, book)
	before := take(t, repo)

	req := boxed("w-new", repo)
	req.ContinueFrom = earlierA
	ans := r.ask(t, req)
	if ans.Outcome != workstate.FolderOK || ans.Folder == nil || ans.Folder.BoxBranch == "" {
		t.Fatalf("answer %+v", ans)
	}
	plan := workruntime.PlanBox(repo, "w-new")
	if got := git(t, plan.Path, "rev-parse", "HEAD"); got != tip || got == mainAt {
		t.Fatalf("the box starts at %s, want the tip of the branch of the note %s (main is at %s)", got, tip, mainAt)
	}
	if got := git(t, plan.Path, "rev-parse", "--abbrev-ref", "HEAD"); got != plan.Branch {
		t.Fatalf("the box is on %q, want %q", got, plan.Branch)
	}
	if _, err := os.Stat(filepath.Join(plan.Path, "feature.txt")); err != nil {
		t.Fatalf("the work of the earlier run is not in the box: %v", err)
	}
	if after := take(t, repo); after != before {
		t.Fatalf("the checkout of the owner changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if got := git(t, repo, "rev-parse", "refs/heads/feature/x"); got != tip {
		t.Fatalf("the branch of the earlier work moved to %s", got)
	}
}

// When git does not confirm the branch of the note the choose is refused as note_branch_missing and nothing is made; only the owner's explicit word
// starts the box from the current branch, and then it starts at HEAD. A note that is gone is note_unavailable. A box that names no note starts at HEAD as ever.
func TestChooseBoxWithoutTheBranchOfTheNoteNeverStartsFromHeadInSilence(t *testing.T) {
	r := newRig(t)
	book := r.withNotes(t)
	repo, _, mainAt := r.noted(t, book)
	git(t, repo, "branch", "-D", "feature/x")
	plan := workruntime.PlanBox(repo, "w-new")

	req := boxed("w-new", repo)
	req.ContinueFrom = earlierA
	ans := r.ask(t, req)
	if ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonNoteBranchMissing || ans.Folder != nil {
		t.Fatalf("answer %+v", ans)
	}
	nothingMade(t, r, repo, plan)
	if _, _, found, _ := r.store.Folder(t.Context(), "w-new"); found {
		t.Fatal("the work was bound")
	}

	gone := boxed("w-new", repo)
	gone.ContinueFrom = earlierB
	if ans := r.ask(t, gone); ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonNoteUnavailable {
		t.Fatalf("a note that is not there: %+v", ans)
	}
	nothingMade(t, r, repo, plan)

	req.StartFromCurrent = true
	ans = r.ask(t, req)
	if ans.Outcome != workstate.FolderOK || ans.Folder == nil || ans.Folder.BoxBranch != plan.Branch {
		t.Fatalf("answer %+v", ans)
	}
	if got := git(t, plan.Path, "rev-parse", "HEAD"); got != mainAt {
		t.Fatalf("the box starts at %s, want the current commit %s", got, mainAt)
	}
}

// A computer built without the notes never starts a box that names one from HEAD: it refuses it as note_unavailable.
func TestChooseBoxNamingANoteWithoutNotesIsRefused(t *testing.T) {
	r := newRig(t)
	repo := r.repo(t, "shop", true)
	req := boxed("w-new", repo)
	req.ContinueFrom = earlierA
	if ans := r.ask(t, req); ans.Outcome != workstate.FolderRefused || ans.Reason != workbridgev1.FolderReasonNoteUnavailable {
		t.Fatalf("answer %+v", ans)
	}
	nothingMade(t, r, repo, workruntime.PlanBox(repo, "w-new"))
}

// A note question answers how the writing of the note of the work stands: nothing before it was tried, then when it was written, then the last
// failure, which a later writing clears.
func TestNoteQuestionAnswersHowTheWritingStands(t *testing.T) {
	r := newRig(t)
	r.withNotes(t)
	r.register(t, "w-1")
	ask := func() *workstate.FolderNoteStatus {
		t.Helper()
		ans := r.ask(t, workstate.FolderRequest{ID: "n-1", WorkID: "w-1", Kind: workbridgev1.FolderKindNote})
		if ans.Outcome != workstate.FolderOK || ans.Note == nil {
			t.Fatalf("answer %+v", ans)
		}
		return ans.Note
	}
	if s := ask(); !s.WrittenAt.IsZero() || s.Error != "" {
		t.Fatalf("before any writing: %+v", s)
	}
	must(t, r.store.RecordNote(t.Context(), "w-1", 3, time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC).UnixMilli()))
	if s := ask(); !s.WrittenAt.Equal(time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)) || s.Error != "" {
		t.Fatalf("after a writing: %+v", s)
	}
	must(t, r.store.RecordNoteFailure(t.Context(), "w-1", "note_write_failed", time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC).UnixMilli()))
	if s := ask(); s.Error != "note_write_failed" || !s.ErrorAt.Equal(time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)) || !s.WrittenAt.Equal(time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("after a failure: %+v", s)
	}
	must(t, r.store.RecordNote(t.Context(), "w-1", 4, time.Date(2026, 11, 16, 9, 30, 0, 0, time.UTC).UnixMilli()))
	if s := ask(); s.Error != "" || !s.ErrorAt.IsZero() {
		t.Fatalf("a later writing clears the failure: %+v", s)
	}
}
