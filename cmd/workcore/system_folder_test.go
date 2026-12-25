package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// systemFolder makes a fresh folder directly in the system temporary directory (/tmp, which is /private/tmp on macOS).
func systemFolder(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wcsys")
	if err != nil {
		t.Skipf("no folder in /tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// TestRegisterRefusesAFolderInASystemDirectoryAtOnce checks that the work core refuses a folder under the system
// temporary directory when it is registered, by the fixed reason system_directory and without naming the path, so the
// host never gets a work whose folder it will refuse at every turn. The folder of the owner's home passes.
func TestRegisterRefusesAFolderInASystemDirectoryAtOnce(t *testing.T) {
	rig := startCoreWith(t, staticAssembly{}, true, orch.SystemDirectories())
	spellings := map[string]string{"/tmp": systemFolder(t)}
	if resolved, err := filepath.EvalSymlinks(spellings["/tmp"]); err == nil && resolved != spellings["/tmp"] {
		spellings["real path"] = resolved
	}
	for name, ws := range spellings {
		id := "w-sys-" + strings.ReplaceAll(name, " ", "-")
		code, stdout, stderr := runCLI(t, "register", "--assembly", "asm-1", "--work", id, "--owner", "owner", "--workspace", ws)
		resp := answerOf(t, stdout)
		if code != exitRefused || resp.Error == nil || resp.Error.Code != workapi.CodeWorkspaceUnusable || !strings.Contains(resp.Error.Message, workruntime.FolderSystem) {
			t.Errorf("%s: exit %d, answer %+v", name, code, resp.Error)
		}
		if out := stdout + stderr; strings.Contains(out, filepath.Base(ws)) || strings.Contains(out, rig.home) {
			t.Errorf("%s: the output names the path: %q", name, out)
		}
		if _, err := rig.store.Load(t.Context(), id); err == nil {
			t.Errorf("%s: a work was registered with a folder in a system directory", name)
		}
	}
	if _, err := os.Stat("/private/tmp"); err == nil {
		sub, err := os.MkdirTemp("/private/tmp", "wcsys")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sub) })
		if code, stdout, _ := runCLI(t, "register", "--assembly", "asm-1", "--work", "w-private", "--owner", "owner", "--workspace", sub); code != exitRefused || !strings.Contains(stdout, workruntime.FolderSystem) {
			t.Errorf("/private/tmp: exit %d, answer %q", code, stdout)
		}
	}
}

// TestRegisterAcceptsAFolderInTheHome checks the other side with the system roots replaced by the test, as every rig of
// the command does for the temporary directory it lives in: a folder in the home directory is registered.
func TestRegisterAcceptsAFolderInTheHome(t *testing.T) {
	rig := startCoreWith(t, staticAssembly{}, true, []string{"/etc"})
	if code, stdout, stderr := runCLI(t, "register", "--assembly", "asm-1", "--work", "w-home", "--owner", "owner", "--workspace", "proj"); code != exitOK {
		t.Fatalf("home folder: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, _, found, err := rig.store.Folder(t.Context(), "w-home"); err != nil || !found {
		t.Fatalf("stored folder: found %v, %v", found, err)
	}
}

// TestBothFolderChecksAgreeOnSystemDirectories compares the work core's check and the host's on a set of directories:
// whatever the work core calls a system directory, the host does too, and the reverse, so the two lists do not drift.
func TestBothFolderChecksAgreeOnSystemDirectories(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home directory: %v", err)
	}
	candidates := []string{
		"/etc", "/usr", "/usr/bin", "/bin", "/sbin", "/System", "/Library", "/Applications", "/private", "/private/tmp",
		"/private/var", "/private/etc", "/var", "/var/tmp", "/dev", "/proc", "/sys", "/boot", "/root", "/tmp", "/Volumes", "/home", "/Users",
		os.TempDir(), home, filepath.Join(home, "Documents"), t.TempDir(), systemFolder(t),
	}
	owner := os.Getuid()
	checked := 0
	for _, c := range candidates {
		resolved, err := filepath.EvalSymlinks(c)
		if err != nil {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() || strings.Count(resolved, string(filepath.Separator)) < 2 {
			// The host refuses a directory of the root itself as "too close to the root" before it looks at the list;
			// the list is compared for those in the domain test.
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			t.Skip("no owner information")
		}
		// The host judges the owner first, so it gets the owner of the directory; the home is not that of this process.
		host := hostworker.FolderRules{Home: filepath.Join(os.TempDir(), "no-such-home"), UID: int(st.Uid)}
		_, hostErr := host.Check(resolved)
		hostSystem := hostErr != nil && errors.Is(hostErr, hostworker.ErrWorkFolder) && strings.Contains(hostErr.Error(), "system")
		core := policyFor(filepath.Join(os.TempDir(), "no-such-home"), config.WorkCoreConfig{}, owner)
		_, coreErr := workruntime.CheckFolder(resolved, core, nil)
		var fe *workruntime.FolderError
		coreSystem := errors.As(coreErr, &fe) && fe.Reason == workruntime.FolderSystem
		if hostSystem != coreSystem {
			t.Errorf("%s: host says system=%v (%v), work core says system=%v (%v)", c, hostSystem, hostErr, coreSystem, coreErr)
		}
		checked++
	}
	if checked < 5 {
		t.Fatalf("only %d directories were compared", checked)
	}
}
