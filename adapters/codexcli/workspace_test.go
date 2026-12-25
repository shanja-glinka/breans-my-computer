package codexcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func workProfile(t *testing.T, mode string) orch.WorkspaceProfile {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder, session := filepath.Join(root, "folder"), filepath.Join(root, "svc", "tools")
	for _, d := range []string{filepath.Join(folder, ".git", "hooks"), filepath.Join(folder, ".git", "objects"), filepath.Join(folder, ".git", "refs"), session} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": "[core]\n"} {
		if err := os.WriteFile(filepath.Join(folder, ".git", name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ro, err := orch.ProtectedInside(folder, mode == "write")
	if err != nil {
		t.Fatal(err)
	}
	return orch.WorkspaceProfile{
		Mode: mode, Folder: folder, Session: session, ReadRoots: []string{"/opt/homebrew"}, DenyPaths: []string{filepath.Join(root, "creds"), "/private/tmp"},
		ReadOnly: ro, DenyGlobs: orch.WorkspaceDenyGlobs(), NoWriteGlobs: orch.WorkspaceNoWriteGlobs(),
	}
}

func joined(settings []string) string { return strings.Join(settings, "\n") }

func TestWorkspaceSettingsModesAndProtectedPaths(t *testing.T) {
	t.Parallel()
	write := joined(workspaceSettings(workProfile(t, "write"), nil))
	read := joined(workspaceSettings(workProfile(t, "read"), nil))
	if !strings.Contains(write, `":workspace_roots"={".git/config"="read"`) && !strings.Contains(write, `"."="write"`) {
		t.Fatalf("write mode does not write the folder: %s", write)
	}
	if strings.Contains(read, `"."="write"`) || !strings.Contains(read, `"."="read"`) {
		t.Fatalf("read mode must only read the folder: %s", read)
	}
	for _, want := range []string{`".git/hooks"="read"`, `".git/config"="read"`, `".husky"="read"`, `".claude"="read"`, `".envrc"="read"`, `"**/.git/hooks"="deny"`, `"*/**/.git/config"="deny"`, `"**/.claude/**"="deny"`, `"**/.vscode/**"="deny"`, `"**/.envrc"="deny"`, `"/private/tmp"="deny"`} {
		if !strings.Contains(write, want) {
			t.Errorf("missing %s in %s", want, write)
		}
	}
	if !strings.Contains(write, "permissions.work.network.enabled=false") {
		t.Fatal("the network is not pinned off")
	}
	if !strings.Contains(write, `shell_environment_policy.inherit="none"`) {
		t.Fatal("the shell inherits the CLI environment")
	}
	for _, name := range []string{"HOME=", "TMPDIR=", "XDG_CACHE_HOME=", "GOCACHE=", "npm_config_cache="} {
		if !strings.Contains(write, name) {
			t.Errorf("the tools' environment lacks %s", name)
		}
	}
}

type captureRunner struct {
	processes []ports.Process
	// agents is the AGENTS.md the CLI's CODEX_HOME held at each run.
	agents []string
}

func (*captureRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (r *captureRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.processes = append(r.processes, p)
	agents := ""
	for _, kv := range p.Env {
		if home, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok {
			if raw, err := os.ReadFile(filepath.Join(home, "AGENTS.md")); err == nil {
				agents = string(raw)
			}
		}
	}
	r.agents = append(r.agents, agents)
	return []byte(`{"type":"thread.started","thread_id":"t"}` + "\n" + `{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}` + "\n" + `{"type":"turn.completed"}`), nil
}

// ownHome makes the File-store login folder an own-login turn links from.
func ownHome(t *testing.T) []string {
	t.Helper()
	home := t.TempDir()
	codex := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codex, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codex, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"HOME=" + home, "CODEX_HOME=" + codex}
}

func TestRunWorkspaceStartsTheCLIInTheFolderWithTheWorkProfile(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	svc := filepath.Join(filepath.Dir(ws.Session), "home")
	work := filepath.Join(filepath.Dir(ws.Session), "work")
	for _, d := range []string{svc, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runner := &captureRunner{}
	e := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: ownHome(t), AllowVersion: true})
	turn := ports.Turn{UserPrompt: "hi", SystemPrompt: "SECRET ROLE", Home: svc, Workdir: work, ProfileRequired: true, Tools: "none", OutputSchema: []byte(`{"type":"object","properties":{}}`)}
	if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); err != nil {
		t.Fatal(err)
	}
	p := runner.processes[0]
	argv := strings.Join(p.Argv, " ")
	if p.Dir != ws.Folder || !strings.Contains(argv, "-C "+ws.Folder) {
		t.Fatalf("dir %q, argv %s", p.Dir, argv)
	}
	if strings.Contains(argv, "-s read-only") || strings.Contains(argv, "SECRET") || strings.Contains(argv, "features.shell_tool=false") {
		t.Fatalf("argv does not carry the Work profile: %s", argv)
	}
	for _, want := range []string{"--strict-config", `skills.include_instructions=false`, `default_permissions="work"`, "permissions.work.network.enabled=false"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv lacks %s", want)
		}
	}
	// The role layers reach the CLI through AGENTS.md of its private home, which keeps the CLI's own base instructions;
	// model_instructions_file would replace them (measured, see CAPABILITIES.md).
	if strings.Contains(argv, "model_instructions_file") || runner.agents[0] != "SECRET ROLE" {
		t.Fatalf("the layers are not delivered through AGENTS.md: agents=%q argv=%s", runner.agents[0], argv)
	}
	// The output schema and the instructions file are service files: outside the folder.
	if entries, _ := os.ReadDir(ws.Folder); len(entries) != 1 {
		t.Fatalf("service files were written into the folder: %v", entries)
	}
	// The login folder of the CLI and the service folders are denied to the tools.
	if !strings.Contains(argv, productFilesystemKey(svc)+`="deny"`) {
		t.Fatalf("the turn's service folder is not denied: %s", argv)
	}
}

func TestRunWorkspaceResumeKeepsTheFolderProfile(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "read")
	args := args(ports.Turn{Mode: ports.TurnResume, NativeHandle: "thread-1", ProfileRequired: true}, "", nil, &ws)
	line := strings.Join(args, " ")
	if !strings.HasPrefix(line, "exec resume") || strings.Contains(line, `sandbox_mode="read-only"`) || !strings.Contains(line, `default_permissions="work"`) {
		t.Fatalf("resume argv: %s", line)
	}
}

func TestRunWorkspaceRefusesWhatIsNotTheOwnersOwnRun(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "read")
	for name, tc := range map[string]struct {
		cfg  Config
		turn ports.Turn
	}{
		"shared host":  {Config{Bin: "codex"}, ports.Turn{}},
		"cross-person": {Config{Bin: "codex", OwnLogin: true}, ports.Turn{CrossPerson: true}},
		"own key":      {Config{Bin: "codex", OwnLogin: true}, ports.Turn{ProviderAPIKey: "k"}},
		"catalogue":    {Config{Bin: "codex", OwnLogin: true}, ports.Turn{Tools: "product-read-v1"}},
	} {
		runner := &captureRunner{}
		tc.cfg.Runner = runner
		if _, err := New(tc.cfg).RunWorkspace(t.Context(), tc.turn, ws, nil); err == nil || len(runner.processes) != 0 {
			t.Errorf("%s: err = %v, processes = %d; nothing may start", name, err, len(runner.processes))
		}
	}
	bad := ws
	bad.Session = filepath.Join(ws.Folder, "inside")
	runner := &captureRunner{}
	if _, err := New(Config{Bin: "codex", Runner: runner, OwnLogin: true}).RunWorkspace(t.Context(), ports.Turn{}, bad, nil); err == nil || len(runner.processes) != 0 {
		t.Fatalf("an invalid profile started: %v", err)
	}
}

// Codex matches enabled_tools against the server's own tool names and offers them to the model with "_" for the dot
// (measured on 0.166.0 with a scripted endpoint: enabled_tools=["pm2.list"] exposes mcp__devops_mcp/pm2_list); no respelling is needed.
func TestMCPEnabledToolsKeepTheServersOwnDottedNames(t *testing.T) {
	t.Parallel()
	settings := joined(mcpSettings([]orch.WorkMCP{{Name: "devops", Command: "/bin/s", Tools: []string{"pm2.list", "nginx.list_sites"}}}))
	if !strings.Contains(settings, `enabled_tools=["pm2.list","nginx.list_sites"]`) {
		t.Fatalf("the allow-list does not carry the server's own names: %s", settings)
	}
}

func TestMCPSettingsPassNamesNotSecrets(t *testing.T) {
	t.Parallel()
	server := orch.WorkMCP{Name: "devops", Command: "/usr/local/bin/devops-mcp", Args: []string{"--stdio"}, Env: []string{"DEVOPS_TOKEN=tok-123"}, Tools: []string{"pm2_list", "pm2_logs"}}
	settings := joined(mcpSettings([]orch.WorkMCP{server}))
	if strings.Contains(settings, "tok-123") {
		t.Fatalf("the secret is in the settings, hence in argv: %s", settings)
	}
	for _, want := range []string{`mcp_servers.devops.env_vars=["DEVOPS_TOKEN"]`, `mcp_servers.devops.enabled_tools=["pm2_list","pm2_logs"]`, `mcp_servers.devops.command="/usr/local/bin/devops-mcp"`} {
		if !strings.Contains(settings, want) {
			t.Errorf("missing %s in %s", want, settings)
		}
	}
	// A folderless turn: the personal deny profile (no shell) plus the granted tools.
	runner := &captureRunner{}
	home := ownHome(t)
	e := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: home, AllowVersion: true})
	none := orch.WorkspaceProfile{Mode: "none", MCP: []orch.WorkMCP{server}}
	svc, work := t.TempDir(), t.TempDir()
	if _, err := e.RunWorkspace(t.Context(), ports.Turn{Home: svc, Workdir: work, ProfileRequired: true, UserPrompt: "x"}, none, nil); err != nil {
		t.Fatal(err)
	}
	p := runner.processes[0]
	argv := strings.Join(p.Argv, " ")
	if !strings.Contains(argv, "features.shell_tool=false") || !strings.Contains(argv, "mcp_servers.devops.enabled_tools") || strings.Contains(argv, "tok-123") {
		t.Fatalf("argv: %s", argv)
	}
	if !slices.Contains(p.Env, "DEVOPS_TOKEN=tok-123") || p.Dir != work {
		t.Fatalf("the server's secret must reach the CLI environment only; dir %q env has it: %v", p.Dir, slices.Contains(p.Env, "DEVOPS_TOKEN=tok-123"))
	}
}

func TestRunWorkspaceRefusesAFolderSwappedAfterTheLastCheck(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	svc := filepath.Join(filepath.Dir(ws.Session), "home")
	work := filepath.Join(filepath.Dir(ws.Session), "work")
	for _, d := range []string{svc, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var swapped atomic.Bool
	ws.Verify = func() error {
		if swapped.Load() {
			return errors.New("replaced")
		}
		return nil
	}
	turn := ports.Turn{UserPrompt: "hi", Home: svc, Workdir: work, Tools: "none"}
	swapped.Store(true)
	runner := &captureRunner{}
	e := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: ownHome(t), AllowVersion: true})
	if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); !errors.Is(err, orch.ErrWorkspaceChanged) || !errors.Is(err, ports.ErrNotStarted) || len(runner.processes) != 0 {
		t.Fatalf("a folder swapped before the start ran: err=%v runs=%d", err, len(runner.processes))
	}
	// Swapped while the CLI runs: the run is stopped and its result is not used.
	swapped.Store(false)
	sw := &swapRunner{onRun: func() { swapped.Store(true) }}
	e = New(Config{Bin: "codex", Runner: sw, OwnLogin: true, Env: ownHome(t), AllowVersion: true})
	if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); !errors.Is(err, orch.ErrWorkspaceChanged) {
		t.Fatalf("the result of a run whose folder was swapped was kept: %v", err)
	}
}

// swapRunner runs the CLI as a stub that swaps the folder while it is running and waits for the guard to stop it.
type swapRunner struct {
	captureRunner
	onRun func()
}

func (r *swapRunner) Run(ctx context.Context, _ ports.Process) ([]byte, error) {
	r.onRun()
	<-ctx.Done()
	return nil, ctx.Err()
}

// The layers of a Work turn reach the model through AGENTS.md of the turn's private CODEX_HOME. The argv must therefore carry no
// setting that replaces the CLI's base instructions or switches the home's document off, and the document must hold the whole
// text. Measured on codex-cli 0.166.0 with a scripted Responses endpoint (the providersmoke test
// TestSmokeCodexWorkTurnDeliversBaseInstructionsAndTheLayersWithProductionArgv): with `project_doc_max_bytes=0` in the production
// argv the first request still carries the base instructions and all of a 180 KB document, while the folder's own AGENTS.md is kept out.
func TestRunWorkspaceKeepsTheInstructionChannelOpen(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	svc := filepath.Join(filepath.Dir(ws.Session), "home")
	work := filepath.Join(filepath.Dir(ws.Session), "work")
	for _, d := range []string{svc, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	layers := "ROLE\n" + strings.Repeat("data line\n", 20000) + "TAIL\n"
	runner := &captureRunner{}
	e := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: ownHome(t), AllowVersion: true})
	turn := ports.Turn{UserPrompt: "hi", SystemPrompt: layers, Home: svc, Workdir: work, ProfileRequired: true, Tools: "none"}
	if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); err != nil {
		t.Fatal(err)
	}
	if runner.agents[0] != layers {
		t.Fatalf("AGENTS.md of the private home holds %d bytes, want the whole %d", len(runner.agents[0]), len(layers))
	}
	for _, setting := range runner.processes[0].Argv {
		for _, replaces := range []string{"model_instructions_file", "base_instructions", "experimental_instructions_file", "developer_instructions", "user_instructions"} {
			if strings.Contains(setting, replaces) {
				t.Errorf("the argv carries %q, which replaces or bypasses the instruction channel", setting)
			}
		}
	}
}

// A repository whose .git is a pointer file keeps that file: the profile lists it read-only.
func TestWorkspaceSettingsProtectTheGitPointerFile(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	ws.ReadOnly = append(ws.ReadOnly, filepath.Join(ws.Folder, "mod", ".git"))
	if got := joined(workspaceSettings(ws, nil)); !strings.Contains(got, `"mod/.git"="read"`) {
		t.Errorf("the pointer file is writable: %s", got)
	}
}

// TestWorkspaceSettingsLetNodeReadTheSystemOpenSSLConfiguration (IMPL-070, live stand 11.11): on macOS a Node of the toolchain
// reads /System/Library/OpenSSL/openssl.cnf at start; without that read `npm test` exits before any test runs. The directory is
// readable in both modes and nothing else of /System is opened by this rule.
func TestWorkspaceSettingsLetNodeReadTheSystemOpenSSLConfiguration(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the OpenSSL configuration of the system is a macOS path")
	}
	if _, err := os.Lstat("/System/Library/OpenSSL"); err != nil {
		t.Skip("this machine has no /System/Library/OpenSSL")
	}
	for _, mode := range []string{"read", "write"} {
		settings := joined(workspaceSettings(workProfile(t, mode), nil))
		if !strings.Contains(settings, `"/System/Library/OpenSSL"="read"`) {
			t.Fatalf("%s: the OpenSSL configuration is not readable:\n%s", mode, settings)
		}
		if strings.Contains(settings, `"/System"="read"`) || strings.Contains(settings, `"/System/Library"="read"`) {
			t.Fatalf("%s: more of /System is opened than the OpenSSL configuration:\n%s", mode, settings)
		}
	}
}

// TestATaskSessionStartsAgainInItsKeptHome (IMPL-072 A1; review of 16 November): two starts of one task session run in the same kept CODEX_HOME, the
// second writes the layers anew over the AGENTS.md of the first instead of failing, and a resume keeps the same home without new layers.
func TestATaskSessionStartsAgainInItsKeptHome(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	svc := filepath.Join(filepath.Dir(ws.Session), "home")
	work := filepath.Join(filepath.Dir(ws.Session), "work")
	for _, d := range []string{svc, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	runner := &captureRunner{}
	e := New(Config{Bin: "codex", Runner: runner, OwnLogin: true, Env: ownHome(t), AllowVersion: true})
	turn := ports.Turn{UserPrompt: "hi", SystemPrompt: "LAYERS ONE", Home: svc, Workdir: work, ProfileRequired: true, Tools: "none", TaskSession: true, OutputSchema: []byte(`{"type":"object","properties":{}}`)}
	if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); err != nil {
		t.Fatal(err)
	}
	turn.SystemPrompt = "LAYERS TWO"
	if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); err != nil {
		t.Fatalf("the second start of the session failed: %v", err)
	}
	turn.Mode, turn.NativeHandle = ports.TurnResume, "t"
	if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); err != nil {
		t.Fatalf("the resume failed: %v", err)
	}
	home := func(p ports.Process) string {
		for _, kv := range p.Env {
			if h, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok {
				return h
			}
		}
		return ""
	}
	want := filepath.Join(svc, taskHomeName)
	for i, p := range runner.processes {
		if home(p) != want {
			t.Fatalf("run %d ran in %q, not the kept home %q", i, home(p), want)
		}
	}
	if runner.agents[0] != "LAYERS ONE" || runner.agents[1] != "LAYERS TWO" || runner.agents[2] != "LAYERS TWO" {
		t.Fatalf("layers per run: %q", runner.agents)
	}
}
