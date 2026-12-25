package main

import (
	"os"
	"path/filepath"
	"testing"
)

// claude-work-2 chooses its sign-in by the name it is invoked by: a session of the default login starts it by its own path, never by the
// file it leads to, and a claude-work name leading to another program is not started (IMPL-087 sessions v1, F3).
func TestLookCLIKeepsTheInvokedNameOfClaudeWork(t *testing.T) {
	bin, dest := t.TempDir(), t.TempDir()
	target := filepath.Join(dest, "claude-work")
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dest, "claude")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(bin, "claude-work-2")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(bin, "claude-work-3")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if got := lookCLI("claude-work-2"); got != filepath.Join(bin, "claude-work-2") {
		t.Fatalf("lookCLI(claude-work-2) = %q, want the invoked path in %s", got, bin)
	}
	if got := lookCLI("claude-work-3"); got != "" {
		t.Fatalf("lookCLI(claude-work-3) = %q, want nothing for a claude-work name leading to another program", got)
	}
}

// A configured claude-work alias starts sessions by its name only while it leads to the launcher it led to when the program found it.
func TestClaudeAliasCheckKeepsTheCheckedTarget(t *testing.T) {
	bin, first, second := t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(dir, "claude-work"), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(bin, "claude-work-2")
	if err := os.Symlink(filepath.Join(first, "claude-work"), alias); err != nil {
		t.Fatal(err)
	}
	if claudeAliasCheck("claude", alias) != nil {
		t.Fatal("a plain claude got the alias check")
	}
	check := claudeAliasCheck("claude-work-2", alias)
	if check == nil {
		t.Fatal("no check for a claude-work alias")
	}
	if _, err := check(); err != nil {
		t.Fatalf("unchanged alias: %v", err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(second, "claude-work"), alias); err != nil {
		t.Fatal(err)
	}
	if _, err := check(); err == nil {
		t.Fatal("the alias leads to another launcher and still starts")
	}
}
