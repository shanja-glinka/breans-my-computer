package gitbox_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// gitCommand is git for a command that is expected to stop.
func gitCommand(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_EDITOR=true"}
	return cmd
}

// TestTheNextAttemptHandsOverWhatTheCutOffOneLeft (D-245): the files stay, also the ones that were staged, and both changes are recorded together.
func TestTheNextAttemptHandsOverWhatTheCutOffOneLeft(t *testing.T) {
	l := newLaneRig(t, map[string]string{"b.txt": "base\n"})
	l.put(l.child, map[string]string{"b.txt": "first attempt\n", "new.txt": "staged\n"})
	git(t, l.child, "add", "new.txt")
	if _, err := l.g.CleanProjectChildHead(t.Context(), l.parent, l.key); !errors.Is(err, workstate.ErrProjectBoxDirty) {
		t.Fatalf("the rule of a first attempt: %v", err)
	}
	head, err := l.g.ResumableChildHead(t.Context(), l.parent, l.key)
	if err != nil || head != git(t, l.child, "rev-parse", "HEAD") || readText(t, l.child, "b.txt") != "first attempt\n" || readText(t, l.child, "new.txt") != "staged\n" {
		t.Fatalf("%q, %v", head, err)
	}
	l.put(l.child, map[string]string{"second.txt": "second attempt\n"})
	if err := l.snapshot([]string{"b.txt", "new.txt"}); !errors.Is(err, workstate.ErrProjectSnapshotScope) {
		t.Fatalf("a file outside the plan: %v", err)
	}
	if err := l.snapshot([]string{"b.txt", "new.txt", "second.txt"}); err != nil {
		t.Fatal(err)
	}
	if got := git(t, l.child, "show", "--name-only", "--format=", "HEAD"); got != "b.txt\nnew.txt\nsecond.txt" || git(t, l.child, "status", "--porcelain") != "" {
		t.Fatalf("recorded: %q", got)
	}

	admin := git(t, l.child, "rev-parse", "--absolute-git-dir")
	for _, name := range []string{"index.lock", "MERGE_HEAD", "BISECT_LOG"} {
		writeFile(t, filepath.Join(admin, name), head+"\n", 0o600)
		if _, err := l.g.ResumableChildHead(t.Context(), l.parent, l.key); !errors.Is(err, workstate.ErrProjectBoxDirty) {
			t.Fatalf("with %s: %v", name, err)
		}
		must(t, os.Remove(filepath.Join(admin, name)))
	}
	git(t, l.child, "branch", "side", head)
	other := l.commit(l.child, map[string]string{"b.txt": "again\n"})
	git(t, l.child, "update-ref", "refs/heads/side", git(t, l.child, "commit-tree", git(t, l.child, "rev-parse", head+"^{tree}"), "-p", other, "-m", "side"))
	l.commit(l.child, map[string]string{"b.txt": "more\n"})
	if out, err := gitCommand(t, l.child, "rebase", "side").CombinedOutput(); err == nil {
		t.Fatalf("the rebase did not stop: %s", out)
	}
	if _, err := l.g.ResumableChildHead(t.Context(), l.parent, l.key); !errors.Is(err, workstate.ErrProjectBoxDirty) {
		t.Fatalf("during a rebase: %v", err)
	}
}

// TestTheChangesOfACutOffAttemptAreReadOnly: what is told, what is not, and that nothing of the repository runs and nothing is written.
func TestTheChangesOfACutOffAttemptAreReadOnly(t *testing.T) {
	g, _, box := resourceRig(t)
	since := time.Now().Add(-time.Hour).UnixMilli()
	if text, err := g.ChangesSince(t.Context(), box, time.Now().Add(time.Hour).UnixMilli()); err != nil || text != "" {
		t.Fatalf("nothing happened: %q, %v", text, err)
	}
	trace := filepath.Join(t.TempDir(), "ran")
	run := "sh -c 'touch " + trace + "'"
	writeFile(t, filepath.Join(box, ".gitattributes"), "*.txt diff=own\n", 0o600)
	writeFile(t, filepath.Join(box, "mine.txt"), "1\n2\n", 0o600)
	git(t, box, "add", ".")
	git(t, box, "commit", "-q", "-m", "Add prices")
	for _, kv := range [][2]string{{"core.fsmonitor", run}, {"diff.external", run}, {"diff.own.textconv", run}, {"diff.own.command", run}, {"log.showSignature", "true"}, {"gpg.program", run}} {
		git(t, box, "config", kv[0], kv[1])
	}
	_ = os.Remove(trace)
	writeFile(t, filepath.Join(box, "mine.txt"), "1\n3\n4\n", 0o600)
	must(t, os.Remove(filepath.Join(box, "a.txt")))
	writeFile(t, filepath.Join(box, "новый файл.md"), "one\ntwo", 0o600)
	writeFile(t, filepath.Join(box, "logo.png"), "\x00\x01", 0o600)
	writeFile(t, filepath.Join(box, "client.pfx"), "secret", 0o600)
	index := filepath.Join(git(t, box, "rev-parse", "--absolute-git-dir"), "index")
	before, err := os.ReadFile(index)
	must(t, err)
	_ = os.Remove(trace)
	text, err := g.ChangesSince(t.Context(), box, since)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{" Add prices\n", "- changed: mine.txt (+2 -1 lines)\n", "- deleted: a.txt (+0 -1 lines)\n", "- new: новый файл.md (2 lines)\n", "- new: logo.png (binary)\n", "- new: hidden file (1 lines)\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "client") {
		t.Errorf("a secret is named:\n%s", text)
	}
	if _, err := os.Lstat(trace); err == nil {
		t.Error("a program of the repository ran")
	}
	if after, err := os.ReadFile(index); err != nil || string(after) != string(before) {
		t.Error("the index was written")
	}
	for i := range 200 {
		writeFile(t, filepath.Join(box, fmt.Sprintf("%03d %s", i, strings.Repeat("ё", 90))), "x", 0o600)
	}
	if text, err = g.ChangesSince(t.Context(), box, since); err != nil || len(text) > 4<<10 || strings.Count(text, "\n- ") > 43 || !strings.Contains(text, "- and more: ") {
		t.Fatalf("%d bytes, %v\n%s", len(text), err, text)
	}
}
