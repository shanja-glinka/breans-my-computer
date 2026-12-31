package standins

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// entry is a file with its content and mode, or a directory when content is nil.
type entry struct {
	path    string
	content *string
	mode    os.FileMode
}

func file(path, content string, mode os.FileMode) entry { return entry{path, &content, mode} }
func dir(path string) entry                             { return entry{path: path} }

func put(t *testing.T, folder string, entries ...entry) {
	t.Helper()
	for _, e := range entries {
		at := filepath.Join(folder, e.path)
		if e.content == nil {
			if err := os.MkdirAll(at, 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(*e.content), e.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(at, e.mode); err != nil {
			t.Fatal(err)
		}
	}
}

func left(t *testing.T, folder string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(folder, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if rel, _ := filepath.Rel(folder, path); rel != "." {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(out)
	return out
}

// watch is what the start of a turn does. No process of the computer is asked: a list of them that is empty.
func watch(t *testing.T, folder string, protected ...string) *Folder {
	t.Helper()
	f := Look(folder)
	f.proc = t.TempDir()
	f.Note(protected)
	return f
}

func TestSweepTakesTheStandInsAndNothingElse(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	put(t, folder, dir(".git/objects/info"), file(".git/config", "[core]\n", 0o600), file("a.txt", "a", 0o600), file("kept-empty", "", 0o444), dir(".vscode"), dir("tools"))
	before := left(t, folder)
	f := watch(t, folder, filepath.Join(folder, "tools", "githooks"), filepath.Join(folder, ".git", "worktrees", "w1", "config.worktree"), "/etc/passwd")
	// What the sandbox leaves, a place of the profile of this very turn among it.
	put(t, folder, file(".gitmodules", "", 0o444), file(".mcp.json", "", 0o444), file(".claude/settings.json", "", 0o444), file(".claude/agents", "", 0o444), dir(".claude/.cc-writes"),
		file(".git/config.lock", "", 0o444), file(".git/config.worktree", "", 0o600), file(".git/objects/info/alternates", "", 0o644), dir(".git/branches"),
		dir(".git/info/.claude-sandbox-noreplace"), dir(".git/lfs/tmp/.claude-sandbox-noreplace"), file("tools/githooks", "", 0o444))
	// What the agent made: an empty file, a directory, a read-only file with a content, empty read-only copies at the top and below.
	made := []entry{file("pkg/__init__.py", "", 0o600), dir("out"), file("LICENSE", "text", 0o444), file("empty.txt", "", 0o600), file("pkg/locked", "", 0o444), file("py.typed", "", 0o444)}
	put(t, folder, made...)
	if n := f.Sweep(); n == 0 {
		t.Fatal("nothing was removed")
	}
	want := slices.Concat(before, []string{"pkg", "pkg/__init__.py", "out", "LICENSE", "empty.txt", "pkg/locked", "py.typed"})
	slices.Sort(want)
	if got := left(t, folder); !slices.Equal(got, want) {
		t.Fatalf("the folder holds\n%v\nwant\n%v", got, want)
	}
}

// A program stopped in the middle of a turn leaves stand-ins behind; the next turn takes them away. An empty .git would pass for a repository.
func TestSweepTakesTheStandInsOfAnEarlierRun(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	put(t, folder, file(".git/HEAD", "ref: refs/heads/main\n", 0o600), file(".git/config.lock", "", 0o444), file(".bashrc", "", 0o444))
	watch(t, folder).Sweep()
	if got := left(t, folder); !slices.Equal(got, []string{".git", ".git/HEAD"}) {
		t.Fatalf("left: %v", got)
	}
	folder = t.TempDir()
	put(t, folder, dir(".git"), dir(".idea"))
	watch(t, folder).Sweep()
	if got := left(t, folder); !slices.Equal(got, []string{".idea"}) {
		t.Fatalf("left without a repository: %v", got)
	}
}

// Codex lays its places over a project that has no repository too, and its files only their owner may write. One that is killed in the
// middle of a command leaves them, and a later Codex takes them for files of the project.
func TestSweepTakesTheStandInsOfCodex(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	put(t, folder, file("a.txt", "a", 0o600), dir("tools"))
	laid := []entry{dir(".git"), dir(".agents"), dir(".aws"), dir(".codex"), file(".breans", "", 0o600), file(".envrc", "", 0o600), file(".vscode", "", 0o600)}
	for _, when := range []string{"in the turn", "before it"} {
		var f *Folder
		if when == "in the turn" {
			f = watch(t, folder, "tools/githooks")
		}
		put(t, folder, laid...)
		if f == nil {
			f = watch(t, folder)
			put(t, folder, dir(".agents"), dir(".aws"), dir(".codex"))
		} else {
			// The profile of the turn closes it, so whatever mode the empty file has, no command made it.
			put(t, folder, file("tools/githooks", "", 0o640))
		}
		// An empty file the agent itself can make at a place Codex does not close.
		put(t, folder, file(".mcp.json", "", 0o600))
		f.Sweep()
		want := []string{".mcp.json", "a.txt", "tools"}
		if when == "before it" {
			want = []string{".agents", ".aws", ".codex", ".mcp.json", "a.txt", "tools"} // empty directories of an earlier run may be the owner's
		}
		if got := left(t, folder); !slices.Equal(got, want) {
			t.Fatalf("%s: left %v", when, got)
		}
	}
}

// A directory with something in it is somebody's, whatever its name.
func TestSweepKeepsAFilledDirectoryAndFollowsNoLink(t *testing.T) {
	t.Parallel()
	folder, outside := t.TempDir(), t.TempDir()
	put(t, outside, file("settings.json", "", 0o444))
	f := watch(t, folder)
	put(t, folder, file("node_modules/x/index.js", "1", 0o600), file(".vscode/tasks.json", "{}", 0o600))
	if err := os.Symlink(outside, filepath.Join(folder, ".claude")); err != nil {
		t.Fatal(err)
	}
	f.Sweep()
	if got := left(t, folder); !slices.Equal(got, []string{".claude", ".vscode", ".vscode/tasks.json", "node_modules", "node_modules/x", "node_modules/x/index.js"}) {
		t.Fatalf("left: %v", got)
	}
	if got := left(t, outside); !slices.Equal(got, []string{"settings.json"}) {
		t.Fatalf("outside: %v", got)
	}
}

// Another directory put in the place of the folder while the turn runs is somebody's too.
func TestSweepStaysInTheFolderItLookedAt(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	folder, moved := filepath.Join(parent, "app"), filepath.Join(parent, "app-old")
	put(t, folder, file("a.txt", "a", 0o600))
	f := watch(t, folder)
	put(t, folder, file(".gitmodules", "", 0o444))
	if err := os.Rename(folder, moved); err != nil {
		t.Fatal(err)
	}
	put(t, folder, file(".gitmodules", "", 0o444), dir(".idea"))
	f.Sweep()
	if got := left(t, folder); !slices.Equal(got, []string{".gitmodules", ".idea"}) {
		t.Errorf("the other project lost files: %v", got)
	}
	if got := left(t, moved); !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("the folder of the turn holds %v", got)
	}
	if n := watch(t, filepath.Join(parent, "gone")).Sweep(); n != 0 {
		t.Errorf("a folder that is not there: %d", n)
	}
}

// A command that still runs in a sandbox keeps its places: without the name the mount would go too, and the command could write there. What
// it does not hold goes.
func TestSweepLeavesThePlacesOfARunningSandbox(t *testing.T) {
	t.Parallel()
	folder := filepath.Join(t.TempDir(), "my project")
	put(t, folder, file("a.txt", "a", 0o600))
	f := watch(t, folder)
	mounted := func(place string) string {
		return "812 790 0:45 / " + strings.ReplaceAll(filepath.Join(folder, place), " ", `\040`) + " ro,relatime - ext4 /dev/sda1 rw\n"
	}
	put(t, f.proc, file("4242/mountinfo", "a short line\n"+mounted("a.txt")+mounted(".claude/settings.json"), 0o600))
	put(t, folder, file(".mcp.json", "", 0o444), file(".claude/settings.json", "", 0o444), file(".claude/agents", "", 0o444))
	if n := f.Sweep(); n != 2 {
		t.Errorf("%d places went", n)
	}
	if got := left(t, folder); !slices.Equal(got, []string{".claude", ".claude/settings.json", "a.txt"}) {
		t.Errorf("left: %v", got)
	}
}

// The git of the tools is told of the places that are absent and closed for writing, by name.
func TestIgnoreNamesOnlyThePlacesOfTheSandbox(t *testing.T) {
	t.Parallel()
	folder, area := t.TempDir(), t.TempDir()
	put(t, folder, file(".vscode/settings.json", "{}", 0o600), file(".mcp.json", "", 0o444), file(".gitmodules", "", 0o600), dir("sub"))
	names := []string{filepath.Join(folder, ".vscode"), filepath.Join(folder, ".envrc"), filepath.Join(folder, "sub", "odd [1]*"), filepath.Join(folder, ".git", "hooks"), "/etc/hosts", ".mcp.json", ".gitmodules", ".claude/settings.json"}
	for range 2 { // a task has its area for many turns
		if err := Ignore(folder, area, names); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filepath.Join(area, "home", ".config", "git", "ignore"))
	if want := "/.envrc\n/sub/odd\\ \\[1]\\*\n/.mcp.json\n/.claude/settings.json\n"; err != nil || string(got) != want {
		t.Fatalf("the list is\n%s\nwant\n%s (%v)", got, want, err)
	}
}

// The tools write their area. A link they left there in one turn must not lead this program to a file of the owner in the next one.
func TestIgnoreWritesNothingOutsideTheAreaOfTheTools(t *testing.T) {
	t.Parallel()
	for _, link := range []string{"home", "home/.config", "home/.config/git", "home/.config/git/ignore"} {
		folder, area, owner := t.TempDir(), t.TempDir(), t.TempDir()
		target := owner
		if strings.HasSuffix(link, "ignore") {
			target = filepath.Join(owner, ".bashrc")
		}
		put(t, owner, file(".bashrc", "alias ll='ls -l'\n", 0o600))
		put(t, area, dir(filepath.Dir(link)))
		if err := os.Symlink(target, filepath.Join(area, link)); err != nil {
			t.Fatal(err)
		}
		err := Ignore(folder, area, []string{".envrc"})
		if got := left(t, owner); !slices.Equal(got, []string{".bashrc"}) {
			t.Errorf("%s: files of the owner %v (%v)", link, got, err)
		}
		if raw, _ := os.ReadFile(filepath.Join(owner, ".bashrc")); string(raw) != "alias ll='ls -l'\n" {
			t.Errorf("%s: a file of the owner was changed", link)
		}
	}
}
