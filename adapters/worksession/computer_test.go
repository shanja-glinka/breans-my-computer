package worksession

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

func TestComputerLaunchReplacesSandboxFlagsAndRefusesSharedHost(t *testing.T) {
	key := "a1b2c3d4e5f6a7b8"
	for _, executor := range []string{"claude", "codex"} {
		t.Run(executor, func(t *testing.T) {
			l := Launcher{Self: "/opt/hostworker", Real: true, Personal: true, Codex: "/opt/codex", Claude: "/opt/claude", Briefs: t.TempDir()}
			args := ws1.StartArgs{Computer: true, Key: key, Executor: executor, Model: "model", Effort: "medium", Profile: "write", SystemPrompt: "system"}
			out, err := l.launch(args, t.TempDir(), t.TempDir(), "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if executor == "codex" {
				if !slices.Contains(out.Argv, "--dangerously-bypass-approvals-and-sandbox") || slices.Contains(out.Argv, "-s") || slices.Contains(out.Argv, "-a") || slices.Contains(out.Argv, "on-request") {
					t.Fatalf("sandbox flags: %v", out.Argv)
				}
			} else {
				n := slices.Index(out.Argv, "--permission-mode")
				if n < 0 || out.Argv[n+1] != "bypassPermissions" {
					t.Fatalf("permission mode: %v", out.Argv)
				}
			}
			l.Personal = false
			l.Isolated = true
			if _, err := l.launch(args, t.TempDir(), t.TempDir(), "", nil); !errors.Is(err, ports.ErrIsolationRequired) {
				t.Fatalf("shared launch: %v", err)
			}
		})
	}
}

func TestComputerDesktopGuideAndNativeCatalogueStayInTheComputerSession(t *testing.T) {
	launcher := Launcher{
		Personal: true, Real: true, Self: "/opt/personal/hostworker", Codex: "/opt/codex", Claude: "/opt/claude",
		DesktopWrapper: "/opt/my computer/bin/breans", ComputerUseAvailable: true, Briefs: t.TempDir(),
	}
	for _, executor := range []string{"codex", "claude"} {
		t.Run(executor, func(t *testing.T) {
			for _, computer := range []bool{false, true} {
				args := ws1.StartArgs{
					Key: "a1b2c3d4e5f6a7b8", Computer: computer, Executor: executor, Profile: "write",
					SystemPrompt: "cooperator instructions", ResumeNativeID: "f2ecbb39-04cb-4c45-978a-d5d5c887b7ed",
				}
				out, err := launcher.launch(args, t.TempDir(), t.TempDir(), "", nil)
				if err != nil {
					t.Fatal(err)
				}
				hasGuide := slices.ContainsFunc(out.Argv, func(arg string) bool {
					return strings.Contains(arg, "'"+launcher.DesktopWrapper+"' desktop run") &&
						strings.Contains(arg, "desktop_busy") && strings.Contains(arg, "snapshot --app") && strings.Contains(arg, "условие остановки") && strings.Contains(arg, "перед правкой файла")
				})
				if hasGuide != computer {
					t.Errorf("managed desktop guide for Computer=%v: %v", computer, hasGuide)
				}
				hasCatalogue := slices.Contains(out.Argv, `mcp_servers.computer_use.args=["-action","codex-computer-use-catalogue"]`) &&
					slices.Contains(out.Argv, `mcp_servers.computer_use.enabled_tools=["list_apps"]`)
				if hasCatalogue != (computer && executor == "codex") {
					t.Errorf("native Computer Use catalogue for Computer=%v: %v", computer, hasCatalogue)
				}
				if computer && executor == "claude" && !slices.Contains(out.Argv, "--append-system-prompt") {
					t.Error("Claude did not receive shell desktop instructions")
				}
			}
		})
	}
}

// TestFakeComputerLaunchStaysInItsFolder: the stand's fake personal host runs the session of the computer only in its own
// folder (IMPL-077), never in another directory, and does not wrap the fake agent in the account's login shell.
func TestFakeComputerLaunchStaysInItsFolder(t *testing.T) {
	folder := t.TempDir()
	l := Launcher{Fake: true, Self: "/opt/hostworker", Personal: true, Briefs: t.TempDir(), FakeComputerHome: folder}
	args := ws1.StartArgs{Computer: true, Key: "a1b2c3d4e5f6a7b8", Executor: "codex", AgentName: "Кооператор", Profile: "write"}
	out, err := l.Launch(args, folder, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if out.LoginShell || len(out.Argv) == 0 || out.Argv[0] != l.Self || !slices.Contains(out.Argv, FakeSessionCommand) {
		t.Fatalf("fake computer argv: %v", out.Argv)
	}
	if _, err := l.Launch(args, t.TempDir(), t.TempDir(), ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fake computer outside its folder: %v", err)
	}
	l.FakeComputerHome = ""
	if _, err := l.Launch(args, folder, t.TempDir(), ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fake computer without a folder: %v", err)
	}
}

func TestComputerCodexTokenReachesAccountShellOnlyAfterTmuxValidation(t *testing.T) {
	const key = "a1b2c3d4e5f6a7b8"
	token := strings.Repeat("a", 64) // synthetic fixture token
	account, err := LookupAccount()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "argv")
	bin := filepath.Join(dir, "probe-tmux")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
if [ "$1" = -V ]; then printf '%s\n' 'tmux 3.7c'; exit 0; fi
shift 4
case "$1" in
has-session) printf '%s\n' 'no server running' >&2; exit 1 ;;
new-session) printf '%s\n' "$@" > "$RECORDED_TMUX_ARGV" ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	tmux, err := New(Config{Bin: bin, StateDir: filepath.Join(dir, "tmux"), Env: []string{"RECORDED_TMUX_ARGV=" + record}})
	if err != nil {
		t.Fatal(err)
	}
	l := Launcher{Self: "/opt/hostworker", Real: true, Personal: true, Codex: "/opt/codex", Briefs: tmux.Briefs()}
	args := ws1.StartArgs{
		Computer: true, Key: key, Executor: "codex", Profile: "write",
		ProductMCPAddress: "http://127.0.0.1:1234", ProductMCPToken: token,
	}
	launch, err := l.Launch(args, account.Home, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !launch.LoginShell || launch.ToolTokenFile == "" || len(launch.Argv) < 6 ||
		!slices.Equal(launch.Argv[:5], []string{l.Self, AgentShellCommand, "--tool-token-file", launch.ToolTokenFile, "--"}) {
		t.Fatal("the real Computer launch did not expose a structured private token handoff to Tmux")
	}
	spec := ports.WorkSessionSpec{
		Key: key, Dir: account.Home, Argv: launch.Argv, ToolTokenFile: launch.ToolTokenFile, LoginShell: launch.LoginShell, Cols: 80, Rows: 24,
	}
	if err := tmux.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSpace(string(raw)), "\n")
	separator := slices.Index(argv, "--")
	if separator < 0 || len(argv) < separator+4 || !slices.Equal(argv[separator+1:separator+3], []string{"/usr/bin/env", "-i"}) {
		t.Fatal("tmux did not launch the computer command under the clean account environment")
	}
	command := "exec " + shellQuote(l.Self) + " " + shellQuote(AgentShellCommand) + " " +
		shellQuote("--tool-token-file") + " " + shellQuote(launch.ToolTokenFile) + " " + shellQuote("--")
	if !strings.HasPrefix(argv[len(argv)-1], command+" ") || strings.Contains(string(raw), token) {
		t.Fatal("the account shell did not invoke the private token helper, or the token reached tmux argv")
	}
	info, err := os.Stat(launch.ToolTokenFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the payload was not left private for its session helper: %v", err)
	}

	spec.Dir = t.TempDir()
	if err := tmux.Start(t.Context(), spec); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the computer session accepted a directory outside the account home: %v", err)
	}
	if _, err := os.Stat(launch.ToolTokenFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused session left its private payload behind: %v", err)
	}
	unrelated := filepath.Join(dir, "unrelated")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Dir, spec.ToolTokenFile = account.Home, unrelated
	if err := tmux.Start(t.Context(), spec); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tmux accepted another path as its private token payload: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("an invalid path was deleted: %v", err)
	}
}

func TestComputerConsentPreservesExistingConfigAndRejectsInvalidJSON(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"projects":{"keep":true,"/home/owner":{"lastCost":1}},"oauthAccount":{"accountUuid":"account"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := acceptComputerConsent(home, "/home/owner"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if string(config["bypassPermissionsModeAccepted"]) != "true" || string(config["projects"]) != `{"/home/owner":{"hasTrustDialogAccepted":true,"lastCost":1},"keep":true}` || string(config["oauthAccount"]) != `{"accountUuid":"account"}` {
		t.Fatalf("consent dropped existing configuration or did not trust the session folder: %s", raw)
	}
	for _, bad := range []string{"null", "[", `[]`, `{"projects":[]}`, `{"projects":{"/home/owner":true}}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := acceptComputerConsent(home, "/home/owner"); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
}

// TestComputerSessionKeepsTheProgramsProviderSignInFolders checks the live defect of 9.12: the program runs with
// CLAUDE_CONFIG_DIR=~/.claude-work, and the session of the computer, started in a clean environment, must get the same folder, or the
// CLI reads its default folder and stops at its login screen. The program's PATH replaces the system default, so a profile
// launcher (claude-work runs "claude" by name) finds its CLI; nothing else of the program's environment crosses.
func TestComputerSessionKeepsTheProgramsProviderSignInFolders(t *testing.T) {
	account, err := LookupAccount()
	if err != nil {
		t.Skip("no account of the current user")
	}
	work := filepath.Join(account.Home, ".claude-work")
	env := []string{
		"PATH=/opt/secret/bin", "SECRET_TOKEN=leak", "CLAUDE_CONFIG_DIR=/elsewhere", "CLAUDE_CONFIG_DIR=" + work,
		"CODEX_HOME=relative/codex", "LANG=C.UTF-8",
	}
	argv, err := computerArgv("a1b2c3d4e5f6a7b8", account.Home, []string{"/opt/claude", "--model", "m"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "/usr/bin/env" || argv[1] != "-i" {
		t.Fatalf("the session must start in a clean environment: %q", argv)
	}
	if !slices.Contains(argv, "CLAUDE_CONFIG_DIR="+work) || slices.Contains(argv, "CLAUDE_CONFIG_DIR=/elsewhere") {
		t.Fatalf("the program's Claude sign-in folder must reach the session, once and the last value: %q", argv)
	}
	line := strings.Join(argv, " ")
	if !slices.Contains(argv, "PATH=/opt/secret/bin") || slices.ContainsFunc(argv, func(a string) bool { return a == "PATH=/usr/bin:/bin:/usr/sbin:/sbin" }) {
		t.Fatalf("the session must run with the program's PATH, once: %q", argv)
	}
	for _, bad := range []string{"SECRET_TOKEN", "CODEX_HOME"} {
		if strings.Contains(line, bad) {
			t.Fatalf("%q crossed into the clean environment: %q", bad, argv)
		}
	}
	shell := slices.IndexFunc(argv, func(a string) bool { return a == "-c" }) - 2
	if shell < 0 || strings.Contains(argv[shell], "=") {
		t.Fatalf("the provider folders must come before the shell: %q", argv)
	}
	plain, err := computerArgv("a1b2c3d4e5f6a7b8", account.Home, []string{"/opt/claude"}, nil)
	if err != nil || strings.Contains(strings.Join(plain, " "), "CLAUDE_CONFIG_DIR") || !slices.Contains(plain, "PATH=/usr/bin:/bin:/usr/sbin:/sbin") {
		t.Fatalf("without a chosen folder the CLI keeps its default: %q, %v", plain, err)
	}
}

// TestComputerConsentGoesToTheChosenClaudeFolder checks that the one-time consent of the computer's session is written into the
// configuration the CLI reads: <CLAUDE_CONFIG_DIR>/.claude.json when the program runs with a chosen folder.
func TestComputerConsentGoesToTheChosenClaudeFolder(t *testing.T) {
	folder := t.TempDir()
	if err := acceptComputerConsent(folder, "/home/owner"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(folder, ".claude.json"))
	if err != nil || !strings.Contains(string(raw), "bypassPermissionsModeAccepted") || !strings.Contains(string(raw), `"/home/owner":{"hasTrustDialogAccepted":true}`) {
		t.Fatalf("consent in the chosen folder: %q, %v", raw, err)
	}
}
