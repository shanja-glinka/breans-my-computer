package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/productmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// newWorkSessions wires the interactive work sessions of this host: the
// private tmux servers (one per session), the agent launcher and the outbound terminal link.
// Without tmux the host runs on without sessions (nil, nil).
// newWorkSessions is newGatedWorkSessions without an admission barrier. The Linux end-to-end tests of this package build the
// sessions through it.
//
//nolint:unused // used by the Linux-only end-to-end tests of this package
func newWorkSessions(cfg config.HostWorkerConfig, state string, signer machinehttp.Signer, isolation *agentlauncher.Launcher, principals []ports.PrincipalInfo, credentials ports.CredentialStore, baseEnv []string, versions map[string]string, reports ports.CommandReporter, logger *slog.Logger) (*hostworker.WorkSessions, error) {
	return newGatedWorkSessions(cfg, state, signer, isolation, principals, credentials, baseEnv, versions, reports, logger, nil, nil, "")
}

// newGatedWorkSessions is newWorkSessions with the admission barrier of the worker (IMPL-059 B15c): the sessions admit
// their transitions, messages and tool calls through gate, so a personal update waits for them.
func newGatedWorkSessions(cfg config.HostWorkerConfig, state string, signer machinehttp.Signer, isolation *agentlauncher.Launcher, principals []ports.PrincipalInfo, credentials ports.CredentialStore, baseEnv []string, versions map[string]string, reports ports.CommandReporter, logger *slog.Logger, gate *hostworker.Gate, cli *cliFallbacks, desktopWrapper string) (*hostworker.WorkSessions, error) {
	wcfg, err := config.LoadHostWorkSessions()
	if err != nil || !wcfg.Enabled {
		return nil, err
	}
	if _, err := exec.LookPath(wcfg.TmuxBin); err != nil {
		logger.Warn("work sessions disabled: tmux is not installed", slog.String("tmux", wcfg.TmuxBin))
		return nil, nil
	}
	root := wcfg.Root
	if root == "" {
		root = filepath.Join(state, "workspaces")
	}
	personal := cfg.PersonalKeyRoot != ""
	tcfg := worksession.Config{Bin: wcfg.TmuxBin, StateDir: filepath.Join(state, "tmux"), Env: append(append([]string{}, baseEnv...), "HOME="+state), Logger: logger}
	switch {
	case isolation != nil:
		// The agent user may reach only HOST_STATE_ROOT/sessions/<key>.
		root, tcfg.Isolation = state, agentlauncher.WorkSessions{L: isolation}
	case runtime.GOOS == "linux" && personal:
		if bin := personalScopeLauncher(); bin != "" {
			tcfg.UserScope, tcfg.ScopeLauncher = true, bin
			// systemd-run --user in the pane and systemctl --user in Stop
			// reach the owner's manager only through its runtime directory.
			tcfg.Env = append(tcfg.Env, userManagerEnv()...)
		}
	}
	if wcfg.Real && isolation == nil && !personal {
		logger.Warn("HOST_WORK_SESSIONS_REAL without HOST_AGENT_USER on a shared host: real sessions are refused (isolation_required)")
	}
	if root, err = filepath.Abs(root); err != nil {
		return nil, err
	}
	tmux, err := worksession.New(tcfg)
	if err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	launcher := worksession.Launcher{Fake: cfg.Fake, Self: self, Real: wcfg.Real, Briefs: tmux.Briefs(), Isolated: isolation != nil, Personal: personal, FakeAskTrust: wcfg.FakeAskTrust, CodexModelCatalogFile: cfg.CodexModelCatalogFile}
	if !cfg.Fake {
		launcher.Codex, launcher.Claude = lookCLI(cfg.CodexBin), lookCLI(cfg.ClaudeBin)
		launcher.ClaudeCheck = claudeAliasCheck(cfg.ClaudeBin, launcher.Claude)
	}
	link, err := hostclient.NewTerminalLink(cfg.OrchURL, cfg.HostID, signer)
	if err != nil {
		return nil, err
	}
	// On the owner's own computer a real CLI keeps the owner's login: the
	// session gets the owner's HOME and provider config, never a login folder.
	ownLogin := personal && !cfg.Fake
	env := baseEnv
	if ownLogin {
		launcher.DesktopWrapper = desktopWrapper
		launcher.ComputerUseAvailable = config.CodexComputerUseCommand() != ""
		env = ownProviderEnv(baseEnv, cfg.ClaudeBin)
		for _, kv := range env {
			if dir, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok && filepath.IsAbs(dir) {
				launcher.ClaudeConfigDir = filepath.Clean(dir)
			}
		}
	}
	group := -1
	if isolation != nil {
		// Session journals are shared with the agent's group, like the session tree.
		if group, err = groupOf(filepath.Join(root, "sessions")); err != nil {
			return nil, err
		}
	}
	computerHome := ""
	// The stand's fake personal host has no own login, yet its conversation with the computer and the computer's terminal are
	// part of what the stand shows: they get a folder of the host's state in place of the account home, so the fake agent never
	// works in the owner's real home (IMPL-077).
	fakeComputer := personal && cfg.Fake
	switch {
	case ownLogin:
		account, err := worksession.LookupAccount()
		if err != nil {
			return nil, err
		}
		computerHome = account.Home
	case fakeComputer:
		if computerHome, err = filepath.Abs(filepath.Join(state, "computer")); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(computerHome, 0o700); err != nil {
			return nil, err
		}
		launcher.FakeComputerHome = computerHome
	}
	toolLink, _ := reports.(ports.WorkToolLink)
	// The worker profile snapshot of a session comes from the Orchestrator over the same signed link (B8c, B8d2b).
	profiles, _ := reports.(ports.WorkSessionProfileSource)
	return hostworker.NewWorkSessions(hostworker.WorkSessionsConfig{
		WorkTools: productmcp.Factory{}, ToolLink: toolLink,
		Runtime: tmux, Launcher: sessionLauncher(launcher, cfg, cli), Link: link, Root: root, OwnLogin: ownLogin, ComputerHome: computerHome, FakeComputer: fakeComputer,
		InputTimeout: wcfg.InputTimeout, QuestionGrace: wcfg.QuestionGrace, ListTimeout: wcfg.ListTimeout, Gate: gate,
		Env: env, Principals: principals, Credentials: credentials,
		Versions: versions, VersionNow: cli.VersionNow, Reports: reports, Journals: worksession.Journals{}, JournalGroup: group,
		LegacyLeaseRoot: cfg.CredentialRuntime, Profiles: profiles,
	}, logger)
}

// workSessionsTmux is the tmux executable of the work sessions, empty when they are off or tmux is missing.
func workSessionsTmux() string {
	wcfg, err := config.LoadHostWorkSessions()
	if err != nil || !wcfg.Enabled {
		return ""
	}
	bin, err := exec.LookPath(wcfg.TmuxBin)
	if err != nil {
		return ""
	}
	return bin
}

// personalScopeLauncher returns the systemd-run that gives each work session of a personal computer its own scope: the system
// path when it exists, else the one on PATH (IMPL-059 B15c). It returns "" when neither exists.
func personalScopeLauncher() string {
	if _, err := os.Stat(worksession.ServerScopeLauncher); err == nil {
		return worksession.ServerScopeLauncher
	}
	if path, err := exec.LookPath("systemd-run"); err == nil {
		return path
	}
	return ""
}

// groupOf is the group of a directory (the agent's group of the session
// tree on a host with agent isolation).
func groupOf(dir string) (int, error) {
	info, err := os.Stat(dir) //nolint:gosec,nolintlint // dir is the host's own session tree, named by operator configuration; gosec taints it on Linux only
	if err != nil {
		return -1, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, nil
	}
	return int(stat.Gid), nil
}

// userManagerEnv names the owner's systemd user manager for the tmux server:
// XDG_RUNTIME_DIR (the login default /run/user/<uid> when unset and its bus
// exists) and the bus address when exported. Nothing else of the owner's
// shell is copied.
func userManagerEnv() []string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = "/run/user/" + strconv.Itoa(os.Getuid())
		if _, err := os.Stat(filepath.Join(dir, "bus")); err != nil {
			return nil
		}
	}
	env := []string{"XDG_RUNTIME_DIR=" + dir}
	if bus := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); bus != "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS="+bus)
	}
	return env
}

// runFakeSession serves the session subcommands before host configuration:
// the bounded read approval hook, fake agent and agent-then-shell wrapper.
func runFakeSession() {
	if len(os.Args) > 1 && os.Args[1] == worksession.MCPReadApprovalCommand {
		// The arguments after the command name are the external READ tools of the session, written by the root launcher's
		// settings (IMPL-059 B8d2c); RunMCPReadApproval checks them.
		os.Exit(worksession.RunMCPReadApproval(os.Stdin, os.Stdout, os.Args[2:]))
	}
	if code, ok := worksession.Subcommand(os.Args); ok {
		os.Exit(code)
	}
}

// fallbackLauncher starts the Work sessions of the computer with the executable that stands in for the program's own CLI copy at the
// moment of each start (D-181): the owner's CLI while the copy is not installed, the copy once it is. An owner's CLI outside the
// supported range leaves the executable unset, and the launch is refused as unverified. Every other behaviour is the launcher's.
//
// The launch carries the version chosen with the executable and a check that runs right before the session starts (the digest of the
// file is compared again; a changed file is read again and refused outside the range). Remaining risk: the executable is not held
// open between that check and the start, so a replacement inside that gap is not prevented.
type fallbackLauncher struct {
	worksession.Launcher
	cli           *cliFallbacks
	codex, claude string
}

// sessionLauncher is the launcher of the Work sessions: the plain one, or the one that lets the owner's CLI stand in for a copy
// that is not installed yet.
func sessionLauncher(launcher worksession.Launcher, cfg config.HostWorkerConfig, cli *cliFallbacks) ports.InteractiveLauncher {
	if !cli.armed() {
		return launcher
	}
	return fallbackLauncher{Launcher: launcher, cli: cli, codex: cfg.CodexBin, claude: cfg.ClaudeBin}
}

// selection is what one launch chose: the launcher with the executables of this moment and, for each executable the program
// stands in for, the file that was checked with its digest and version.
type selection struct {
	launcher worksession.Launcher
	pins     map[string]pinnedCLI
	planned  map[string]string
}

// current is the launcher with the executables of this moment, and what was chosen for each executor.
func (l fallbackLauncher) current() selection {
	out := selection{launcher: l.Launcher, pins: map[string]pinnedCLI{}, planned: map[string]string{executorCodexName: l.codex, executorClaudeName: l.claude}}
	for _, e := range []struct {
		name, planned string
		set           *string
	}{{executorCodexName, l.codex, &out.launcher.Codex}, {executorClaudeName, l.claude, &out.launcher.Claude}} {
		pinned, err := l.cli.pick(e.planned)
		switch {
		case err != nil:
			*e.set = ""
		case pinned.path != "":
			// The session starts by the name it was found by, never by the file the name leads to (F3): reverify proves the link again.
			*e.set = pinned.path
			if filepath.IsAbs(pinned.invoked) {
				*e.set = pinned.invoked
			}
			if e.name == executorClaudeName {
				// The stand-in has its own check (reverify): the check of the configured alias does not apply to it.
				out.launcher.ClaudeCheck = nil
			}
			out.pins[e.name] = pinned
		case pinned.version != "":
			out.pins[e.name] = pinned
		}
	}
	return out
}

// Executor names, as the launch arguments carry them.
const (
	executorCodexName  = "codex"
	executorClaudeName = "claude"
)

// done adds to a launch the version that was chosen with its executable and the check that runs right before the session starts.
func (l fallbackLauncher) done(sel selection, executor string, launch ports.InteractiveLaunch, err error) (ports.InteractiveLaunch, error) {
	pinned, ok := sel.pins[executor]
	if err != nil || !ok {
		return launch, err
	}
	launch.CLIVersion = pinned.version
	if pinned.path != "" {
		planned := sel.planned[executor]
		launch.Verify = func() (string, error) { return l.cli.reverify(planned, pinned) }
	}
	return launch, nil
}

// LaunchAs implements [ports.AccountLauncher]. A command login runs its own snapshot, which its login checks: no stand-in applies to it.
// The default login (no CLI of its own) runs the executable of this moment, as Launch does, with the Claude folder it was given.
func (l fallbackLauncher) LaunchAs(args ws1.StartArgs, dir, home, journal string, as ports.LaunchAccount) (ports.InteractiveLaunch, error) {
	if as.CLI != "" {
		return l.Launcher.LaunchAs(args, dir, home, journal, as)
	}
	sel := l.current()
	launch, err := sel.launcher.LaunchAs(args, dir, home, journal, as)
	return l.done(sel, args.Executor, launch, err)
}

// Launch implements [ports.InteractiveLauncher].
func (l fallbackLauncher) Launch(args ws1.StartArgs, dir, home, journal string) (ports.InteractiveLaunch, error) {
	sel := l.current()
	launch, err := sel.launcher.Launch(args, dir, home, journal)
	return l.done(sel, args.Executor, launch, err)
}

// LaunchWorker is the launch of a session with a worker profile (IMPL-059 B8d2b) on the same executables.
func (l fallbackLauncher) LaunchWorker(args ws1.StartArgs, dir, home, journal string, w orch.WorkerLaunch) (ports.InteractiveLaunch, error) {
	sel := l.current()
	launch, err := sel.launcher.LaunchWorker(args, dir, home, journal, w)
	return l.done(sel, args.Executor, launch, err)
}

// claudeAliasCheck is the check the launcher runs right before a Claude session starts when the configuration names a claude-work alias
// (claude-work-2): the session starts by the alias, so the alias must still lead to the launcher it led to when the program found it (the
// pair «invoked name → checked target», code review R1). Nil for any other Claude.
func claudeAliasCheck(bin, invoked string) func() (string, error) {
	if !clisupport.IsClaudeWorkExecutable(bin) || !filepath.IsAbs(invoked) {
		return nil
	}
	target, err := filepath.EvalSymlinks(invoked)
	if err != nil {
		return func() (string, error) {
			return "", fmt.Errorf("the claude-work launcher %s cannot be followed: %w", invoked, err)
		}
	}
	return func() (string, error) {
		if current, err := filepath.EvalSymlinks(invoked); err != nil || current != target || !clisupport.IsClaudeWorkExecutable(current) {
			return "", fmt.Errorf("the claude-work launcher %s no longer leads to %s", invoked, target)
		}
		return "", nil
	}
}

// lookCLI resolves a CLI by name or path. An absolute path that is not there yet is the checked copy the program is installing in
// the background (D-173 item 7): it is kept as it is, so sessions started after the install use it without a restart.
func lookCLI(bin string) string {
	if path, err := exec.LookPath(bin); err == nil {
		if clisupport.IsClaudeWorkExecutable(bin) {
			// Checked by the file it leads to, and still started by its own name (IMPL-087 sessions v1, F3): claude-work-2 chooses its
			// login by the name it is invoked by, so the session of the default login runs as claude-work-2, never as claude-work.
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || !clisupport.IsClaudeWorkExecutable(resolved) {
				return ""
			}
			abs, err := filepath.Abs(path)
			if err != nil {
				return ""
			}
			return abs
		}
		return path
	}
	if filepath.IsAbs(bin) {
		return bin
	}
	return ""
}
