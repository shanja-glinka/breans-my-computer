package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// TestReplayOfARegistrationNeverMovesTheFolder checks item 11: a command id that registered a work with one folder, sent
// again with another folder, is a conflict and leaves the first folder in place. The same request is a replay that
// leaves the folder alone too, and no receipt carries the path.
func TestReplayOfARegistrationNeverMovesTheFolder(t *testing.T) {
	uc, r, _, folders, fr := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	first := filepath.Join(fr.home, "proj")
	other := filepath.Join(fr.home, "other")
	req := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9", Workspace: first}
	if res, err := uc.Execute(ctx, req); err != nil || !res.Receipt.Applied {
		t.Fatalf("register: applied=%v err=%v", res.Receipt.Applied, err)
	}

	moved := req
	moved.Workspace = other
	if _, err := uc.Execute(ctx, moved); !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("the same command id with another folder = %v, want a fingerprint mismatch", err)
	}
	if folders.paths[testWorkID] != first {
		t.Fatalf("the folder moved to %q on a refused replay", folders.paths[testWorkID])
	}

	without := req
	without.Workspace = ""
	if _, err := uc.Execute(ctx, without); !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("the same command id without the folder = %v, want a fingerprint mismatch", err)
	}
	if folders.paths[testWorkID] != first || folders.modes[testWorkID] != workbridgev1.WorkspaceWrite {
		t.Fatalf("the folder changed to %q %q", folders.paths[testWorkID], folders.modes[testWorkID])
	}

	// A later command moves the work to another folder; the replay of the first command must not move it back.
	later := req
	later.CommandID, later.Workspace = "register-2", other
	if res, err := uc.Execute(ctx, later); err != nil || res.Receipt.Replayed {
		t.Fatalf("the later command: replayed=%v err=%v", res.Receipt.Replayed, err)
	}
	if folders.paths[testWorkID] != other {
		t.Fatalf("the later command left the folder at %q", folders.paths[testWorkID])
	}
	if res, err := uc.Execute(ctx, req); err != nil || !res.Receipt.Replayed {
		t.Fatalf("the replay of the first command: replayed=%v err=%v", res.Receipt.Replayed, err)
	}
	if folders.paths[testWorkID] != other {
		t.Fatalf("a replay of the first command moved the folder back to %q", folders.paths[testWorkID])
	}

	for key, rec := range r.st.receipts {
		raw, _ := json.Marshal(rec)
		if strings.Contains(string(raw), fr.root) {
			t.Errorf("the receipt %s names the folder path: %s", key, raw)
		}
	}
}

// TestRegisteredWorkKeepsItsFolderWhenNoPathIsGiven checks that a registration of a registered work with a new command
// id and no path leaves the stored folder as it is.
func TestRegisteredWorkKeepsItsFolderWhenNoPathIsGiven(t *testing.T) {
	uc, _, _, folders, fr := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	proj := filepath.Join(fr.home, "proj")
	if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "c1", OwnerID: "owner", Revision: "asm-9", Workspace: proj}); err != nil {
		t.Fatal(err)
	}
	if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "c2", OwnerID: "owner", Revision: "asm-9"}); err != nil {
		t.Fatal(err)
	}
	if folders.paths[testWorkID] != proj || folders.modes[testWorkID] != workbridgev1.WorkspaceWrite {
		t.Fatalf("the folder = %q %q, want it kept", folders.paths[testWorkID], folders.modes[testWorkID])
	}
}

// TestConcurrentRegistrationsOfOneFolderAcceptOne checks item 17: two registrations of different works for one folder,
// run at the same time, are not both accepted; the other one is refused as overlapping.
func TestConcurrentRegistrationsOfOneFolderAcceptOne(t *testing.T) {
	uc, r, _, folders, fr := assemblyRig(t, developmentAssembly())
	proj := filepath.Join(fr.home, "proj")
	ids := []string{"work-a", "work-b"}
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, id := range ids {
		wg.Go(func() {
			<-start
			_, errs[i] = uc.Execute(context.Background(), RegisterAssemblyRequest{
				WorkID: id, CommandID: "register-" + id, OwnerID: "owner", Revision: "asm-9", Workspace: proj,
			})
		})
	}
	close(start)
	wg.Wait()

	accepted := 0
	for i, err := range errs {
		var fe *FolderError
		switch {
		case err == nil:
			accepted++
		case errors.As(err, &fe) && fe.Reason == FolderOverlap:
		default:
			t.Errorf("registration %s: %v", ids[i], err)
		}
	}
	if accepted != 1 || len(r.st.states) != 1 {
		t.Fatalf("accepted=%d registered=%d, want exactly one", accepted, len(r.st.states))
	}
	holders := 0
	for _, p := range folders.paths {
		if p == proj {
			holders++
		}
	}
	if holders != 1 {
		t.Fatalf("%d works hold the folder", holders)
	}
}

// TestRefusedRegistrationLeavesNoFolderBehind checks that a first registration the domain refuses stores no folder, so
// the folder is free for another work.
func TestRefusedRegistrationLeavesNoFolderBehind(t *testing.T) {
	resp := developmentAssembly()
	resp.Participants = nil
	uc, r, _, folders, fr := assemblyRig(t, resp)
	proj := filepath.Join(fr.home, "proj")
	if _, err := uc.Execute(context.Background(), RegisterAssemblyRequest{WorkID: "work-a", CommandID: "c1", OwnerID: "owner", Revision: "asm-9", Workspace: proj}); err == nil {
		t.Fatal("the registration of an assembly without participants was accepted")
	}
	if folders.paths["work-a"] != "" || folders.modes["work-a"] != "" || len(r.st.states) != 0 {
		t.Fatalf("the refused registration left %q %q and %d states", folders.paths["work-a"], folders.modes["work-a"], len(r.st.states))
	}
}

// TestFolderSwappedBetweenTheCheckAndTheRegistrationIsNotKept checks item 21: a path that starts to resolve to another
// directory after the first check, before the registration is written, is refused inside the transaction. Neither the
// folder, nor the state, nor the receipt records the other directory, and the same command succeeds once the path
// resolves to the checked directory again.
func TestFolderSwappedBetweenTheCheckAndTheRegistrationIsNotKept(t *testing.T) {
	uc, r, _, folders, fr := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	proj, other := filepath.Join(fr.home, "proj"), filepath.Join(fr.home, "other")
	link := filepath.Join(fr.root, "swap")
	if err := os.Symlink(proj, link); err != nil {
		t.Fatal(err)
	}
	folders.beforeApply = func() {
		_ = os.Remove(link)
		_ = os.Symlink(other, link)
	}
	req := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9", Workspace: link}
	_, err := uc.Execute(ctx, req)
	var fe *FolderError
	if !errors.As(err, &fe) || fe.Reason != FolderChanged {
		t.Fatalf("err = %v, want the folder changed during the check", err)
	}
	if len(r.st.states) != 0 || len(r.st.receipts) != 0 || folders.paths[testWorkID] != "" || folders.modes[testWorkID] != "" {
		t.Fatalf("the swap left states=%d receipts=%d folder=%q", len(r.st.states), len(r.st.receipts), folders.paths[testWorkID])
	}

	folders.beforeApply = nil
	_ = os.Remove(link)
	if err := os.Symlink(proj, link); err != nil {
		t.Fatal(err)
	}
	if res, err := uc.Execute(ctx, req); err != nil || !res.Receipt.Applied || folders.paths[testWorkID] != proj {
		t.Fatalf("retry: applied=%v err=%v folder=%q", res.Receipt.Applied, err, folders.paths[testWorkID])
	}
}

// TestFailedFolderChangeOfARegisteredWorkLeavesNoReceipt checks item 21 for a work that is registered already: a folder
// step that fails after the transition succeeded records no receipt, so the repeat of the command runs the change
// again instead of being answered as a replay that skips it.
func TestFailedFolderChangeOfARegisteredWorkLeavesNoReceipt(t *testing.T) {
	uc, r, _, folders, fr := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	proj, other := filepath.Join(fr.home, "proj"), filepath.Join(fr.home, "other")
	if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9", Workspace: proj}); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(fr.root, "swap")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	folders.beforeApply = func() {
		_ = os.Remove(link)
		_ = os.Symlink(proj, link)
	}
	move := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-2", OwnerID: "owner", Revision: "asm-9", Workspace: link}
	if _, err := uc.Execute(ctx, move); err == nil {
		t.Fatal("the swapped folder was accepted")
	}
	if _, kept := r.st.receipts[receiptKey(testWorkID, "register-2")]; kept || folders.paths[testWorkID] != proj {
		t.Fatalf("receipt kept=%v folder=%q after the failed change", kept, folders.paths[testWorkID])
	}
	folders.beforeApply = nil
	_ = os.Remove(link)
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if res, err := uc.Execute(ctx, move); err != nil || res.Receipt.Replayed || folders.paths[testWorkID] != other {
		t.Fatalf("repeat: replayed=%v err=%v folder=%q, want the change done", res.Receipt.Replayed, err, folders.paths[testWorkID])
	}
}
