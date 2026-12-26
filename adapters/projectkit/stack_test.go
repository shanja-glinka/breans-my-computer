package projectkit

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
)

func putStackFile(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

// standing is a kit with the programs of bin whose guard has just answered.
func standing(bin string) *Kit {
	return &Kit{Env: []string{"PATH=" + bin}, probeUntil: time.Now().Add(time.Hour)}
}

func TestStackUsesTheSameCommandsAsScript(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for _, name := range []string{npm, pnpm, yarn, golang, "python3"} {
		putStackFile(t, bin, name, "")
	}
	k := standing(bin)
	putStackFile(t, root, "requirements-dev.txt", "")
	putStackFile(t, root, "manage.py", "")
	putStackFile(t, root, manifest, `{"packageManager":"yarn@1","scripts":{"prepare":"x","-hidden":"x","test":false}}`)
	putStackFile(t, root, yarnLock, "")
	putStackFile(t, root, pnpmLock, "")
	putStackFile(t, root, "web/package.json", `{"scripts":{"check":"x"}}`)
	putStackFile(t, root, "server/go.mod", "module fixture\n")
	putStackFile(t, root, "testdata/Cargo.toml", "")
	putStackFile(t, root, "web/nested/composer.json", "")
	got := k.InspectStack(root)
	if got == nil || !slices.Equal(got.Names, []string{"django", "go", "node", "python"}) || !slices.Equal(got.Runs, []string{"go", "python", "yarn"}) {
		t.Fatalf("stack: %+v", got)
	}
	for _, req := range []struct{ dir, name, manager string }{
		{"web", "check", yarn}, {"server", "vet", golang}, {".", "prepare", ""}, {".", "-hidden", ""}, {".", "test", "python3"},
	} {
		cmd, err := k.script(t.Context(), projectjobs.Request{Folder: root, Dir: req.dir, Script: req.name})
		if req.manager == "" {
			if err == nil {
				t.Fatalf("script %s unexpectedly runs: %v", req.name, cmd.argv)
			}
			continue
		}
		if err != nil || len(cmd.argv) == 0 || filepath.Base(cmd.argv[0]) != req.manager {
			t.Fatalf("script %s: %v, %v", req.name, cmd.argv, err)
		}
	}

	putStackFile(t, root, "server/package.json", `{"scripts":{"test":"x","build":"x","vet":"x"}}`)
	got = k.InspectStack(root)
	if !slices.Equal(got.Runs, []string{"go", "python", "yarn"}) {
		t.Fatalf("the commands of Go that package scripts shadow still run by their full names: %+v", got)
	}
	if cmd, err := k.script(t.Context(), projectjobs.Request{Folder: root, Dir: "server", Script: "go:test"}); err != nil || filepath.Base(cmd.argv[0]) != golang {
		t.Fatalf("%v %v", cmd.argv, err)
	}
}

func TestStackFollowsNoLinks(t *testing.T) {
	t.Parallel()
	root, other, k := t.TempDir(), t.TempDir(), standing(t.TempDir())
	putStackFile(t, root, "private.json", `{"scripts":{"check":"private"}}`)
	putStackFile(t, other, "go.mod", "")
	for name, target := range map[string]string{
		manifest: filepath.Join(root, "private.json"), "linked": other, goMod: filepath.Join(other, "go.mod"),
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	got := k.InspectStack(root)
	if got == nil || len(got.Names) != 0 || len(got.Runs) != 0 {
		t.Fatalf("a link supplied a project marker or runner: %+v", got)
	}
	if got := k.InspectStack(filepath.Join(root, "linked")); got != nil {
		t.Fatalf("a linked root supplied a stack: %+v", got)
	}

	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	if _, err := readStackFile(dir, manifest); err == nil {
		t.Fatal("the manifest opener followed a link inside the project")
	}
}

func openedStack(t *testing.T, folder string) (dir *os.File, entries []os.DirEntry) {
	t.Helper()
	dir, err := os.Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	entries, err = dir.ReadDir(-1)
	if err != nil {
		t.Fatal(err)
	}
	return dir, entries
}
