package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudesession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexappserver"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

// liveAllowed refuses a live session whose CLI is outside the range or below the first version that serves one, or whose selected
// launcher does not resolve as selected: the probe of the turn adapter decides, at every server launch (review F1B-10), so a CLI
// changed since the host announced its capabilities never runs a session.
func liveAllowed(ctx context.Context, executor string, probe ports.CLIExecutor) error {
	if probe == nil {
		return fmt.Errorf("no %s adapter on this host", executor)
	}
	caps, err := probe.Probe(ctx)
	if err != nil {
		return fmt.Errorf("%s probe: %w", executor, err)
	}
	if caps.Blocked != "" || !clisupport.AppServer(executor, caps.CLIVersion) {
		return fmt.Errorf("%s %q does not serve a live assistant session", executor, caps.CLIVersion)
	}
	return nil
}

// assistantServer builds the app-server process of the owner's assistant sessions (IMPL-083 Assignment): the owner's Codex binary, a
// private kept Codex home linked to the owner's login under root, and the chat turn's execution profile.
func assistantServer(bin string, runner ports.ProcessRunner, probe ports.CLIExecutor, root string, env []string) func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
	return func(ctx context.Context, principal string) (ports.AgentServerSpec, func() error, error) {
		if err := liveAllowed(ctx, clisupport.Codex, probe); err != nil {
			return ports.AgentServerSpec{}, nil, err
		}
		if err := os.MkdirAll(root, 0o700); err != nil {
			return ports.AgentServerSpec{}, nil, fmt.Errorf("assistant root: %w", err)
		}
		resolved, err := runner.Resolve(bin)
		if err != nil {
			return ports.AgentServerSpec{}, nil, fmt.Errorf("codex binary: %w", err)
		}
		home, deny, closeHome, err := codexcli.AppServerHome(root, env)
		if err != nil {
			return ports.AgentServerSpec{}, nil, fmt.Errorf("assistant codex home: %w", err)
		}
		return ports.AgentServerSpec{
			Bin: resolved.Path, Env: processenv.Normalize(append(slices.Clone(env), "CODEX_HOME="+home)), Dir: root, Principal: principal,
			Settings: codexcli.AppServerSettings(root, deny), ClientName: "breans-host", ClientVersion: buildRelease,
		}, closeHome, nil
	}
}

// assistantClaudeServer builds the server of the owner's Claude assistant sessions (IMPL-083 phase 1b): the owner's Claude binary (a
// claude-work launcher keeps its own profile), the owner's environment, a private directory for the server's files and the
// execution profile of a live session (no settings of the owner, every hook disabled) as argv of every thread's process.
func assistantClaudeServer(bin string, runner ports.ProcessRunner, probe ports.CLIExecutor, root string, env []string) func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
	return func(ctx context.Context, principal string) (ports.AgentServerSpec, func() error, error) {
		if err := liveAllowed(ctx, clisupport.Claude, probe); err != nil {
			return ports.AgentServerSpec{}, nil, err
		}
		if err := os.MkdirAll(root, 0o700); err != nil {
			return ports.AgentServerSpec{}, nil, fmt.Errorf("assistant root: %w", err)
		}
		resolved, err := runner.Resolve(bin)
		if err != nil {
			return ports.AgentServerSpec{}, nil, fmt.Errorf("claude binary: %w", err)
		}
		args, release, err := claudecli.AssistantSessionArgs(ctx, root)
		if err != nil {
			return ports.AgentServerSpec{}, nil, fmt.Errorf("assistant claude profile: %w", err)
		}
		return ports.AgentServerSpec{
			Bin: resolved.Path, Executable: resolved, Env: processenv.Normalize(slices.Clone(env)), Dir: root, Principal: principal,
			Settings: args, ClientName: "breans-host", ClientVersion: buildRelease,
		}, release, nil
	}
}

// liveLoginServer builds the live Codex app-server of a login other than the default one (IMPL-084 D-192 §8): the server of the owner's
// assistant sessions, run from the login's own private copy of its command, with a Codex home of its own under root, one for each login and
// generation. A login without such a copy cannot serve a live conversation. The default login keeps the server and the paths it always had.
func liveLoginServer(reg *hostworker.LoginRegistry, runner ports.ProcessRunner, root string, env []string) hostworker.LoginServerFunc {
	return func(ctx context.Context, principal string, login providerlogins.Login) (ports.AgentServerSpec, func() error, error) {
		bin := reg.SnapshotPath(login)
		if bin == "" {
			return ports.AgentServerSpec{}, nil, fmt.Errorf("provider login %s has no private copy to run a live conversation", login.Label)
		}
		probe := codexcli.New(codexcli.Config{Bin: bin, Runner: runner, Env: env, OwnLogin: true})
		home := liveLoginHome(root, login.ID, login.Generation)
		return assistantServer(bin, runner, probe, home, env)(ctx, principal)
	}
}

// newAssistantLoops builds the assistant runtime of a personal computer, or nil when it does not run here. Each provider CLI the
// computer has gets its backend: Codex through app-server, Claude through live stream-json sessions (IMPL-083 phase 1b).
func newAssistantLoops(enabled bool, codexBin, claudeBin string, probes map[string]ports.CLIExecutor, runner interface {
	ports.ProcessRunner
	ports.SessionRunner
}, root string, env []string, link ports.LoopLink, fetcher ports.AttachmentFetcher, report func(context.Context, string, ports.HostCommandUpdate) error, log *slog.Logger,
) (*hostworker.AssistantLoops, error) {
	if !enabled {
		return nil, nil
	}
	cfg := hostworker.AssistantLoopsConfig{
		Link: link, Fetcher: fetcher, Report: report, Check: richcheckmcp.Remarks, Root: root, Log: log,
		ThreadRoots: func(ref hostworker.ThreadRef) []string { return personalThreadRoots(root, env, ref) },
	}
	if local, ok := runner.(processRunner); ok && local.isolation != nil {
		// A turn of this host's launcher is a unit the host lists, so a restart waits for that listing (IMPL-084 C1).
		cfg.TurnUnits = local.isolation.TurnUnitsNow
	}
	if local, ok := runner.(processRunner); ok && local.isolation == nil && processhost.PipeWriteDeadlinesSupported() {
		// Claude reads its instructions from an inherited pipe (--system-prompt-file /dev/fd/3), checked on the pinned minimum of D-218.
		cfg.WriteFence = func(executor string) bool {
			return executor == clisupport.Codex && codexBin != "" || executor == clisupport.Claude && claudeBin != ""
		}
	}
	if codexBin != "" {
		// A small computer copies and starts the CLI for longer than the default ten seconds.
		launcher, err := codexappserver.NewLauncher(codexappserver.Config{Sessions: runner, HandshakeTimeout: 30 * time.Second})
		if err != nil {
			return nil, err
		}
		cfg.Launcher, cfg.Server = launcher, assistantServer(codexBin, runner, probes[clisupport.Codex], filepath.Join(root, "home"), env)
	}
	if claudeBin != "" {
		probe := probes[clisupport.Claude]
		launcher, err := claudesession.NewLauncher(claudesession.Config{Sessions: runner, BeforeHandsSpawn: claudecli.AssistantHandsCheck, BeforeSpawn: func(ctx context.Context) error {
			// Every start of a Claude process — a thread, a resume, a respawn — is checked again (review F1B-08, F1B-10): no managed
			// hooks the profile cannot disable, and the CLI still inside the range from the first version that serves a live session.
			// The probe runs first; the managed-settings check is the last step before the start itself, so a source added while the
			// probe ran is still seen (review round 3, F1B-08).
			if err := liveAllowed(ctx, clisupport.Claude, probe); err != nil {
				return err
			}
			return claudecli.AssistantSessionCheck(ctx)
		}})
		if err != nil {
			return nil, err
		}
		cfg.Backends = map[string]hostworker.AssistantBackend{
			clisupport.Claude: {Launcher: launcher, Server: assistantClaudeServer(claudeBin, runner, probe, filepath.Join(root, "claude"), env)},
		}
	}
	addAPIBackends(&cfg, probes)
	return hostworker.NewAssistantLoops(cfg), nil
}

// personalThreadRoots are the directories of a personal computer that hold the threads of a session: the private Codex home of its login,
// or the directory Claude Code keeps for the folder of that session alone.
func personalThreadRoots(root string, env []string, ref hostworker.ThreadRef) []string {
	switch ref.Executor {
	case clisupport.Codex:
		home := filepath.Join(root, "home")
		if ref.Hands {
			home = filepath.Join(root, "hands-codex")
		}
		if ref.LoginID != "" {
			home = liveLoginHome(home, ref.LoginID, ref.LoginGeneration)
		}
		return []string{codexcli.AppServerThreads(home)}
	case clisupport.Claude:
		if dir := claudesession.ThreadDir(processenv.Normalize(slices.Clone(env)), filepath.Join(root, "loop-cwd", ref.SessionKey)); dir != "" {
			return []string{dir}
		}
	}
	return nil
}

// liveLoginHome is the root of the Codex home of one login and generation.
func liveLoginHome(root, login string, generation int64) string {
	return filepath.Join(root, "login", login, strconv.FormatInt(generation, 10))
}

// systemLoopOn reports whether this host runs the assistant sessions as a system host (IMPL-083 F01): the host has no personal key
// root and is not the fake, and its processes are isolated, so each owner's session runs in its own unit with its principal's login.
// Any other host keeps the rule of [newAssistantLoops].
func systemLoopOn(cfg config.HostWorkerConfig, isolated bool) bool {
	return cfg.PersonalKeyRoot == "" && !cfg.Fake && isolated
}

// systemTreeName names a directory of the launcher's session tree after a digest of its parts, so no principal or session key
// becomes a path element as it is.
func systemTreeName(prefix string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return prefix + hex.EncodeToString(sum[:16])
}

// systemRunner is what the system assistant sessions need of the process runner.
type systemRunner interface {
	ports.ProcessRunner
	ports.SessionRunner
}

// systemServerTree is the session tree of one session of a principal's server on a system host: its home, its CLI folder, its
// journal and the directory of its thread lie in it, and nothing of another session or principal does (IMPL-083 F01).
func systemServerTree(sessions, principal, sessionKey string) string {
	executor := clisupport.Codex
	if strings.HasSuffix(principal, "-claude") {
		executor = clisupport.Claude
	}
	return filepath.Join(sessions, systemTreeName("loopsrv-", executor, principal, sessionKey))
}

// systemServerIdle is how long the Codex server of a session on a system host stays up with no turn and no open input. Its unit is
// not held for an owner who is not talking to the agent (IMPL-083 F01). The session keeps its state, and its next input starts a
// server that goes on in the same thread.
const systemServerIdle = 10 * time.Minute

// systemProtectedIdle is the same for a protected session, which every personal conversation is. Its server used to stay up until the
// restart of the host, even after the conversation was deleted (IMPL-118).
const systemProtectedIdle = 2 * time.Hour

// systemAssistantConfig is the configuration of the assistant sessions of a system host (IMPL-083 F01). The loop state lives in root,
// apart from a personal computer's. Each thread runs in loop-cwd/<key> of its session's server tree, which the launcher binds into the
// server's unit, and the launcher shares that tree with the agent group before the thread starts. Every input of a live session is a
// protected one since IMPL-084 removed the plain input, so the host enforces the write barrier for Codex as a personal computer does: the
// launcher hands the unit the host's own pipe (sudo, the launcher and systemd-run --pipe pass the descriptor, nothing relays the bytes), so
// the OS pipe deadline bounds the write to the CLI itself, and the server checks that its actual stdin takes a deadline before every
// protected write (codexappserver). Without the fence a shared host announced no assistant_loop_tools_v1 and every personal chat paid by
// the platform was refused as host_capability_missing (11.12).
func systemAssistantConfig(bins systemCLIs, probes map[string]ports.CLIExecutor, runner systemRunner, isolation *agentlauncher.Launcher, bind hostworker.LoginBinder, root, sessions string, link ports.LoopLink, fetcher ports.AttachmentFetcher, report func(context.Context, string, ports.HostCommandUpdate) error, log *slog.Logger) (hostworker.AssistantLoopsConfig, error) {
	cfg := hostworker.AssistantLoopsConfig{
		ServerPerSession: true, ServerIdle: systemServerIdle, ProtectedIdle: systemProtectedIdle, System: true,
		WriteFence: func(executor string) bool {
			return (executor == clisupport.Codex && bins.codex != "" || executor == clisupport.Claude && runtime.GOOS == "linux" && bins.claude != "" && probes[executor] != nil) && processhost.PipeWriteDeadlinesSupported()
		},
		Link: link, Fetcher: fetcher, Report: report, Check: richcheckmcp.Remarks, Root: root, Log: log,
		WorkDir: func(principal, key string) string {
			tree := systemServerTree(sessions, principal, key)
			// Claude runs directly in the thread directory. The launcher binds
			// exactly its parent, which must be the login session root.
			if strings.HasSuffix(principal, "-claude") {
				return filepath.Join(tree, "claude-cwd")
			}
			return filepath.Join(tree, "loop-cwd", key)
		},
		// The unit binds only the journal of the CLI from outside its attempt folder: the threads are in it, and nothing of the login is.
		ThreadRoots: func(ref hostworker.ThreadRef) []string {
			journal := filepath.Join(systemServerTree(sessions, ref.Principal, ref.SessionKey), "journal")
			if ref.Executor == clisupport.Claude {
				return claudecli.JournalMounts(journal)
			}
			return codexcli.JournalMounts(journal)
		},
		PrepareWorkDir: func(dir string) error {
			if filepath.Base(dir) == "claude-cwd" {
				return isolation.Share(dir)
			}
			return isolation.Share(filepath.Dir(dir))
		},
	}
	if versions, ok := bind.(hostworker.LoginVersions); ok {
		cfg.LoginVersion = versions.Version
	}
	if bins.codex != "" {
		// A cold unit competes with deployment and storage IO. A 10s timeout was
		// tearing it down during initialize, repeatedly paying the full setup cost.
		launcher, err := codexappserver.NewLauncher(codexappserver.Config{Sessions: runner, HandshakeTimeout: 30 * time.Second})
		if err != nil {
			return cfg, err
		}
		cfg.Launcher = launcher
		cfg.SessionServer = bins.server(clisupport.Codex, runner, probes[clisupport.Codex], isolation, bind, sessions)
	}
	if bins.claude != "" && probes[clisupport.Claude] != nil {
		if _, ok := bind.(hostworker.ClaudeSeeder); !ok {
			return cfg, errors.New("isolated Claude requires session credentials")
		}
		versions, ok := bind.(hostworker.LoginVersions)
		if !ok {
			return cfg, errors.New("isolated Claude requires login versions")
		}
		launcher, err := claudesession.NewLauncher(claudesession.Config{Sessions: runner, BeforeSpawn: claudecli.AssistantSessionCheck})
		if err != nil {
			return cfg, err
		}
		bins.rememberClaude(runner)
		cfg.Backends = map[string]hostworker.AssistantBackend{clisupport.Claude: {Launcher: launcher, Versions: versions, SessionServer: bins.server(clisupport.Claude, runner, probes[clisupport.Claude], isolation, bind, sessions)}}
	}
	return cfg, nil
}

// newSystemAssistantLoops builds the assistant runtime of a system host (IMPL-083 F01), or nil without a CLI.
// Every provider requires both isolation and a login bind.
func newSystemAssistantLoops(bins systemCLIs, probes map[string]ports.CLIExecutor, runner systemRunner, isolation *agentlauncher.Launcher, bind hostworker.LoginBinder, root, sessions string, link ports.LoopLink, fetcher ports.AttachmentFetcher, report func(context.Context, string, ports.HostCommandUpdate) error, log *slog.Logger) (*hostworker.AssistantLoops, error) {
	if bins.codex == "" && bins.claude == "" && probes[wire.KeyProviderGemini] == nil && probes[wire.KeyProviderDeepSeek] == nil {
		return nil, nil
	}
	if isolation == nil || bind == nil {
		return nil, errors.New("system assistant sessions need the agent isolation and the login bind")
	}
	cfg, err := systemAssistantConfig(bins, probes, runner, isolation, bind, root, sessions, link, fetcher, report, log)
	if err != nil {
		return nil, err
	}
	cfg.TurnUnits = isolation.TurnUnitsNow
	addAPIBackends(&cfg, probes)
	return hostworker.NewAssistantLoops(cfg), nil
}
