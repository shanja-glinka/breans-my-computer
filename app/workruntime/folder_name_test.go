package workruntime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// folderWithName makes a directory in the rig's home whose name holds the control character, or skips the test where the disk refuses it.
func folderWithName(t *testing.T, home, name string) string {
	t.Helper()
	dir := filepath.Join(home, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Skipf("the disk does not take the name %q: %v", name, err)
	}
	return dir
}

// F10: the check of a folder refuses a name the wire refuses, with a fixed word, and stores nothing; the name of an ordinary folder passes.
func TestSetWorkFolderRefusesANameTheWireRefuses(t *testing.T) {
	set, _, _, folders, fr := folderSetRig(t)
	ctx := context.Background()
	for _, name := range []string{"a\nb", "a\u0085b", "a\x1bb", "a\x7fb", "tab\tname"} {
		dir := folderWithName(t, fr.home, name)
		_, err := set.Execute(ctx, FolderRequest{WorkID: "w-name", Path: dir, Mode: workbridgev1.WorkspaceWrite})
		if fe, ok := err.(*FolderError); !ok || fe.Reason != FolderNameInvalid { //nolint:errorlint // CheckFolder-style errors are returned as they are
			t.Errorf("%q: %v", name, err)
		}
		if _, stored := folders.paths["w-name"]; stored {
			t.Errorf("%q: the folder was stored", name)
		}
		if !workbridgev1.ValidFolderReason(FolderNameInvalid) {
			t.Fatal("name_invalid is not a fixed word")
		}
	}
	long := folderWithName(t, fr.home, strings.Repeat("n", 255))
	if _, err := set.Execute(ctx, FolderRequest{WorkID: "w-long", Path: long, Mode: workbridgev1.WorkspaceWrite}); err != nil {
		t.Fatalf("a name of 255 bytes: %v", err)
	}
	ok := filepath.Join(fr.home, "shop ")
	if err := os.MkdirAll(ok, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := set.Execute(ctx, FolderRequest{WorkID: "w-ok", Path: ok, Mode: workbridgev1.WorkspaceWrite}); err != nil {
		t.Fatalf("a name with a space at its end: %v", err)
	}
}

// F10: the system dialog picking such a folder is answered once with name_invalid and binds nothing, so the answer is not delivered
// again for ever.
func TestDialogPickOfAFolderWithAControlCharacterIsRefusedOnce(t *testing.T) {
	uc, link, _, folders, fr := folderRequestsRig(t, nil)
	dir := folderWithName(t, fr.home, "a\nb")
	uc.dialog = &fakeDialog{path: dir}
	link.queue = []workstate.FolderRequest{
		{ID: "d", WorkID: "w-new", Kind: "dialog"},
		{ID: "c", WorkID: "w-new2", Kind: "choose", Path: dir},
	}
	if _, err := uc.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	uc.Wait()
	seen := map[string]workstate.FolderAnswer{}
	for i := range 2 {
		a := link.answer(t, i)
		seen[a.ID] = a
	}
	for id, a := range seen {
		if a.Outcome != workstate.FolderRefused || a.Reason != workbridgev1.FolderReasonNameInvalid {
			t.Errorf("%s: %+v", id, a)
		}
	}
	if len(folders.paths) != 0 {
		t.Fatalf("a folder was bound: %v", folders.paths)
	}
	link.mu.Lock()
	n := len(link.answers)
	link.mu.Unlock()
	if n != 2 {
		t.Fatalf("%d answers were delivered, want one each", n)
	}
}
