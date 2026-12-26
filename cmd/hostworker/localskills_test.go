package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// A home directory that cannot be listed makes discovery incomplete, so the sync removes no skill it could not see; a readable one
// finds the config folders and is complete (IMPL-085 review F09).
func TestLocalSkillRootsReportsAnUnreadableHome(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude-work", "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	roots, complete := localSkillRoots(home, nil)()
	if !complete || !slices.Contains(roots, hostworker.LocalSkillRoot{Path: filepath.Join(home, ".claude-work", "skills"), Origin: "claude"}) ||
		!slices.Contains(roots, hostworker.LocalSkillRoot{Path: filepath.Join(home, ".agents", "skills"), Origin: "shared"}) {
		t.Fatalf("readable home: %v %v", roots, complete)
	}
	if err := os.Chmod(home, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, 0o700) })
	if _, complete := localSkillRoots(home, nil)(); complete {
		t.Fatal("an unreadable home was taken for a complete discovery")
	}
}

// A wrapper that is missing selects nothing and is complete; one that exists and cannot be read leaves its folders unknown.
func TestWrapperConfigDirsReportsAnUnreadableWrapper(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	home := t.TempDir()
	wrapper := filepath.Join(home, "claude-work")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nCLAUDE_CONFIG_DIR=\"$HOME/.claude-work\" exec claude \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if dirs, ok := wrapperConfigDirs(wrapper, home); !ok || !slices.Equal(dirs, []string{filepath.Join(home, ".claude-work")}) {
		t.Fatalf("readable wrapper: %v %v", dirs, ok)
	}
	if dirs, ok := wrapperConfigDirs(filepath.Join(home, "missing"), home); !ok || dirs != nil {
		t.Fatalf("missing wrapper: %v %v", dirs, ok)
	}
	if err := os.Chmod(wrapper, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, ok := wrapperConfigDirs(wrapper, home); ok {
		t.Fatal("an unreadable wrapper was taken as read")
	}
}
