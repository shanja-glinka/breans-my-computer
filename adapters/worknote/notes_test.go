package worknote

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	idA    = "0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee1"
	idB    = "0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee2"
	idNew  = "0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee3"
	commit = "0123456789abcdef0123456789abcdef01234567"
	tip    = "89abcdef0123456789abcdef0123456789abcdef"
)

// fakeGit answers for a folder that is a repository (common) or is none, with the branches named in refs and the ancestry in behind.
type fakeGit struct {
	common string
	refs   map[string]string
	behind map[string]bool
	bad    map[string]bool
}

func (g fakeGit) CommonDir(_ context.Context, _ string) (common string, ok bool, err error) {
	return g.common, g.common != "", nil
}

func (g fakeGit) Head(context.Context, string) (ref, commit string, err error) { return "", "", nil }

func (g fakeGit) ValidRef(_ context.Context, _, ref string) (bool, error) { return !g.bad[ref], nil }

func (g fakeGit) ResolveRef(_ context.Context, _, ref string) (commit string, ok bool, err error) {
	commit, ok = g.refs[ref]
	return commit, ok, nil
}

func (g fakeGit) IsAncestor(_ context.Context, _, a, d string) (bool, error) {
	return g.behind[a+d], nil
}

// note makes the text of a note of the work id with the branch ref and commit.
func note(t *testing.T, id string, at time.Time, ref, commit string) string {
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

func repoNotes(t *testing.T, g fakeGit) (notes *Notes, folder, common string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder, common = filepath.Join(root, "p"), filepath.Join(root, "p", ".git")
	if err := os.MkdirAll(common, 0o700); err != nil {
		t.Fatal(err)
	}
	g.common = common
	return New(g, func() time.Time { return time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC) }), folder, common
}

// TestWriteMakesTheNoteInsideTheGitDirectoryAtomically: the note lies in <common>/breans/work-<id>.md with the mode 0600 in a directory of 0700,
// a second writing replaces it whole, and no temporary file stays.
func TestWriteMakesTheNoteInsideTheGitDirectoryAtomically(t *testing.T) {
	n, folder, common := repoNotes(t, fakeGit{})
	ctx := context.Background()
	for _, text := range []string{note(t, idA, time.Now(), "", ""), note(t, idA, time.Now().Add(time.Hour), "", "")} {
		if err := n.Write(ctx, folder, idA, text); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(common, "breans", FileName(idA)))
		if err != nil || string(got) != text {
			t.Fatalf("the file is not the note: %v", err)
		}
	}
	info, _ := os.Stat(filepath.Join(common, "breans", FileName(idA)))
	dir, _ := os.Stat(filepath.Join(common, "breans"))
	if info.Mode().Perm() != 0o600 || dir.Mode().Perm() != 0o700 {
		t.Fatalf("modes %v %v", info.Mode().Perm(), dir.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Join(common, "breans"))
	if len(entries) != 1 {
		t.Fatalf("the directory holds %d entries", len(entries))
	}
}

// TestWriteInAFolderWithoutGitUsesTheHiddenDirectory: a folder that is no repository keeps its notes in <folder>/.breans.
func TestWriteInAFolderWithoutGitUsesTheHiddenDirectory(t *testing.T) {
	folder := t.TempDir()
	n := New(fakeGit{}, nil)
	if err := n.Write(context.Background(), folder, idA, note(t, idA, time.Now(), "", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, FolderDirName, FileName(idA))); err != nil {
		t.Fatal(err)
	}
}

// TestWriteDoesNotFollowALinkInPlaceOfTheDirectoryOrTheFile: a link planted where the directory of the notes, the file or the temporary file
// belongs is never written through.
func TestWriteDoesNotFollowALinkInPlaceOfTheDirectoryOrTheFile(t *testing.T) {
	n, folder, common := repoNotes(t, fakeGit{})
	outside := t.TempDir()
	ctx := context.Background()
	if err := os.Symlink(outside, filepath.Join(common, "breans")); err != nil {
		t.Fatal(err)
	}
	if err := n.Write(ctx, folder, idA, "x"); err == nil {
		t.Fatal("a note was written through a link in place of the directory")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("the target of the link got %d entries", len(entries))
	}
	if err := os.Remove(filepath.Join(common, "breans")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(common, "breans"), 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{FileName(idA), "." + FileName(idA) + ".tmp"} {
		if err := os.Symlink(secret, filepath.Join(common, "breans", name)); err != nil {
			t.Fatal(err)
		}
	}
	text := note(t, idA, time.Now(), "", "")
	if err := n.Write(ctx, folder, idA, text); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(secret); string(got) != "keep" {
		t.Fatalf("the file behind the link was written: %q", got)
	}
	if got, err := os.ReadFile(filepath.Join(common, "breans", FileName(idA))); err != nil || string(got) != text {
		t.Fatalf("the note is not in place: %v", err)
	}
}

// TestCandidatesRefuseEveryBadFileAndOrderTheGood covers the contract of untrusted reading: the name has one form, the size is checked before
// the read, the header is checked and its id is the id of the name, links and non-files are skipped, the newest come first and at most five.
func TestCandidatesRefuseEveryBadFileAndOrderTheGood(t *testing.T) {
	n, folder, common := repoNotes(t, fakeGit{refs: map[string]string{"refs/heads/main": tip}, behind: map[string]bool{commit + tip: true}})
	dir := filepath.Join(common, "breans")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	put(FileName(idA), note(t, idA, base, "refs/heads/main", commit))
	put(FileName(idB), note(t, idB, base.Add(time.Hour), "", ""))
	put(FileName(idNew), note(t, idNew, base.Add(2*time.Hour), "", ""))
	put("work-"+idA+".md.bak", "x")
	put("work-NOT-A-UUID.md", note(t, idA, base, "", ""))
	put("work-0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee4.md", note(t, idA, base, "", ""))
	put("work-0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee5.md", strings.Repeat("x", work.MaxNoteBytes+1))
	put("work-0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee6.md", "not a note")
	if err := os.Symlink(filepath.Join(dir, FileName(idA)), filepath.Join(dir, "work-0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee7.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "work-0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee8.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := n.Candidates(context.Background(), folder, idNew)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != idB || got[1].ID != idA {
		t.Fatalf("candidates = %v", got)
	}
	if got[1].BranchState != BranchOK || got[1].Tip != tip || got[0].BranchState != BranchNone {
		t.Fatalf("branches: %+v %+v", got[0], got[1])
	}
}

// TestBranchOfANoteIsJudgedByGit: a branch that is missing, that git does not accept, or whose commit is not behind the tip is not a branch to start from.
func TestBranchOfANoteIsJudgedByGit(t *testing.T) {
	g := fakeGit{refs: map[string]string{"refs/heads/main": tip, "refs/heads/box/x": tip}, behind: map[string]bool{}, bad: map[string]bool{"refs/heads/bad..name": true}}
	n, folder, common := repoNotes(t, g)
	if err := os.Mkdir(filepath.Join(common, "breans"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for ref, want := range map[string]string{"refs/heads/gone": BranchMissing, "refs/heads/bad..name": BranchInvalid, "refs/heads/main": BranchInvalid} {
		if err := n.Write(ctx, folder, idA, note(t, idA, time.Now(), ref, commit)); err != nil {
			t.Fatal(err)
		}
		c, _, err := n.Read(ctx, folder, idA)
		if err != nil || c.BranchState != want {
			t.Fatalf("%s: state %q err %v, want %q", ref, c.BranchState, err, want)
		}
	}
	if err := n.Write(ctx, folder, idA, note(t, idA, time.Now(), "refs/heads/box/x", tip)); err != nil {
		t.Fatal(err)
	}
	if c, _, err := n.Read(ctx, folder, idA); err != nil || c.BranchState != BranchOK {
		t.Fatalf("the tip itself: %q %v", c.BranchState, err)
	}
}

// TestRecordContinuationMarksTheSuccessorAndOnlyHints: continuations.json lists the old note as continued, once, and a candidate shows by whom.
func TestRecordContinuationMarksTheSuccessorAndOnlyHints(t *testing.T) {
	n, folder, _ := repoNotes(t, fakeGit{})
	ctx := context.Background()
	if err := n.Write(ctx, folder, idA, note(t, idA, time.Now(), "", "")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := n.RecordContinuation(ctx, folder, idA, idNew); err != nil {
			t.Fatal(err)
		}
	}
	got, err := n.Candidates(ctx, folder, "")
	if err != nil || len(got) != 1 || got[0].ContinuedBy != idNew {
		t.Fatalf("candidates %+v, err %v", got, err)
	}
}
