package main

import (
	"os"
	"path/filepath"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestFileScopeAttemptsCountPerTargetAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scope-restart")
	first := &fileScopeAttempts{path: path}
	target := []string{"claude", "codex"}
	if got := first.Count(target); got != 0 {
		t.Fatalf("a new file counts %d", got)
	}
	must(t, first.Record(target))
	must(t, first.Record(target))
	// A new process reads the same file.
	second := &fileScopeAttempts{path: path}
	if got := second.Count(target); got != 2 {
		t.Fatalf("count after two records = %d, want 2", got)
	}
	if got := second.Count([]string{"codex"}); got != 0 {
		t.Fatalf("another target counts %d", got)
	}
	must(t, second.Record([]string{"codex"}))
	if got := second.Count(target); got != 0 {
		t.Fatalf("a record of another target kept the old one: %d", got)
	}
	must(t, second.Record(nil))
	if got := second.Count(nil); got != 1 {
		t.Fatalf("the empty set counts %d, want 1", got)
	}
	second.Clear()
	if got := second.Count(nil); got != 0 {
		t.Fatalf("count after clear = %d", got)
	}
}

func TestFileScopeAttemptsIgnoresADamagedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scope-restart")
	if err := os.WriteFile(path, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	attempts := &fileScopeAttempts{path: path}
	if got := attempts.Count([]string{"codex"}); got != 0 {
		t.Fatalf("a damaged file counts %d", got)
	}
}

func TestFileScopeAttemptsReportsARecordThatCannotBeKept(t *testing.T) {
	// The state directory is missing, as one that cannot be written is.
	attempts := &fileScopeAttempts{path: filepath.Join(t.TempDir(), "gone", "scope-restart")}
	if err := attempts.Record([]string{"codex"}); err == nil {
		t.Fatal("a record that was not kept was reported as kept")
	}
	if got := attempts.Count([]string{"codex"}); got != 0 {
		t.Fatalf("count = %d after a failed record", got)
	}
}

func TestFileScopeAttemptsLeavesNoTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	attempts := &fileScopeAttempts{path: filepath.Join(dir, "scope-restart")}
	must(t, attempts.Record([]string{"codex"}))
	must(t, attempts.Record([]string{"codex"}))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "scope-restart" {
		t.Fatalf("state directory = %v, want only scope-restart", entries)
	}
	if got := attempts.Count([]string{"codex"}); got != 2 {
		t.Fatalf("count = %d, want 2", got)
	}
}
