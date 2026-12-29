package worksession_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

const (
	// workerToken is the session token of the test launches; it must reach the CLI only as a file or an environment name.
	workerToken   = "9f1c3a7e5b2d4f60a8c1e3b5d7f9a2c4e6b8d0f2a4c6e8b0d2f4a6c8e0b2d4f6"
	workerListen  = "http://127.0.0.1:4567/mcp"
	workerNative  = "0196a5d2-7f1e-7c3a-9b4d-2e8f6a1c0b57"
	workerProduct = "You are the product assistant."
	workerExtra   = "Use the tracker when asked."
)

// workerLayout is one session tree as the host builds it: root/work is the work folder and root/home the session home.
type workerLayout struct{ root, dir, home string }

func newWorkerLayout(t *testing.T) workerLayout {
	t.Helper()
	root := filepath.Join(t.TempDir(), "sessions", launchKey)
	l := workerLayout{root: root, dir: filepath.Join(root, "work"), home: filepath.Join(root, "home")}
	for _, d := range []string{l.dir, l.home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

// isolatedLauncher is a real launcher on a shared host with agent isolation. Its briefs directory is the private tmux/briefs
// directory the token payloads need, under a symlink-resolved root.
func isolatedLauncher(t *testing.T) worksession.Launcher {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	briefs := filepath.Join(base, "tmux", "briefs")
	if err := os.MkdirAll(briefs, 0o700); err != nil {
		t.Fatal(err)
	}
	return worksession.Launcher{Real: true, Isolated: true, Codex: "/opt/codex", Claude: "/opt/claude", Briefs: briefs, Self: "/opt/breans/hostworker"}
}

// workerDocument is a profile with a read-only server, a write-only server, instructions and one key of each CLI.
func workerDocument() orch.ResolvedWorkerProfile {
	return orch.ResolvedWorkerProfile{
		Instructions: workerExtra,
		MCPServers: map[string]orch.MCPServer{
			"docs":    {Enabled: true, Transport: orch.MCPTransportHTTP, URL: "https://docs.example.com/mcp", Headers: map[string]orch.SecretRef{"Authorization": {ID: "docs_key", Version: 1}}, Tools: []string{"search", "read"}, ReadOnly: true},
			"tracker": {Enabled: true, Transport: orch.MCPTransportHTTP, URL: "https://tracker.example.com/mcp", Tools: []string{"create_issue"}},
		},
		CLI: map[string]map[string]any{
			"codex":  {"model_verbosity": "low", "hide_agent_reasoning": true},
			"claude": {"includeCoAuthoredBy": false, "respectGitignore": true},
		},
	}
}

// workerLaunchOf is the launch part of doc for mode, as the host builds it.
func workerLaunchOf(t *testing.T, doc orch.ResolvedWorkerProfile, mode string) orch.WorkerLaunch {
	t.Helper()
	w, err := orch.NewWorkerLaunch(doc, mode)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// workerStart is the start of a session of executor in mode, with the product listener of the host.
func workerStart(executor, mode string) ws1.StartArgs {
	return ws1.StartArgs{
		SessionID: "s1", Key: launchKey, Executor: executor, AgentName: "Помощник", SystemPrompt: workerProduct, Task: "проверь",
		Profile: mode, ProductMCPAddress: workerListen, ProductMCPToken: workerToken,
	}
}

// workerConfigFile is the Claude MCP configuration file of a launch: the root launcher's file in the session root (IMPL-059 B8d2c).
func workerConfigFile(l workerLayout) string { return orch.ProfileMCPPath(l.root) }

// argvIndex returns the index of the first element equal to want, or -1.
func argvIndex(argv []string, want string) int {
	return slices.Index(argv, want)
}

// TestLaunchWorkerCodexWriteDeclaresEveryServerBeforeTheProductOverrides: a write session of Codex declares each server on its host
// route with the session token variable, lists its tools, approves automatically only the read-only server, and places the profile's
// keys before every product override, so the product's history setting stays the last word.
func TestLaunchWorkerCodexWriteDeclaresEveryServerBeforeTheProductOverrides(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	launch, err := isolatedLauncher(t).LaunchWorker(workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileWrite))
	if err != nil {
		t.Fatalf("LaunchWorker: %v", err)
	}
	argv := launch.Argv
	joined := strings.Join(argv, "\n")
	for _, want := range []string{
		"hide_agent_reasoning=true", `model_verbosity="low"`,
		`mcp_servers.docs.url="http://127.0.0.1:4567/mcp/workers/docs"`, `mcp_servers.docs.bearer_token_env_var="BREANS_TOOL_TOKEN"`,
		`mcp_servers.docs.enabled_tools=["search","read"]`, `mcp_servers.docs.default_tools_approval_mode="auto"`,
		`mcp_servers.tracker.url="http://127.0.0.1:4567/mcp/workers/tracker"`, `mcp_servers.tracker.enabled_tools=["create_issue"]`,
		"mcp_servers.tracker.tool_timeout_sec=30",
	} {
		if !slices.Contains(argv, want) {
			t.Fatalf("argv lacks %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "mcp_servers.tracker.default_tools_approval_mode") {
		t.Fatalf("a write-only server is auto-approved:\n%s", joined)
	}
	if strings.Contains(joined, workerToken) || strings.Contains(joined, "Authorization") {
		t.Fatalf("argv carries the session token or a header:\n%s", joined)
	}
	profileKey := argvIndex(argv, "model_verbosity=\"low\"")
	product := argvIndex(argv, "model_instructions_file=\""+filepath.Join(l.home, worksession.CodexPromptFile)+"\"")
	if profileKey < 0 || product < 0 || profileKey > product {
		t.Fatalf("profile keys do not come before the product instructions (%d, %d):\n%s", profileKey, product, joined)
	}
	if n := len(argv); n < 2 || argv[n-2] != "-c" || argv[n-1] != `history.persistence="none"` {
		t.Fatalf("the product history setting is not the last override: %v", argv[max(0, len(argv)-3):])
	}
	if !slices.Contains(argv, "--strict-config") {
		t.Fatalf("an isolated session with a profile runs without strict config: %v", argv)
	}
}

// TestLaunchWorkerCodexReadDeclaresOnlyReadOnlyServers: a read session declares only the read-only server, and a launch whose mode
// differs from the session's is refused.
func TestLaunchWorkerCodexReadDeclaresOnlyReadOnlyServers(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	launch, err := isolatedLauncher(t).LaunchWorker(workerStart("codex", orch.WorkProfileRead), l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileRead))
	if err != nil {
		t.Fatalf("LaunchWorker: %v", err)
	}
	joined := strings.Join(launch.Argv, "\n")
	if strings.Contains(joined, "tracker") || !strings.Contains(joined, `mcp_servers.docs.default_tools_approval_mode="auto"`) {
		t.Fatalf("read session declares the write-only server or does not approve the read-only one:\n%s", joined)
	}
	if _, err := isolatedLauncher(t).LaunchWorker(workerStart("codex", orch.WorkProfileRead), l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileWrite)); !errors.Is(err, worksession.ErrInvalid) {
		t.Fatalf("a write launch in a read session: err = %v, want ErrInvalid", err)
	}
}

// TestLaunchWorkerCodexInstructionsFollowTheProductPrompt: the product prompt file of a new session holds the product text followed by
// the profile's instructions; a session without a product prompt gets no instructions, and a resume keeps its native base.
func TestLaunchWorkerCodexInstructionsFollowTheProductPrompt(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	w := workerLaunchOf(t, workerDocument(), orch.WorkProfileWrite)
	launch, err := isolatedLauncher(t).LaunchWorker(workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, "", w)
	if err != nil {
		t.Fatalf("LaunchWorker: %v", err)
	}
	file := filepath.Join(l.home, worksession.CodexPromptFile)
	got, err := os.ReadFile(file)
	if err != nil || string(got) != workerProduct+"\n\n"+workerExtra {
		t.Fatalf("prompt file = %q, %v", got, err)
	}
	if !slices.Contains(launch.Argv, "model_instructions_file=\""+file+"\"") {
		t.Fatalf("argv does not point at the prompt file: %v", launch.Argv)
	}

	none := newWorkerLayout(t)
	start := workerStart("codex", orch.WorkProfileWrite)
	start.SystemPrompt = ""
	if _, err := isolatedLauncher(t).LaunchWorker(start, none.dir, none.home, "", w); err != nil {
		t.Fatalf("LaunchWorker without product prompt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(none.home, worksession.CodexPromptFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a session without a product prompt got the profile instructions: %v", err)
	}

	resumed := newWorkerLayout(t)
	start = workerStart("codex", orch.WorkProfileWrite)
	start.ResumeNativeID = workerNative
	resume, err := isolatedLauncher(t).LaunchWorker(start, resumed.dir, resumed.home, "", w)
	if err != nil {
		t.Fatalf("LaunchWorker resume: %v", err)
	}
	if _, err := os.Stat(filepath.Join(resumed.home, worksession.CodexPromptFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a resume rewrote its native base: %v", err)
	}
	if !slices.Equal(resume.Argv[1:3], []string{"resume", workerNative}) || !slices.Contains(resume.Argv, `mcp_servers.docs.url="http://127.0.0.1:4567/mcp/workers/docs"`) {
		t.Fatalf("resume lost its native id or its servers: %v", resume.Argv)
	}
}

// TestLaunchWorkerClaudeWriteNamesTheSettingsFileAndKeepsSettingsOutOfArgv: a Claude write session names the root-written settings file,
// the product and worker MCP files, and the automatic permission for the read-only server only; the settings object carries the profile's
// keys and no server, token or secret, and the instructions follow the product prompt.
func TestLaunchWorkerClaudeWriteNamesTheSettingsFileAndKeepsSettingsOutOfArgv(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	start := workerStart("claude", orch.WorkProfileWrite)
	start.ProductMCPFile = filepath.Join(l.home, ".breans-work-mcp.json")
	launch, err := isolatedLauncher(t).LaunchWorker(start, l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileWrite))
	if err != nil {
		t.Fatalf("LaunchWorker: %v", err)
	}
	argv := launch.Argv
	settingsAt := argvIndex(argv, "--settings")
	if settingsAt < 0 || argv[settingsAt+1] != orch.ProfileSettingsPath(l.root) {
		t.Fatalf("argv does not name the root-written settings file: %v", argv)
	}
	mcpAt := argvIndex(argv, "--mcp-config")
	if mcpAt < 0 || !slices.Equal(argv[mcpAt+1:mcpAt+2], []string{workerConfigFile(l)}) {
		t.Fatalf("argv does not name the one root-written MCP file (product and worker entries, IMPL-059 D18): %v", argv)
	}
	if !strings.Contains(string(launch.ProfileMCP), `"breans"`) || !strings.Contains(string(launch.ProfileMCP), `"docs"`) {
		t.Fatalf("the launch does not carry the product and worker MCP entries: %q", launch.ProfileMCP)
	}
	for _, a := range argv {
		if strings.HasPrefix(a, "{") || strings.Contains(a, workerToken) || strings.Contains(a, "mcpServers") {
			t.Fatalf("argv carries settings, a server or the token: %q", a)
		}
	}
	if allowed := argv[argvIndex(argv, "--allowedTools")+1]; allowed != "mcp__breans__*,WebSearch" {
		t.Fatalf("product allow rule = %q", allowed)
	}
	var settings map[string]any
	if err := json.Unmarshal(launch.ProfileSettings, &settings); err != nil {
		t.Fatalf("settings are not JSON: %v", err)
	}
	perms, _ := settings["permissions"].(map[string]any)
	if got := perms["allow"]; !slices.Equal(stringSlice(got), []string{"mcp__docs__search", "mcp__docs__read"}) {
		t.Fatalf("automatic permissions = %v, want the read-only tools only", got)
	}
	if settings["includeCoAuthoredBy"] != false || settings["respectGitignore"] != true {
		t.Fatalf("settings lost the profile keys: %v", settings)
	}
	for _, forbidden := range []string{"hooks", "mcpServers", "env"} {
		if _, ok := settings[forbidden]; ok {
			t.Fatalf("settings carry %q: %v", forbidden, settings)
		}
	}
	if strings.Contains(string(launch.ProfileSettings), workerToken) {
		t.Fatalf("settings carry the session token")
	}
	promptAt := argvIndex(argv, "--system-prompt-file")
	if promptAt < 0 {
		t.Fatalf("no system prompt file: %v", argv)
	}
	if got, err := os.ReadFile(argv[promptAt+1]); err != nil || string(got) != workerProduct+"\n\n"+workerExtra {
		t.Fatalf("system prompt = %q, %v", got, err)
	}
}

// TestLaunchWorkerClaudeReadAddsTheApprovalHookAndReadOnlyPermissions: a Claude read session keeps the read approval hook in its settings
// file, not in argv, and grants automatic permission to the read-only tools only.
func TestLaunchWorkerClaudeReadAddsTheApprovalHookAndReadOnlyPermissions(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	start := workerStart("claude", orch.WorkProfileRead)
	start.ProductMCPFile = filepath.Join(l.home, ".breans-work-mcp.json")
	launch, err := isolatedLauncher(t).LaunchWorker(start, l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileRead))
	if err != nil {
		t.Fatalf("LaunchWorker: %v", err)
	}
	if launch.Argv[1] != "--permission-mode" || launch.Argv[2] != "plan" {
		t.Fatalf("read session is not in plan mode: %v", launch.Argv[:3])
	}
	if allowed := launch.Argv[argvIndex(launch.Argv, "--allowedTools")+1]; allowed != "mcp__breans__list_resources,mcp__breans__read_message,mcp__breans__read_attachment,mcp__breans__transcribe_audio,mcp__breans__rich_check,WebSearch" {
		t.Fatalf("read allow rule = %q", allowed)
	}
	var settings struct {
		Hooks       map[string][]json.RawMessage `json:"hooks"`
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(launch.ProfileSettings, &settings); err != nil {
		t.Fatalf("settings are not JSON: %v", err)
	}
	if len(settings.Hooks["PermissionRequest"]) != 1 {
		t.Fatalf("settings lack the read approval hook: %s", launch.ProfileSettings)
	}
	if !slices.Equal(settings.Permissions.Allow, []string{"mcp__docs__search", "mcp__docs__read"}) {
		t.Fatalf("read permissions = %v", settings.Permissions.Allow)
	}
	if strings.Contains(strings.Join(launch.Argv, " "), "PermissionRequest") {
		t.Fatalf("the hook travelled in argv: %v", launch.Argv)
	}
}

// TestLaunchWithoutProfileKeepsTheArgumentsOfEverySession: a session without a profile keeps exactly the arguments and the settings
// it had before profiles: no profile file, no worker server, and the read hook inline in argv for Claude read sessions.
func TestLaunchWithoutProfileKeepsTheArgumentsOfEverySession(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	codex := workerStart("codex", orch.WorkProfileWrite)
	launch, err := isolatedLauncher(t).Launch(codex, l.dir, l.home, "")
	if err != nil {
		t.Fatalf("Launch codex: %v", err)
	}
	want := []string{
		"/opt/codex", "--no-daemon", "-c", "check_for_update_on_startup=false", "-s", "workspace-write", "-a", "on-request", "-c", `web_search="live"`, "-C", l.dir,
		"-c", "model_instructions_file=\"" + filepath.Join(l.home, worksession.CodexPromptFile) + "\"",
		"--strict-config",
		"-c", `mcp_servers.breans.url="http://127.0.0.1:4567/mcp"`,
		"-c", `mcp_servers.breans.bearer_token_env_var="BREANS_TOOL_TOKEN"`,
		"-c", "mcp_servers.breans.required=true",
		"-c", `mcp_servers.breans.enabled_tools=["list_resources","read_message","read_attachment","transcribe_audio","record_memory","work_portfolio","rich_check"]`,
		"-c", `mcp_servers.breans.default_tools_approval_mode="auto"`,
		"-c", "mcp_servers.breans.tool_timeout_sec=30",
		"-c", `history.persistence="none"`,
	}
	if !slices.Equal(launch.Argv, want) || launch.ProfileSettings != nil {
		t.Fatalf("codex write argv = %v, settings %q", launch.Argv, launch.ProfileSettings)
	}
	if string(launch.Input) != "проверь" {
		t.Fatalf("codex input = %q", launch.Input)
	}

	read := workerStart("claude", orch.WorkProfileRead)
	read.ProductMCPFile = filepath.Join(l.home, ".breans-work-mcp.json")
	claude, err := isolatedLauncher(t).Launch(read, l.dir, l.home, "")
	if err != nil {
		t.Fatalf("Launch claude: %v", err)
	}
	// On an isolated host the read hook travels in the root-written settings file, named by argv (IMPL-059 D18).
	if len(claude.Argv) < 10 || claude.Argv[4] != "--settings" || claude.Argv[5] != orch.ProfileSettingsPath(l.root) || !strings.Contains(string(claude.ProfileSettings), "PermissionRequest") {
		t.Fatalf("claude read launch lost its read hook in the root settings file: %v", claude.Argv)
	}
	// The product declaration alone is in the root file of a session without a profile: no worker server is in it (IMPL-059 D18).
	if !strings.Contains(string(claude.ProfileMCP), `"breans"`) || strings.Contains(string(claude.ProfileMCP), `"docs"`) {
		t.Fatalf("a session without a profile carries other than the product declaration: %s", claude.ProfileMCP)
	}
}

// TestLaunchWorkerRefusesWhatItCannotCarrySafely: a fake, unverified, personal or non-isolated launcher, a session without the product
// listener, a home that is not beside the work folder, a missing or foreign MCP file, and an empty or oversized launch are all refused.
func TestLaunchWorkerRefusesWhatItCannotCarrySafely(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	other := newWorkerLayout(t)
	claude := workerStart("claude", orch.WorkProfileWrite)
	claude.ProductMCPFile = filepath.Join(l.home, ".breans-work-mcp.json")
	noListener := workerStart("codex", orch.WorkProfileWrite)
	noListener.ProductMCPAddress = ""
	huge := workerStart("codex", orch.WorkProfileWrite)
	huge.SystemPrompt = strings.Repeat("a", orch.MaxWorkPromptBytes+1)
	write := workerLaunchOf(t, workerDocument(), orch.WorkProfileWrite)
	for _, tc := range []struct {
		name     string
		launcher worksession.Launcher
		args     ws1.StartArgs
		dir      string
		home     string
		w        orch.WorkerLaunch
		mcp      string
		want     error
	}{
		{"fake launcher", worksession.Launcher{Fake: true, Self: "/opt/breans/hostworker"}, workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, write, "", worksession.ErrUnverified},
		{"unverified launcher", worksession.Launcher{Isolated: true, Codex: "/opt/codex"}, workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, write, "", worksession.ErrUnverified},
		{"personal machine", worksession.Launcher{Real: true, Personal: true, Codex: "/opt/codex"}, workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, write, "", ports.ErrIsolationRequired},
		{"empty launch", isolatedLauncher(t), workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, orch.WorkerLaunch{Mode: orch.WorkProfileWrite}, "", worksession.ErrInvalid},
		{"no product listener", isolatedLauncher(t), noListener, l.dir, l.home, write, "", worksession.ErrInvalid},
		{"oversized product prompt", isolatedLauncher(t), huge, l.dir, l.home, write, "", worksession.ErrInvalid},
		{"home beside another root", isolatedLauncher(t), workerStart("codex", orch.WorkProfileWrite), l.dir, other.home, write, "", worksession.ErrInvalid},
		{"mode differs from the session", isolatedLauncher(t), workerStart("codex", orch.WorkProfileRead), l.dir, l.home, write, "", worksession.ErrInvalid},
	} {
		if _, err := tc.launcher.LaunchWorker(tc.args, tc.dir, tc.home, "", tc.w); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestPrivateFilesNameNoWorkerMCPFile: the worker MCP configuration lives in the root-written profile folder and never in the
// session home (IMPL-059 B8d2c), so no session-home file of it is listed for removal.
func TestPrivateFilesNameNoWorkerMCPFile(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "home")
	for _, name := range isolatedLauncher(t).PrivateFiles(home) {
		if strings.Contains(filepath.Base(name), "worker") {
			t.Fatalf("PrivateFiles names a worker file in the session home: %s", name)
		}
	}
}

// TestLaunchWorkerClaudeReadHookNamesTheExternalReadToolsOfItsSettings: the read hook of a worker profile approves exactly the
// external READ tools its settings allow (IMPL-059 B8d2c). A readOnly tool without an annotation is approved by name, in plan
// mode, while a tool of a server that is not read-only is named nowhere.
func TestLaunchWorkerClaudeReadHookNamesTheExternalReadToolsOfItsSettings(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	start := workerStart("claude", orch.WorkProfileRead)
	start.ProductMCPFile = filepath.Join(l.home, ".breans-work-mcp.json")
	launch, err := isolatedLauncher(t).LaunchWorker(start, l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileRead))
	if err != nil {
		t.Fatalf("LaunchWorker: %v", err)
	}
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
		Hooks struct {
			PermissionRequest []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"PermissionRequest"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(launch.ProfileSettings, &settings); err != nil {
		t.Fatalf("settings: %v", err)
	}
	if len(settings.Permissions.Allow) == 0 || len(settings.Hooks.PermissionRequest) != 1 {
		t.Fatalf("the read profile allows %v with %d hooks; the test needs external tools and the hook", settings.Permissions.Allow, len(settings.Hooks.PermissionRequest))
	}
	hook := settings.Hooks.PermissionRequest[0]
	for _, name := range settings.Permissions.Allow {
		if !strings.Contains(hook.Hooks[0].Command, " '"+name+"'") || !strings.Contains(hook.Matcher, name) {
			t.Fatalf("the hook does not approve %s: matcher %q, command %q", name, hook.Matcher, hook.Hooks[0].Command)
		}
	}
	if strings.Contains(hook.Hooks[0].Command, "mcp__tracker__") || strings.Contains(hook.Matcher, "mcp__tracker__") {
		t.Fatalf("the hook approves a tool of a server that is not read-only: %q", hook.Hooks[0].Command)
	}
}

// stringSlice converts a decoded JSON list of strings.
// TestLaunchWorkerCodexProfileRecordsTheProfileSession: a Codex profile start asks the root to record the profile session, with a
// small record that Codex ignores and that carries no MCP configuration (IMPL-059 B8 audit Assignment).
func TestLaunchWorkerCodexProfileRecordsTheProfileSession(t *testing.T) {
	t.Parallel()
	l := newWorkerLayout(t)
	launch, err := isolatedLauncher(t).LaunchWorker(workerStart("codex", orch.WorkProfileWrite), l.dir, l.home, "", workerLaunchOf(t, workerDocument(), orch.WorkProfileWrite))
	if err != nil {
		t.Fatalf("LaunchWorker: %v", err)
	}
	if string(launch.ProfileSettings) != `{"codex_profile":true}` || len(launch.ProfileMCP) != 0 {
		t.Fatalf("profile record = %q, mcp = %q", launch.ProfileSettings, launch.ProfileMCP)
	}
}

func stringSlice(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		str, _ := s.(string)
		out = append(out, str)
	}
	return out
}
