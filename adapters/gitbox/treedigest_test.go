package gitbox_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
)

// TestTreeDigestFixesTheVersionOfTheTree is the version half of T18 (IMPL-072 A6.3): the digest of a tree nobody touched stays,
// any change of a tracked or an untracked file gives another one, the same content gives the same one again, an ignored file (a
// cache, a dependency) is no part of the version, and nothing is committed to fix it.
func TestTreeDigestFixesTheVersionOfTheTree(t *testing.T) {
	g, _, box := resourceRig(t)
	ctx := t.Context()
	digest := func() string {
		t.Helper()
		d, err := g.TreeDigest(ctx, box)
		if err != nil || len(d) != 64 {
			t.Fatalf("digest = %q, %v", d, err)
		}
		return d
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(box, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(box, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	head := git(t, box, "rev-parse", "HEAD")
	clean := digest()
	if again := digest(); again != clean {
		t.Fatalf("an untouched tree changed its digest: %s, %s", clean, again)
	}
	write("a.txt", "changed")
	changed := digest()
	if changed == clean {
		t.Fatal("a change of a tracked file kept the digest")
	}
	write("a.txt", "changed again")
	if digest() == changed {
		t.Fatal("another content of the same changed file kept the digest")
	}
	write("a.txt", "a")
	if digest() != clean {
		t.Fatal("the content of the commit back in place gave another digest")
	}
	write("node_modules/dep/index.js", "cache")
	if digest() != clean {
		t.Fatal("an ignored file became part of the version")
	}
	write("new.txt", "new")
	if digest() == clean {
		t.Fatal("an untracked file is not part of the version")
	}
	if now := git(t, box, "rev-parse", "HEAD"); now != head {
		t.Fatalf("fixing the version moved HEAD from %s to %s", head, now)
	}
	if _, err := g.TreeDigest(ctx, t.TempDir()); !errors.Is(err, gitbox.ErrNotTree) {
		t.Fatalf("a directory outside git = %v", err)
	}
}

// TestTreeWitnessSeesATreeWrittenBackToItsVersion is T18 (IMPL-072 A6.3): a file written from A to B and back to A gives the digest
// of A again, but not the witness of A, so a check that ran while the tree changed is never taken as a check of A.
func TestTreeWitnessSeesATreeWrittenBackToItsVersion(t *testing.T) {
	g, _, box := resourceRig(t)
	ctx := t.Context()
	path := filepath.Join(box, "a.txt")
	before, err := g.TreeDigest(ctx, box)
	if err != nil {
		t.Fatal(err)
	}
	witness, err := g.TreeWitness(ctx, box)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := g.TreeWitness(ctx, box); again != witness {
		t.Fatal("an untouched tree changed its witness")
	}
	for _, text := range []string{"b", "a"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	after, err := g.TreeDigest(ctx, box)
	if err != nil || after != before {
		t.Fatalf("the content of A back in place: digest %s, want %s (%v)", after, before, err)
	}
	if now, _ := g.TreeWitness(ctx, box); now == witness {
		t.Fatal("A then B then A kept the witness of A")
	}
}

// TestTreeWitnessKeepsToWhatGitDoesNotIgnore is T18 (IMPL-072 A6.3): the witness holds the files git does not ignore and no line of a
// directory, so neither its size and times nor the entries git ignores move it. An ignored file created and removed again in the root, in a subdirectory or in an ignored
// directory gives the same witness, so a check that writes a log every run is not stale every run; a new file that git does not ignore
// gives another one, and so does a file created and kept. The stated limit: such a file created and removed again between the two
// moments is seen by neither, and the witness stays; the digest, which holds every file there is at its moment, stays as well.
func TestTreeWitnessKeepsToWhatGitDoesNotIgnore(t *testing.T) {
	g, _, box := resourceRig(t)
	ctx := t.Context()
	witness := func() string {
		t.Helper()
		w, err := g.TreeWitness(ctx, box)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	if err := os.MkdirAll(filepath.Join(box, "empty", "deeper"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(box, "node_modules", "dep"), 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := g.TreeDigest(ctx, box)
	if err != nil {
		t.Fatal(err)
	}
	for name, churn := range map[string]func(){
		"a file in an empty directory": func() {
			path := filepath.Join(box, "empty", "deeper", "transient.txt")
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
		"a file": func() {
			path := filepath.Join(box, "transient.txt")
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
		"a directory": func() {
			path := filepath.Join(box, "transient")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
	} {
		w := witness()
		time.Sleep(10 * time.Millisecond) // a time of the file system that moves, even where it is coarse
		churn()
		if witness() != w {
			t.Fatalf("%s created and removed between two witnesses moved the witness (the stated limit is that it does not)", name)
		}
		if after, err := g.TreeDigest(ctx, box); err != nil || after != before {
			t.Fatalf("%s that came and went changed the version: %s, %v", name, after, err)
		}
	}
	// An ignored file in a directory of the tree comes and goes: the witness is the same.
	if err := os.MkdirAll(filepath.Join(box, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	w0 := witness()
	for _, rel := range []string{".env", filepath.Join("sub", ".env"), filepath.Join("node_modules", "top.js")} {
		path := filepath.Join(box, rel)
		time.Sleep(10 * time.Millisecond)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if witness() != w0 {
			t.Fatalf("an ignored %s created in a directory of the tree moved the witness", rel)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if witness() != w0 {
			t.Fatalf("an ignored %s removed from a directory of the tree moved the witness", rel)
		}
	}
	// A file git does not ignore, once it is there, moves the witness, in the root and in a subdirectory, and removing it moves it back.
	for _, rel := range []string{"new.txt", filepath.Join("sub", "new.txt")} {
		path := filepath.Join(box, rel)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if witness() == w0 {
			t.Fatalf("a new file %s that git does not ignore kept the witness", rel)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if witness() != w0 {
			t.Fatalf("the witness did not return when %s was removed", rel)
		}
	}
	w := witness()
	if err := os.WriteFile(filepath.Join(box, "node_modules", "dep", "cache.js"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if witness() != w {
		t.Fatal("a write inside an ignored directory moved the witness")
	}
}

// TestADigestRefusesATreeWithASubmodule (IMPL-072 A6.3): neither the digest nor the witness follows the content of a submodule, so a
// tree with a submodule has no version to fix, at its pinned commit as well as at another one.
func TestADigestRefusesATreeWithASubmodule(t *testing.T) {
	g, _, box := resourceRig(t)
	ctx := t.Context()
	sub := filepath.Join(box, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, sub, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(sub, "s.txt"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, sub, "add", ".")
	git(t, sub, "commit", "-q", "-m", "one")
	git(t, box, "add", "sub")
	git(t, box, "commit", "-q", "-m", "pin the submodule")
	if _, err := g.TreeDigest(ctx, box); !errors.Is(err, gitbox.ErrSubmodule) {
		t.Fatalf("a submodule at its pinned commit = %v", err)
	}
	if _, err := g.TreeWitness(ctx, box); !errors.Is(err, gitbox.ErrSubmodule) {
		t.Fatalf("the witness of a tree with a submodule = %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "s.txt"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, sub, "commit", "-q", "-am", "two")
	if _, err := g.TreeDigest(ctx, box); !errors.Is(err, gitbox.ErrSubmodule) {
		t.Fatalf("a submodule at another commit = %v", err)
	}
}
