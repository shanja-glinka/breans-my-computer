package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// folderOf decodes the folder a command printed.
func folderOf(t *testing.T, stdout string) workapi.FolderAnswer {
	t.Helper()
	var got workapi.FolderAnswer
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("folder answer %q: %v", stdout, err)
	}
	return got
}

// TestFolderSetAndShowKeepTheFolderBeforeTheWorkExists sets the folder of a work id that is not registered, reads it back
// through the command and the store, and checks that the creation that needs it then proceeds.
func TestFolderSetAndShowKeepTheFolderBeforeTheWorkExists(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	ctx := context.Background()
	proj := filepath.Join(rig.home, "proj")
	if code, out, errOut := runCLI(t, "folder", "show", "--work", "w-new"); code != exitOK || folderOf(t, out).Found {
		t.Fatalf("show before: exit %d, %q %q", code, out, errOut)
	}
	if code, out, errOut := runCLI(t, "folder", "set", "--work", "w-new", "--path", proj, "--mode", "write"); code != exitOK || !folderOf(t, out).Found {
		t.Fatalf("set: exit %d, %q %q", code, out, errOut)
	}
	_, out, _ := runCLI(t, "folder", "show", "--work", "w-new")
	if got := folderOf(t, out); got.Path != proj || got.Mode != "write" || !got.Found {
		t.Fatalf("show = %+v, want %q write", got, proj)
	}
	if path, mode, found, err := rig.store.Folder(ctx, "w-new"); err != nil || !found || path != proj || mode != "write" {
		t.Fatalf("store folder = %q %q %v %v", path, mode, found, err)
	}

	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	asm := staticAssembly{}
	create := workruntime.NewCreateFromRevision(asm, workruntime.NewRegisterAssembly(asm, workruntime.NewRegisterWork(rig.store), rig.store, rig.store, folderPolicy(cfg)), rig.store, nil)
	rep := &stubReporter{}
	proc := workruntime.NewProcessCreation(rig.store, rig.store, rig.store, create, workruntime.NewCreationRegistrar(&scriptedCore{}, rig.store, rig.store), rep)
	res, err := proc.Execute(ctx, ports.WorkCreation{WorkID: "w-new", Attempt: 1, AssemblyRevisionID: "asm-1"}, "owner")
	if err != nil || res.Outcome != workruntime.CreationBuilt || len(rep.failed) != 0 {
		t.Fatalf("creation with the folder: %+v err %v reported %v", res, err, rep.failed)
	}
	// Without a chosen folder the same assembly is refused.
	res, err = proc.Execute(ctx, ports.WorkCreation{WorkID: "w-bare", Attempt: 1, AssemblyRevisionID: "asm-1"}, "owner")
	if err != nil || res.Outcome != workruntime.CreationFailed || res.Code != "workspace_required" {
		t.Fatalf("creation without the folder: %+v err %v", res, err)
	}
}

// TestFolderSetRefusals checks that the folder goes through the registration check, that a refusal names a reason word and
// no path, that nothing is stored for it, and that a registered work and a bad mode are refused.
func TestFolderSetRefusals(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	ctx := context.Background()
	if code, out, errOut := runCLI(t, "folder", "set", "--work", "w-home", "--path", rig.home, "--mode", "read"); code != exitRefused ||
		!strings.Contains(errOut, workruntime.FolderHome) || strings.Contains(out+errOut, rig.home) {
		t.Fatalf("home: exit %d, %q %q", code, out, errOut)
	}
	if code, _, errOut := runCLI(t, "folder", "set", "--work", "w-rel", "--path", "proj", "--mode", "read"); code != exitRefused || !strings.Contains(errOut, workruntime.FolderNotAbsolute) {
		t.Fatalf("relative: exit %d, %q", code, errOut)
	}
	for _, id := range []string{"w-home", "w-rel"} {
		if _, _, found, _ := rig.store.Folder(ctx, id); found {
			t.Fatalf("a refused folder was stored for %q", id)
		}
	}
	if code, _, errOut := runCLI(t, "register", "--assembly", "asm-1", "--work", "w-reg", "--owner", "owner", "--workspace", "proj", "--command-id", "r1"); code != exitOK {
		t.Fatalf("register: exit %d, %q", code, errOut)
	}
	if code, _, errOut := runCLI(t, "folder", "set", "--work", "w-reg", "--path", filepath.Join(rig.home, "proj"), "--mode", "read"); code != exitRefused || !strings.Contains(errOut, workapi.CodeFolderWorkRegistered) {
		t.Fatalf("registered: exit %d, %q", code, errOut)
	}
	if code, _, errOut := runCLI(t, "folder", "set", "--work", "w-reg", "--path", "proj", "--mode", "read"); code != exitRefused || !strings.Contains(errOut, workapi.CodeFolderWorkRegistered) {
		t.Fatalf("registered, relative path: exit %d, %q", code, errOut)
	}
	for _, args := range [][]string{
		{"folder"}, {"folder", "other"}, {"folder", "set", "--work", "w"}, {"folder", "set", "--work", "w", "--path", "/x", "--mode", "none"}, {"folder", "show"},
	} {
		if code, _, _ := runCLI(t, args...); code != exitUsage {
			t.Fatalf("%v: exit %d, want usage", args, code)
		}
	}
}

// TestFolderSetRacingARegistrationNeverReplacesItsFolder runs the folder command against the registration of the same
// work id on the real store, many times with the two released together. Whichever commits first, the registered work
// keeps the folder of its registration (D-113): a folder set that lost the race is refused as work_registered.
func TestFolderSetRacingARegistrationNeverReplacesItsFolder(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	ctx := context.Background()
	chosen := filepath.Join(rig.home, "proj")
	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	asm := staticAssembly{}
	register := workruntime.NewRegisterAssembly(asm, workruntime.NewRegisterWork(rig.store), rig.store, rig.store, folderPolicy(cfg))
	set := workruntime.NewSetWorkFolder(rig.store, rig.store, folderPolicy(cfg))
	var refused, applied int
	for i := range 60 {
		id := fmt.Sprintf("w-race-%d", i)
		registered := filepath.Join(rig.home, fmt.Sprintf("reg-%d", i))
		if err := os.MkdirAll(registered, 0o755); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var setErr, regErr error
		wg.Go(func() {
			<-start
			_, setErr = set.Execute(ctx, workruntime.FolderRequest{WorkID: id, Path: chosen, Mode: "read"})
		})
		wg.Go(func() {
			<-start
			_, regErr = register.Execute(ctx, workruntime.RegisterAssemblyRequest{WorkID: id, CommandID: "r-" + id, OwnerID: "owner", Revision: "asm-1", Workspace: registered})
		})
		close(start)
		wg.Wait()
		if regErr != nil {
			t.Fatalf("%s: registration: %v", id, regErr)
		}
		switch {
		case setErr == nil:
			applied++
		case errors.Is(setErr, workruntime.ErrFolderWorkRegistered):
			refused++
		default:
			t.Fatalf("%s: folder set: %v", id, setErr)
		}
		path, mode, found, err := rig.store.Folder(ctx, id)
		if err != nil || !found || path != registered || mode != "write" {
			t.Fatalf("%s: the registered work has folder %q %q (found %v, err %v), want its registration's %q write; set err %v", id, path, mode, found, err, registered, setErr)
		}
	}
	t.Logf("folder set won %d times, was refused %d times", applied, refused)
}

// registeringChooser registers the work in the window between the check of the chosen folder and its write, which is
// the interleaving that the race can produce: OtherFolders is the last call before ChooseFolder.
type registeringChooser struct {
	*worksqlite.Store
	register func()
}

// OtherFolders lists the folders of the other works, then lets the registration land.
func (c registeringChooser) OtherFolders(ctx context.Context, workID string) ([]string, error) {
	others, err := c.Store.OtherFolders(ctx, workID)
	c.register()
	return others, err
}

// TestFolderSetLosesToARegistrationInTheWindow forces the registration into the window between the folder check and its
// write: the folder set is refused as work_registered and the folder of the registration is kept.
func TestFolderSetLosesToARegistrationInTheWindow(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	ctx := context.Background()
	registered := filepath.Join(rig.home, "reg")
	if err := os.MkdirAll(registered, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	asm := staticAssembly{}
	reg := workruntime.NewRegisterAssembly(asm, workruntime.NewRegisterWork(rig.store), rig.store, rig.store, folderPolicy(cfg))
	chooser := registeringChooser{Store: rig.store, register: func() {
		if _, err := reg.Execute(ctx, workruntime.RegisterAssemblyRequest{WorkID: "w-win", CommandID: "r1", OwnerID: "owner", Revision: "asm-1", Workspace: registered}); err != nil {
			t.Errorf("registration in the window: %v", err)
		}
	}}
	_, err = workruntime.NewSetWorkFolder(chooser, rig.store, folderPolicy(cfg)).Execute(ctx, workruntime.FolderRequest{WorkID: "w-win", Path: filepath.Join(rig.home, "proj"), Mode: "read"})
	if !errors.Is(err, workruntime.ErrFolderWorkRegistered) {
		t.Fatalf("err = %v, want work_registered", err)
	}
	if path, mode, _, _ := rig.store.Folder(ctx, "w-win"); path != registered || mode != "write" {
		t.Fatalf("folder = %q %q, want the registration's %q write", path, mode, registered)
	}
}
