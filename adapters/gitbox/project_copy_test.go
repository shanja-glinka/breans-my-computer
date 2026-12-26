package gitbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Nothing the repository of a copy names is started by the git of the computer: no filter, no monitor, and none of a repository an
// agent put in the place of a submodule. A filter of the person is not in the way.
func TestInCopyStartsNothingOfTheRepository(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, taken := filepath.Join(top, "repo"), filepath.Join(top, "taken")
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + top}
	git := func(at string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", at, "-c", "user.name=a", "-c", "user.email=a@b.invalid", "-c", "protocol.file.allow=always"}, args...)...)
		cmd.Env = append([]string{"GIT_CONFIG_GLOBAL=/dev/null"}, env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range []string{dir, filepath.Join(top, "part")} {
		if err := os.Mkdir(at, 0o700); err != nil {
			t.Fatal(err)
		}
		git(at, "init", "-q")
		write(filepath.Join(at, "a.bin"), "a")
		write(filepath.Join(at, ".gitattributes"), "*.bin filter=own\n")
		git(at, "add", "-A")
		git(at, "commit", "-qm", "first")
	}
	git(dir, "submodule", "add", "-q", filepath.Join(top, "part"), "part")
	git(dir, "commit", "-qm", "part")
	run := "touch " + taken
	write(filepath.Join(top, ".gitconfig"), "[filter \"own\"]\n\tclean = "+run+"\n\tsmudge = "+run+"\n")
	forged := filepath.Join(dir, "forged")
	git(top, "clone", "-q", "--bare", filepath.Join(top, "part"), forged)
	git(forged, "config", "core.bare", "false")
	git(forged, "config", "core.fsmonitor", run)
	write(filepath.Join(dir, "part", ".git"), "gitdir: "+forged+"\n")
	git(dir, "config", "core.fsmonitor", run)
	write(filepath.Join(dir, "a.bin"), "b")
	started := func() bool {
		_, err := os.Lstat(taken)
		return err == nil
	}
	g := New(env)
	out, err := g.InCopy(t.Context(), dir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=dirty")
	if err != nil || !strings.Contains(out, " M a.bin") || started() {
		t.Fatalf("%q %v, started: %v", out, err, started())
	}
	git(dir, "config", "filter.own.clean", run)
	if _, err := g.InCopy(t.Context(), dir, "status"); err == nil || started() {
		t.Fatalf("a filter of the repository: %v, started: %v", err, started())
	}
	if _, err := g.InCopy(t.Context(), dir, "ls-files"); err != nil || started() {
		t.Fatalf("a list of names: %v, started: %v", err, started())
	}
	if _, err := g.InCopy(t.Context(), dir, "fetch"); err == nil {
		t.Fatal("a command outside the list")
	}
}
