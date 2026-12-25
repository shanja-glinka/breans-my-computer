package workruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// memChooser adds the atomic choose of the store to the folder fake: it stores the folder only while the work is not
// registered in the state store of the rig.
type memChooser struct {
	*memFolders
}

// ChooseFolder stores the folder of an unregistered work, or reports false.
func (m memChooser) ChooseFolder(ctx context.Context, workID, path, mode string) (bool, error) {
	if _, err := m.store.Load(ctx, workID); err == nil {
		return false, nil
	}
	return true, m.SetFolder(ctx, workID, path, mode)
}

// folderSetRig is a store with no work, a folder store and the policy of the rig.
func folderSetRig(t *testing.T) (*SetWorkFolder, *ShowWorkFolder, *rig, *memFolders, folderRig) {
	t.Helper()
	r := newRig()
	folders := newMemFolders()
	folders.store = r.st
	fr := newFolderRig(t)
	return NewSetWorkFolder(memChooser{folders}, r.st, fr.policy), NewShowWorkFolder(folders), r, folders, fr
}

// TestSetWorkFolderStoresTheRealPathBeforeTheWorkExists checks that a folder is stored for a work id that is not
// registered, with its real path and its mode, and that the show use case reads it back.
func TestSetWorkFolderStoresTheRealPathBeforeTheWorkExists(t *testing.T) {
	set, show, r, folders, fr := folderSetRig(t)
	ctx := context.Background()
	proj := filepath.Join(fr.home, "proj")
	link := filepath.Join(fr.root, "alias")
	if err := os.Symlink(proj, link); err != nil {
		t.Fatal(err)
	}
	got, err := set.Execute(ctx, FolderRequest{WorkID: "w-new", Path: link, Mode: workbridgev1.WorkspaceWrite})
	if err != nil || got != (FolderView{Path: proj, Mode: workbridgev1.WorkspaceWrite, Found: true}) {
		t.Fatalf("set = %+v err %v", got, err)
	}
	if folders.paths["w-new"] != proj || folders.modes["w-new"] != workbridgev1.WorkspaceWrite || len(r.st.states) != 0 {
		t.Fatalf("stored %q %q, works %d", folders.paths["w-new"], folders.modes["w-new"], len(r.st.states))
	}
	if seen, err := show.Execute(ctx, "w-new"); err != nil || seen != got {
		t.Fatalf("show = %+v err %v", seen, err)
	}
	if none, err := show.Execute(ctx, "w-other"); err != nil || none.Found {
		t.Fatalf("show of a work with no folder = %+v err %v", none, err)
	}
}

// TestSetWorkFolderRefusals checks that a folder the policy refuses, a mode other than read or write, a registered work
// and a bad id store nothing.
func TestSetWorkFolderRefusals(t *testing.T) {
	set, _, r, folders, fr := folderSetRig(t)
	ctx := context.Background()
	proj := filepath.Join(fr.home, "proj")
	cases := []struct {
		name string
		req  FolderRequest
		want string
	}{
		{"home", FolderRequest{WorkID: "w1", Path: fr.home, Mode: "read"}, FolderHome},
		{"protected", FolderRequest{WorkID: "w1", Path: filepath.Join(fr.home, ".ssh"), Mode: "read"}, FolderProtected},
		{"relative", FolderRequest{WorkID: "w1", Path: "proj", Mode: "read"}, FolderNotAbsolute},
		{"missing", FolderRequest{WorkID: "w1", Path: filepath.Join(fr.home, "nope"), Mode: "read"}, FolderNotFound},
		{"mode none", FolderRequest{WorkID: "w1", Path: proj, Mode: "none"}, FolderMode},
		{"mode unknown", FolderRequest{WorkID: "w1", Path: proj, Mode: "rw"}, FolderMode},
	}
	for _, tc := range cases {
		_, err := set.Execute(ctx, tc.req)
		if fe, ok := errors.AsType[*FolderError](err); !ok || fe.Reason != tc.want {
			t.Errorf("%s: err = %v, want folder reason %q", tc.name, err, tc.want)
		}
	}
	if _, err := set.Execute(ctx, FolderRequest{Path: proj, Mode: "read"}); err == nil {
		t.Error("an empty work id was accepted")
	}
	if len(folders.paths) != 0 {
		t.Fatalf("a refused folder was stored: %v", folders.paths)
	}
	r.register(t)
	if _, err := set.Execute(ctx, FolderRequest{WorkID: testWorkID, Path: proj, Mode: "read"}); !errors.Is(err, ErrFolderWorkRegistered) {
		t.Fatalf("registered work: err = %v", err)
	}
}

// TestSetWorkFolderRefusesTheFolderOfAnotherWork checks the overlap rule against a registered work, as a registration
// does, and that the same folder may be chosen again for the same work id.
func TestSetWorkFolderRefusesTheFolderOfAnotherWork(t *testing.T) {
	set, _, _, folders, fr := folderSetRig(t)
	ctx := context.Background()
	proj := filepath.Join(fr.home, "proj")
	folders.others["w-new"] = []string{proj}
	_, err := set.Execute(ctx, FolderRequest{WorkID: "w-new", Path: filepath.Join(proj, "sub"), Mode: "read"})
	if fe, ok := errors.AsType[*FolderError](err); !ok || fe.Reason != FolderOverlap {
		t.Fatalf("err = %v, want overlap", err)
	}
	folders.others["w-new"] = nil
	for range 2 {
		if _, err := set.Execute(ctx, FolderRequest{WorkID: "w-new", Path: proj, Mode: "read"}); err != nil {
			t.Fatalf("set again: %v", err)
		}
	}
}

// TestCreationFindsTheFolderSetBefore checks R3-5b with the use cases together: the creation of an assembly whose role
// writes in a folder fails with workspace_required, then the owner sets the folder for the work id, and the next
// attempt builds the work with it.
func TestCreationFindsTheFolderSetBefore(t *testing.T) {
	c := newCreationRig(t, developmentAssembly())
	set := NewSetWorkFolder(memChooser{c.folders}, c.st, c.fr.policy)
	if res := c.run(t, creationAttempt(1)); res.Outcome != CreationFailed || res.Code != workbridgev1.CreationFailWorkspaceRequired {
		t.Fatalf("without the folder: %+v", res)
	}
	proj := filepath.Join(c.fr.home, "proj")
	if _, err := set.Execute(context.Background(), FolderRequest{WorkID: testWorkID, Path: proj, Mode: "write"}); err != nil {
		t.Fatal(err)
	}
	if res := c.run(t, creationAttempt(2)); res.Outcome != CreationBuilt {
		t.Fatalf("with the folder: %+v", res)
	}
	if c.folders.paths[testWorkID] != proj || c.folders.modes[testWorkID] != workbridgev1.WorkspaceWrite {
		t.Fatalf("folder = %q %q", c.folders.paths[testWorkID], c.folders.modes[testWorkID])
	}
}

// TestSetWorkFolderRefusesARegisteredWorkBeforeCheckingThePath checks the order of the refusals (review F12): a registered
// work is work_registered whatever the path, even a relative one that fails its folder check, while the same path for an
// unregistered work is the folder refusal not_absolute.
func TestSetWorkFolderRefusesARegisteredWorkBeforeCheckingThePath(t *testing.T) {
	set, _, r, folders, _ := folderSetRig(t)
	ctx := context.Background()
	if _, err := set.Execute(ctx, FolderRequest{WorkID: "w-free", Path: "proj", Mode: "read"}); !isFolderReason(err, FolderNotAbsolute) {
		t.Fatalf("unregistered, relative path: err = %v, want not_absolute", err)
	}
	r.register(t)
	if _, err := set.Execute(ctx, FolderRequest{WorkID: testWorkID, Path: "proj", Mode: "read"}); !errors.Is(err, ErrFolderWorkRegistered) {
		t.Fatalf("registered, relative path: err = %v, want work_registered", err)
	}
	if len(folders.paths) != 0 {
		t.Fatalf("a refused folder was stored: %v", folders.paths)
	}
}

// isFolderReason reports whether err is a folder refusal with the reason.
func isFolderReason(err error, reason string) bool {
	fe, ok := errors.AsType[*FolderError](err)
	return ok && fe.Reason == reason
}
