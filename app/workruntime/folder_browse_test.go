package workruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// browseChooser is a folder store that knows the folders of the other works.
type browseChooser struct{ others []string }

func (c browseChooser) OtherFolders(context.Context, string) ([]string, error) { return c.others, nil }

func (c browseChooser) ChooseFolder(context.Context, string, string, string) (bool, error) {
	return true, nil
}

// browseHome builds a home directory with projects and a protected directory, and the policy of it.
func browseHome(t *testing.T) (string, FolderPolicy) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"Work/shop/.git", "Work/Shelf", "Work/notes", "Work/.hidden", ".ssh/keys", "Other"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"Work/shop/AGENTS.md", "Work/shop/CLAUDE.md", "Work/file.txt"} {
		if err := os.WriteFile(filepath.Join(home, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, FolderPolicy{Home: home, Protected: []string{filepath.Join(home, ".ssh")}, UID: os.Getuid()}
}

func reasonOf(err error) string {
	if fe, ok := errors.AsType[*FolderError](err); ok {
		return fe.Reason
	}
	return ""
}

func names(entries []BrowseEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name)
	}
	return out
}

// TestBrowseCompletesATypedPathLikeCd checks IMPL-070, D-127: a directory lists its child directories, a started name
// filters them without regard to case, hidden directories show only when asked for, files are never listed, and an entry
// tells whether it may be chosen and whether it is a project.
func TestBrowseCompletesATypedPathLikeCd(t *testing.T) {
	home, pol := browseHome(t)
	uc := NewBrowseFolder(browseChooser{others: []string{filepath.Join(home, "Work", "notes")}}, pol)
	ctx := context.Background()

	root, err := uc.Execute(ctx, BrowseRequest{WorkID: "w"})
	if err != nil {
		t.Fatalf("the home directory: %v", err)
	}
	if got := names(root.Entries); len(got) != 2 || got[0] != "Other" || got[1] != "Work" {
		t.Fatalf("home lists %v, want Other and Work (no .ssh)", got)
	}
	if root.Dir != home || root.Current.Reason != FolderHome {
		t.Errorf("home itself = %q %+v, want the reason %s", root.Dir, root.Current, FolderHome)
	}

	all, err := uc.Execute(ctx, BrowseRequest{WorkID: "w", Input: "~/Work/"})
	if err != nil {
		t.Fatalf("~/Work/: %v", err)
	}
	if got := names(all.Entries); len(got) != 3 || got[0] != "Shelf" || got[1] != "notes" || got[2] != "shop" {
		t.Fatalf("~/Work/ lists %v", got)
	}
	if e := all.Entries[1]; e.Reason != FolderOverlap {
		t.Errorf("the folder of another work = %+v, want %s", e, FolderOverlap)
	}
	if e := all.Entries[2]; e.Reason != "" || !e.Repo || len(e.Docs) != 2 {
		t.Errorf("the project = %+v, want a choosable repository with two instruction files", e)
	}

	started, err := uc.Execute(ctx, BrowseRequest{WorkID: "w", Input: "~/Work/sh"})
	if err != nil {
		t.Fatalf("~/Work/sh: %v", err)
	}
	if got := names(started.Entries); started.Prefix != "sh" || len(got) != 2 || got[0] != "Shelf" || got[1] != "shop" {
		t.Fatalf("~/Work/sh lists %v with the prefix %q", got, started.Prefix)
	}
	if hidden, _ := uc.Execute(ctx, BrowseRequest{WorkID: "w", Input: "Work/."}); len(hidden.Entries) != 1 || hidden.Entries[0].Name != ".hidden" {
		t.Errorf("a started hidden name lists %v", names(hidden.Entries))
	}
	if exact, _ := uc.Execute(ctx, BrowseRequest{WorkID: "w", Input: filepath.Join(home, "Work", "shop")}); exact.Dir != filepath.Join(home, "Work", "shop") || exact.Current.Reason != "" {
		t.Errorf("an existing directory without a separator = %q %+v", exact.Dir, exact.Current)
	}
}

// TestBrowseStaysInsideTheHomeAndOutOfProtectedDirectories checks that the picker cannot look around: a path outside the
// home directory, a protected directory, and a way out through "..", are refused by reason.
func TestBrowseStaysInsideTheHomeAndOutOfProtectedDirectories(t *testing.T) {
	home, pol := browseHome(t)
	uc := NewBrowseFolder(browseChooser{}, pol)
	ctx := context.Background()
	cases := map[string]string{
		"/":                              FolderOutside,
		filepath.Dir(home) + "/":         FolderOutside,
		"~/Work/../../":                  FolderOutside,
		"~/.ssh/":                        FolderProtected,
		"~/.ssh/keys/":                   FolderProtected,
		"~/missing/deeper/":              FolderNotFound,
		string([]byte{'~', '/', 0, 'x'}): FolderNotAbsolute,
	}
	for input, want := range cases {
		if _, err := uc.Execute(ctx, BrowseRequest{WorkID: "w", Input: input}); reasonOf(err) != want {
			t.Errorf("%q: %v, want %s", input, err, want)
		}
	}
	if _, err := NewBrowseFolder(browseChooser{}, FolderPolicy{HomeUnknown: true}).Execute(ctx, BrowseRequest{}); reasonOf(err) != FolderNoHome {
		t.Errorf("an unknown home: %v", err)
	}
}

// TestCreateFolderMakesOneNewDirectory checks that the picker creates one level inside the home directory, refuses an
// existing name and a name that is a path, and that the new directory may be the folder of a work.
func TestCreateFolderMakesOneNewDirectory(t *testing.T) {
	home, pol := browseHome(t)
	uc := NewCreateFolder(browseChooser{}, pol)
	ctx := context.Background()
	made, err := uc.Execute(ctx, CreateRequest{WorkID: "w", Parent: filepath.Join(home, "Work"), Name: "new-project"})
	if err != nil || made != filepath.Join(home, "Work", "new-project") {
		t.Fatalf("create = %q, %v", made, err)
	}
	if info, err := os.Stat(made); err != nil || !info.IsDir() {
		t.Fatalf("the directory was not made: %v", err)
	}
	refused := []struct{ parent, name, want string }{
		{filepath.Join(home, "Work"), "new-project", FolderExists},
		{filepath.Join(home, "Work"), "a/b", FolderBadName},
		{filepath.Join(home, "Work"), "..", FolderBadName},
		{filepath.Join(home, "Work"), " padded", FolderBadName},
		{filepath.Join(home, ".ssh"), "x", FolderProtected},
		{filepath.Dir(home), "x", FolderOutside},
		{filepath.Join(home, "missing"), "x", FolderNotFound},
	}
	for _, c := range refused {
		if _, err := uc.Execute(ctx, CreateRequest{WorkID: "w", Parent: c.parent, Name: c.name}); reasonOf(err) != c.want {
			t.Errorf("create %q in %q: %v, want %s", c.name, c.parent, err, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "x")); err == nil {
		t.Errorf("a directory was made in a protected directory")
	}
}
