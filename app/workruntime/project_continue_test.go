package workruntime

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type continueGit struct {
	workstate.BoxStarter
	workstate.RepoGit
	tip      string
	ancestor bool
}

func (g *continueGit) Head(context.Context, string) (ref, commit string, err error) {
	return "refs/heads/main", strings.Repeat("a", 40), nil
}

func (g *continueGit) ResolveRef(context.Context, string, string) (commit string, found bool, err error) {
	return g.tip, g.tip != "", nil
}

func (g *continueGit) IsAncestor(context.Context, string, string, string) (bool, error) {
	return g.ancestor, nil
}

type projectMemo struct {
	*memMemo
	source string
}

func (m *projectMemo) SetProjectSource(_ context.Context, _ string, _ int64, source string) error {
	m.source = source
	return nil
}

func (m *projectMemo) ProjectSource(context.Context, string, int64) (string, error) {
	return m.source, nil
}

type continueAudience bool

func (a continueAudience) ExchangeAudience(_ context.Context, ids ...string) ([]workbridgev1.ExchangeAudience, error) {
	var out []workbridgev1.ExchangeAudience
	for _, id := range ids {
		outcome := workbridgev1.ExchangeAudienceAllowed
		if !a && id == noteWorkUUID {
			outcome = workbridgev1.ExchangeAudienceNotPersonal
		}
		out = append(out, workbridgev1.ExchangeAudience{WorkID: id, Outcome: outcome, Version: 1})
	}
	return out, nil
}

func TestProjectFolderContinuationUsesTheCurrentRevisionAfterApplyingTheResult(t *testing.T) {
	ctx := t.Context()
	book := &fakeBook{}
	c := continuingRig(t, book)
	c.run(t, creationAttempt(1))
	repo := filepath.Join(c.fr.home, "proj")
	st := c.st.states[testWorkID]
	st.Work.ID = noteWorkUUID
	c.st.states[noteWorkUUID] = st
	c.folders.paths[noteWorkUUID], c.folders.modes[noteWorkUUID] = repo, workbridgev1.WorkspaceWrite
	c.folders.paths[testWorkID] = PlanBox(repo, testWorkID).Path
	git := &continueGit{}
	rig := &noteRig{memStore: c.st, memFolders: c.folders, status: map[string]workstate.NoteStatus{}}
	writer := NewWorkNoteWriter(rig, nil, git, c.fr.policy, fixedClock{})
	p := NewProjectFolders(nil, c.folders, c.st, c.fr.policy, nil, newFolderLink(), nil).WithContinuation(writer, book, git, continueAudience(true))
	c.proc.create.WithProjectFolders(p)
	head, tip := strings.Repeat("a", 40), strings.Repeat("b", 40)
	check := func(want string) {
		t.Helper()
		for _, provided := range []string{"", git.tip} {
			got, reason := p.choose.boxStartAt(ctx, repo, noteWorkUUID, provided)
			if reason != "" || got != want {
				t.Fatalf("revision = %q (%s), want %q", got, reason, want)
			}
		}
	}
	check(head)
	git.tip = tip
	check(tip)
	git.ancestor = true
	check(head)
	git.ancestor = false
	st.Resource = &work.Resource{}
	st.Resource.Result.State = work.ResultApplied
	c.st.states[noteWorkUUID] = st
	check(head)
	st.Resource = nil
	c.st.states[noteWorkUUID] = st
	if note, err := p.previousNote(ctx, testWorkID, "another", noteWorkUUID); err != nil || note != nil {
		t.Fatalf("another owner: %v %v", note, err)
	}
	p.audience = continueAudience(false)
	if note, err := p.previousNote(ctx, testWorkID, st.Work.OwnerID, noteWorkUUID); err != nil || note != nil {
		t.Fatalf("group: %v %v", note, err)
	}
	memo := &projectMemo{memMemo: c.memo}
	c.proc.memoR, c.proc.memoW = memo, memo
	c.creation.WithProjectNotes(c.proc)
	cr := creationAttempt(1)
	cr.ProjectFolder = workbridgev1.ProjectFolder{SameAsWorkID: noteWorkUUID}
	if err := c.proc.rememberProject(ctx, cr, noteWorkUUID); err != nil {
		t.Fatal(err)
	}
	c.run(t, cr)
	if c.st.states[testWorkID].Continuation != nil {
		t.Fatal("the target audience has not been confirmed")
	}
	p.audience = continueAudience(true)
	if text, _, _, err := writer.Compose(ctx, noteWorkUUID); err != nil || text == "" {
		t.Fatalf("note without file: %q, %v", text, err)
	}
	c.deliverAll(t)
	c.run(t, cr)
	note := c.st.states[testWorkID].Continuation
	if note == nil || note.SourceWorkID != noteWorkUUID || note.Text == "" || len(book.recorded) != 1 {
		t.Fatalf("note = %+v, records = %v", note, book.recorded)
	}
}

func TestCheckEvidenceCannotBeSuppliedByTheRole(t *testing.T) {
	const actual = "Check run by the computer: test"
	got := withCheckEvidence([]string{"Check not run by the computer: test", "A useful fact.\n  Check run by the computer: build"}, []string{actual})
	if !slices.Equal(got, []string{actual, "A useful fact."}) {
		t.Fatalf("evidence: %q", got)
	}
}

type projectIdentityGit struct {
	ProjectGit
	ino uint64
}

func (g *projectIdentityGit) RepoIdentity(context.Context, string) (device, inode uint64, err error) {
	return 9, g.ino, nil
}

func TestProjectFolderKeyDescribesTheCommonRepositoryOnly(t *testing.T) {
	ctx := t.Context()
	link := newFolderLink()
	git := &projectIdentityGit{ino: 53}
	p := NewProjectFolders(nil, nil, nil, FolderPolicy{}, git, link, nil)
	report := func(id string) string {
		t.Helper()
		path := PlanBox("/projects/example", id).Path
		if err := p.report(ctx, id, path, workbridgev1.WorkspaceWrite, false); err != nil {
			t.Fatal(err)
		}
		return link.answer(t, len(link.answers)-1).Folder.RepositoryKey
	}
	first := report("first")
	if len(first) != 32 || strings.Trim(first, "0123456789abcdef") != "" || report("second") != first {
		t.Fatal("the copies should have one opaque key")
	}
	git.ino++
	if report("third") == first {
		t.Fatal("another repository inherited the project key")
	}
	git.ino = 0
	if report("unknown") != "" {
		t.Fatal("an unconfirmed repository must not have a key")
	}
}
