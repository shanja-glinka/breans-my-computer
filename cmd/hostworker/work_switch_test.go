package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBreansWorkOnIsTheCommandOfTheRelease (IMPL-119): the choice from the site is written by breans.sh itself, so its folder, text and mode are
// those of `breans work on`; a home without a computer is an error and leaves no file.
func TestBreansWorkOnIsTheCommandOfTheRelease(t *testing.T) {
	home := t.TempDir()
	script, err := os.ReadFile(filepath.Join("..", "..", "release", "breans.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "current"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "current", "breans.sh"), script, 0o644); err != nil {
		t.Fatal(err)
	}
	choice := filepath.Join(home, "computer", "work")
	if err := breansWorkOn(t.Context(), home); err == nil {
		t.Fatal("a home without a computer was accepted")
	}
	if err := os.Mkdir(filepath.Join(home, "computer"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(choice, []byte("off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if on, changed, err := breansWorkChoice(home); err != nil || on || changed.IsZero() {
		t.Fatalf("the choice before: %v %v %v", on, changed, err)
	}
	if err := breansWorkOn(t.Context(), home); err != nil {
		t.Fatal(err)
	}
	if on, _, err := breansWorkChoice(home); err != nil || !on {
		t.Fatalf("the choice after: %v %v", on, err)
	}
	raw, err := os.ReadFile(choice)
	info, serr := os.Stat(choice)
	if err != nil || serr != nil || string(raw) != "on\n" || info.Mode().Perm() != 0o600 {
		t.Fatalf("the choice is %q, %v %v %v", raw, info, err, serr)
	}
}
