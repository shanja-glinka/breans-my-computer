package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

// TestTheInstalledProgramIsProtectedFromWorkFolders (IMPL-067 B5c, Sol r2 Assignment): a work core that runs from a version
// directory of the installed program refuses that program's home, a version directory and a link to the home as a work
// folder, also when the program is installed outside the standard place; a work core outside an installation adds nothing.
func TestTheInstalledProgramIsProtectedFromWorkFolders(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "BreansPersonal")
	version := filepath.Join(program, "versions", "0123456789ab-5")
	if err := os.MkdirAll(version, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(version, "workcore"), []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "program-link")
	if err := os.Symlink(program, link); err != nil {
		t.Fatal(err)
	}
	// The executable is named through the current link, as the host may start it; the real path decides.
	if err := os.Symlink(filepath.Join("versions", "0123456789ab-5"), filepath.Join(program, "current")); err != nil {
		t.Fatal(err)
	}
	exe := func() (string, error) { return filepath.Join(program, "current", "workcore"), nil }
	if got := programHomeOf(exe); got != program {
		t.Fatalf("programHomeOf = %q, want %q", got, program)
	}
	if got := programHomeOf(func() (string, error) { return filepath.Join(root, "bin", "workcore"), nil }); got != "" {
		t.Fatalf("a work core outside an installation protects %q", got)
	}
	if got := programHomeOf(func() (string, error) { return "", errors.New("no executable") }); got != "" {
		t.Fatalf("an unknown executable protects %q", got)
	}

	pol := policyFor(filepath.Join(root, "home"), config.WorkCoreConfig{}, os.Getuid())
	pol.SystemRoots = nil
	pol.Protected = append(pol.Protected, programHomeOf(exe))
	for what, folder := range map[string]string{"the program's home": program, "a version directory": version, "a link to the home": link} {
		_, err := workruntime.CheckFolder(folder, pol, nil)
		var refusal *workruntime.FolderError
		if !errors.As(err, &refusal) || refusal.Reason != workruntime.FolderProtected {
			t.Errorf("%s: %v, want the refusal %q", what, err, workruntime.FolderProtected)
		}
	}
}
