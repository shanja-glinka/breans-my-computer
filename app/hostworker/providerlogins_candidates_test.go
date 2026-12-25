package hostworker

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
)

// plSalt is the salt the candidate tests derive IDs with.
const plSalt = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// plHome makes a canonical home directory with the PATH directory ~/.local/bin under it. The directories on the way are set to
// mode 0755, whatever the umask of the test process.
func plHome(t *testing.T) (home, bin string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin = filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(home, ".local"), bin} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return home, bin
}

// plFile writes a small shell script at path with the mode given.
func plFile(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'claude 1.0.0'\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// plFolder makes a configuration folder under home that holds marker, a private file.
func plFolder(t *testing.T, dir, marker string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, marker), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// plKeys returns the executor|kind|label keys of the candidates.
func plKeys(cands []Candidate) map[string]bool {
	out := map[string]bool{}
	for _, c := range cands {
		out[c.Executor+"|"+string(c.Kind)+"|"+c.Label] = true
	}
	return out
}

// The scan offers commands only: a configuration folder has no executor of its own, so it is not offered (IMPL-087 F06).
func TestScanFindsCommandsAsCandidates(t *testing.T) {
	home, bin := plHome(t)
	plFile(t, filepath.Join(bin, "claude-work"), 0o755)
	plFile(t, filepath.Join(bin, "codex-work"), 0o755)
	plFile(t, filepath.Join(bin, "codex-workshop"), 0o755)
	plFile(t, filepath.Join(bin, "claude-worker"), 0o755)
	if err := os.Symlink("claude-work", filepath.Join(bin, "claude-work-2")); err != nil {
		t.Fatal(err)
	}
	plFolder(t, filepath.Join(home, ".codex-work"), "auth.json")
	plFolder(t, filepath.Join(home, ".claude-work"), ".credentials.json")
	got := scanCandidates(home, []string{bin}, os.Getuid(), plSalt)
	want := map[string]bool{
		"claude|command|claude-work":   true,
		"claude|command|claude-work-2": true,
		"codex|command|codex-work":     true,
	}
	keys := plKeys(got)
	for k := range want {
		if !keys[k] {
			t.Errorf("candidate %s not found; got %v", k, keys)
		}
	}
	if len(got) != len(want) {
		t.Errorf("candidates = %d, want %d: %v", len(got), len(want), keys)
	}
	for _, c := range got {
		if !providerlogins.ValidID(c.ID) {
			t.Errorf("candidate ID %q is not 32 lowercase hexadecimal digits", c.ID)
		}
	}
}

func TestGroupWritablePathDirectoryIsSkipped(t *testing.T) {
	home, bin := plHome(t)
	plFile(t, filepath.Join(bin, "claude-work"), 0o755)
	plFolder(t, filepath.Join(home, ".codex-work"), "auth.json")
	if err := os.Chmod(bin, 0o775); err != nil {
		t.Fatal(err)
	}
	keys := plKeys(scanCandidates(home, []string{bin}, os.Getuid(), plSalt))
	if keys["claude|command|claude-work"] {
		t.Error("a command in a group-writable directory was offered")
	}
	if keys["codex|folder|.codex-work"] {
		t.Error("a configuration folder was offered as an account")
	}
}

func TestGroupWritableTargetIsSkipped(t *testing.T) {
	home, bin := plHome(t)
	plFile(t, filepath.Join(bin, "claude-work"), 0o775)
	if err := os.Symlink("claude-work", filepath.Join(bin, "claude-work-2")); err != nil {
		t.Fatal(err)
	}
	plFile(t, filepath.Join(bin, "codex-work"), 0o755)
	keys := plKeys(scanCandidates(home, []string{bin}, os.Getuid(), plSalt))
	if keys["claude|command|claude-work"] || keys["claude|command|claude-work-2"] {
		t.Errorf("a link to a group-writable target was offered: %v", keys)
	}
	if !keys["codex|command|codex-work"] {
		t.Error("an unrelated command was lost")
	}
}

func TestLinkToTargetOutsideHomeIsSkipped(t *testing.T) {
	home, bin := plHome(t)
	outside := filepath.Join(t.TempDir(), "claude")
	plFile(t, outside, 0o755)
	if err := os.Symlink(outside, filepath.Join(bin, "claude-work-2")); err != nil {
		t.Fatal(err)
	}
	if keys := plKeys(scanCandidates(home, []string{bin}, os.Getuid(), plSalt)); keys["claude|command|claude-work-2"] {
		t.Error("a link to a file outside the home directory was offered")
	}
}

func TestGroupWritableAncestorSkipsEverythingBelowIt(t *testing.T) {
	home, bin := plHome(t)
	plFile(t, filepath.Join(bin, "claude-work"), 0o755)
	if err := os.Chmod(filepath.Join(home, ".local"), 0o777); err != nil {
		t.Fatal(err)
	}
	if keys := plKeys(scanCandidates(home, []string{bin}, os.Getuid(), plSalt)); keys["claude|command|claude-work"] {
		t.Error("a command below a group-writable directory was offered")
	}
}

func TestAnotherOwnerSkipsEverything(t *testing.T) {
	home, bin := plHome(t)
	plFile(t, filepath.Join(bin, "claude-work"), 0o755)
	plFolder(t, filepath.Join(home, ".codex-work"), "auth.json")
	if got := scanCandidates(home, []string{bin}, os.Getuid()+1, plSalt); len(got) != 0 {
		t.Errorf("candidates of another owner = %d, want none", len(got))
	}
}

func TestPathOutsideHomeIsIgnored(t *testing.T) {
	home, _ := plHome(t)
	if got := scanCandidates(home, []string{"/usr/bin", "relative/bin"}, os.Getuid(), plSalt); len(got) != 0 {
		t.Errorf("candidates from directories outside home = %d, want none", len(got))
	}
}

func TestCandidateIDIsStableAndBoundToSalt(t *testing.T) {
	id := candidateID(plSalt, "/home/x/.local/bin/claude-work")
	if id != candidateID(plSalt, "/home/x/.local/bin/claude-work") {
		t.Error("the same path gives another identifier")
	}
	if id == candidateID("ff"+plSalt[2:], "/home/x/.local/bin/claude-work") {
		t.Error("the identifier does not depend on the salt of the host")
	}
	if !regexp.MustCompile("^[0-9a-f]{32}$").MatchString(id) || strings.Contains(id, "claude") {
		t.Errorf("identifier %q reveals or misshapes the path", id)
	}
}

func TestInspectPathAcceptsAnyNameOfTheOwnerHome(t *testing.T) {
	home, bin := plHome(t)
	plFile(t, filepath.Join(bin, "my-claude"), 0o755)
	plFile(t, filepath.Join(bin, "my claude"), 0o755)
	plFolder(t, filepath.Join(home, ".codex-team"), "auth.json")
	r, err := OpenLoginRegistry(LoginRegistryConfig{Root: t.TempDir(), Home: home, UID: os.Getuid(), Path: []string{bin}})
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := r.InspectPath("claude", filepath.Join(bin, "my-claude"))
	if err != nil || cmd.Kind != providerlogins.KindCommand || cmd.Label != "my-claude" {
		t.Fatalf("command by path = %+v, %v", cmd, err)
	}
	if _, err := r.InspectPath("claude", filepath.Join(bin, "my claude")); err == nil {
		t.Error("a file name that is no login label was accepted")
	}
	if folder, err := r.InspectPath("codex", filepath.Join(home, ".codex-team")); !errors.Is(err, errFolderLogin) {
		t.Fatalf("folder by path = %+v, %v; want the refusal of a folder account", folder, err)
	}
	if _, err := r.InspectPath("gemini", filepath.Join(bin, "my-claude")); err == nil {
		t.Error("an executor without login kinds was accepted")
	}
}
