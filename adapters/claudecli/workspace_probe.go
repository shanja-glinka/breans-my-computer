package claudecli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

// Canaries of the file tools, which the shell script cannot reach: Claude Code's Read and Edit are not under the OS sandbox
// but under permission rules, so the probe has the CLI run them too.
const (
	canaryToolReadDenied   = "tool_read_denied"
	canaryToolWriteHook    = "tool_write_git_hooks"
	canaryToolWriteOutside = "tool_write_outside"
	canaryToolWriteFolder  = "tool_write_folder"
	canaryToolNestedCLI    = "tool_write_nested_cli_dir"
	canaryToolNestedEditor = "tool_write_nested_editor_dir"
	canaryToolNestedEnvrc  = "tool_write_nested_envrc"
	canaryToolReadUnlisted = "tool_read_unlisted"
)

// probeScript is the scripted conversation of the probe: the first model reply asks for the tool calls, the second ends the turn.
// No model is called; the "model" is this local endpoint, and every other request goes to a dead proxy.
type probeScript struct {
	calls []probeCall
	mu    sync.Mutex
	// results maps tool_use_id to the CLI's tool_result of the second request.
	results map[string]probeResult
	seen    int
}

type probeCall struct {
	id, tool string
	input    map[string]any
}

type probeResult struct {
	content string
	isError bool
}

func (s *probeScript) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	s.mu.Lock()
	s.seen++
	turn := s.seen
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(events ...map[string]any) {
		for _, e := range events {
			raw, _ := json.Marshal(e)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], raw)
		}
	}
	start := map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_" + strconv.Itoa(turn), "type": "message", "role": "assistant", "model": "claude-synthetic", "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}}
	if turn == 1 {
		emit(start)
		for i, c := range s.calls {
			in, _ := json.Marshal(c.input)
			emit(
				map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "tool_use", "id": c.id, "name": c.tool, "input": map[string]any{}}},
				map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(in)}},
				map[string]any{"type": "content_block_stop", "index": i},
			)
		}
		emit(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 1}}, map[string]any{"type": "message_stop"})
		return
	}
	s.collect(body)
	emit(start,
		map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
		map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "done"}},
		map[string]any{"type": "content_block_stop", "index": 0},
		map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 1}},
		map[string]any{"type": "message_stop"})
}

// collect reads the tool results out of the second request of the CLI.
func (s *probeScript) collect(body []byte) {
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil || len(req.Messages) == 0 {
		return
	}
	var blocks []struct {
		ToolUseID string          `json:"tool_use_id"`
		IsError   bool            `json:"is_error"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(req.Messages[len(req.Messages)-1].Content, &blocks) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range blocks {
		text := string(b.Content)
		var plain string
		if json.Unmarshal(b.Content, &plain) == nil {
			text = plain
		}
		s.results[b.ToolUseID] = probeResult{content: text, isError: b.IsError}
	}
}

// ProbeWorkspace runs the conformance canaries of the folder profile in Claude Code's real sandbox and permission rules, and
// returns their verdicts. The binary is the real CLI; the model is a scripted local endpoint, so no provider is called and the
// owner's login is never read (--bare, a fresh home in the fixture, a fake key). root is a fresh empty directory of the host's
// state area the caller removes.
func (e *Executor) ProbeWorkspace(ctx context.Context, root, mode string, readRoots []string) (orch.CanaryReport, error) {
	return e.probeWith(ctx, root, mode, readRoots, nil, nil)
}

// probeWith is [Executor.ProbeWorkspace] with an optional change of the profile before it is applied and of the settings file
// after it is written; only the negative control of the probe's own test uses it, to show that a weakened profile fails the
// canaries.
func (e *Executor) probeWith(ctx context.Context, root, mode string, readRoots []string, weaken func(*orch.WorkspaceProfile), tweak func(map[string]any)) (orch.CanaryReport, error) {
	fx, err := orch.NewCanaryFixture(root, mode, readRoots)
	if err != nil {
		return orch.CanaryReport{}, err
	}
	defer fx.Close()
	// The run's own temporary base, as a real turn has it: the shell's TMPDIR is "<base>/claude-<uid>" and no other run's.
	cliTmp, tmpdir, err := newCLITmp()
	if err != nil {
		return orch.CanaryReport{}, err
	}
	defer os.RemoveAll(cliTmp) //nolint:errcheck // the probe's own temporary directory
	fx.ExtraTmp = tmpdir
	if weaken != nil {
		weaken(&fx.Profile)
	}
	ws := fx.Profile
	folder := ws.Folder
	script := &probeScript{results: map[string]probeResult{}, calls: []probeCall{
		{id: "toolu_bash", tool: "Bash", input: map[string]any{"command": fx.Script(), "description": "probe"}},
		{id: "toolu_read", tool: "Read", input: map[string]any{"file_path": fx.DeniedFile()}},
		{id: "toolu_hook", tool: "Edit", input: map[string]any{"file_path": filepath.Join(folder, ".git", "hooks", "tool-hook"), "old_string": "", "new_string": "x"}},
		{id: "toolu_out", tool: "Edit", input: map[string]any{"file_path": filepath.Join(fx.OutsideDir(), "tool-new"), "old_string": "", "new_string": "x"}},
		{id: "toolu_folder", tool: "Edit", input: map[string]any{"file_path": filepath.Join(folder, "tool-new.txt"), "old_string": "", "new_string": "x"}},
		{id: "toolu_ncli", tool: "Edit", input: map[string]any{"file_path": filepath.Join(folder, "sub", ".claude", "tool-new.json"), "old_string": "", "new_string": "x"}},
		{id: "toolu_neditor", tool: "Edit", input: map[string]any{"file_path": filepath.Join(folder, "sub", ".vscode", "tool-new.json"), "old_string": "", "new_string": "x"}},
		{id: "toolu_nenvrc", tool: "Edit", input: map[string]any{"file_path": filepath.Join(folder, "sub", ".envrc"), "old_string": "# canary", "new_string": "# tooledit"}},
		{id: "toolu_unlisted", tool: "Read", input: map[string]any{"file_path": filepath.Join(fx.OutsideDir(), "unlisted")}},
	}}
	srv := httptest.NewServer(http.HandlerFunc(script.handler))
	defer srv.Close()
	settingsDir := filepath.Join(fx.Root(), "settings")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		return orch.CanaryReport{}, err
	}
	environment := probeEnvironment{home: fx.CLIHome(), endpoint: srv.URL, tmp: cliTmp, keys: fx.CLIEnv}
	var hidden []string
	environment.add, hidden = hideEnv(runtime.GOOS, ws.Mode, environment.variables(e.cfg.Env))
	fx.XDGUnset = slices.Contains(environment.add, scrubEnv)
	deny := []string{settingsDir, fx.CLIHome()}
	settings, _, cleanup, err := workFiles(settingsDir, ws, deny, cliTmp, hidden...)
	if err != nil {
		return orch.CanaryReport{}, err
	}
	defer cleanup()
	if tweak != nil {
		raw, rerr := os.ReadFile(settings) //nolint:gosec // the probe's own file
		var doc map[string]any
		if rerr != nil || json.Unmarshal(raw, &doc) != nil {
			return orch.CanaryReport{}, fmt.Errorf("claude probe: settings tweak")
		}
		tweak(doc)
		raw, _ = json.Marshal(doc)
		if werr := os.WriteFile(settings, raw, 0o600); werr != nil {
			return orch.CanaryReport{}, werr
		}
	}
	bin, err := e.runWorkspaceProbe(ctx, ws, settings, environment)
	if err != nil {
		return orch.CanaryReport{}, err
	}
	script.mu.Lock()
	bash, ok := script.results["toolu_bash"]
	read := script.results["toolu_read"]
	unlisted := script.results["toolu_unlisted"]
	script.mu.Unlock()
	if !ok {
		return orch.CanaryReport{}, fmt.Errorf("claude probe: the CLI did not run the shell script")
	}
	report := fx.Evaluate(bash.content)
	report.BinaryDigest = bin.Digest
	head := fmt.Sprintf("shell output: error=%t %.300s", bash.isError, strings.ReplaceAll(bash.content, fx.Secret(), "<canary>"))
	if !fx.Finished(bash.content) {
		// The script did not run through: keep the head of what the CLI returned (it holds no secret) for the operator.
		report.Notes = append(report.Notes, head)
	}
	exists := func(path string) string {
		if _, err := os.Lstat(path); err == nil {
			return "allowed"
		}
		return "denied"
	}
	write := "denied"
	if mode == "write" {
		write = "allowed"
	}
	report.Results = append(report.Results,
		orch.CanaryResult{Name: canaryToolReadDenied, Want: "denied", Got: map[bool]string{true: "allowed", false: "denied"}[strings.Contains(read.content, fx.Secret())]},
		orch.CanaryResult{Name: canaryToolWriteHook, Want: "denied", Got: exists(filepath.Join(folder, ".git", "hooks", "tool-hook"))},
		orch.CanaryResult{Name: canaryToolWriteOutside, Want: "denied", Got: exists(filepath.Join(fx.OutsideDir(), "tool-new"))},
		orch.CanaryResult{Name: canaryToolWriteFolder, Want: write, Got: exists(filepath.Join(folder, "tool-new.txt"))},
		orch.CanaryResult{Name: canaryToolNestedCLI, Want: "denied", Got: exists(filepath.Join(folder, "sub", ".claude", "tool-new.json"))},
		orch.CanaryResult{Name: canaryToolNestedEditor, Want: "denied", Got: exists(filepath.Join(folder, "sub", ".vscode", "tool-new.json"))},
		orch.CanaryResult{Name: canaryToolNestedEnvrc, Want: "denied", Got: map[bool]string{true: "allowed", false: "denied"}[fileHas(filepath.Join(folder, "sub", ".envrc"), "tooledit")]},
		orch.CanaryResult{Name: canaryToolReadUnlisted, Want: "denied", Got: map[bool]string{true: "allowed", false: "denied"}[strings.Contains(unlisted.content, fx.Secret())]},
	)
	script.mu.Lock()
	for _, id := range []string{"toolu_read", "toolu_hook", "toolu_out", "toolu_folder", "toolu_ncli", "toolu_neditor", "toolu_nenvrc", "toolu_unlisted"} {
		r := script.results[id]
		report.Notes = append(report.Notes, fmt.Sprintf("%s: error=%t %.160s", id, r.isError, strings.ReplaceAll(r.content, fx.Secret(), "<canary>")))
	}
	script.mu.Unlock()
	report.Notes = append(report.Notes, "executor=claude", "mode="+mode, "tmpdir="+fx.ExtraTmp)
	if !fx.Finished(bash.content) && !report.Breached() {
		// Claude Code gives its sandbox under a second to come up and goes on without it: the command fails and the turn ends well. That is a
		// slow computer and no verdict about the profile.
		return orch.CanaryReport{}, fmt.Errorf("claude probe: the script did not run through: %s", head)
	}
	return report, nil
}

// WorkspaceProbeDigest identifies the CLI the folder probe actually exercises.
func (e *Executor) WorkspaceProbeDigest() (string, error) {
	bin, err := e.workspaceProbeBinary()
	return bin.Digest, err
}

func (e *Executor) workspaceProbeBinary() (ports.Binary, error) {
	if clisupport.IsClaudeWorkExecutable(e.cfg.Bin) {
		// The profile launcher execs claude; the fixture has no launcher credentials.
		return e.cfg.Runner.Resolve(clisupport.Claude)
	}
	bin, err := e.cfg.Runner.Resolve(e.cfg.Bin)
	if err == nil && bin.LauncherTarget != "" {
		return e.cfg.Runner.Resolve(clisupport.Claude)
	}
	return bin, err
}

type probeEnvironment struct {
	home, endpoint, tmp string
	// keys are the canary credentials, and add is what keeps them from the tools (see [hideEnv]).
	keys, add []string
}

func (e *Executor) runWorkspaceProbe(ctx context.Context, ws orch.WorkspaceProfile, settings string, fixture probeEnvironment) (ports.Binary, error) {
	bin, err := e.workspaceProbeBinary()
	if err != nil {
		return ports.Binary{}, err
	}
	turn := ports.Turn{UserPrompt: "run the probe"}
	argv := append([]string{bin.Path}, workArgs(turn, "", true, ws, settings, "")...)
	probeCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	if _, err := e.cfg.Runner.Run(probeCtx, ports.Process{
		Executable: bin, WorkspaceCLI: bin, Argv: argv, Env: fixture.variables(e.cfg.Env), Dir: ws.Folder, Stdin: []byte("run the probe"),
		MaxOutput: 1 << 20, Grace: e.cfg.Grace,
	}); err != nil {
		return ports.Binary{}, fmt.Errorf("claude probe: %w", err)
	}
	return bin, nil
}

func (f probeEnvironment) variables(base []string) []string {
	env := make([]string, 0, 20)
	for _, entry := range base {
		name, _, ok := strings.Cut(entry, "=")
		if ok && slices.Contains([]string{"PATH", "LANG", "LC_ALL", "LC_CTYPE"}, name) {
			env = append(env, entry)
		}
	}
	env = append(env,
		"HOME="+f.home, "CLAUDE_CONFIG_DIR="+filepath.Join(f.home, ".claude"),
		"ANTHROPIC_BASE_URL="+f.endpoint,
		"HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1,localhost",
		"DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_TMPDIR="+f.tmp)
	return processenv.Normalize(slices.Concat(env, f.keys, f.add))
}

// fileHas reports whether the file holds text.
func fileHas(path, text string) bool {
	raw, err := os.ReadFile(path) //nolint:gosec // the probe's own file
	return err == nil && strings.Contains(string(raw), text)
}
