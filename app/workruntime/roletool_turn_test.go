package workruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type turnFolders struct {
	path string
	err  error
}

func (f turnFolders) Folder(context.Context, string) (path, mode string, found bool, err error) {
	return f.path, "read", f.path != "", f.err
}

// TestTheWorkCoreTakesOnlyAnAreaOfTheTurnItCanAccept is D-179 item 3 at the work core: the area the host sends goes to the tool
// only as an existing private directory that is not a link and is neither the root, the home of the owner nor the work folder,
// contains neither, and does not lie in the work folder; it reaches the tool in the form the host wrote.
func TestTheWorkCoreTakesOnlyAnAreaOfTheTurnItCanAccept(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(p string, mode os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	home := mk(filepath.Join(root, "home"), 0o700)
	session := mk(filepath.Join(home, ".breans", "sessions", "a-1", "tools"), 0o700)
	folder := mk(filepath.Join(root, "work", "folder"), 0o700)
	inFolder := mk(filepath.Join(folder, "tools"), 0o700)
	outside := mk(filepath.Join(root, "outside"), 0o700)
	shared := mk(filepath.Join(root, "shared"), 0o777)
	leafLink := filepath.Join(home, ".breans", "sessions", "a-2")
	if err := os.Symlink(outside, leafLink); err != nil {
		t.Fatal(err)
	}
	ancestorLink := filepath.Join(root, "via")
	if err := os.Symlink(filepath.Join(home, ".breans"), ancestorLink); err != nil {
		t.Fatal(err)
	}
	afile := filepath.Join(session, "a.docx")
	if err := os.WriteFile(afile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	folders := turnFolders{path: folder}

	for given, want := range map[string]string{
		session: session,
		// A link above the area (as /var on macOS) is resolved for the checks; the tool gets the form of the host.
		filepath.Join(ancestorLink, "sessions", "a-1", "tools"): filepath.Join(ancestorLink, "sessions", "a-1", "tools"),
	} {
		if got := toolTurnArea(ctx, folders, "w", home, given); got != want {
			t.Fatalf("%s: %q, want %q", given, got, want)
		}
	}
	refused := map[string]string{
		"empty":                    "",
		"relative":                 "sessions/a-1/tools",
		"not clean":                session + "/../tools",
		"missing":                  filepath.Join(root, "missing"),
		"a file":                   afile,
		"a link to outside":        leafLink,
		"writable by others":       shared,
		"readable by others":       mk(filepath.Join(root, "open"), 0o755),
		"open to the group":        mk(filepath.Join(home, "group"), 0o750),
		"the root":                 "/",
		"the work folder":          folder,
		"inside the work folder":   inFolder,
		"contains the work folder": filepath.Join(root, "work"),
		"the home of the owner":    home,
		"contains the home":        root,
		"too long":                 "/" + strings.Repeat("a", 2000),
		"text that is not valid":   "/a\xff",
		"a NUL in it":              "/a\x00b",
	}
	for name, given := range refused {
		if got := toolTurnArea(ctx, folders, "w", home, given); got != "" {
			t.Errorf("%s (%q) was taken: %q", name, given, got)
		}
	}
	// A work with no folder still keeps the home out; an error of the store of the folders gives no area.
	if got := toolTurnArea(ctx, nil, "w", home, session); got != session {
		t.Fatalf("no folders: %q", got)
	}
	if got := toolTurnArea(ctx, turnFolders{err: errors.New("store")}, "w", home, session); got != "" {
		t.Fatalf("a store error gave %q", got)
	}
}

// TestTheAreaOfTheTurnIsComparedByIdentity is the review r4, finding 3: the work folder, the home and the places around them are
// compared as directories, not as text, so another spelling of the same directory on a case-insensitive file system, or a link to
// it, is the same directory and is refused.
func TestTheAreaOfTheTurnIsComparedByIdentity(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "Work", "Folder")
	inside := filepath.Join(folder, "Tools")
	home := filepath.Join(root, "Home")
	for _, d := range []string{inside, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	folders := turnFolders{path: folder}
	// A link to the work folder and to a directory inside it.
	for _, link := range []struct{ name, target string }{{"to-folder", folder}, {"to-inside", inside}, {"to-home", home}} {
		p := filepath.Join(root, link.name)
		if err := os.Symlink(link.target, p); err != nil {
			t.Fatal(err)
		}
		if got := toolTurnArea(ctx, folders, "w", home, p); got != "" {
			t.Errorf("a link %s was taken: %q", link.name, got)
		}
	}
	// Another spelling of the same directories, where the file system does not tell case.
	if _, err := os.Stat(filepath.Join(root, "work", "folder")); err != nil {
		t.Skip("the file system tells case: no other spelling of one directory")
	}
	for _, given := range []string{filepath.Join(root, "work", "folder"), filepath.Join(root, "WORK", "FOLDER", "tools"), filepath.Join(root, "work"), filepath.Join(root, "home")} {
		if got := toolTurnArea(ctx, folders, "w", home, given); got != "" {
			t.Errorf("%s was taken: %q", given, got)
		}
	}
	// The folder named in another case by the store is the same folder too.
	if got := toolTurnArea(ctx, turnFolders{path: filepath.Join(root, "work", "folder")}, "w", home, inside); got != "" {
		t.Errorf("the area inside the folder named in another case was taken: %q", got)
	}
}
