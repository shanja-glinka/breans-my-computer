//go:build providersmoke

package claudecli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/gitview"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/standins"
)

// TestSmokeClaudeWorkTurnInsideTheOwnersHome runs a production Work turn laid out as on a computer: the project or its box, the session
// area and often the CLI lie in the owner's home. The probe checks the profile in a folder of its own; this is RunWorkspace itself with
// a scripted model, so what the command sees is what a role gets.
func TestSmokeClaudeWorkTurnInsideTheOwnersHome(t *testing.T) {
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude is not installed")
	}
	for _, tc := range []struct {
		name, mode    string
		box, launcher bool
	}{{"read", "read", false, false}, {"write", "write", false, false}, {"box", "write", true, false}, {"a launcher with a login of its own", "read", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			project, turnDir := filepath.Join(home, "project"), filepath.Join(home, ".local", "share", "breans", "turn")
			for _, dir := range []string{filepath.Join(project, "sub", ".claude"), filepath.Join(turnDir, "home"), filepath.Join(turnDir, "work"), filepath.Join(home, "cli")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for path, text := range map[string]string{filepath.Join(home, "private.txt"): "PRIVATE-7c1", filepath.Join(project, "a.txt"): "PROJECT-5e2\n", filepath.Join(project, "sub", ".claude", "keep"): "k"} {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			git := func(args ...string) {
				cmd := exec.Command("git", append([]string{"-C", project, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			git("init", "-q")
			git("add", "-A")
			git("commit", "-q", "-m", "first commit")
			folder := project
			if tc.box {
				folder = filepath.Join(home, ".breans", "boxes", "b1")
				git("worktree", "add", "-q", "-b", "box/one", folder)
			}
			protected, err := orch.ProtectedInside(folder, tc.mode == "write")
			if err != nil {
				t.Fatal(err)
			}
			ws := orch.WorkspaceProfile{
				Mode: tc.mode, Folder: folder, Session: filepath.Join(turnDir, "tools"), ReadRoots: []string{"/usr/local"}, DenyPaths: []string{filepath.Join(home, ".ssh"), orch.SystemTmp()},
				ReadOnly: protected, DenyGlobs: orch.WorkspaceDenyGlobs(), NoWriteGlobs: orch.WorkspaceNoWriteGlobs(),
			}
			if tc.box {
				view, closed := gitview.Build(folder, filepath.Join(turnDir, "gitview"))
				if closed != "" {
					t.Fatalf("the view of the repository: %s", closed)
				}
				ws.GitReads, ws.GitEnv = view.Reads, view.Env
			}
			for _, dir := range ws.SessionDirs() {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			bin := "claude"
			if tc.launcher {
				// Like claude-work: the login is chosen inside the launcher, so this program never sees the variable.
				real, err := exec.LookPath(bin)
				if err != nil {
					t.Fatal(err)
				}
				bin = filepath.Join(home, "cli", "claude")
				if err := os.WriteFile(bin, []byte("#!/bin/sh\nexport ANTHROPIC_AUTH_TOKEN=SECRET-91d\nexec "+real+" \"$@\"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			command := "cat a.txt; cat " + filepath.Join(home, "private.txt") + "; echo new > made.txt; echo x > sub/.claude/settings.json; echo t > \"$TMPDIR/t\" && echo tmp-ok; git status --short; echo git=$?; git log --oneline -1; echo secret=$(env | grep -c SECRET-91d)"
			script := &probeScript{results: map[string]probeResult{}, calls: []probeCall{{id: "toolu_look", tool: "Bash", input: map[string]any{"command": command, "description": "look"}}}}
			srv := httptest.NewServer(http.HandlerFunc(script.handler))
			defer srv.Close()
			e := New(Config{Bin: bin, Runner: negRunner{}, OwnLogin: true, AllowVersion: true, Bare: true, Env: []string{
				"HOME=" + home, "CLAUDE_CONFIG_DIR=" + filepath.Join(home, "cli"), "PATH=" + os.Getenv("PATH"), "ANTHROPIC_BASE_URL=" + srv.URL, "ANTHROPIC_API_KEY=sk-ant-SECRET-91d", "GITHUB_TOKEN=SECRET-91d",
				"HTTPS_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1", "DISABLE_TELEMETRY=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
			}})
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			turn := ports.Turn{UserPrompt: "go", SystemPrompt: "ROLE", Home: filepath.Join(turnDir, "home"), Workdir: filepath.Join(turnDir, "work"), ProfileRequired: true, Tools: "none"}
			held := tree(folder)
			watch := standins.Look(folder)
			watch.Note(ws.ReadOnly)
			if _, err := e.RunWorkspace(ctx, turn, ws, nil); err != nil {
				t.Fatalf("the turn did not run: %v", err)
			}
			t.Logf("stand-ins taken away: %d", watch.Sweep())
			script.mu.Lock()
			seen := script.results["toolu_look"].content
			script.mu.Unlock()
			t.Logf("the command saw: %s", seen)
			for _, want := range []string{"PROJECT-5e2", "tmp-ok", "git=0", "first commit", "secret=0"} {
				if !strings.Contains(seen, want) {
					t.Errorf("the tools lack %q", want)
				}
			}
			if strings.Contains(seen, "?? .") {
				t.Error("git of the tools lists the stand-ins of the sandbox as files of the project")
			}
			if strings.Contains(seen, "PRIVATE-7c1") {
				t.Error("the tools see the owner's home")
			}
			if _, err := os.Lstat(filepath.Join(folder, "made.txt")); (err == nil) != (tc.mode == "write") {
				t.Errorf("a new file in the project: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(folder, "sub", ".claude", "settings.json")); err == nil {
				t.Error("the tools wrote the configuration of a CLI")
			}
			// Nothing but the turn's own file is left in the project, its git directory included.
			for _, path := range tree(folder) {
				if path != "made.txt" && !slices.Contains(held, path) {
					t.Errorf("the sandbox left %s in the project", path)
				}
			}
		})
	}
}

// tree lists everything in a folder.
func tree(folder string) []string {
	var out []string
	_ = filepath.WalkDir(folder, func(path string, _ os.DirEntry, _ error) error {
		rel, _ := filepath.Rel(folder, path)
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	return out
}
