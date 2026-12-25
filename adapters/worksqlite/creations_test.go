package worksqlite_test

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
)

// TestCreationMemoLifecycle checks the memo of a creation attempt: it is absent first, begins open, is replaced only by a
// newer attempt, and a closed attempt is never reopened.
func TestCreationMemoLifecycle(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if _, known, err := store.CreationMemo(ctx, workID); err != nil || known {
		t.Fatalf("empty store: known=%v err=%v", known, err)
	}
	if begun, err := store.BeginCreation(ctx, workID, 1, "rev-1", false); err != nil || !begun {
		t.Fatalf("begin 1: begun=%v err=%v", begun, err)
	}
	memo, known, err := store.CreationMemo(ctx, workID)
	if err != nil || !known || memo != (ports.CreationMemo{Attempt: 1, Revision: "rev-1", State: ports.CreationOpen}) {
		t.Fatalf("memo = %+v known=%v err=%v", memo, known, err)
	}
	if attempt, open, err := store.CreationAttempt(ctx, workID); err != nil || !open || attempt != 1 {
		t.Fatalf("open attempt = %d %v %v", attempt, open, err)
	}
	if begun, err := store.BeginCreation(ctx, workID, 1, "rev-1", true); err != nil || begun {
		t.Fatalf("the same attempt began again: begun=%v err=%v", begun, err)
	}
	if err := store.AbandonCreation(ctx, workID, 1); err != nil {
		t.Fatal(err)
	}
	if _, open, _ := store.CreationAttempt(ctx, workID); open {
		t.Fatal("an abandoned attempt is still open")
	}
	if begun, _ := store.BeginCreation(ctx, workID, 1, "rev-1", false); begun {
		t.Fatal("an abandoned attempt was reopened")
	}
	if begun, err := store.BeginCreation(ctx, workID, 2, "rev-1", true); err != nil || !begun {
		t.Fatalf("begin 2: begun=%v err=%v", begun, err)
	}
	if memo, _, _ := store.CreationMemo(ctx, workID); memo != (ports.CreationMemo{Attempt: 2, Revision: "rev-1", State: ports.CreationOpen, Direct: true}) {
		t.Fatalf("memo after the new attempt = %+v", memo)
	}
}

// TestCreationMemoIgnoresLateCalls checks that a call about an older attempt, or about a closed one, changes nothing.
func TestCreationMemoIgnoresLateCalls(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if _, err := store.BeginCreation(ctx, workID, 2, "rev-1", false); err != nil {
		t.Fatal(err)
	}
	if begun, _ := store.BeginCreation(ctx, workID, 1, "rev-0", false); begun {
		t.Fatal("an older attempt replaced the memo")
	}
	if err := store.AbandonCreation(ctx, workID, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisteredCreation(ctx, workID, 2); err != nil {
		t.Fatal(err)
	}
	if err := store.AbandonCreation(ctx, workID, 2); err != nil {
		t.Fatal(err)
	}
	memo, _, _ := store.CreationMemo(ctx, workID)
	if memo.State != ports.CreationRegistered || memo.Attempt != 2 {
		t.Fatalf("memo = %+v, want attempt 2 registered", memo)
	}
	if _, open, _ := store.CreationAttempt(ctx, workID); open {
		t.Fatal("a registered attempt is still open")
	}
}

// TestCreationMemoSurvivesReopenAndKeepsTheWork checks that the memo lives in the data directory, and that marking an
// attempt abandoned deletes nothing: the registered work is still there.
func TestCreationMemoSurvivesReopenAndKeepsTheWork(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	if _, err := store.BeginCreation(ctx, workID, 3, "rev-1", false); err != nil {
		t.Fatal(err)
	}
	if err := store.AbandonCreation(ctx, workID, 3); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	memo, known, err := store.CreationMemo(ctx, workID)
	if err != nil || !known || memo.State != ports.CreationAbandoned || memo.Attempt != 3 {
		t.Fatalf("memo after reopen = %+v known=%v err=%v", memo, known, err)
	}
	if _, err := store.Load(ctx, workID); err != nil {
		t.Fatalf("the abandoned work is gone: %v", err)
	}
}

// TestCreationMemoRejectsMalformedBegin checks that a memo needs a work, an attempt and a revision.
func TestCreationMemoRejectsMalformedBegin(t *testing.T) {
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	for _, c := range []struct {
		work, rev string
		attempt   int64
	}{{"", "r", 1}, {workID, "", 1}, {workID, "r", 0}} {
		if _, err := store.BeginCreation(context.Background(), c.work, c.attempt, c.rev, false); err == nil {
			t.Fatalf("begin %+v was accepted", c)
		}
	}
}

// TestFolderChosenBeforeTheWorkExistsSurvivesARestart checks R3-5b on the store: the folder of a work id that is not
// registered is kept in the data directory, and a later mode none leaves no path.
func TestFolderChosenBeforeTheWorkExistsSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	if err := store.SetFolder(ctx, "w-new", "/work/proj", "read"); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	path, mode, found, err := store.Folder(ctx, "w-new")
	if err != nil || !found || path != "/work/proj" || mode != "read" {
		t.Fatalf("folder after restart = %q %q %v %v", path, mode, found, err)
	}
	if _, err := store.Load(ctx, "w-new"); err == nil {
		t.Fatal("setting a folder registered a work")
	}
	if others, _ := store.OtherFolders(ctx, "somebody"); len(others) != 0 {
		t.Fatalf("the folder of an unregistered work is listed as another one: %v", others)
	}
}

// TestChooseFolderNeverReplacesTheFolderOfARegisteredWork checks the atomic choose: it stores the folder of an
// unregistered work, replaces its own earlier choice, and changes nothing for a registered work, which keeps the folder
// of its registration.
func TestChooseFolderNeverReplacesTheFolderOfARegisteredWork(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if stored, err := store.ChooseFolder(ctx, "w-new", "/work/a", "read"); err != nil || !stored {
		t.Fatalf("first choice: stored=%v err=%v", stored, err)
	}
	if stored, err := store.ChooseFolder(ctx, "w-new", "/work/b", "write"); err != nil || !stored {
		t.Fatalf("second choice: stored=%v err=%v", stored, err)
	}
	if path, mode, _, _ := store.Folder(ctx, "w-new"); path != "/work/b" || mode != "write" {
		t.Fatalf("folder = %q %q", path, mode)
	}
	registerSample(t, store)
	if err := store.SetFolder(ctx, workID, "/work/reg", "write"); err != nil {
		t.Fatal(err)
	}
	if stored, err := store.ChooseFolder(ctx, workID, "/work/other", "read"); err != nil || stored {
		t.Fatalf("registered work: stored=%v err=%v", stored, err)
	}
	if stored, err := store.ChooseFolder(ctx, "w-none", "/work/c", "read"); err != nil || !stored {
		t.Fatal("a work with no row and no registration was refused")
	}
	if path, mode, _, _ := store.Folder(ctx, workID); path != "/work/reg" || mode != "write" {
		t.Fatalf("the folder of the registered work changed: %q %q", path, mode)
	}
	for _, bad := range [][3]string{{"", "/p", "read"}, {"w", "", "read"}, {"w", "/p", "none"}, {"w", "/p", "rw"}} {
		if _, err := store.ChooseFolder(ctx, bad[0], bad[1], bad[2]); err == nil {
			t.Fatalf("choice %v accepted", bad)
		}
	}
}
