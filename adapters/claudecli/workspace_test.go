package claudecli

import (
	"context"
	"encoding/json"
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

// testCLITmp is a run's temporary base as the settings name it.
var testCLITmp = filepath.Join(orch.SystemTmp(), "bptest")

// workProfile is a valid folder profile with a real folder and a session area.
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
		Mode: mode, Folder: folder, Session: session, ReadRoots: []string{"/opt/homebrew"},
		DenyPaths: []string{filepath.Join(root, "creds")}, ReadOnly: ro, DenyGlobs: orch.WorkspaceDenyGlobs(), NoWriteGlobs: orch.WorkspaceNoWriteGlobs(),
	}
}

type captureRunner struct{ processes []ports.Process }

func (*captureRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/claude"}, nil
}

func (r *captureRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.processes = append(r.processes, p)
	return []byte(`{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s"}`), nil
}

func TestClaudeWorkRefusesAnotherExecutableOrPaymentRoute(t *testing.T) {
	runner := &captureRunner{}
	executor := New(Config{Bin: "/owner/bin/claude-work", Runner: runner, OwnLogin: true})
	if _, err := executor.Probe(t.Context()); err == nil || !strings.Contains(err.Error(), "selected profile launcher") {
		t.Fatalf("probe accepted a different executable: %v", err)
	}
	if _, err := executor.Run(t.Context(), ports.Turn{ProviderAPIKey: "synthetic-key"}, nil); !errors.Is(err, ports.ErrNotStarted) || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("profile accepted another payment route: %v", err)
	}
	if len(runner.processes) != 0 {
		t.Fatal("an unapproved executable was started")
	}
}

func sandboxOf(t *testing.T, settings map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	return back
}

func list(v any) []string {
	var out []string
	for _, e := range v.([]any) {
		out = append(out, e.(string))
	}
	return out
}

func TestWorkSettingsReadModeClosesTheFolderForWriting(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "read")
	s := sandboxOf(t, workSettings(ws, []string{"/svc"}, testCLITmp))
	fs := s["sandbox"].(map[string]any)["filesystem"].(map[string]any)
	if slices.Contains(list(fs["allowWrite"]), ws.Folder) || !slices.Contains(list(fs["allowWrite"]), ws.Session) {
		t.Fatalf("read mode must write only the session area: %v", fs["allowWrite"])
	}
	if !slices.Contains(list(fs["denyWrite"]), ws.Folder) {
		t.Fatalf("the working directory is writable by default in the sandbox; read mode must deny it: %v", fs["denyWrite"])
	}
	for _, edit := range []string{"Edit", "Write"} {
		if strings.Contains(workTools(ws), edit) {
			t.Fatalf("read mode offers %s", edit)
		}
	}
}

func TestWorkSettingsWriteModeProtectsHooksAndConfigurationInsideTheFolder(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	s := sandboxOf(t, workSettings(ws, nil, testCLITmp))
	fs := s["sandbox"].(map[string]any)["filesystem"].(map[string]any)
	if !slices.Contains(list(fs["allowWrite"]), ws.Folder) {
		t.Fatalf("write mode must write the folder: %v", fs["allowWrite"])
	}
	denyWrite := list(fs["denyWrite"])
	for _, name := range []string{".git/hooks", ".git/config", ".claude", ".codex", ".envrc", ".vscode", ".husky", ".git/modules"} {
		if !slices.Contains(denyWrite, filepath.Join(ws.Folder, name)) {
			t.Errorf("%s inside the folder is writable: %v", name, denyWrite)
		}
	}
	if !slices.Contains(denyWrite, ws.Folder+"/**/.git/hooks") {
		t.Errorf("nested hook directories are not closed by pattern: %v", denyWrite)
	}
	// The file tools follow the permission rules: the editor is allowed in the folder and denied on the protected paths.
	perms := s["permissions"].(map[string]any)
	if !slices.Contains(list(perms["allow"]), rule("Edit", ws.Folder)) || !slices.Contains(list(perms["deny"]), rule("Edit", filepath.Join(ws.Folder, ".git", "hooks"))) {
		t.Fatalf("file tool rules: %v", perms)
	}
	if perms["blockReadsOutsideWorkingDirectories"] != true {
		t.Fatal("the file readers are not confined to the working directory")
	}
	if !slices.Equal(list(perms["additionalDirectories"]), []string{ws.Session}) || slices.Contains(list(perms["allow"]), rule("Edit", ws.Session)) {
		t.Fatalf("the pictures of the turn are not readable, or its area is open to the editor: %v", perms)
	}
	if s["disableAllHooks"] != true {
		t.Fatal("hooks are not disabled")
	}
}

func TestWorkSettingsClosesReadsToAListOfWhatIsAllowed(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	s := sandboxOf(t, workSettings(ws, []string{"/svc"}, testCLITmp))
	fs := s["sandbox"].(map[string]any)["filesystem"].(map[string]any)
	if got := list(fs["denyRead"]); !slices.Equal(got, []string{"/"}) {
		t.Fatalf("reads are not closed at the root: %v", got)
	}
	allow := list(fs["allowRead"])
	for _, want := range []string{ws.Folder, ws.Session, testCLITmp, "/opt/homebrew", "/usr", "/bin"} {
		if !slices.Contains(allow, want) {
			t.Errorf("%s is not readable: %v", want, allow)
		}
	}
	// Nothing broad is opened: no ancestor of the folder, no home, no whole temporary area, no /srv or /opt.
	for _, broad := range []string{"/", "/Users", "/home", "/private", "/private/var", "/private/tmp", "/srv", "/opt", "/mnt", "/Volumes", orch.SystemTmp()} {
		if slices.Contains(allow, broad) {
			t.Errorf("%s is opened wholesale: %v", broad, allow)
		}
	}
	// The run's temporary base is its own: writable, and it is the only temporary area.
	if !slices.Contains(list(fs["allowWrite"]), testCLITmp) {
		t.Errorf("the run's temporary base is not writable: %v", fs["allowWrite"])
	}
}

func TestWorkSettingsRefuseWritesToConfigurationDirectoriesAtAnyDepth(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	s := sandboxOf(t, workSettings(ws, nil, testCLITmp))
	denyWrite := list(s["sandbox"].(map[string]any)["filesystem"].(map[string]any)["denyWrite"])
	perms := list(s["permissions"].(map[string]any)["deny"])
	for _, glob := range []string{"**/.claude/**", "**/.codex/**", "**/.vscode/**", "**/.envrc", "**/.git/hooks/**"} {
		if !slices.Contains(denyWrite, ws.Folder+"/"+glob) {
			t.Errorf("the shell may write %s: %v", glob, denyWrite)
		}
		if !slices.Contains(perms, globRule("Edit", ws.Folder, glob)) {
			t.Errorf("the editor may write %s: %v", glob, perms)
		}
	}
}

func TestNewCLITmpIsShortPrivateAndPerRun(t *testing.T) {
	t.Parallel()
	a, tmpA, err := newCLITmp()
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := newCLITmp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(a); _ = os.RemoveAll(b) })
	if a == b {
		t.Fatal("two runs share a temporary base")
	}
	if len(tmpA) > 44 || !strings.HasPrefix(tmpA, a+"/claude-") {
		t.Fatalf("Claude Code ignores a base this long (limit 44 bytes for the whole directory): %q", tmpA)
	}
	if info, err := os.Stat(a); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("base %s: %v %v", a, info, err)
	}
}

func TestWorkSettingsKeepEveryListNonNullAndNeverDenyThePlaceTheSandboxNeeds(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	ws.DenyPaths, ws.ReadOnly, ws.DenyGlobs, ws.NoWriteGlobs = []string{orch.SystemTmp()}, nil, nil, nil
	raw, err := json.Marshal(workSettings(ws, nil, testCLITmp))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "null") {
		t.Fatalf("a null list makes the CLI drop its block: %s", raw)
	}
	// The system temporary directory is closed wholesale for the sandbox, but never by a permission rule: such a rule would also
	// close the sandbox's own temporary directory inside it.
	var s map[string]any
	_ = json.Unmarshal(raw, &s)
	deny := list(s["permissions"].(map[string]any)["deny"])
	for _, d := range deny {
		if strings.Contains(d, strings.TrimPrefix(orch.SystemTmp(), "/")+"/**") && !strings.Contains(d, "claude-") {
			t.Fatalf("permission rule %s would close the sandbox's own temporary directory", d)
		}
	}
}

func TestWorkSettingsEnvPutsHomeAndCachesInTheSessionArea(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	env := sandboxOf(t, workSettingsFor("darwin", ws, nil, testCLITmp, nil))["env"].(map[string]any)
	for name, want := range map[string]string{"HOME": filepath.Join(ws.Session, "home"), "GOCACHE": filepath.Join(ws.Session, "go"), "npm_config_cache": filepath.Join(ws.Session, "npm"), "XDG_CACHE_HOME": filepath.Join(ws.Session, "cache")} {
		if env[name] != want {
			t.Errorf("%s = %v, want %s", name, env[name], want)
		}
	}
	if env["TMPDIR"] != filepath.Join(ws.Session, "tmp") {
		t.Errorf("TMPDIR = %v", env["TMPDIR"])
	}
}

func TestRunWorkspaceRunsInTheFolderWithServiceFilesOutsideIt(t *testing.T) {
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
	e := New(Config{Bin: "claude", Runner: runner, OwnLogin: true, Env: []string{"HOME=/owner"}, managed: managedFixture(t)})
	turn := ports.Turn{UserPrompt: "hi", SystemPrompt: "SECRET ROLE TEXT", Home: svc, Workdir: work, ProfileRequired: true, Tools: "none", NativeSettingsFile: "/must/not/be/used"}
	if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); err != nil {
		t.Fatal(err)
	}
	p := runner.processes[0]
	if p.Dir != ws.Folder {
		t.Fatalf("dir = %q, want the folder", p.Dir)
	}
	if slices.Contains(p.Argv, "/must/not/be/used") || strings.Contains(strings.Join(p.Argv, " "), "SECRET") {
		t.Fatalf("argv: %v", p.Argv)
	}
	i := slices.Index(p.Argv, "--system-prompt-file")
	if i < 0 || strings.HasPrefix(p.Argv[i+1], ws.Folder) {
		t.Fatalf("the system prompt file must live outside the folder: %v", p.Argv)
	}
	if i := slices.Index(p.Argv, "--tools"); p.Argv[i+1] != "Bash,Read,Glob,Grep,Edit,Write" {
		t.Fatalf("tools = %q", p.Argv[i+1])
	}
	if slices.Contains(p.Env, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1") != (runtime.GOOS == "darwin") {
		t.Fatal("the credential scrub belongs to macOS alone: on Linux it opens the owner's home")
	}
	tmp := ""
	for _, kv := range p.Env {
		if v, ok := strings.CutPrefix(kv, "CLAUDE_CODE_TMPDIR="); ok {
			tmp = v
		}
	}
	if tmp == "" || len(tmp)+len("/claude-4294967295") > 44 {
		t.Fatalf("the run has no short temporary base of its own: %q", tmp)
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Fatalf("the run's temporary base %s outlived the run", tmp)
	}
	if entries, _ := os.ReadDir(ws.Folder); len(entries) > 1 { // only .git from the fixture
		t.Fatalf("the CLI's service files were written into the folder: %v", entries)
	}
}

func TestRunWorkspaceRefusesWhatIsNotTheOwnersOwnRun(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "read")
	for name, tc := range map[string]struct {
		cfg  Config
		turn ports.Turn
	}{
		"shared host":  {Config{Bin: "claude"}, ports.Turn{}},
		"cross-person": {Config{Bin: "claude", OwnLogin: true}, ports.Turn{CrossPerson: true}},
		"own key":      {Config{Bin: "claude", OwnLogin: true}, ports.Turn{ProviderAPIKey: "k"}},
		"catalogue":    {Config{Bin: "claude", OwnLogin: true}, ports.Turn{Tools: "product-read-v1"}},
	} {
		runner := &captureRunner{}
		tc.cfg.Runner = runner
		tc.turn.Home, tc.turn.Workdir = t.TempDir(), t.TempDir()
		_, err := New(tc.cfg).RunWorkspace(t.Context(), tc.turn, ws, nil)
		if err == nil || len(runner.processes) != 0 {
			t.Errorf("%s: err = %v, processes = %d; nothing may start", name, err, len(runner.processes))
		}
	}
}

func TestRunWorkspaceRefusesAnInvalidProfile(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	ws.Session = filepath.Join(ws.Folder, "inside") // a session area inside the folder
	runner := &captureRunner{}
	e := New(Config{Bin: "claude", Runner: runner, OwnLogin: true, managed: managedFixture(t)})
	if _, err := e.RunWorkspace(t.Context(), ports.Turn{Home: t.TempDir(), Workdir: t.TempDir()}, ws, nil); err == nil || len(runner.processes) != 0 {
		t.Fatalf("a profile whose session area is inside the folder started: %v", err)
	}
}

func TestMCPSecretsAreInThePrivateFileAndNeverInArgv(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "none")
	ws.Folder, ws.Session, ws.ReadOnly, ws.DenyGlobs, ws.NoWriteGlobs, ws.ReadRoots, ws.DenyPaths = "", "", nil, nil, nil, nil, nil
	ws.MCP = []orch.WorkMCP{{Name: "devops", Command: "/usr/local/bin/devops-mcp", Args: []string{"--stdio"}, Env: []string{"DEVOPS_TOKEN=tok-123"}, Tools: []string{"pm2.list", "nginx.list_sites"}}}
	svc, work := t.TempDir(), t.TempDir()
	runner := &captureRunner{}
	e := New(Config{Bin: "claude", Runner: runner, OwnLogin: true, managed: managedFixture(t)})
	var mcpPath string
	runner.processes = nil
	if _, err := e.RunWorkspace(t.Context(), ports.Turn{Home: svc, Workdir: work}, ws, nil); err != nil {
		t.Fatal(err)
	}
	p := runner.processes[0]
	if strings.Contains(strings.Join(p.Argv, " "), "tok-123") || strings.Contains(strings.Join(p.Env, " "), "tok-123") {
		t.Fatalf("the secret reached argv or the CLI environment: %v %v", p.Argv, p.Env)
	}
	i := slices.Index(p.Argv, "--mcp-config")
	if i < 0 {
		t.Fatalf("no MCP config: %v", p.Argv)
	}
	mcpPath = p.Argv[i+1]
	if !strings.HasPrefix(mcpPath, svc) {
		t.Fatalf("the MCP file must be in the service folder: %s", mcpPath)
	}
	if args := p.Argv; args[slices.Index(args, "--tools")+1] != "" {
		t.Fatalf("a folderless turn must offer no built-in tool: %v", args)
	}
	cfg := mcpConfig(ws.MCP)
	raw, _ := json.Marshal(cfg)
	if !strings.Contains(string(raw), "tok-123") {
		t.Fatalf("the server does not get its secret: %s", raw)
	}
	s := workSettings(ws, nil, testCLITmp)
	allow := s["permissions"].(map[string]any)["allow"].([]string)
	// Claude Code offers the server's "pm2.list" as mcp__devops__pm2_list and matches a rule against that spelling only.
	if !slices.Equal(allow, []string{"mcp__devops__pm2_list", "mcp__devops__nginx_list_sites"}) {
		t.Fatalf("allow-list = %v, want exactly the granted tool", allow)
	}
}

func TestRunWorkspaceRefusesAFolderSwappedAfterTheLastCheck(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	svc, work := t.TempDir(), t.TempDir()
	var swapped atomic.Bool
	ws.Verify = func() error {
		if swapped.Load() {
			return errors.New("replaced")
		}
		return nil
	}
	runner := &swapRunner{onRun: func() { swapped.Store(true) }}
	e := New(Config{Bin: "claude", Runner: runner, OwnLogin: true, managed: managedFixture(t)})
	// Swapped before the start: nothing starts.
	swapped.Store(true)
	if _, err := e.RunWorkspace(t.Context(), ports.Turn{Home: svc, Workdir: work}, ws, nil); !errors.Is(err, orch.ErrWorkspaceChanged) || !errors.Is(err, ports.ErrNotStarted) || runner.runs != 0 {
		t.Fatalf("a folder swapped before the start ran: err=%v runs=%d", err, runner.runs)
	}
	// Swapped while the CLI runs: the run is stopped and its result is not used.
	swapped.Store(false)
	if _, err := e.RunWorkspace(t.Context(), ports.Turn{Home: svc, Workdir: work}, ws, nil); !errors.Is(err, orch.ErrWorkspaceChanged) {
		t.Fatalf("the result of a run whose folder was swapped was kept: %v", err)
	}
}

// swapRunner runs the CLI as a stub that swaps the folder while it is running.
type swapRunner struct {
	captureRunner
	onRun func()
	runs  int
}

func (r *swapRunner) Run(ctx context.Context, _ ports.Process) ([]byte, error) {
	r.runs++
	r.onRun()
	<-ctx.Done() // the guard must stop the CLI
	return nil, ctx.Err()
}

type resolveFailRunner struct{ captureRunner }

func (*resolveFailRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{}, errors.New("no such binary")
}

func TestRunReportsAMissingBinaryBeforeItPreparesAnything(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	runner := &resolveFailRunner{}
	e := New(Config{Bin: "claude", Runner: runner, OwnLogin: true, managed: managedFixture(t)})
	// The profile is required, so the preparation would read the managed settings and write files into Home; neither happens.
	turn := ports.Turn{Home: filepath.Join(work, "no-such-home"), Workdir: work, ProfileRequired: true, Tools: "none"}
	_, err := e.Run(t.Context(), turn, nil)
	if err == nil || !errors.Is(err, ports.ErrNotStarted) || !strings.Contains(err.Error(), "no such binary") {
		t.Fatalf("a missing binary was not reported first: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(work, "no-such-home")); serr == nil {
		t.Fatal("files were prepared for a turn that cannot start")
	}
}

// A repository whose .git is a pointer file keeps that file: it is closed to the shell (denyWrite) and to the file tools (Edit).
func TestWorkSettingsProtectTheGitPointerFile(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	pointer := filepath.Join(ws.Folder, "mod", ".git")
	ws.ReadOnly = append(ws.ReadOnly, pointer)
	s := sandboxOf(t, workSettings(ws, nil, testCLITmp))
	fs := s["sandbox"].(map[string]any)["filesystem"].(map[string]any)
	if !slices.Contains(list(fs["denyWrite"]), pointer) {
		t.Errorf("the pointer file is writable by the shell: %v", fs["denyWrite"])
	}
	if perms := s["permissions"].(map[string]any); !slices.Contains(list(perms["deny"]), rule("Edit", pointer)) {
		t.Errorf("the pointer file is writable by the file tools: %v", perms["deny"])
	}
}
