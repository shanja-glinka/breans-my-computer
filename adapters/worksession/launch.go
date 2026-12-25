package worksession

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/codexhistory"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/codexcatalogfile"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/codexpromptfile"
)

// ErrUnverified refuses a provider CLI whose interactive start with the
// pinned behavior and sandbox was not verified on this host (concept 09 §9
// T0); the session is never started as a degraded substitute.
var ErrUnverified = errors.New("interactive executor not verified on this host")

// Launcher builds interactive commands. With Fake every executor runs the
// fake agent of this binary (Self); otherwise Codex and Claude run only
// when Real confirms the T0 probe of this host, and only with the agent
// isolation of a shared host (Isolated) or on the owner's own machine
// (Personal, as the owner's user, like its own login) — never as the host
// worker's user on a shared host (09 §8). Private instructions go to
// a 0600 file: Claude's to Briefs (the runtime removes it on stop), or on a
// shared host to the session home the agent user can read; a new Codex
// session's to its session home, passed as model_instructions_file (resumes
// keep their native base). Argv carries no instruction text and no task.
//
// A worker profile (IMPL-059 B8d2b) reaches a launch only through [Launcher.LaunchWorker], on an isolated real CLI: its whitelisted
// keys and HTTP servers join the arguments of the CLI, its instructions follow the product prompt in the same file, and a Claude launch
// names the settings file the root launcher installs. Launch itself is unchanged for every session without a profile.
//
// Every session runs the agent first and then, in the same pane, a shell
// (owner decision, 5 Oct 2026): the root launcher's session mode does it on
// a shared host (Isolated, see agentlauncher), the host binary's
// [AgentShellCommand] (Self) everywhere else.
type Launcher struct {
	Fake   bool
	Self   string
	Real   bool
	Codex  string
	Claude string
	Briefs string
	// CodexModelCatalogFile optionally supplies a private complete catalog for fresh
	// Codex sessions. Resumes retain their native model metadata and are not upgraded.
	CodexModelCatalogFile string
	// Isolated is true when the runtime starts sessions as the agent user.
	Isolated bool
	// Personal is true on an owner's own machine.
	Personal bool
	// DesktopWrapper is the signed desktop tool's program wrapper for the computer's own session.
	DesktopWrapper string
	// ComputerUseAvailable enables the native Codex app catalogue in the computer's own session.
	ComputerUseAvailable bool
	// ClaudeConfigDir is the folder of the owner's Claude sign-in the program runs with (CLAUDE_CONFIG_DIR), empty for the CLI's
	// default; the session of the computer accepts its one-time consent in that folder's configuration.
	ClaudeConfigDir string
	// ClaudeCheck, when set, proves right before a Claude session starts that Claude still is what was checked when the program found it:
	// a claude-work alias the configuration names still leads to the launcher it led to (IMPL-087 sessions v1, code review R1). It becomes
	// the Verify of the launch; a login's own snapshot (LaunchAs with a CLI) has its own check and drops it.
	ClaudeCheck func() (string, error)
	// FakeComputerHome is the folder a fake launcher (the stand's fake personal host) runs the session of the computer in, in
	// place of the account home; a real launcher ignores it and runs that session only in the account home.
	FakeComputerHome string
	// FakeAskTrust makes the fake agent ask a folder trust question first
	// (a stand-in for a real CLI's first run; tests and stand demos).
	FakeAskTrust bool
	// CodexSystemFolder is the folder of Codex's administrator layers that a worker profile start checks (IMPL-059 B8 audit
	// Assignment); empty means /etc/codex. Tests point it at a temporary folder.
	CodexSystemFolder string
}

// openSessionGreeting starts an opened Codex session that has no task. It is
// English and short so it fits any conversation language: one word back, then
// the agent waits for the person.
const openSessionGreeting = ws1.OpenSessionGreeting

// startInput is what is typed into a new session at once: the task, after the data that goes first (the memory). A session opened without
// a task types nothing (Codex its greeting, added where it is built): no model turn is started for the memory alone, and the data is
// never typed alone as the person's words. The next input from the conversation carries the memory (captureMainInput); what the person
// types straight into the terminal does not (a terminal's bytes are the person's own and are not rewritten; R5-01, decision of 18 Nov).
func startInput(args ws1.StartArgs) string {
	if args.Task == "" {
		return ""
	}
	return args.Context + args.Task
}

var _ ports.InteractiveLauncher = Launcher{}

// PromptFile is the name of the Claude instructions file in a shared host's
// session home (the agent user reads it there; Briefs is the worker's own).
const PromptFile = ".breans-system-prompt"

// CodexPromptFile is private application base instructions for new Codex sessions.
const CodexPromptFile = ".breans-codex-system-prompt"

// CodexCatalogDir is the private catalog directory of an opted-in new session.
const CodexCatalogDir = ".breans-codex-model-catalog"

// Launch implements [ports.InteractiveLauncher]; it refuses rather than
// substitutes. home is the session home (the agent's HOME on a shared host);
// journal is the directory the fake agent writes its journal to (a real CLI
// writes into its own home).
func (l Launcher) Launch(args ws1.StartArgs, dir, home, journal string) (ports.InteractiveLaunch, error) {
	if args.Computer && (!l.Personal || l.Isolated || args.Project != "") {
		return ports.InteractiveLaunch{}, ports.ErrIsolationRequired
	}
	switch {
	case args.Computer && l.Fake:
		// The fake agent of the stand stands in for the CLI in a folder of the host's state, never in the account home, and
		// accepts no consent in the owner's real CLI configuration.
		if !filepath.IsAbs(l.FakeComputerHome) || filepath.Clean(dir) != filepath.Clean(l.FakeComputerHome) {
			return ports.InteractiveLaunch{}, ErrInvalid
		}
	case args.Computer:
		account, err := LookupAccount()
		if err != nil || account.Home != dir {
			return ports.InteractiveLaunch{}, ErrInvalid
		}
		if args.Executor == "claude" {
			config := account.Home
			if l.ClaudeConfigDir != "" {
				// With CLAUDE_CONFIG_DIR set the CLI keeps its configuration (.claude.json) in that folder, not in the home.
				config = l.ClaudeConfigDir
			}
			if err := acceptComputerConsent(config, dir); err != nil {
				return ports.InteractiveLaunch{}, err
			}
		}
	}
	launch, err := l.launch(args, dir, home, journal, nil)
	if err == nil && args.Executor == "claude" && l.ClaudeCheck != nil && launch.Verify == nil {
		launch.Verify = l.ClaudeCheck
	}
	if err != nil || l.Isolated && !l.Fake {
		return launch, err
	}
	if !filepath.IsAbs(l.Self) {
		return ports.InteractiveLaunch{}, ErrInvalid
	}
	if launch.ToolTokenFile != "" {
		launch.Argv = append([]string{l.Self, AgentShellCommand, "--tool-token-file", launch.ToolTokenFile, "--"}, launch.Argv...)
	} else {
		launch.Argv = AgentShellArgv(l.Self, launch.Argv)
	}
	// The runtime checks the token helper as structured argv before quoting it for the account shell.
	launch.LoginShell = args.Computer && !l.Fake
	return launch, nil
}

var _ ports.AccountLauncher = Launcher{}

// LaunchAs implements [ports.AccountLauncher]: Launch with the executable of the provider login as (its private snapshot, under the
// name it is invoked by) and the Claude configuration folder its CLI named, where the consent of the computer session goes (IMPL-087
// sessions v1). An empty field keeps the launcher's own; a CLI that is not an absolute path is refused as unverified.
func (l Launcher) LaunchAs(args ws1.StartArgs, dir, home, journal string, as ports.LaunchAccount) (ports.InteractiveLaunch, error) {
	if as.CLI != "" {
		if !filepath.IsAbs(as.CLI) {
			return ports.InteractiveLaunch{}, ErrUnverified
		}
		switch args.Executor {
		case "codex":
			l.Codex = as.CLI
		case "claude":
			l.Claude, l.ClaudeCheck = as.CLI, nil
		default:
			return ports.InteractiveLaunch{}, ErrUnverified
		}
	}
	if as.ClaudeConfigDir != "" {
		if !filepath.IsAbs(as.ClaudeConfigDir) {
			return ports.InteractiveLaunch{}, ErrInvalid
		}
		l.ClaudeConfigDir = filepath.Clean(as.ClaudeConfigDir)
	}
	return l.Launch(args, dir, home, journal)
}

// PrivateFiles implements [ports.InteractiveLauncher]: session-home instruction
// files are removed by the runtime on start refusal and stop.
func (l Launcher) PrivateFiles(home string) []string {
	if !filepath.IsAbs(home) {
		return nil
	}
	// A restarted worker may have the catalog setting unset. Reserved payload
	// paths still need cleanup; os.Remove removes the file before its empty parent.
	return []string{
		filepath.Join(home, PromptFile), filepath.Join(home, ".breans-work-mcp.json"),
		filepath.Join(home, CodexPromptFile), filepath.Join(home, CodexCatalogDir, "catalog.json"), filepath.Join(home, CodexCatalogDir),
	}
}

// RootDeliversMCP reports whether the product declaration of a Claude session goes into the root-written profile folder
// (IMPL-059 D18): true on a shared host's isolation, where the agent can write its own session home. A fake launcher keeps
// the file in the home of the session, as the tests of the host expect. The host writes nothing with the token into the
// home of such a session.
func (l Launcher) RootDeliversMCP() bool { return l.Isolated && !l.Fake }

// launch builds the command of one session; worker is nil for every session without a worker profile, which keeps the
// arguments of those sessions exactly as they were before profiles existed (IMPL-059 B8d2b).
func (l Launcher) launch(args ws1.StartArgs, dir, home, journal string, worker *workerSpec) (ports.InteractiveLaunch, error) {
	if args.Computer && (!l.Personal || l.Isolated || worker != nil) {
		return ports.InteractiveLaunch{}, ports.ErrIsolationRequired
	}
	if dir == "" || !orch.ValidWorkKey(args.Key) ||
		args.ResumeNativeID != "" && !orch.ValidNativeID(args.ResumeNativeID) || args.NewNativeID != "" && !orch.ValidNativeID(args.NewNativeID) {
		return ports.InteractiveLaunch{}, ErrInvalid
	}
	if l.Fake {
		if !filepath.IsAbs(l.Self) {
			return ports.InteractiveLaunch{}, ErrInvalid
		}
		argv := []string{l.Self, FakeSessionCommand, "--agent", args.AgentName}
		if l.FakeAskTrust && args.ResumeNativeID == "" {
			argv = append(argv, "--ask-trust")
		}
		if JournalDir(args.Executor) != "" && filepath.IsAbs(journal) {
			// The fake agent writes the journal of the executor it stands in for.
			argv = append(argv, "--journal-format", args.Executor, "--journal", journal, "--cwd", dir)
			switch {
			case args.ResumeNativeID != "":
				argv = append(argv, "--native-id", args.ResumeNativeID, "--resume")
			case args.NewNativeID != "":
				argv = append(argv, "--native-id", args.NewNativeID)
			}
		}
		return ports.InteractiveLaunch{Argv: argv, Input: []byte(startInput(args))}, nil
	}
	if !l.Real {
		return ports.InteractiveLaunch{}, ErrUnverified
	}
	if !l.Isolated && !l.Personal {
		return ports.InteractiveLaunch{}, ports.ErrIsolationRequired
	}
	if worker != nil {
		if err := worker.check(args, dir, home); err != nil {
			return ports.InteractiveLaunch{}, err
		}
	}
	switch args.Executor {
	case "codex":
		if !filepath.IsAbs(l.Codex) {
			return ports.InteractiveLaunch{}, ErrUnverified
		}
		sandbox := "read-only"
		if args.Profile == orch.WorkProfileWrite {
			sandbox = "workspace-write"
		}
		input := startInput(args)
		catalogFile := ""
		catalogLaunched := false
		if l.CodexModelCatalogFile != "" && args.ResumeNativeID == "" {
			if !filepath.IsAbs(home) || !l.Isolated && !filepath.IsAbs(l.Self) {
				return ports.InteractiveLaunch{}, ErrInvalid
			}
			var err error
			catalogFile, err = codexcatalogfile.Copy(l.CodexModelCatalogFile, filepath.Join(home, CodexCatalogDir), args.Model)
			if err != nil {
				return ports.InteractiveLaunch{}, err
			}
			defer func() {
				if !catalogLaunched {
					_ = os.Remove(catalogFile)
					_ = os.Remove(filepath.Dir(catalogFile))
				}
			}()
		}
		promptFile := ""
		if args.SystemPrompt != "" && args.ResumeNativeID == "" {
			// Resumes inherit their native base. Old user-prefix sessions are not
			// silently upgraded or sent another system message.
			if !l.Isolated && !filepath.IsAbs(l.Self) {
				return ports.InteractiveLaunch{}, ErrInvalid
			}
			if !filepath.IsAbs(home) {
				return ports.InteractiveLaunch{}, ErrInvalid
			}
			// The runtime removes PrivateFiles(home) on every start refusal/stop,
			// including personal sessions before tmux owns any Briefs payload.
			promptFile = filepath.Join(home, CodexPromptFile)
			if err := codexpromptfile.Write(promptFile, worker.instructions(args.SystemPrompt)); err != nil {
				return ports.InteractiveLaunch{}, err
			}
			if args.Task == "" {
				// Opened without a task: the greeting alone, as before; the memory is never typed here, the next input from the
				// conversation carries it (R5-01, rounds 7 and 8).
				input = openSessionGreeting
			}
		}
		// --no-daemon: the interactive TUI of 0.159.2 otherwise looks for its
		// background service package and exits at once (production, 5 Oct 2026).
		argv := []string{l.Codex}
		if args.ResumeNativeID != "" {
			argv = append(argv, "resume", args.ResumeNativeID)
		}
		// The TUI of a pinned older copy (0.168.0 once 0.169.0 is out) otherwise opens on «Update available» and waits for a
		// key; a session the product drives must start at its prompt (seen 18 Nov 2026).
		argv = append(argv, "--no-daemon", "-c", "check_for_update_on_startup=false")
		if args.Computer {
			argv = append(argv, "--dangerously-bypass-approvals-and-sandbox")
			argv = l.computerDesktopCodexArgs(argv)
		} else {
			argv = append(argv, "-s", sandbox, "-a", "on-request")
		}
		if args.Computer || args.ProductMCPAddress != "" {
			argv = append(argv, "-c", `web_search="live"`)
		}
		argv = append(argv, "-C", dir)
		if worker != nil {
			// Before every product override below, so a product key wins on any shared key (B8 decision 6).
			over, err := codexWorkerOverrides(worker, args.ProductMCPAddress)
			if err != nil {
				return ports.InteractiveLaunch{}, err
			}
			argv = append(argv, over...)
		}
		if args.Model != "" {
			argv = append(argv, "-m", args.Model)
		}
		if args.Effort != "" {
			argv = append(argv, "-c", fmt.Sprintf("model_reasoning_effort=%q", args.Effort))
		}
		if promptFile != "" {
			argv = append(argv, "-c", codexpromptfile.Setting(promptFile))
		}
		if catalogFile != "" {
			argv = append(argv, "-c", codexcatalogfile.Setting(catalogFile))
		}
		if args.HelpAddress != "" {
			argv = append(argv, "-c", fmt.Sprintf("mcp_servers.breans_computer.url=%q", args.HelpAddress), "-c", `mcp_servers.breans_computer.bearer_token_env_var="BREANS_TOOL_TOKEN"`, "-c", `mcp_servers.breans_computer.enabled_tools=["computer_help"]`, "-c", `mcp_servers.breans_computer.default_tools_approval_mode="auto"`)
		}
		toolFile := ""
		if args.ProductMCPAddress != "" {
			// OwnLogin keeps the owner's native config compatibility; isolated
			// sessions retain strict validation of their controlled configuration.
			if l.Isolated {
				argv = append(argv, "--strict-config")
			}
			argv = append(argv, "-c", fmt.Sprintf("mcp_servers.breans.url=%q", args.ProductMCPAddress), "-c", `mcp_servers.breans.bearer_token_env_var="BREANS_TOOL_TOKEN"`, "-c", `mcp_servers.breans.required=true`, "-c", `mcp_servers.breans.enabled_tools=["list_resources","read_message","read_attachment","record_memory","work_portfolio","rich_check"]`, "-c", `mcp_servers.breans.default_tools_approval_mode="auto"`, "-c", `mcp_servers.breans.tool_timeout_sec=30`)
			var err error
			toolFile, err = writeToolToken(l.Briefs, args.Key, args.ProductMCPToken)
			if err != nil {
				if promptFile != "" {
					err = errors.Join(err, os.Remove(promptFile))
				}
				return ports.InteractiveLaunch{}, err
			}
		}
		// Last, so the product wins: a prompt never reaches the shared history.jsonl of the login folder (D-87).
		argv = append(argv, "-c", codexhistory.Setting)
		catalogLaunched = true
		out := ports.InteractiveLaunch{Argv: argv, Input: []byte(input), ToolTokenFile: toolFile, CredentialHomeEnv: "CODEX_HOME"}
		if worker != nil {
			// The root records the profile session in its registry through profile-settings (IMPL-059 B8 audit Assignment). Codex ignores
			// the record; a Codex record carries no MCP configuration.
			out.ProfileSettings = []byte(`{"codex_profile":true}`)
		}
		return out, nil
	case "claude":
		if !filepath.IsAbs(l.Claude) || !filepath.IsAbs(l.Briefs) {
			return ports.InteractiveLaunch{}, ErrUnverified
		}
		mode := "plan"
		if args.Profile == orch.WorkProfileWrite {
			mode = "acceptEdits"
		}
		if args.Computer {
			mode = "bypassPermissions"
		}
		argv := []string{l.Claude, "--permission-mode", mode, "--strict-mcp-config"}
		if args.Computer && filepath.IsAbs(l.DesktopWrapper) {
			argv = append(argv, "--append-system-prompt", computerDesktopInstructions(l.DesktopWrapper))
			if args.SystemPrompt != "" {
				// Resumes with the supplied product prompt get current host capabilities too.
				argv = append(argv, "--system-prompt-snapshot", "off")
			}
		}
		var profileSettings, profileMCP []byte
		allowed := "mcp__breans__*"
		if args.Profile == orch.WorkProfileRead {
			allowed = mcpReadAllowedTools
		}
		// Public search is independent of permission to write in the workspace.
		allowed += ",WebSearch"
		switch {
		case l.RootDeliversMCP():
			// The root launcher installs both files beside the session root before the CLI starts (IMPL-059 B8d2a, D18): the
			// product declaration and the servers of a profile are in mcp.json, never in the agent-writable session home. Every
			// such session has both files, a worker profile or not; argv names them only.
			root := filepath.Dir(filepath.Clean(dir))
			var err error
			if profileSettings, err = claudeProfileSettings(worker, args.Profile, l.Self, args.ProductMCPAddress != ""); err != nil {
				return ports.InteractiveLaunch{}, err
			}
			if profileMCP, err = claudeProfileMCP(args.ProductMCPAddress, args.ProductMCPToken, worker); err != nil {
				return ports.InteractiveLaunch{}, err
			}
			// A session whose tool setup failed starts with its root profile all the same (IMPL-059 D18): its MCP file is empty and
			// no tool is allowed beyond the CLI's own.
			tools := []string{"--settings", orch.ProfileSettingsPath(root), "--mcp-config", orch.ProfileMCPPath(root)}
			if args.ProductMCPAddress != "" {
				tools = append(tools, "--allowedTools", allowed)
			}
			argv = append(argv, tools...)
		case worker != nil:
			// A worker profile runs only on an isolated host, where the case above holds; anything else is refused.
			return ports.InteractiveLaunch{}, ErrInvalid
		case args.ProductMCPFile != "":
			// A personal session (the owner's own machine) keeps its file and its arguments as they were.
			if args.Profile == orch.WorkProfileRead {
				settings, err := claudeMCPReadSettings(l.Self)
				if err != nil {
					return ports.InteractiveLaunch{}, err
				}
				// The pinned CLI asks for non-readOnly MCP tools before its
				// allow rules in plan mode. The exact-catalog hook preserves
				// native plan policy and rechecks the unchanged tool input.
				argv = append(argv, "--settings", settings)
			}
			if args.HelpAddress != "" {
				allowed += ",mcp__breans_computer__computer_help"
			}
			argv = append(argv, "--mcp-config", args.ProductMCPFile, "--allowedTools", allowed)
		}
		switch {
		case args.ResumeNativeID != "":
			argv = append(argv, "--resume", args.ResumeNativeID)
		case args.NewNativeID != "":
			// The main session can be resumed by this id later.
			argv = append(argv, "--session-id", args.NewNativeID)
		}
		if args.Model != "" {
			argv = append(argv, "--model", args.Model)
		}
		if args.Effort != "" {
			argv = append(argv, "--effort", args.Effort)
		}
		if args.SystemPrompt != "" {
			// The file goes with a resume too, unlike Codex's (IMPL-078 debt, checked on CLI 2.1.332): Claude Code records the system prompt on the
			// first request of a conversation and reuses the record on every resume (--system-prompt-snapshot on, the default), so the file is not
			// read while the record lives; but after a compaction, or for a conversation that has no record (a session of an older CLI), the prompt
			// is rendered from the launch, and a resume without the file would run on the default prompt and lose the canon of the work.
			file := filepath.Join(l.Briefs, args.Key+".prompt")
			if l.Isolated {
				// The CLI runs as the agent user, who cannot read Briefs; the
				// session home is shared with it when the session starts.
				if !filepath.IsAbs(home) {
					return ports.InteractiveLaunch{}, ErrInvalid
				}
				file = filepath.Join(home, PromptFile)
			}
			if err := os.WriteFile(file, []byte(worker.instructions(args.SystemPrompt)), 0o600); err != nil {
				return ports.InteractiveLaunch{}, err
			}
			argv = append(argv, "--system-prompt-file", file)
		}
		return ports.InteractiveLaunch{Argv: argv, Input: []byte(startInput(args)), CredentialHomeEnv: "CLAUDE_CONFIG_DIR", ProfileSettings: profileSettings, ProfileMCP: profileMCP}, nil //nolint:gosec // an environment variable name, not a credential
	}
	return ports.InteractiveLaunch{}, ErrUnverified
}
