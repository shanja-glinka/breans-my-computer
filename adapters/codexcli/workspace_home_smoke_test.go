//go:build providersmoke

package codexcli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/standins"
)

// TestSmokeCodexWorkTurnInsideTheOwnersHome runs a production Work turn laid out as on a computer: the folder, the session area, the
// private CODEX_HOME and often the CLI itself lie in the owner's home, and the turn closes that home by name. The probe runs
// `codex sandbox`; this is `codex exec` with the adapter's own argv, so what the model's command sees is what a role gets.
func TestSmokeCodexWorkTurnInsideTheOwnersHome(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not installed")
	}
	for _, mode := range []string{"read", "write"} {
		t.Run(mode, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			folder, turnDir := filepath.Join(home, "project"), filepath.Join(home, ".local", "share", "breans", "turn")
			for _, dir := range []string{filepath.Join(home, ".codex"), filepath.Join(folder, "sub", ".claude"), filepath.Join(turnDir, "home"), filepath.Join(turnDir, "work"), filepath.Join(turnDir, "tools")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for path, text := range map[string]string{
				filepath.Join(home, ".codex", "auth.json"): "{}", filepath.Join(home, "private.txt"): "PRIVATE-7c1", filepath.Join(folder, "a.txt"): "PROJECT-5e2",
			} {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			protected, err := orch.ProtectedInside(folder, mode == "write")
			if err != nil {
				t.Fatal(err)
			}
			ws := orch.WorkspaceProfile{
				Mode: mode, Folder: folder, Session: filepath.Join(turnDir, "tools"), ReadRoots: roots(), DenyPaths: []string{filepath.Join(home, ".ssh"), orch.SystemTmp()},
				ReadOnly: protected, DenyGlobs: orch.WorkspaceDenyGlobs(), NoWriteGlobs: orch.WorkspaceNoWriteGlobs(),
			}
			for _, dir := range ws.SessionDirs() {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			args, _ := json.Marshal(map[string]any{"cmd": "cat a.txt; cat " + filepath.Join(home, "private.txt") + "; ls -A " + home + "; echo new > made.txt; echo x > sub/.claude/settings.json; echo t > \"$TMPDIR/t\" && echo tmp-ok", "yield_time_ms": 30000})
			script := &responsesScript{steps: [][]map[string]any{{{"type": "function_call", "call_id": "look", "name": "exec_command", "arguments": string(args)}}}}
			srv := httptest.NewServer(http.HandlerFunc(script.handler))
			defer srv.Close()
			runner := &productionRunner{bin: bin, endpoint: srv.URL}
			e := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, AllowVersion: true})
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			turn := ports.Turn{UserPrompt: "go", SystemPrompt: "ROLE", Home: filepath.Join(turnDir, "home"), Workdir: filepath.Join(turnDir, "work"), ProfileRequired: true, Tools: "none"}
			watch := standins.Look(folder)
			watch.Note(ws.ReadOnly)
			if _, err := e.RunWorkspace(ctx, turn, ws, nil); err != nil {
				t.Fatalf("the turn did not run: %v", err)
			}
			t.Logf("stand-ins taken away: %d", watch.Sweep())
			script.mu.Lock()
			seen := script.outputs["look"]
			script.mu.Unlock()
			t.Logf("the command saw: %s", seen)
			if !strings.Contains(seen, "PROJECT-5e2") || !strings.Contains(seen, "tmp-ok") {
				t.Error("the tools cannot work in the project")
			}
			if strings.Contains(seen, "PRIVATE-7c1") || strings.Contains(seen, "private.txt\\n") {
				t.Error("the tools see the owner's home")
			}
			if made := fileExists(filepath.Join(folder, "made.txt")); made != (mode == "write") {
				t.Errorf("a new file in the project: %t", made)
			}
			if fileExists(filepath.Join(folder, "sub", ".claude", "settings.json")) {
				t.Error("the tools wrote the configuration of a CLI")
			}
			entries, _ := os.ReadDir(folder)
			for _, entry := range entries {
				if name := entry.Name(); name != "a.txt" && name != "sub" && name != "made.txt" {
					info, _ := entry.Info()
					t.Errorf("the sandbox left %s %s %d in the project", info.Mode(), name, info.Size())
				}
			}
		})
	}
}
