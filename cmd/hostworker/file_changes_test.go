package main

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/filechange"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
)

func TestFileChangesJournalRoundTrip(t *testing.T) {
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "prices.csv")
	const before, after = "name,price\npump,100\n", "name,price\npump,110\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	identity, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("file identity unavailable")
	}
	dir := filepath.Join(t.TempDir(), "changes")
	open := func() fileChangeJournal {
		t.Helper()
		store, err := filechange.Open(dir, filechange.Options{CheckName: ownerdesk.CheckDeskFileName, Folder: func(name string) (filechange.Folder, error) {
			return filechange.Folder{Name: name, Path: root, Writable: true, Holds: func(current os.FileInfo) bool { return os.SameFile(rootInfo, current) }}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		return fileChangeJournal{store}
	}
	checkBytes := func(want string) {
		t.Helper()
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("file bytes %q, want %q; error %v", data, want, err)
		}
	}
	j := open()
	prep, err := j.Prepare(ctx, filechange.Input{
		RequestID: "request", Entries: []filechange.Entry{{Folder: "lists", Path: "prices.csv", Cells: map[string]string{"B2": "110"}}},
		Seen: []filechange.Seen{{Path: path, Device: uint64(identity.Dev), Inode: identity.Ino, SHA: sha256.Sum256([]byte(before))}},
	})
	if err != nil || prep.Change.State != filechange.Waiting {
		t.Fatalf("prepare: %v, state %s", err, prep.Change.State)
	}
	checkBytes(before)
	shown, _, _, err := j.Pending(ctx)
	if err != nil || len(shown) != 1 || shown[0].RequestID != "request" || shown[0].Files[0].Path != "prices.csv" || len(shown[0].Items) != 1 {
		t.Fatal("journal did not expose a complete relative view")
	}
	if err := j.MarkShown(ctx, prep.Change.ID); err != nil {
		t.Fatal(err)
	}
	apply := orchv1.FileChangeOrder{ID: prep.Change.ID, OrderID: uuid.NewString(), Do: orchv1.FileChangeApply}
	if got, err := j.Execute(ctx, apply); err != nil || got.State != orchv1.FileChangeApplied || !got.Files[0].Applied {
		t.Fatalf("apply: %s (%s), %v", got.State, got.Problem, err)
	}
	checkBytes(after)
	j = open()
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	shown, held, results, err := j.Pending(ctx)
	if err != nil || len(shown) != 0 || !slices.Equal(held, []string{apply.ID}) || len(results) != 1 || results[0].OrderID != apply.OrderID {
		t.Fatal("the restarted journal lost what was shown or the unsent outcome")
	}
	if err := j.MarkResults(ctx, results...); err != nil {
		t.Fatal(err)
	}
	undo := orchv1.FileChangeOrder{ID: apply.ID, OrderID: uuid.NewString(), Do: orchv1.FileChangeUndo, Items: []int{1}}
	if got, err := j.Execute(ctx, undo); err != nil || got.State != orchv1.FileChangeApplied || !slices.Equal(got.Returned, []int{1}) {
		t.Fatalf("undo: %s (%s), %v", got.State, got.Problem, err)
	}
	checkBytes(before)
	if got, err := j.Execute(ctx, apply); err != nil || got.State != orchv1.FileChangeApplied {
		t.Fatalf("replay: %s (%s), %v", got.State, got.Problem, err)
	}
	checkBytes(before)
}
