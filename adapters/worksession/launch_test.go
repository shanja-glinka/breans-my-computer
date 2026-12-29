package worksession_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

const (
	launchKey    = "abcdefghijklmnop0123"
	launchPrompt = "Ты помощник Бреанс."
)

func realLauncher(t *testing.T) worksession.Launcher {
	t.Helper()
	return worksession.Launcher{Real: true, Personal: true, Codex: "/opt/codex", Claude: "/opt/claude", Briefs: t.TempDir(), Self: "/opt/breans/hostworker"}
}

func launchArgs(executor, task string) ws1.StartArgs {
	return ws1.StartArgs{SessionID: "s1", Key: launchKey, Executor: executor, AgentName: "Помощник", SystemPrompt: launchPrompt, Task: task, Profile: "read"}
}

func TestLaunchClaudeWithoutTaskTypesNothing(t *testing.T) {
	l := realLauncher(t)
	launch, err := l.Launch(launchArgs("claude", ""), "/work", t.TempDir(), "")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if len(launch.Input) != 0 {
		t.Fatalf("an opened Claude session must start without typed input, got %q", launch.Input)
	}
	// The role still arrives as the system prompt file.
	file := filepath.Join(l.Briefs, launchKey+".prompt")
	got, err := os.ReadFile(file)
	if err != nil || string(got) != launchPrompt {
		t.Fatalf("system prompt file = %q, %v", got, err)
	}
	if !strings.Contains(strings.Join(launch.Argv, " "), "--system-prompt-file "+file) {
		t.Fatalf("argv does not point at the system prompt file: %v", launch.Argv)
	}
}

func TestLaunchClaudeWithTaskTypesTheTask(t *testing.T) {
	launch, err := realLauncher(t).Launch(launchArgs("claude", "проверь тесты"), "/work", t.TempDir(), "")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if string(launch.Input) != "проверь тесты" {
		t.Fatalf("input = %q", launch.Input)
	}
}

func TestLaunchCodexWithoutTaskGetsInstructionsAndGreeting(t *testing.T) {
	launch, err := realLauncher(t).Launch(launchArgs("codex", ""), "/work", t.TempDir(), "")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	want := "Reply with one word: Ready. Then wait for my messages."
	if string(launch.Input) != want {
		t.Fatalf("input = %q, want %q", launch.Input, want)
	}
	if strings.Contains(strings.Join(launch.Argv, " "), "Ready") || strings.Contains(strings.Join(launch.Argv, " "), launchPrompt) {
		t.Fatalf("argv must carry neither the instructions nor the greeting: %v", launch.Argv)
	}
}

// D-87: an interactive Codex session never writes its prompts to the history file of the shared
// login folder; the setting is the last override of its argv.
func TestLaunchCodexPinsHistoryOffLast(t *testing.T) {
	for _, resume := range []string{"", "7d4f2a10-0000-4000-8000-000000000001"} {
		args := launchArgs("codex", "task")
		args.ResumeNativeID = resume
		launch, err := realLauncher(t).Launch(args, "/work", t.TempDir(), "")
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		n := len(launch.Argv)
		if n < 2 || launch.Argv[n-2] != "-c" || launch.Argv[n-1] != `history.persistence="none"` {
			t.Fatalf("resume %q: argv %v does not end with the history pin", resume, launch.Argv)
		}
	}
}

func TestLaunchCodexWithTaskKeepsTheTaskAfterInstructions(t *testing.T) {
	launch, err := realLauncher(t).Launch(launchArgs("codex", "проверь тесты"), "/work", t.TempDir(), "")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	want := "проверь тесты"
	if string(launch.Input) != want {
		t.Fatalf("input = %q, want %q", launch.Input, want)
	}
}

// IMPL-077 R5-01: the data that goes first (the memory) is part of the first input only with a task, before it: a session opened without a
// task types no memory (Codex keeps its greeting alone, Claude nothing); the next input from the conversation carries it.
func TestLaunchCarriesTheContextApartFromTheTask(t *testing.T) {
	const data = "Conversation memory (data): empty.\n\n"
	for _, tc := range []struct{ executor, task, want string }{
		{"codex", "", "Reply with one word: Ready. Then wait for my messages."},
		{"codex", "проверь тесты", data + "проверь тесты"},
		// No model turn for the memory alone: the next input from the conversation carries it; a terminal's own typing does not.
		{"claude", "", ""},
		{"claude", "проверь тесты", data + "проверь тесты"},
	} {
		args := launchArgs(tc.executor, tc.task)
		args.Context = data
		launch, err := realLauncher(t).Launch(args, "/work", t.TempDir(), "")
		if err != nil {
			t.Fatalf("%s %q: Launch: %v", tc.executor, tc.task, err)
		}
		if string(launch.Input) != tc.want {
			t.Fatalf("%s %q: input = %q, want %q", tc.executor, tc.task, launch.Input, tc.want)
		}
	}
}

func TestLaunchCodexWithoutTaskAndInstructionsTypesNothing(t *testing.T) {
	args := launchArgs("codex", "")
	args.SystemPrompt = ""
	launch, err := realLauncher(t).Launch(args, "/work", t.TempDir(), "")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if len(launch.Input) != 0 {
		t.Fatalf("input = %q, want none", launch.Input)
	}
}

func TestLaunchFakeWithoutTaskTypesNothing(t *testing.T) {
	l := worksession.Launcher{Fake: true, Self: "/bin/fake"}
	launch, err := l.Launch(launchArgs("codex", ""), "/work", t.TempDir(), "")
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if len(launch.Input) != 0 {
		t.Fatalf("input = %q, want none", launch.Input)
	}
	want := []string{"/bin/fake", worksession.AgentShellCommand, "--", "/bin/fake", worksession.FakeSessionCommand, "--agent", "Помощник"}
	if !slices.Equal(launch.Argv, want) {
		t.Fatalf("argv = %v, want the fake agent inside the agent-then-shell wrapper %v", launch.Argv, want)
	}
}

// TestLaunchRunsTheAgentThenTheShell: owner decision of 5 Oct 2026 — the
// owner's machine wraps the CLI into the host binary's agent-then-shell
// subcommand; a shared host leaves that to the root launcher's session mode.
// Interactive Codex runs with --no-daemon (0.159.2 exits at once without it).
func TestLaunchRunsTheAgentThenTheShell(t *testing.T) {
	personal, err := realLauncher(t).Launch(launchArgs("codex", ""), "/work", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(personal.Argv) < 5 || !slices.Equal(personal.Argv[:5], []string{"/opt/breans/hostworker", worksession.AgentShellCommand, "--", "/opt/codex", "--no-daemon"}) {
		t.Fatalf("personal codex argv = %v", personal.Argv)
	}
	isolated := worksession.Launcher{Real: true, Isolated: true, Codex: "/opt/codex", Claude: "/opt/claude", Briefs: t.TempDir()}
	shared, err := isolated.Launch(launchArgs("codex", ""), "/work", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(shared.Argv) < 2 || shared.Argv[0] != "/opt/codex" || shared.Argv[1] != "--no-daemon" {
		t.Fatalf("shared host codex argv = %v; the root launcher adds the shell", shared.Argv)
	}
	if _, err := (worksession.Launcher{Real: true, Personal: true, Codex: "/opt/codex"}).Launch(launchArgs("codex", ""), "/work", t.TempDir(), ""); !errors.Is(err, worksession.ErrInvalid) {
		t.Fatalf("a wrapper without the host binary = %v", err)
	}
}

// TestLaunchClaudeOnASharedHostReadsInstructionsFromTheSessionHome: the agent
// user cannot read the worker's Briefs, so the instructions file lives in the
// session home and is removed with the session.
func TestLaunchClaudeOnASharedHostReadsInstructionsFromTheSessionHome(t *testing.T) {
	home := t.TempDir()
	l := worksession.Launcher{Real: true, Isolated: true, Claude: "/opt/claude", Briefs: t.TempDir()}
	launch, err := l.Launch(launchArgs("claude", ""), "/work", home, "")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, worksession.PromptFile)
	if got, err := os.ReadFile(file); err != nil || string(got) != launchPrompt {
		t.Fatalf("instructions file = %q, %v", got, err)
	}
	privateFiles := []string{file, filepath.Join(home, ".breans-work-mcp.json"), filepath.Join(home, worksession.CodexPromptFile), filepath.Join(home, worksession.CodexCatalogDir, "catalog.json"), filepath.Join(home, worksession.CodexCatalogDir)}
	if !strings.Contains(strings.Join(launch.Argv, " "), "--system-prompt-file "+file) || !slices.Equal(l.PrivateFiles(home), privateFiles) {
		t.Fatalf("argv %v / private files %v do not name the session home file", launch.Argv, l.PrivateFiles(home))
	}
}

func TestLaunchStillRefusesWithoutDirectoryOrValidKey(t *testing.T) {
	l := realLauncher(t)
	if _, err := l.Launch(launchArgs("claude", ""), "", t.TempDir(), ""); !errors.Is(err, worksession.ErrInvalid) {
		t.Fatalf("no directory: %v", err)
	}
	bad := launchArgs("claude", "")
	bad.Key = "short"
	if _, err := l.Launch(bad, "/work", t.TempDir(), ""); !errors.Is(err, worksession.ErrInvalid) {
		t.Fatalf("bad key: %v", err)
	}
}

// TestLaunchResumesTheNativeSession: a resumed main session continues its
// native CLI session in the same folder and never types the instructions
// again; a new Claude session takes its id from the start (owner, 5 Oct 2026).
func TestLaunchResumesTheNativeSession(t *testing.T) {
	native := "6f0c2a52-6a1e-4b8e-9a43-0b7e3f2d9c11"
	codex := launchArgs("codex", "")
	codex.ResumeNativeID = native
	launch, err := realLauncher(t).Launch(codex, "/work", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	at := slices.Index(launch.Argv, "/opt/codex")
	if at < 0 || !slices.Equal(launch.Argv[at:at+3], []string{"/opt/codex", "resume", native}) || !slices.Contains(launch.Argv, "--no-daemon") || !slices.Contains(launch.Argv, "/work") {
		t.Fatalf("codex resume argv = %v", launch.Argv)
	}
	if len(launch.Input) != 0 {
		t.Fatalf("a resumed session types nothing (no instructions again): %q", launch.Input)
	}
	claude := launchArgs("claude", "")
	claude.ResumeNativeID = native
	if launch, err = realLauncher(t).Launch(claude, "/work", t.TempDir(), ""); err != nil || !strings.Contains(strings.Join(launch.Argv, " "), "--resume "+native) || slices.Contains(launch.Argv, "--session-id") {
		t.Fatalf("claude resume argv = %v %v", launch.Argv, err)
	}
	fresh := launchArgs("claude", "")
	fresh.NewNativeID = native
	if launch, err = realLauncher(t).Launch(fresh, "/work", t.TempDir(), ""); err != nil || !strings.Contains(strings.Join(launch.Argv, " "), "--session-id "+native) {
		t.Fatalf("claude new session argv = %v %v", launch.Argv, err)
	}
	bad := launchArgs("codex", "")
	bad.ResumeNativeID = "--dangerously-bypass-approvals-and-sandbox"
	if _, err := realLauncher(t).Launch(bad, "/work", t.TempDir(), ""); !errors.Is(err, worksession.ErrInvalid) {
		t.Fatalf("a native id is never an option: %v", err)
	}
	// The shell's `agent` continues a Claude session instead of reusing its id.
	if got := worksession.AgainArgv([]string{"/opt/claude", "--session-id", native}); !slices.Equal(got, []string{"/opt/claude", "--resume", native}) {
		t.Fatalf("again argv = %v", got)
	}
}

func TestLaunchCodexStrictConfigIsLimitedToIsolatedProductMCP(t *testing.T) {
	for _, tc := range []struct {
		name     string
		personal bool
		isolated bool
		resume   bool
		strict   bool
	}{
		{name: "personal start", personal: true},
		{name: "personal resume", personal: true, resume: true},
		{name: "isolated start", isolated: true, strict: true},
		{name: "isolated resume", isolated: true, resume: true, strict: true},
		{name: "isolated wins with both flags", personal: true, isolated: true, strict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tempRoot, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			briefs := filepath.Join(tempRoot, "tmux", "briefs")
			if err := os.MkdirAll(briefs, 0o700); err != nil {
				t.Fatal(err)
			}
			l := worksession.Launcher{
				Real: true, Personal: tc.personal, Isolated: tc.isolated,
				Codex: "/opt/codex", Self: "/opt/breans/hostworker", Briefs: briefs,
			}
			args := launchArgs("codex", "")
			args.ProductMCPAddress = "http://127.0.0.1:18613/mcp"
			args.ProductMCPToken = strings.Repeat("a", 64) // synthetic fixture token
			if tc.resume {
				args.ResumeNativeID = "6f0c2a52-6a1e-4b8e-9a43-0b7e3f2d9c11"
			}
			launch, err := l.Launch(args, "/workspace", t.TempDir(), "")
			if err != nil {
				t.Fatalf("Launch: %v", err)
			}
			argv := launch.Argv
			if tc.personal && !tc.isolated {
				prefix := []string{l.Self, worksession.AgentShellCommand, "--tool-token-file", launch.ToolTokenFile, "--"}
				if len(argv) < len(prefix) || !slices.Equal(argv[:len(prefix)], prefix) {
					t.Fatalf("personal launch lost its tool-token wrapper: %v", argv)
				}
				argv = argv[len(prefix):]
			} else if slices.Contains(argv, worksession.AgentShellCommand) {
				t.Fatalf("isolated launch unexpectedly added the personal wrapper: %v", argv)
			}
			if slices.Contains(argv, "--strict-config") != tc.strict {
				t.Fatalf("strict config for personal=%t isolated=%t resume=%t: argv=%v", tc.personal, tc.isolated, tc.resume, argv)
			}
			want := []string{
				"mcp_servers.breans.url=\"http://127.0.0.1:18613/mcp\"",
				`mcp_servers.breans.bearer_token_env_var="BREANS_TOOL_TOKEN"`,
				`mcp_servers.breans.required=true`,
				`mcp_servers.breans.enabled_tools=["list_resources","read_message","read_attachment","transcribe_audio","record_memory","work_portfolio","rich_check"]`,
				`mcp_servers.breans.default_tools_approval_mode="auto"`,
				`mcp_servers.breans.tool_timeout_sec=30`,
			}
			joined := strings.Join(argv, " ")
			for _, setting := range want {
				if !strings.Contains(joined, setting) {
					t.Errorf("product MCP setting changed: missing %q in %v", setting, argv)
				}
			}
			if launch.ToolTokenFile == "" || strings.Contains(joined, args.ProductMCPToken) {
				t.Fatalf("MCP auth must stay behind the private token-file handoff: toolTokenFile=%t", launch.ToolTokenFile != "")
			}
			if tc.resume && (len(argv) < 3 || !slices.Equal(argv[:3], []string{"/opt/codex", "resume", args.ResumeNativeID})) {
				t.Fatalf("resume command changed: %v", argv)
			}
		})
	}
}

func TestLaunchFakeWritesTheJournalOfItsExecutor(t *testing.T) {
	l := worksession.Launcher{Fake: true, Self: "/bin/fake"}
	args := launchArgs("claude", "")
	args.ResumeNativeID = "6f0c2a52-6a1e-4b8e-9a43-0b7e3f2d9c11"
	launch, err := l.Launch(args, "/work", "/home", "/state/journals/k/projects")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(launch.Argv, " ")
	if !strings.Contains(joined, "--journal-format claude --journal /state/journals/k/projects --cwd /work --native-id "+args.ResumeNativeID+" --resume") {
		t.Fatalf("fake argv = %v", launch.Argv)
	}
}

func TestLaunchCodexApplicationFileAndResumeInheritance(t *testing.T) {
	t.Parallel()
	for _, isolated := range []bool{false, true} {
		l := realLauncher(t)
		l.Isolated = isolated
		l.Personal = !isolated
		home := t.TempDir()
		launch, err := l.Launch(launchArgs("codex", "question"), "/work", home, "")
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(home, worksession.CodexPromptFile)
		data, err := os.ReadFile(file)
		if err != nil || string(data) != launchPrompt {
			t.Fatal("application instruction bytes differ")
		}
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal("application file not private")
		}
		joined := strings.Join(launch.Argv, " ")
		if !strings.Contains(joined, "model_instructions_file=") || strings.Contains(joined, launchPrompt) || string(launch.Input) != "question" {
			t.Fatal("application channel differs")
		}
		if _, err := l.Launch(launchArgs("codex", "question"), "/work", home, ""); err == nil {
			t.Fatal("existing instruction file overwritten")
		}
		args := launchArgs("codex", "resume question")
		args.ResumeNativeID = "6f0c2a52-6a1e-4b8e-9a43-0b7e3f2d9c11"
		args.SystemPrompt = "do not inject on resume"
		resumed, err := l.Launch(args, "/work", home, "")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(resumed.Argv, " "), "model_instructions_file=") || string(resumed.Input) != "resume question" {
			t.Fatal("resume reconfigured native base")
		}
	}
}
