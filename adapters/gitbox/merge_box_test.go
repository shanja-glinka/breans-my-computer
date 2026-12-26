package gitbox_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// laneRig is a Work box with one registered child, on the real git program.
type laneRig struct {
	t                   *testing.T
	g                   *gitbox.Git
	repo, parent, child string
	key                 string
}

func admitted(context.Context) error { return nil }

// newLaneRig makes both from a commit that holds the files.
func newLaneRig(t *testing.T, files map[string]string) *laneRig {
	t.Helper()
	g, repo, parent := resourceRig(t)
	git(t, repo, "config", "user.name", "Fixture Owner")
	git(t, repo, "config", "user.email", "owner@example.com")
	l := &laneRig{t: t, g: g, repo: repo, parent: parent, key: strings.Repeat("a", 64)}
	l.commit(parent, files)
	child, err := g.ProjectBox(t.Context(), parent, l.key, true)
	must(t, err)
	l.child = child
	return l
}

// commit writes the files, takes away the ones with the text "-", and commits all of it.
func (l *laneRig) commit(dir string, files map[string]string) string {
	l.t.Helper()
	l.put(dir, files)
	git(l.t, dir, "add", "-A")
	git(l.t, dir, "commit", "-q", "-m", "fixture")
	return git(l.t, dir, "rev-parse", "HEAD")
}

func (l *laneRig) put(dir string, files map[string]string) {
	l.t.Helper()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if text == "-" {
			must(l.t, os.Remove(path))
			continue
		}
		must(l.t, os.MkdirAll(filepath.Dir(path), 0o700))
		writeFile(l.t, path, text, 0o600)
	}
}

func (l *laneRig) merge() (workstate.BoxMerge, error) {
	l.t.Helper()
	return l.g.MergeIntoBox(l.t.Context(), l.parent, l.key, git(l.t, l.parent, "rev-parse", "HEAD"), admitted)
}

func (l *laneRig) compose() error {
	return l.g.ComposeProjectBox(l.t.Context(), l.parent, l.key, admitted)
}

func (l *laneRig) snapshot(paths []string) error {
	return l.g.SnapshotProjectBox(l.t.Context(), workstate.ProjectSnapshot{
		Parent: l.parent, Box: l.key, Base: git(l.t, l.child, "rev-parse", "HEAD"), Attempt: strings.Repeat("b", 64), Paths: paths,
	}, admitted)
}

func readText(t *testing.T, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return "<none>"
	}
	must(t, err)
	return string(raw)
}

func sameNames(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

const plainTable = "Title\n=======\none\ntwo\nthree\n"

// TestADisputeOfTwoPartsStaysVisibleUntilItIsDecided (D-245) goes through every kind of dispute: the conflict names exactly the files the merge then
// leaves, nothing unfinished is handed over or composed, and the decided version composes without a conflict.
func TestADisputeOfTwoPartsStaysVisibleUntilItIsDecided(t *testing.T) {
	long := strings.Repeat("a line of the file\n", 30)
	l := newLaneRig(t, map[string]string{
		"цена и срок.txt": plainTable, "dos.txt": "1\r\n2\r\n3\r\n", "logo.png": "\x00base", "gone.txt": long, "kept.txt": "k" + long, "old.txt": "o" + long,
		"docs/rst.txt": "Other\n", "логотип": "\x00base",
	})
	l.commit(l.child, map[string]string{
		"цена и срок.txt": strings.Replace(plainTable, "two", "part", 1), "dos.txt": "1\r\npart\r\n3\r\n", "logo.png": "\x00part", "gone.txt": "-",
		"kept.txt": "k" + long + "part\n", "both.txt": "part\n", "old.txt": "-", "part name.txt": "o" + long, "docs/rst.txt": "Other\n=======\n", "логотип": "\x00part",
		"logo.другая-версия.png": "the name is taken",
	})
	head := l.commit(l.parent, map[string]string{
		"цена и срок.txt": strings.Replace(plainTable, "two", "other", 1), "dos.txt": "1\r\nother\r\n3\r\n", "logo.png": "\x00other", "gone.txt": long + "other\n",
		"kept.txt": "-", "both.txt": "other\n", "old.txt": "-", "other name.txt": "o" + long, "логотип": "\x00other",
	})
	part := git(t, l.child, "rev-parse", "HEAD")

	var conflict *workstate.ProjectBoxConflict
	if err := l.compose(); !errors.As(err, &conflict) || !errors.Is(err, workstate.ErrProjectBoxConflict) || conflict.PartHead != part || conflict.OtherHead != head {
		t.Fatalf("the conflict: %+v, %v", conflict, err)
	}
	merge, err := l.merge()
	if err != nil {
		t.Fatal(err)
	}
	others := []string{
		"logo.другая-версия-2.png", "логотип.другая-версия", "gone.txt.другая-версия.txt", "kept.txt.другая-версия.txt", "part name.txt.другая-версия.txt",
	}
	texts := []string{"цена и срок.txt", "dos.txt", "both.txt"}
	want := slices.Concat(others, texts, []string{"logo.png", "логотип", "gone.txt", "kept.txt", "old.txt", "part name.txt", "other name.txt"})
	if !sameNames(merge.Files, want) || !sameNames(conflict.Files, merge.Files) || merge.PartHead != part || merge.OtherHead != head ||
		!sameNames(merge.Unresolved, slices.Concat(others, texts)) {
		t.Fatalf("the merge: %+v\nthe conflict: %+v", merge, conflict)
	}
	made := git(t, l.child, "rev-parse", "HEAD")
	if git(t, l.child, "show", "-s", "--format=%P %an", "HEAD") != part+" "+head+" Fixture Owner" || git(t, l.child, "status", "--porcelain") != "" {
		t.Fatal("the merge is no clean commit with both parents")
	}
	if text := readText(t, l.child, "цена и срок.txt"); !strings.Contains(text, "<<<<<<< "+part+"\npart\n=======\nother\n>>>>>>> "+head+"\n") {
		t.Fatalf("both versions of a text: %q", text)
	}
	if text := readText(t, l.child, "dos.txt"); strings.Count(text, "\n") != strings.Count(text, "\r\n") {
		t.Fatalf("the line endings: %q", text)
	}
	if readText(t, l.child, "logo.png") != "\x00part" || readText(t, l.child, others[0]) != "\x00other" || readText(t, l.child, "logo.другая-версия.png") != "the name is taken" ||
		readText(t, l.child, "gone.txt") != long+"other\n" || readText(t, l.child, "kept.txt") != "k"+long+"part\n" {
		t.Fatal("a version is lost")
	}
	if note := readText(t, l.child, others[2]); !strings.Contains(note, "gone.txt deleted in this copy and modified in the other version") {
		t.Fatalf("the note: %q", note)
	}

	again, err := l.merge()
	if err != nil || !slices.Equal(again.Files, merge.Files) || again.PartHead != part || git(t, l.child, "rev-parse", "HEAD") != made {
		t.Fatalf("the repeat: %+v, %v", again, err)
	}
	var left *workstate.ProjectMergeLeft
	if err := l.compose(); !errors.As(err, &left) || !errors.Is(err, workstate.ErrProjectMergeLeft) || !sameNames(left.Files, merge.Unresolved) {
		t.Fatalf("an unfinished merge was composed: %v", err)
	}
	if err := l.snapshot(merge.Files); !errors.As(err, &left) {
		t.Fatalf("an attempt that decided nothing was recorded: %v", err)
	}
	if git(t, l.parent, "rev-parse", "HEAD") != head || git(t, l.child, "rev-parse", "HEAD") != made {
		t.Fatal("a refusal moved a branch")
	}

	// One side of a marker forgotten is still an unfinished merge.
	decided := map[string]string{"цена и срок.txt": strings.Replace(plainTable, "two", "part\n>>>>>>> "+head+"\nother", 1), "dos.txt": "1\r\npart, other\r\n3\r\n", "both.txt": "part\nother\n", "other name.txt": "-"}
	for _, name := range others {
		decided[name] = "-"
	}
	l.put(l.child, decided)
	if err := l.snapshot(merge.Files); !errors.As(err, &left) || !slices.Equal(left.Files, []string{"цена и срок.txt"}) {
		t.Fatalf("a forgotten marker: %v, %+v", err, left)
	}
	// The title of the text is underlined with the line git writes between two versions: it was there before.
	l.put(l.child, map[string]string{"цена и срок.txt": strings.Replace(plainTable, "two", "part, other", 1)})
	if now, err := l.g.ProjectMerge(t.Context(), l.parent, l.key, head); err != nil || len(now.Unresolved) != 0 || now.PartHead != part || now.OtherHead != head {
		t.Fatalf("the decided merge: %+v, %v", now, err)
	}
	if err := l.snapshot(merge.Files); err != nil {
		t.Fatal(err)
	}
	if err := l.compose(); err != nil {
		t.Fatal(err)
	}
	if readText(t, l.parent, "both.txt") != "part\nother\n" || readText(t, l.parent, others[0]) != "<none>" || git(t, l.parent, "status", "--porcelain") != "" {
		t.Fatal("the Work box does not hold the decided version")
	}
	if git(t, l.repo, "status", "--porcelain") != "" {
		t.Fatal("the folder of the owner changed")
	}
}

// TestAMergeCutShortChangesNothingAndItsRepeatMakesIt covers the stop between the commit and the checkout, a version that is there already and what
// a merge never starts over.
func TestAMergeCutShortChangesNothingAndItsRepeatMakesIt(t *testing.T) {
	l := newLaneRig(t, map[string]string{"b.txt": "base\n"})
	part := l.commit(l.child, map[string]string{"b.txt": "part\n"})
	first := git(t, l.parent, "rev-parse", "HEAD")
	if merge, err := l.g.MergeIntoBox(t.Context(), l.parent, l.key, first, admitted); err != nil || len(merge.Files) != 0 || git(t, l.child, "rev-parse", "HEAD") != part {
		t.Fatalf("a version the child has: %+v, %v", merge, err)
	}
	other := l.commit(l.parent, map[string]string{"b.txt": "other\n"})
	stop := errors.New("stopped")
	if _, err := l.g.MergeIntoBox(t.Context(), l.parent, l.key, other, func(context.Context) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if git(t, l.child, "rev-parse", "HEAD") != part || git(t, l.child, "status", "--porcelain") != "" {
		t.Fatal("a merge that was stopped left a trace in the child")
	}
	l.put(l.child, map[string]string{"b.txt": "not saved\n"})
	if _, err := l.merge(); !errors.Is(err, workstate.ErrProjectBoxDirty) || readText(t, l.child, "b.txt") != "not saved\n" {
		t.Fatalf("over a file that is not saved: %v", err)
	}
	l.put(l.child, map[string]string{"b.txt": "part\n"})
	if _, err := l.merge(); err != nil {
		t.Fatal(err)
	}
	// Another part came meanwhile. A second dispute on top of the first one would show markers inside markers.
	l.commit(l.parent, map[string]string{"b.txt": "third\n"})
	l.put(l.child, map[string]string{"b.txt": "half decided\n<<<<<<< x\n"})
	if merge, err := l.merge(); err != nil || merge.OtherHead != other || !slices.Equal(merge.Unresolved, []string{"b.txt"}) || readText(t, l.child, "b.txt") != "half decided\n<<<<<<< x\n" {
		t.Fatalf("over an unfinished merge: %+v, %v", merge, err)
	}
}

// TestOnlyADisputeIsAConflict: a git that failed is no work for the team, and a secret is no file for it.
func TestOnlyADisputeIsAConflict(t *testing.T) {
	l := newLaneRig(t, map[string]string{"b.txt": "base\n"})
	l.commit(l.child, map[string]string{"b.txt": "part\n"})
	l.commit(l.parent, map[string]string{"b.txt": "other\n"})
	blob := git(t, l.child, "rev-parse", "HEAD:b.txt")
	must(t, os.Remove(filepath.Join(l.repo, ".git", "objects", blob[:2], blob[2:])))
	if err := l.compose(); err == nil || errors.Is(err, workstate.ErrProjectBoxConflict) {
		t.Fatalf("a broken repository: %v", err)
	}

	l = newLaneRig(t, map[string]string{"id_rsa": "base\n"})
	part := l.commit(l.child, map[string]string{"id_rsa": "part\n"})
	l.commit(l.parent, map[string]string{"id_rsa": "other\n"})
	var conflict *workstate.ProjectBoxConflict
	if err := l.compose(); !errors.As(err, &conflict) || len(conflict.Files) != 0 {
		t.Fatalf("a secret in dispute: %v, %+v", err, conflict)
	}
	if _, err := l.merge(); !errors.As(err, &conflict) || git(t, l.child, "rev-parse", "HEAD") != part {
		t.Fatalf("a secret was merged: %v", err)
	}
}

// TestASplitDirectoryIsADispute: git names no version of a file here, only the directory, and still it is no failure of git.
func TestASplitDirectoryIsADispute(t *testing.T) {
	one, two := strings.Repeat("the first file\n", 20), strings.Repeat("the second file\n", 20)
	l := newLaneRig(t, map[string]string{"old/one.txt": one, "old/two.txt": two})
	l.commit(l.child, map[string]string{"old/one.txt": "-", "old/two.txt": "-", "left/one.txt": one, "right/two.txt": two})
	l.commit(l.parent, map[string]string{"old/new.txt": "new\n"})
	var conflict *workstate.ProjectBoxConflict
	if err := l.compose(); !errors.As(err, &conflict) {
		t.Fatalf("the conflict: %v", err)
	}
	merge, err := l.merge()
	note := "old.другая-версия.txt"
	if err != nil || !sameNames(merge.Files, []string{"old", note}) || !sameNames(conflict.Files, merge.Files) || !slices.Equal(merge.Unresolved, []string{note}) ||
		readText(t, l.child, "old/new.txt") != "new\n" || !strings.Contains(readText(t, l.child, note), "Unclear where to rename old") {
		t.Fatalf("the merge: %+v, %v", merge, err)
	}
	l.put(l.child, map[string]string{note: "-"})
	if err := l.snapshot(merge.Files); err != nil {
		t.Fatal(err)
	}
	if err := l.compose(); err != nil || readText(t, l.parent, "old/new.txt") != "new\n" || readText(t, l.parent, "left/one.txt") != one {
		t.Fatalf("after the decision: %v", err)
	}
}

// folderBytes is everything in the folder of the owner and what git keeps for it; objects and the work trees of the copies are shared.
func folderBytes(t *testing.T, repo string) map[string]string {
	t.Helper()
	all := map[string]string{}
	must(t, filepath.WalkDir(repo, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(repo, path)
		if d.IsDir() {
			if slices.Contains([]string{".git/objects", ".git/worktrees", ".git/refs/heads/box", ".git/logs/refs/heads/box"}, filepath.ToSlash(rel)) {
				return filepath.SkipDir
			}
			return nil
		}
		raw, err := os.ReadFile(path)
		all[rel] = string(raw)
		return err
	}))
	return all
}

func (r *resultRig) mergeOwner() (merge workstate.BoxMerge, word string) {
	r.t.Helper()
	before := folderBytes(r.t, r.repo)
	merge, word, err := r.g.MergeOwnerIntoBox(r.t.Context(), r.place, admitted)
	must(r.t, err)
	after := folderBytes(r.t, r.repo)
	for name, text := range before {
		if after[name] != text {
			r.t.Fatalf("the folder of the owner changed: %s", name)
		}
	}
	if len(after) != len(before) {
		r.t.Fatal("the folder of the owner has another number of files")
	}
	return merge, word
}

// TestTheTeamCombinesTheChangeOfTheOwner (D-245): the owner and the team changed one line. An answer of the team that knows both is still a conflict
// until the commit of the owner is a parent of it.
func TestTheTeamCombinesTheChangeOfTheOwner(t *testing.T) {
	alone := newResultRig(t)
	alone.put(alone.box, "a.txt", "owner and team")
	alone.save(alone.box, "team")
	alone.put(alone.repo, "a.txt", "owner")
	alone.save(alone.repo, "owner")
	if v := alone.view(); v.Reason != work.ResultConflict {
		t.Fatalf("without the merge: %+v", v)
	}

	r := newResultRig(t)
	r.put(r.box, "a.txt", "team")
	r.save(r.box, "team")
	r.put(r.box, "page.html", "not committed by the team")
	r.put(r.repo, "a.txt", "owner")
	r.save(r.repo, "owner")
	r.put(r.repo, "lines.txt", "not saved by the owner")
	head := git(t, r.repo, "rev-parse", "HEAD")
	merge, word := r.mergeOwner()
	if word != "" || merge.OtherHead != head || !slices.Equal(merge.Files, []string{"a.txt"}) || !slices.Equal(merge.Unresolved, merge.Files) {
		t.Fatalf("the merge: %+v, %q", merge, word)
	}
	if text := readText(t, r.box, "a.txt"); !strings.Contains(text, "team") || !strings.Contains(text, "owner") || !strings.HasPrefix(readText(t, r.box, "lines.txt"), "1\n") {
		t.Fatalf("the copy does not hold both versions: %q", text)
	}
	v := r.view()
	if v.State != work.ResultBlocked || v.Reason != work.ResultCopyUnfinished || !slices.Equal(v.Paths, []string{"a.txt"}) || v.CanApply {
		t.Fatalf("an unfinished merge: %+v", v)
	}
	if s := r.apply(v.Version); s.Reason != work.ResultCopyUnfinished || r.read("a.txt") != "owner" {
		t.Fatalf("an unfinished merge was transferred: %+v", s)
	}
	tip := git(t, r.box, "rev-parse", "HEAD")
	if again, word := r.mergeOwner(); word != "" || again.OtherHead != head || !slices.Equal(again.Files, merge.Files) || git(t, r.box, "rev-parse", "HEAD") != tip {
		t.Fatalf("the repeat: %+v, %q", again, word)
	}
	r.put(r.box, "a.txt", "owner and team")
	if v = r.view(); v.State != work.ResultReady || !v.CanApply {
		t.Fatalf("after the decision: %+v", v)
	}
	if s := r.apply(v.Version); s.Reason != "" || r.read("a.txt") != "owner and team" || r.read("page.html") != "not committed by the team" || r.read("lines.txt") != "not saved by the owner" {
		t.Fatalf("the transfer: %+v", s)
	}
}

// TestAReturnIsNoReasonToLoseTheWorkOfTheTeam: the owner took the result back and changed the same line. By its history alone git would take the
// files of the team out of the copy.
func TestAReturnIsNoReasonToLoseTheWorkOfTheTeam(t *testing.T) {
	r := newResultRig(t)
	r.put(r.box, "a.txt", "team")
	r.put(r.box, "new.txt", "team")
	r.save(r.box, "team")
	r.apply(r.view().Version)
	if s := r.giveBack(r.view().Version); s.Reason != "" {
		t.Fatalf("the return: %+v", s)
	}
	r.put(r.repo, "a.txt", "owner")
	r.save(r.repo, "owner")
	if v := r.view(); v.Reason != work.ResultConflict {
		t.Fatalf("before the merge: %+v", v)
	}
	if merge, word := r.mergeOwner(); word != "" || !slices.Equal(merge.Files, []string{"a.txt"}) || readText(t, r.box, "new.txt") != "team" {
		t.Fatalf("the merge: %+v, %q, new.txt %q", merge, word, readText(t, r.box, "new.txt"))
	}
	r.put(r.box, "a.txt", "owner and team")
	r.save(r.box, "decided")
	if s := r.apply(r.view().Version); s.Reason != "" || r.read("a.txt") != "owner and team" || r.read("new.txt") != "team" {
		t.Fatalf("the transfer: %+v", s)
	}
	if s := r.giveBack(r.view().Version); s.Reason != "" || r.read("a.txt") != "owner" || r.read("new.txt") != "<none>" {
		t.Fatalf("the second return: %+v", s)
	}
	if v := r.view(); v.State != work.ResultReturned || !v.CanApply {
		t.Fatalf("after the second return: %+v", v)
	}
}

// TestAnUnfinishedOperationOfTheOwnerIsLeftAlone: during a rebase the folder stands on a version the owner has not finished.
func TestAnUnfinishedOperationOfTheOwnerIsLeftAlone(t *testing.T) {
	r := newResultRig(t)
	r.put(r.box, "a.txt", "team")
	r.save(r.box, "team")
	tip := git(t, r.box, "rev-parse", "HEAD")
	git(t, r.repo, "branch", "topic")
	r.put(r.repo, "a.txt", "owner")
	r.save(r.repo, "owner")
	git(t, r.repo, "checkout", "-q", "topic")
	r.put(r.repo, "a.txt", "topic")
	r.save(r.repo, "topic")
	cmd := gitCommand(t, r.repo, "rebase", "main")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("the rebase did not stop: %s", out)
	}
	if merge, word := r.mergeOwner(); word != work.ResultOperationOpen || merge.OtherHead != "" || git(t, r.box, "rev-parse", "HEAD") != tip {
		t.Fatalf("during a rebase: %+v, %q", merge, word)
	}
}
