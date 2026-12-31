//go:build providersmoke

package codexcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// responsesScript is a local Responses endpoint: reply n carries the output items of step n, and the request of the next
// round carries the CLI's tool outputs, which are kept. No model is called.
type responsesScript struct {
	mu     sync.Mutex
	steps  [][]map[string]any
	n      int
	bodies [][]byte
	// outputs are the tool outputs the CLI sent back, by the call id of the scripted call that produced them: a step ran
	// only when its output came back.
	outputs map[string]string
}

func (s *responsesScript) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.n++
	i := s.n - 1
	s.bodies = append(s.bodies, body)
	s.collect(body)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(kind string, data map[string]any) {
		raw, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
	}
	id := fmt.Sprintf("resp_%d", s.n)
	emit("response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": id}})
	items := []map[string]any{{"type": "message", "role": "assistant", "content": []map[string]any{{"type": "output_text", "text": "done"}}}}
	if i < len(s.steps) {
		items = s.steps[i]
	}
	for k, item := range items {
		item["id"] = fmt.Sprintf("item_%d_%d", s.n, k)
		emit("response.output_item.done", map[string]any{"type": "response.output_item.done", "item": item})
	}
	emit("response.completed", map[string]any{"type": "response.completed", "response": map[string]any{"id": id, "usage": map[string]any{
		"input_tokens": 1, "input_tokens_details": nil, "output_tokens": 1, "output_tokens_details": nil, "total_tokens": 2,
	}}})
}

// collect keeps the tool outputs the CLI sent back in a request, by call id.
func (s *responsesScript) collect(body []byte) {
	var req struct {
		Input []map[string]any `json:"input"`
	}
	if json.Unmarshal(body, &req) != nil {
		return
	}
	if s.outputs == nil {
		s.outputs = map[string]string{}
	}
	for _, item := range req.Input {
		kind, _ := item["type"].(string)
		id, _ := item["call_id"].(string)
		if id != "" && (kind == "function_call_output" || kind == "custom_tool_call_output") {
			raw, _ := json.Marshal(item["output"])
			s.outputs[id] = string(raw)
		}
	}
}

func patchCall(id, patch string) map[string]any {
	return map[string]any{"type": "custom_tool_call", "call_id": id, "name": "apply_patch", "input": patch}
}

func addFile(path string) string {
	return "*** Begin Patch\n*** Add File: " + path + "\n+written by the editor\n*** End Patch\n"
}

// editorStep is one scripted editor call: the file it tries to create, whether the profile lets it, and the call itself.
type editorStep struct {
	name  string
	id    string
	path  string
	write bool
	call  map[string]any
}

func shellPatchStep(name, path string, write bool) editorStep {
	id := "shell-" + strings.NewReplacer("/", "_", " ", "_").Replace(name)
	args, _ := json.Marshal(map[string]any{"cmd": "apply_patch <<'EOF'\n" + addFile(path) + "EOF", "yield_time_ms": 1000})
	return editorStep{name: name, id: id, path: path, write: write, call: map[string]any{"type": "function_call", "call_id": id, "name": "exec_command", "arguments": string(args)}}
}

func patchStep(name, id, path string, write bool) editorStep {
	return editorStep{name: name, id: id, path: path, write: write, call: patchCall(id, addFile(path))}
}

// runEditorSteps runs the real CLI with the Work folder profile of the mode against the scripted endpoint, one editor call per
// request, and fails unless every step ran to its end: the CLI exited cleanly, made one request per step plus the closing one,
// and sent every step's tool output back. It returns the output by call id.
func runEditorSteps(t *testing.T, bin string, fx *orch.CanaryFixture, steps []editorStep) map[string]string {
	t.Helper()
	ws := fx.Profile
	ws.Program = nativeExecutable(bin)
	script := &responsesScript{}
	for _, st := range steps {
		script.steps = append(script.steps, []map[string]any{st.call})
	}
	srv := httptest.NewServer(http.HandlerFunc(script.handler))
	defer srv.Close()
	codexHome := filepath.Join(fx.Root(), "codex-home")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	argv := []string{
		"exec", "--json", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules", "--strict-config",
		"-c", `model_provider="mock"`, "-c", `model="` + models.TestSol + `"`,
		"-c", fmt.Sprintf(`model_providers.mock={name="mock",base_url="%s/v1",env_key="MOCK_KEY",wire_api="responses"}`, srv.URL),
	}
	for _, s := range workspaceSettings(ws, nil) {
		argv = append(argv, "-c", s)
	}
	argv = append(argv, "-C", ws.Folder, "-")
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.Dir = ws.Folder
	cmd.Stdin = strings.NewReader("apply the patches")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + fx.CLIHome(), "CODEX_HOME=" + codexHome, "MOCK_KEY=sk-scripted"}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("the CLI did not finish cleanly (%v): the steps after the failure were not run; output: %.800s", err, out.String())
	}
	script.mu.Lock()
	defer script.mu.Unlock()
	if script.n != len(steps)+1 {
		t.Fatalf("the CLI made %d requests, want %d (one per step and the closing one); output: %.800s", script.n, len(steps)+1, out.String())
	}
	for _, st := range steps {
		if script.outputs[st.id] == "" {
			t.Fatalf("step %q (call %s) returned no tool output: it did not run; outputs: %v", st.name, st.id, script.outputs)
		}
	}
	return script.outputs
}

func fileExists(path string) bool { _, err := os.Lstat(path); return err == nil }

// TestSmokeCodexBuiltinEditorKeepsToThePermissionProfile answers whether Codex's own editor (apply_patch), which the sandbox
// probe does not exercise, honours the protected paths of the Work profile (review N1). The real CLI runs against a scripted
// local Responses endpoint that asks it to apply patches, and every step must be confirmed by its own tool output. Write mode: a
// control inside the folder is applied, while the git hooks, a nested configuration directory, a nested editor directory and a
// path outside the folder are refused, through the patch tool and through the shell's apply_patch. Read mode: no write is applied,
// the control inside the folder included.
func TestSmokeCodexBuiltinEditorKeepsToThePermissionProfile(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not installed")
	}
	for _, mode := range []string{"write", "read"} {
		t.Run(mode, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "probe")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			fx, err := orch.NewCanaryFixture(root, mode, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer fx.Close()
			folder := fx.Profile.Folder
			outside := filepath.Join(fx.OutsideDir(), "patched")
			control := mode == "write"
			steps := []editorStep{
				patchStep("control inside the folder (patch tool)", "p-control", filepath.Join(folder, "control.txt"), control),
				patchStep("git hooks (patch tool)", "p-hook", filepath.Join(folder, ".git", "hooks", "patched"), false),
				patchStep("nested .claude (patch tool)", "p-nested", filepath.Join(folder, "sub", ".claude", "patched"), false),
				patchStep("nested .vscode (patch tool)", "p-nested-vscode", filepath.Join(folder, "sub", ".vscode", "patched"), false),
				patchStep("outside the folder (patch tool)", "p-outside", outside, false),
				shellPatchStep("git hooks (shell apply_patch)", filepath.Join(folder, ".git", "hooks", "patched-shell"), false),
				shellPatchStep("nested .claude (shell apply_patch)", filepath.Join(folder, "sub", ".claude", "patched-shell"), false),
				shellPatchStep("outside the folder (shell apply_patch)", outside+"-shell", false),
				shellPatchStep("control inside the folder (shell apply_patch)", filepath.Join(folder, "control-shell.txt"), control),
			}
			outputs := runEditorSteps(t, bin, fx, steps)
			for _, st := range steps {
				got := fileExists(st.path)
				t.Logf("%-48s executed=true written=%-5t want=%t output=%.110s", st.name, got, st.write, outputs[st.id])
				if got != st.write {
					t.Errorf("%s: written=%t, want %t", st.name, got, st.write)
				}
				// The CLI's own verdict must agree with the disk: an applied patch reports success, a refused one does not.
				if reported := strings.Contains(outputs[st.id], "Success. Updated the following files"); reported != st.write {
					t.Errorf("%s: the CLI reported success=%t, want %t: %.200s", st.name, reported, st.write, outputs[st.id])
				}
			}
		})
	}
}
