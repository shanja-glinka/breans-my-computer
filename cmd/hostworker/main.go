// Command hostworker runs provider CLI turns for one host (IMPL-044 §5.4). It
// pulls envelopes from the Orchestrator, so it needs no inbound port; its
// only listener is /healthz on loopback. HOST_FAKE (default true) serves
// every executor with the fake CLI: no provider is called before the deploy
// gates (D-72).
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/redact"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/assistantmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/awake"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudeoauth"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/credentialvault"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/desktoptool"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownerdesk"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/ownlogin"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/productmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/telegrammcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/variablerun"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workparticipantmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/cmd/internal/demand"
)

// buildRelease is the release label of this build, set by release/build.sh with -ldflags. It is the default of
// APP_RELEASE, so that a personal computer reports the release it runs.
//
//nolint:gochecknoglobals // set at link time by release/build.sh (-X main.buildRelease)
var buildRelease string

func main() {
	if err := leadShimGroup(); err != nil {
		boot := slog.New(slog.NewJSONHandler(os.Stderr, nil))
		boot.Error("hostworker stopped", slog.String("error", err.Error()))
		os.Exit(1)
	}
	runFakeSession()
	if len(os.Args) >= 3 && os.Args[1] == "-action" && os.Args[2] == "variables" {
		os.Exit(variablesAction(os.Args[3:]))
	}
	if code, ok := personalActionMain(os.Args[1:]); ok {
		os.Exit(code)
	}
	boot := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(); err != nil {
		if status, ok := errors.AsType[exitStatus](err); ok {
			// The worker ended on purpose, after its shutdown order: the status tells the shim what to do next.
			os.Exit(int(status))
		}
		boot.Error("hostworker stopped", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func run() error {
	if os.Getenv("APP_RELEASE") == "" && buildRelease != "" {
		_ = os.Setenv("APP_RELEASE", buildRelease)
	}
	cfg, err := config.LoadHostWorkerWithBuildKey(buildTelegramAPIID, buildTelegramAPIHash)
	if err != nil {
		return err
	}
	// The Work core data directory of this machine is denied to every provider turn (IMPL-067 B3). Only that
	// variable is read, so the core's vault key never enters this process; the path is kept absolute like the
	// state root; the default data directory applies when the variable is unset.
	workCoreDir, err := config.LoadWorkCoreDataDir()
	if err != nil {
		return err
	}
	if workCoreDir != "" {
		if workCoreDir, err = filepath.Abs(workCoreDir); err != nil {
			return err
		}
	}
	var workHostConfig config.WorkImageHostConfig
	var workImageConfigErr error
	if cfg.PersonalKeyRoot != "" && workCoreRequested(os.Args[1:]) {
		workHostConfig, workImageConfigErr = config.LoadWorkImageHost(workCoreDir)
	}
	// The key lives only in cfg: children get explicit environments, and
	// nothing below re-reads the process environment.
	_ = os.Unsetenv("HOST_ORCH_KEY")
	_ = os.Unsetenv("HOST_ATTACHMENT_FETCH_KEY")
	_ = os.Unsetenv("HOST_PROVIDER_VAULT_KEY")
	_ = os.Unsetenv("HOST_PROVIDER_VAULT_PREVIOUS_KEYS")
	_ = os.Unsetenv("HOST_WORK_IMAGE_GENERATION_API_KEY")
	for _, name := range []string{"HOST_GEMINI_API_KEY", "HOST_DEEPSEEK_API_KEY", "GEMINI_API_KEY", "DEEPSEEK_API_KEY"} {
		_ = os.Unsetenv(name)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	var protected redact.Index
	proc, err := telemetry.Boot(ctx, "hostworker", redact.LogWriter{Out: os.Stderr, Index: &protected}, cfg.LogLevel)
	if err != nil {
		return err
	}
	defer proc.Close()
	logger := proc.Logger
	if workImageConfigErr != nil {
		logger.WarnContext(ctx, "Work image generation is unavailable", slog.Any("error", workImageConfigErr))
	}
	// The agent MCP servers record their tool calls through the default logger (event agent_tool_call).
	slog.SetDefault(logger)
	state, err := filepath.Abs(cfg.StateRoot)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	// The Telegram client of this computer lives as long as the worker; its downloaded media is swept past the retention every hour.
	telegram, err := newTelegramClient(cfg, state, logger)
	if err != nil {
		return err
	}
	defer telegram.Close() //nolint:errcheck // the connection stops with the worker
	go runTelegramPrune(ctx, telegram, logger)

	// A personal computer keeps the worker lock for the whole life of the worker (IMPL-059 B15c): a second worker is refused
	// before anything starts, and the updater switches only while no worker holds the lock.
	var layout *personalupdate.Layout
	var started string
	if cfg.PersonalKeyRoot != "" {
		if l, lerr := resolveLayout(""); lerr != nil {
			logger.WarnContext(ctx, "personal updates are off: the program does not run from a version directory", slog.Any("error", lerr))
		} else {
			version, verr := runningVersion()
			if verr != nil {
				return verr
			}
			lock, lerr := lockWorker(l)
			if lerr != nil {
				return lerr
			}
			defer func() { _ = lock.Release() }()
			layout = &l
			started = version
		}
	}
	// The CLI copies are decided here and installed later, in the background after the program is registered (D-173 item 7).
	cliPlan := preparePersonalCLIs(ctx, &cfg, layout, started, logger)
	// The health listener is bound before worker loops start: confirmation requires it bound (IMPL-059 B15c).
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.HealthAddr)
	if err != nil {
		return fmt.Errorf("health listener: %w", err)
	}
	defer func() { _ = listener.Close() }()
	listening := make(chan struct{})
	close(listening)
	// Every loop of the process runs on loops: a stop cancels them all and waits for each one (IMPL-059 B15c).
	loops := hostworker.NewLoops(ctx)
	defer loops.Stop()
	signer, fetcher, err := hostTransport(cfg)
	if err != nil {
		return err
	}
	machine := machinehttp.NewClient(cfg.OrchURL, cfg.MachineHTTPTimeout, signer)
	link := hostclient.New(machine, cfg.HostID)
	// The candidates of Discussion attempts go out on the machine transport of this host, as its other calls (IMPL-083 phase 5 H).
	loopLink := hostclient.NewLink(machine)
	// The admission barrier of this worker, and the update status of the personal program that every poll reports.
	gate := hostworker.NewGate()
	var program func() *ports.ProgramStatus
	if layout != nil {
		program = programStatus(layout.State())
	}
	if len(cliPlan.Book.snapshot()) != 0 {
		program = programWithCopies(program, cliPlan.Book.snapshot)
	}
	var desktop *desktoptool.Client
	if layout != nil && cfg.PersonalKeyRoot != "" {
		keys, err := builtinKeys()
		if err != nil {
			return err
		}
		desktop = desktopClient(*layout, keys, started)
		program = programWithDesktop(ctx, program, desktop)
		loops.Go(desktop.RunChecks)
	}
	// Why the probe leaves an executor out goes with every status report (IMPL-077 G11); only a personal program reports one.
	issues := hostworker.NewProviderIssues().WithOwnCLI(cliPlan.Fallbacks.Using)
	program = issues.Program(program)
	installs := hostworker.CLIInstalls{Jobs: cliPlan.Installs, Issues: issues, Update: cliPlan.Update, Log: logger}
	// The first report already says which providers are being installed, so the owner never sees them as off the line.
	installs.Begin()
	isolation, err := newAgentIsolation(cfg, state)
	if err != nil {
		return err
	}
	if isolation != nil {
		// Every poll reports the live turn units of the launcher, so the attempts this host left in
		// outcome_unknown are closed once none of them is alive (IMPL-060).
		link = link.WithTurnUnits(isolation.TurnUnitsNow)
	}
	groups, err := personalGroups(cfg, state)
	if err != nil {
		return err
	}
	// groupsLeft names the groups of an earlier worker whose end is not known; empty proves that none of its turns runs any more.
	var groupsLeft processhost.ReapResult
	if groups != nil {
		// Before anything is probed or served: the model CLIs of an earlier worker that crashed end now, and nothing
		// starts while one is left running (IMPL-059 B15b).
		reaped, err := groups.Reap(ctx, reapGrace)
		if err != nil {
			return errors.Join(errors.New("end the model CLIs of an earlier worker"), err)
		}
		if len(reaped.Ended) > 0 {
			logger.InfoContext(ctx, "model CLIs of an earlier worker ended", slog.Any("groups", reaped.Ended))
		}
		groupsLeft = reaped
		if len(reaped.Undecided) > 0 {
			logger.WarnContext(ctx, "model CLI groups of an earlier worker kept: their ownership cannot be read", slog.Any("groups", reaped.Undecided))
		}
	}
	runner := processRunner{isolation: isolation, groups: groups, cli: cliPlan.Fallbacks}
	if isolation != nil {
		runner.digests = &digestCache{} // the CLIs of a system host, which root alone installs
	}
	if cfg.PersonalKeyRoot != "" {
		runner.turnMemoryKB = turnMemoryKB(totalMemory())
	}
	baseEnv := []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}
	executors := map[string]ports.CLIExecutor{}
	var principals []ports.PrincipalInfo
	// Each principal logs in once into its own login folder (D-92 item 9); the CLIs
	// of its turns and sessions run in that folder, with no copy and no lease.
	homes := map[string]hostworker.PrincipalHome{}
	// turns counts the turns of a personal computer; nil on the fake and shared hosts.
	var turns *hostworker.TurnTracker
	if cfg.Fake {
		delay, mode := time.Duration(cfg.FakeDelayMS)*time.Millisecond, fakecli.MutualReplyMode(cfg.FakeContinue)
		// Measured fake usage settles holds like a real CLI (no paid call).
		for _, name := range wire.RuntimeExecutors() {
			executors[name] = fakecli.NewWithMode(name, delay, mode).WithMeasuredUsage()
		}
		fakeID := fakePrincipalID(cfg)
		principals = []ports.PrincipalInfo{{ID: fakeID, Provider: fakeProvider(cfg), AuthMode: "fake", Executors: wire.RuntimeExecutors()}}
		// A personal fake host keeps its login the way a personal computer does: the owner's own login, announced as such, with
		// no candidate to activate (an owner has no panel command that activates one).
		homes[fakeID] = hostworker.PrincipalHome{Flow: &fakecli.Login{File: "auth.json", Delay: 5 * time.Minute}, OwnLogin: cfg.PersonalKeyRoot != ""}
	} else {
		// The Codex shell tool is allowed only when the CLI runs as the
		// separate agent user (CAPABILITIES.md) or, on a personal worker, as
		// the owner on their own computer; otherwise Probe blocks it.
		ownLogin := cfg.PersonalKeyRoot != ""
		cliEnv := baseEnv
		if ownLogin {
			if err := requireOwnCLI(cfg, runner); err != nil {
				logger.WarnContext(ctx, "personal CLI unavailable; executor probe will report it", slog.Any("error", err))
			}
			cliEnv = ownProviderEnv(baseEnv, cfg.ClaudeBin)
		}
		executors["codex"] = codexcli.New(codexcli.Config{NativeImages: nativeWorkImage(runner), Bin: cfg.CodexBin, ManagedVersion: cliPlan.installed["codex"], ModelCatalogFile: cfg.CodexModelCatalogFile, Runner: runner, Env: cliEnv, Isolated: isolation != nil, OwnLogin: ownLogin})
		readSDK := config.PersonalProviderAPIKey
		if cfg.VaultKeyID == config.DeviceVaultID {
			readSDK = personalkey.SDKKey
		}
		apiPrincipals := addAPIExecutors(cfg, executors, readSDK)
		executors["claude"] = claudecli.New(claudecli.Config{Bin: cfg.ClaudeBin, ManagedVersion: cliPlan.installed["claude"], Runner: runner, Env: cliEnv, OwnLogin: ownLogin})
		if ownLogin {
			// The sign-in of the owner's CLIs is read again between registrations by local files only (IMPL-077 G11).
			checks := map[string]ports.LoginChecker{}
			for name, exec := range executors {
				if check, ok := exec.(ports.LoginChecker); ok {
					checks[name] = check
				}
			}
			issues.WithLoginChecks(checks, nil)
			// A personal computer refuses its owner's login while a turn of the principal runs (IMPL-059 B10b H1).
			turns = hostworker.NewTurnTracker()
			executors["codex"], executors["claude"] = turns.Wrap(executors["codex"]), turns.Wrap(executors["claude"])
		}
		principals = []ports.PrincipalInfo{
			{ID: cfg.HostID + "-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}},
			{ID: cfg.HostID + "-claude", Provider: "claude", AuthMode: "cli_login", Executors: []string{"claude"}},
		}
		principals = append(principals, apiPrincipals...)
		// The owner's own Codex login runs in the owner's home on a personal computer (IMPL-059 B10b).
		homes[cfg.HostID+"-codex"] = hostworker.PrincipalHome{Flow: codexcli.NewLogin(codexcli.LoginConfig{Principal: cfg.HostID + "-codex", Bin: cfg.CodexBin, Sessions: runner, Runner: runner, Env: cliEnv, OwnHome: ownLogin}), OwnLogin: ownLogin}
		homes[cfg.HostID+"-claude"] = hostworker.PrincipalHome{Flow: claudecli.NewLogin(claudecli.LoginConfig{Principal: cfg.HostID + "-claude", Bin: cfg.ClaudeBin, Sessions: runner, Runner: runner, Env: baseEnv})}
	}
	executors, principals, homes, loginFiles := selectPersonalRuntime(cfg, executors, principals, homes)
	executors, principals, homes, loginFiles = selectSharedRuntime(cfg, executors, principals, homes, loginFiles)
	// The provider logins of a personal computer (IMPL-084 D-192): the default login of each executor on first start, and the
	// candidates on disk, which the worker scans again while it runs.
	var loginRegistry *hostworker.LoginRegistry
	if cfg.PersonalKeyRoot != "" {
		reg, err := openLoginRegistry(state, loginExecutors(executors), map[string]string{"claude": cfg.ClaudeBin, "codex": cfg.CodexBin}, logger)
		if err != nil {
			return fmt.Errorf("provider logins: %w", err)
		}
		loginRegistry = reg
		go loginRegistry.Run(ctx, loginScanEvery)
	}
	// The report every poll and registration carries has the provider logins in it: the program is wrapped once, here, before the link
	// or the worker holds it, and no poll runs yet (IMPL-087 r2 item 14).
	program = hostworker.ProgramWithLogins(program, loginRegistry)
	link = linkWithProgram(link, program)
	// A personal computer keeps the owner's own CLI login where the CLI keeps it,
	// and the platform stores nothing. A shared host keeps one login folder per
	// principal (D-92 item 9); its one-time migration from the retired vault runs here.
	var store ports.CredentialStore
	var folders hostworker.CredentialFolders
	var migrate hostworker.LoginMigration
	var legacyFiles map[string][]string
	if cfg.PersonalKeyRoot != "" {
		ids := make([]string, 0, len(homes))
		for id := range homes {
			ids = append(ids, id)
		}
		store = ownlogin.New(ids...)
	} else {
		principalsRoot := cfg.PrincipalsRoot
		if principalsRoot == "" {
			principalsRoot = filepath.Join(state, "principals")
		}
		if cfg.Fake {
			// The synthetic principal logs in through the same folder store, with its fixture file.
			loginFiles[fakePrincipalID(cfg)] = []string{"auth.json"}
		}
		cfgStore := loginfolder.Config{Root: principalsRoot, Migrated: filepath.Join(state, "login-migration"), Holds: filepath.Join(state, "login-holds"), Files: loginFiles, Shared: isolation != nil, IDs: idgen.NewRandom(), Log: logger}
		if isolation != nil {
			// The login CLI runs as the agent user; the root launcher gives its files the
			// ownership the host reads and replaces them with.
			cfgStore.Access = isolation
			// A Codex login is one file in the principal's credential folder, given to the agent
			// group, which the launcher binds into each run (IMPL-059 B2b).
			cfgStore.Credential = codexCredentialFiles(principals, loginFiles)
			// A Claude login lives in the principal's host folder, read and refreshed by this host
			// alone; units get a copy without the refresh token (IMPL-059 B2b-2).
			cfgStore.HostLogin = claudeHostLoginFiles(principals, loginFiles)
			if cfgStore.AgentGID, err = groupOf(filepath.Join(state, "sessions")); err != nil {
				return err
			}
		}
		fileStore, err := loginfolder.New(ctx, cfgStore)
		if err != nil {
			return err
		}
		folders = fileStore
		legacyFiles = loginFiles
		migrate = fileStore
	}
	credentials := hostworker.NewCredentials(homes, store, folders, logger)
	if turns != nil {
		credentials.WithOwnLoginGuards(turns.Busy).WithTurnStarts(turns.Starts)
	}
	var claudeRefresher *hostworker.ClaudeRefresher
	// claudeLogin is the host-held Claude login store, when this host keeps one: the refresher and
	// the Claude quota read use it.
	var claudeLogin hostworker.ClaudeHostLogin
	if isolation != nil {
		// A hold from an unproven stop is lifted only when the launcher proves its units.
		credentials.WithRecovery(isolation.Recover).WithLoginBinding(isolation)
		if hostLogin, ok := folders.(hostworker.ClaudeHostLogin); ok && !cfg.Fake {
			// The host is the only refresher of the Claude login; sessions hold copies without the
			// refresh token, written through the root launcher (B2b-2 redaction 5).
			copies := &hostworker.ClaudeCopies{Sync: isolation, Login: hostLogin, Log: logger}
			credentials.WithClaudeCopies(copies)
			claudeRefresher = &hostworker.ClaudeRefresher{Login: hostLogin, Poster: claudeoauth.Client{}, Copies: copies, Log: logger}
			claudeLogin = hostLogin
		}
	}
	// The Quota reads the limits of this worker's registered principals for the login and limit
	// checks (IMPL-059 B12): the one reader and the one cache of them. Core no longer asks the
	// worker for limits over loopback; it shows the checks the Orchestrator keeps.
	var launchUsage func(context.Context, string, string, string) ([]byte, error)
	if isolation != nil {
		launchUsage = usageProbe(isolation, credentials, logger)
	}
	quota := hostworker.NewQuota(credentials, launchUsage, logger)
	if claudeLogin != nil {
		// Claude's limits are read with the access token of the host-held login: no CLI probe.
		quota.WithClaude(claudeLogin, claudeCheckFetcher())
	}
	// The checks of the principals this host registered go to the Orchestrator every five minutes
	// and after a login is activated; a personal computer and the fake stand report none (D-92 item 7).
	var checker *hostworker.PrincipalChecker
	if !cfg.Fake && cfg.PersonalKeyRoot == "" {
		checker = hostworker.NewPrincipalChecker(hostworker.CheckTargetsOf(principals), quota, link, logger)
		credentials.WithActivation(checker.Activated)
		if claudeRefresher != nil {
			claudeRefresher.OnInvalidGrant = checker.InvalidGrant
		}
	}
	journal, err := hostjournal.New(filepath.Join(state, "receipts"))
	if err != nil {
		return err
	}
	defer func() { _ = journal.Close() }()
	instrumental, closeInstrumental, err := instrumentalRunner(cfg, state, signer)
	if err != nil {
		return err
	}
	defer closeInstrumental()
	routes, versions, verified := probeRoutes(ctx, executors, cfg.Fake)
	bins := systemCLIs{codex: cfg.CodexBin, claude: cfg.ClaudeBin, verified: verified}
	if !cfg.Fake && cfg.PersonalKeyRoot == "" {
		bins.reuseSystemVersions(executors, runner)
	}
	desktopWrapper := ""
	if desktop != nil {
		desktopWrapper = desktop.Wrapper
	}
	speech := startSpeech(loops, cfg, machine, state, layout, started, logger)
	var voice *hostworker.Speech
	if speech != nil {
		voice = speech.loop
	}
	workSessions, err := newGatedWorkSessions(cfg, state, signer, isolation, principals, credentials, baseEnv, versions, link, logger, gate, cliPlan.Fallbacks, voice)
	if err != nil {
		return err
	}
	var devices hostworker.DeviceAccess
	var registry *variables.Registry
	var supportsVariables bool
	deviceLink := workSessions
	if deviceLink == nil && cfg.PersonalKeyRoot != "" && cfg.VaultKeyID == config.DeviceVaultID && !cfg.Fake {
		relay, err := hostclient.NewTerminalLink(cfg.OrchURL, cfg.HostID, signer)
		if err != nil {
			return err
		}
		account, err := worksession.LookupAccount()
		if err != nil {
			return err
		}
		deviceLink = hostworker.NewDeviceLink(relay, account.Home, logger)
	}
	if deviceLink != nil && cfg.PersonalKeyRoot != "" {
		// The owner's computer opens full access, terminals and its screen by the signature of an approved device alone (IMPL-125).
		book := deviceBook(state, cfg.HostID, logger)
		devices = book
		if cfg.VaultKeyID == config.DeviceVaultID {
			registry = personalkey.NewVariableRegistry(cfg.PersonalKeyRoot, cfg.HostID, book)
			if err := registry.Protect(protected.Add); err != nil {
				// Keep the device channel alive to report a storage refusal and
				// retry a temporarily locked vault on the next local snapshot.
				logger.Warn("variable registry unavailable")
			}
			supportsVariables = deviceLink.UseVariables(registry)
		}
		deviceLink.UseDevices(devices)
	}
	transfers, err := newTransferWorker(cfg, state, signer, isolation)
	if err != nil {
		return err
	}
	// The store of the files of a Work and its transfer to Core (IMPL-071 P7, stage 3); no turn calls it yet.
	registration := &registrationGeneration{}
	workFiles, closeWorkFiles, err := newWorkFiles(cfg, state, workCoreDir, workCoreRequested(os.Args[1:]), signer, loops, logger, registration, speech)
	if err != nil {
		return err
	}
	// The store closes after every loop ended: the sweeper is one of them (a stop and a join twice are harmless).
	defer func() {
		loops.Stop()
		loops.Join()
		closeWorkFiles()
	}()
	// A nil interface, not a nil pointer, announces no transfer capability and routes no transfer command.
	var transferReadiness hostworker.TransferReadiness
	if transfers != nil {
		transferReadiness = transfers
	}
	if workSessions != nil {
		if desktop != nil {
			workSessions.UseComputerScreen(desktop)
		}
		credentials.WithLiveSessions(workSessions.LiveCount)
	}
	// The startup stage runs to completion before anything is served (G6): legacy lease sessions
	// are stopped (their holds recorded), then the retired vault is migrated, then holds are retried.
	stage := startupStage{Verify: launcherVerifier(isolation, folders != nil)}
	var proof, personalProof *hostworker.TurnProof
	if stage.Verify != nil {
		// A turn's end is proven by the host only next to a launcher that writes absence marks:
		// the contract check above is what makes "no record of this turn" an answer (IMPL-059 B7).
		proof = &hostworker.TurnProof{Journal: journal, Stop: isolation.Prove, Hold: credentials, Log: logger}
		stage.Prove = proof.Prove
		// The roots of runs that an earlier process left go only after their own stop is proven, and
		// before anything is admitted (the probe roots of the checks included).
		stage.Sweep = hostworker.SweepLoginRoots{StateRoot: state, Prove: isolation.Prove, Cleanup: isolation.CleanupRoot, Log: logger}.Execute
	}
	if groups != nil {
		personalProof = &hostworker.TurnProof{
			Journal: hostworker.JobProofs{TurnProofJournal: journal, GoneAfter: journal.TurnGoneAfter, StateRoot: state}, Stop: earlierTurnEnded(groupsLeft), Log: logger,
		}
		stage.Prove = personalProof.Prove
	}
	if workSessions != nil {
		stage.Retire = workSessions.RetireLegacy
		if migrate == nil || cfg.Fake {
			// No retired vault is read on this host: the leases have nothing to wait for.
			stage.SweepLeases = workSessions.SweepLegacyLeases
		}
	}
	if migrate != nil && !cfg.Fake {
		// The retired vault's keys are read only for a principal that still needs its login moved.
		// A Claude login that a vault-era unit refreshed in its unsealed lease copy and could not seal
		// back is taken from the copy when it is newer and of the same account (B2b item 5).
		legacy := credentialvault.NewLegacy(filepath.Join(state, "provider-vault"), cfg.VaultKeyID, cfg.VaultKeys, legacyPrincipals(legacyFiles)).WithLeases(cfg.CredentialRuntime)
		if workSessions != nil {
			// The unsealed leases go only once the Claude login was saved from them (after the import):
			// a lease can hold the only current refresh token. Without a readable login folder they stay.
			if saved, ok := folders.(claudeLoginSettlement); ok {
				stage.SweepLeases = sweepLeasesAfterImport(saved, legacy, claudePrincipals(principals), workSessions.SweepLegacyLeases)
			}
		}
		migration := hostworker.MigrateLegacyLogins{Vault: legacy, Folders: migrate, Gate: credentials, Log: logger}
		if isolation != nil {
			// With an older launcher or an unprovisioned layout the activation could not follow, and the
			// marker would forbid a retry: the migration waits for the B2 launcher instead (G1).
			migration.Preflight = isolation.LoginStoreContract
			if stage.Verify != nil {
				// A copy that a dead vault-era supervisor left in staging goes back to the lease directory
				// before the import compares logins (it may hold the only current refresh token).
				stage.ReturnLeases = returnStagedLeases(isolation, logger)
			}
		}
		stage.Migrate = migration.Execute
	}
	if isolation != nil && folders != nil && !cfg.Fake {
		// After the vault import, under the recovery hold: each Codex folder moves to the v3 layout.
		migrateStores := hostworker.MigrateLoginStores{Principals: slices.Concat(codexPrincipals(principals), claudePrincipals(principals)), Binding: isolation, Gate: credentials, Log: logger}
		if accounts, ok := folders.(hostworker.LoginAccounts); ok {
			// Trust on migration: a B2-era record learns the account of its file now, before anything runs.
			migrateStores.Accounts = accounts
		}
		stage.StoreMigrate = migrateStores.Execute
	}
	if folders != nil {
		stage.Release = func(ctx context.Context) {
			// A hold that survived a restart is retried now: a proven stop lifts it at once.
			for _, id := range sortedKeys(homes) {
				if err := credentials.Gate(ctx, id); err != nil {
					logger.WarnContext(ctx, "login folder still held after a restart", slog.String("principal", id), slog.String("reason", "credential_recovery_hold"))
				}
			}
		}
	}
	if err := stage.run(ctx); err != nil {
		return err
	}
	if claudeRefresher != nil {
		// Only after the startup stage: the migration and the vault import have placed the login.
		loops.Go(func(ctx context.Context) { claudeRefresher.Run(ctx, claudePrincipals(principals), claudeRefreshTick) })
	}
	if proof != nil {
		// A proof that was refused at startup is repeated until it is given; the journal adds
		// process_gone behind the dispatch_interrupted receipt that Recover wrote.
		loops.Go(func(ctx context.Context) { proof.Repeat(ctx) })
	}
	if personalProof != nil && len(groupsLeft.Undecided) > 0 {
		loops.Go(func(ctx context.Context) {
			retryEarlierTurns(ctx, groups, groupsLeft, personalProof, 30*time.Second)
		})
	}
	var commands ports.CommandHandler = credentials
	var commandWake <-chan struct{}
	// The owner's assistant sessions run in a live Codex app-server on a personal computer (IMPL-083, D-189), and on a system host with
	// real isolation (IMPL-083 F01); any other host runs none.
	// The platform's stand-in host serves them with the fake model (IMPL-120) and counts as a system host below.
	systemLoop := systemLoopOn(cfg, isolation != nil) || fakeLoopOn(cfg)
	var assistant *hostworker.AssistantLoops
	var localSkills *hostworker.LocalSkills
	switch {
	case fakeLoopOn(cfg):
		loopFiles := hostclient.NewPersonalFetcher(cfg.OrchURL, max(cfg.MachineHTTPTimeout, hostworker.LoopAudioTimeout), signer)
		assistant = newFakeAssistantLoops(executors, filepath.Join(state, "assistant-fake"), link.Loops(), loopFiles, link.UpdateCommand, logger)
	case cfg.Fake && devices != nil:
		assistant = fakeAssistantLoops(true, executors, filepath.Join(state, "assistant-fake"), link.Loops(), fetcher, link.UpdateCommand, logger)
	case systemLoop:
		// Loop claims use Orchestrator's host/fence-bound artifact locators
		// even on a system host that fetches ordinary chat attachments from Core.
		loopFiles := hostclient.NewPersonalFetcher(cfg.OrchURL, max(cfg.MachineHTTPTimeout, hostworker.LoopAudioTimeout), signer)
		assistant, err = newSystemAssistantLoops(bins, executors, runner, isolation, credentials, filepath.Join(state, "assistant-system"), filepath.Join(state, "sessions"), link.Loops(), loopFiles, link.UpdateCommand, logger)
	default:
		assistant, err = newAssistantLoops(cfg.PersonalKeyRoot != "" && !cfg.Fake, cfg.CodexBin, cfg.ClaudeBin, executors, runner,
			filepath.Join(state, "assistant"), ownProviderEnv(baseEnv, cfg.ClaudeBin), link.Loops(), fetcher, link.UpdateCommand, logger)
	}
	if err != nil {
		return fmt.Errorf("assistant sessions: %w", err)
	}
	if assistant != nil && systemLoop {
		assistant.WithProviderKeys(link)
	}
	if assistant != nil && !systemLoop && loginRegistry != nil {
		// The live conversations of a personal computer run on the provider logins it holds (IMPL-084 D-192 §8).
		assistant.WithLogins(loginRegistry.Routes(), liveLoginServer(loginRegistry, runner, filepath.Join(state, "assistant", "home"), ownProviderEnv(baseEnv, cfg.ClaudeBin)))
	}
	// One count of the turns keeps the owner's computer awake, whichever part of the program runs them.
	var keepAwake func() func()
	if cfg.PersonalKeyRoot != "" {
		keeper := awake.New(os.Getpid(), logger)
		defer keeper.Close()
		keepAwake = keeper.Hold
		if assistant != nil {
			assistant.WithKeepAwake(keepAwake)
		}
	}
	var hands *handsProbe
	if assistant != nil && devices != nil {
		home := deviceLink.ComputerHome()
		if filepath.IsAbs(home) {
			hands = newHandsProbe(ctx, runner, bins, loginRegistry, filepath.Join(state, "assistant"), home, desktopWrapper, ownProviderEnv(baseEnv, cfg.ClaudeBin), cfg.Fake, logger)
			assistant.UseHands(home, devices, hands.server, hands.invalidate, hands.threadFiles)
			if registry != nil {
				assistant.Protected = &protected
				assistant.UseVariables(registry, func(ctx context.Context, argv []string, dir string, values map[string]string, addresses []string) (string, error) {
					protected.Add(values)
					if len(argv) >= 2 && argv[0] == "workcore" && argv[1] == "demand" {
						return demand.Run(ctx, workCoreDir, roletoolrun.DemandRequest(ctx), false, argv, values, addresses)
					}
					return variablerun.Run(ctx, argv, dir, values, addresses)
				})
			}
			deviceLink.UseAssistantHands(assistant)
		}
	}
	// A system host announces the loop only for the executors it runs in isolation (IMPL-083 F01); a personal computer announces as before.
	var assistantExecutor func(string) bool
	if systemLoop {
		assistantExecutor = assistant.Serves
	}
	// The QR logins this computer starts are pushed to Orchestrator on the host's own signed channel (IMPL-084 phase 3 D6).
	telegramPusher := hostworker.NewTelegramLoginPusher(telegram, link, logger)
	if assistant != nil && !systemLoop {
		// The owner's personal assistant reads and writes Telegram through the tools of the frozen catalogue; every write goes through the host's gate to Messenger.
		assistant.UseTelegram(telegram, telegramPusher)
		// D-194 item 2: the chats of the Telegram dialogs of assignments are read here and an unanswered incoming message wakes the agent,
		// also right after the computer was off.
		watcher := hostworker.NewTelegramWatcher(telegram, link, logger)
		assistant.UseTelegramWatcher(watcher)
		loops.Go(watcher.Run)
		// D-227 item 4: the Telegram actions that wait for the owner's press are kept and done here.
		loops.Go(func(ctx context.Context) { assistant.TelegramCards().Run(ctx, link) })
		// D-225 item 7: the owner is told of new files in the folders they asked to watch.
		loops.Go(func(ctx context.Context) {
			hostworker.WatchFolders(ctx, ownerdesk.At(workCoreDir), link, logger)
		})
		// IMPL-085 (D-195 item 11): the skills installed for every Claude and Codex account of this computer are indexed here and
		// reported to the catalog by name, description and fingerprint; their texts are read from the disk for the owner's turns only.
		localSkills = hostworker.NewLocalSkills(hostworker.LocalSkillsConfig{
			Roots: localSkillRoots(os.Getenv("HOME"), loginRegistry), StatePath: filepath.Join(state, "assistant", "skills-sync.json"),
			Folders: ownerdesk.At(workCoreDir).ComputerFolders,
			Sink:    link, Log: logger,
		})
		assistant.UseLocalSkills(localSkills)
		loops.Go(localSkills.Run)
	}
	if assistant != nil {
		assistant.UseSpeech(voice)
		assistant.WithStage(func(ctx context.Context, s hostworker.TurnStage) {
			writeHostTurnStage(ctx, proc.Telemetry, logger, s)
		}).WithStageDrops(proc.DropTurnStage)
	}
	// worker is set below; the generation of the window's command is read from it when the command arrives.
	var worker *hostworker.Worker
	// The owner's "Turn on" for Work on the site (IMPL-119): only the program the shim started can record the choice and start itself again.
	workSwitch := newWorkSwitch(cfg, layout, gate, assistant, workSessions, func() int64 {
		if worker == nil {
			return -1
		}
		return worker.Generation()
	}, logger)
	if workSessions != nil || transfers != nil || desktop != nil || assistant != nil || loginRegistry != nil || workSwitch != nil {
		router := hostworker.CommandRouter{Default: credentials, Telegram: hostworker.TelegramLoginCommands{Client: telegram, Pusher: telegramPusher}}
		if loginRegistry != nil {
			router.Logins = hostworker.ProviderLoginsCommands{Registry: loginRegistry, Generation: func() int64 {
				if worker == nil {
					return -1
				}
				return worker.Generation()
			}, Log: logger}
		}
		if workSwitch != nil {
			router.Work = workSwitch.switcher
		}
		if assistant != nil {
			router.Loops = assistant
		}
		if desktop != nil {
			router.Desktop = desktop
		}
		if transfers != nil {
			router.Transfers = transfers
		}
		if workSessions != nil {
			router.WorkSessions = workSessions
			commandWake = workSessions.Wake()
		}
		commands = router
	}
	// Roots that carry an unproven-stop marker go only after the launcher proves that turn stopped;
	// "no record" is an answer only next to the verified launcher (the same rule as the startup sweep).
	var stopProof func(string) error
	if proof != nil {
		stopProof = isolation.Prove
	}
	// The work core of this release runs beside the worker only when the owner turned Work on (breans work on passes
	// -workcore, IMPL-067 B5c). The worker tells the Orchestrator that Work is on, and that the core runs only while the
	// supervised core is verified and answers (IMPL-067 B5c-2); a core that cannot be set up is never live.
	var workCoreState func() hostworker.WorkCoreState
	var workCore *workCoreSupervisor
	// The protected local Work lane (IMPL-083 phase 4 §4.2): only beside a supervised work core and with Core's lease key.
	var lane *localLane
	var serveLane func(context.Context) error
	if workCoreRequested(os.Args[1:]) {
		workCore = newWorkCoreSupervisor(cfg, workCoreDir, logger)
		if workCore != nil {
			if lane, serveLane, err = newLocalLane(cfg, state); err != nil {
				return fmt.Errorf("local work lane: %w", err)
			}
			if lane != nil {
				workCore.Inherit = lane.workCoreFiles
				lane.relay = link.AssistantRelay
			}
			workCore.configureImageProvider(workHostConfig.ImageGenerationAPIKey)
			speech.share(loops, workCore)
		}
		workCoreState = func() hostworker.WorkCoreState {
			return hostworker.WorkCoreState{
				Enabled: true, Live: workCore.Live(), Files: workCore.Files(), Reply: workCore.Reply(), ImageOutput: workCore.ImageOutput(),
				ToolTurnDir: workCore.ToolTurnDir(), DueDuty: workCore.DueDuty(), NativeDutyFence: workCore.NativeDutyFence(), NativeCoordination: workCore.NativeCoordination(),
				SourceSheet: workCore.SourceSheet(), ImageGeneration: workCore.ImageGeneration(), NativeImageGeneration: workCore.NativeImageGeneration(),
			}
		}
	}
	workCoreState = workSwitch.withState(workCoreState)
	workHost := newWorkHost(cfg, state, workCoreDir, logger)
	if workHost != nil && workSessions != nil {
		// The probe of the terminal drives tmux of its own, with the secrets planted in its environment (IMPL-071 Z5). The terminal is
		// the owner's own login shell in a clean environment: the launcher takes only the locale from the program's.
		if tmuxBin := workSessionsTmux(); tmuxBin != "" {
			launcher := worksession.NewShellLauncher(worksession.ShellLauncherConfig{Env: baseEnv})
			workHost.Shell = &hostworker.ShellProbeBackend{
				Prober: worksession.NewShellProber(tmuxBin, filepath.Join(state, "shell-probe")), Launcher: launcher,
				Home: func() (string, error) { a, err := launcher.Account(); return a.Home, err },
			}
		}
	}
	// EXPERIMENTAL (IMPL-072 P9): HOST_WORK_EXPERIMENT_BASELINE withholds the session of a task or the handoff; empty changes nothing.
	taskJournals, withholdHandoff, err := workBaseline(cfg.WorkExperimentBaseline)
	if err != nil {
		return err
	}
	if cfg.WorkExperimentBaseline != "" {
		logger.WarnContext(ctx, "experimental work baseline: the host withholds work capabilities", slog.String("baseline", cfg.WorkExperimentBaseline))
	}
	var personalRoleCommandRunner ports.PersonalRoleCommandRunner
	if workCoreDir != "" {
		personalRoleCommandRunner = personalRoleRunner{assistant: assistant, policy: worksqlite.NewPersonalRolePolicy(workCoreDir), journal: journal}
	}
	var fileChanges *hostworker.FileChanges
	if cfg.PersonalKeyRoot != "" {
		fileChanges, err = newHostFileChanges(workCoreDir, cfg.PersonalKeyRoot, state, link, logger)
		if err != nil {
			logger.WarnContext(ctx, "file changes are unavailable")
		}
		if fileChanges != nil {
			loops.Go(fileChanges.Run)
		}
	}
	// A refused start-up registration wakes the scope watch: a provider the owner took off the computer shows itself so (D-173).
	scopeWake := make(chan struct{}, 1)
	updateWake := make(chan struct{}, 1)
	localAssistant, err := lane.assistantActs(workCoreDir)
	if err != nil {
		return fmt.Errorf("local work lane assistant: %w", err)
	}
	// The logins of this computer (IMPL-084 D-192): the worker chooses a login per turn; a command login runs its own CLI copy.
	loginRoutes, loginExec := personalLogins(loginRegistry, executors, func(executor, bin string) (ports.CLIExecutor, bool) {
		var exec ports.CLIExecutor
		switch executor {
		case "claude":
			exec = claudecli.New(claudecli.Config{Bin: bin, Runner: runner, Env: ownLoginEnv(baseEnv), OwnLogin: true})
		case "codex":
			exec = codexcli.New(codexcli.Config{NativeImages: nativeWorkImage(runner), Bin: bin, ModelCatalogFile: cfg.CodexModelCatalogFile, Runner: runner, Env: ownLoginEnv(baseEnv), Isolated: isolation != nil, OwnLogin: true})
		default:
			return nil, false
		}
		if turns != nil {
			exec = turns.Wrap(exec)
		}
		return exec, true
	})
	var noteWorkRead func(context.Context, string) error
	if cfg.PersonalKeyRoot != "" && cfg.VaultKeyID == config.DeviceVaultID {
		noteWorkRead = func(ctx context.Context, executionID string) error {
			return demand.NoteWorkRead(ctx, workCoreDir, executionID)
		}
	}
	worker = hostworker.New(link, hostworker.Config{
		NoteWorkRead:          noteWorkRead,
		NoteHelperPrivateRead: assistant.NoteHelperPrivateRead,
		Logins:                loginRoutes, LoginExecutor: loginExec,
		DiscussionLink: loopLink,
		Stage: func(ctx context.Context, s hostworker.TurnStage) {
			writeHostTurnStage(ctx, proc.Telemetry, logger, s)
		},
		StageDropped: proc.DropTurnStage,
		RegisterFailed: func(error) {
			select {
			case scopeWake <- struct{}{}:
			default:
			}
		},
		HostID: cfg.HostID, Version: cfg.Release, Principals: principals, Executors: executors, StateRoot: state, StopProof: stopProof,
		WorkCoreDir: workCoreDir,
		WorkCoop:    cfg.WorkCoop || (workCoreRequested(os.Args[1:]) && workCoopRequested(os.Args[1:])),
		WorkCore:    workCoreState,
		WorkFiles:   workFiles,
		// The session of a task (IMPL-072 A1): the same reader of the CLI journals the interactive Work sessions use.
		TaskJournals: taskJournals,
		// EXPERIMENTAL B0 (IMPL-072 P9): withholds work_handoff_v1.
		WithholdHandoff: withholdHandoff,
		Work:            workHost, StandIns: sandboxStandIns(runtime.GOOS),
		Gate: gate, Program: program, Issues: issues,
		Env: baseEnv, Concurrency: cfg.Concurrency, Fetcher: fetcher,
		Credentials: credentials, Commands: commands, CommandWake: commandWake, UpdateWake: updateWake, Journal: journal, Instrumental: instrumental,
		Transfers:    transferReadiness,
		ProviderKeys: link,
		// The adapters apply the personal deny profile (D-92 item 8) to every run that needs it, but no executor
		// announces cross_person_safe_v1 yet: an executor is declared here only after its profile is checked on
		// the pinned binary itself (IMPL-059 acceptance), so participants' turns on an owner's computer are
		// refused until then.
		CrossPerson:             map[string]bool{},
		AssistantLoop:           assistant != nil,
		AssistantExecutor:       assistantExecutor,
		AssistantWriteFence:     assistant.SupportsWriteFence,
		AssistantVariablesReady: assistant.VariablesReady,
		AssistantHandsProbe:     hands.observe,
		AssistantHandsReady:     hands.ready,
		StartupProbesPending: func() bool {
			return hands.pending() || workCore != nil && !workCore.Live()
		},
		ComputerUseCommand: codexComputerUseBridge(),
		KeepAwake:          keepAwake,
		SupportsVariables:  supportsVariables,
		Personal:           cfg.PersonalKeyRoot != "", Speech: voice, ToolServers: productmcp.Factory{ServesVoice: voice.ServesVoice},
		ReadPage: func(ctx context.Context, address string) (string, string, string, error) {
			page, err := webpage.Read(ctx, address)
			return page.Title, page.URL, page.Text, err
		}, NativeTools: isolation != nil, NativeToolGuard: isolation,
		WorkParticipantTools: workparticipantmcp.Factory{}, WorkParticipantCaller: newWorkParticipantCaller(workCoreDir, workCore.ProjectWorkspace),
		PersonalRoleTools: workparticipantmcp.Factory{}, PersonalRoleRunner: personalRoleCommandRunner, FileChanges: fileChanges,
		LocalAuthority:  lane.authority,
		AssistantTools:  assistantmcp.Factory{},
		LocalAssistant:  localAssistant,
		Telegram:        hostworker.NewTelegramTools(telegram, nil).WithLoginPusher(telegramPusher),
		WorkTelegram:    newWorkTelegramCaller(workCoreDir),
		TelegramServers: telegrammcp.Factory{},
	}, logger)
	// The file calls carry the registration generation of this process from now on (IMPL-084 phase 4-O4 C3).
	registration.set(worker.Generation)
	// A helper of a computer task runs by the skills of this computer its task named: their folders are copied into its working folder.
	worker.Protected = &protected
	worker.UseLocalSkills(localSkills)
	if workSessions == nil && deviceLink != nil {
		loops.Go(deviceLink.RunDeviceLink)
	}
	if workSessions != nil {
		if workHost != nil && workHost.Shell != nil {
			sup := &hostworker.ShellSupport{Host: workHost, Launcher: workHost.Shell.Launcher, Verified: worker.ShellVerified}
			// The folder of the work is taken from the work core before a shell starts (IMPL-071, D-143).
			if gate, ok := workHost.Source.(hostworker.ShellGate); ok {
				sup.Gate = gate
			}
			workSessions.UseShells(sup)
		}
		if loginRegistry != nil && loginExec != nil {
			// The sessions of the owner's computer run on its provider logins too (IMPL-087 sessions v1): a new pane chooses its login once,
			// a command login runs its own snapshot under the name it is invoked by.
			workSessions.UseLogins(loginRegistry.SessionRoutes(), loginExec, loginRegistry.SnapshotPath, worksession.LoginProfiles{})
		}
		loops.Go(func(ctx context.Context) { workSessions.Run(ctx) })
	}
	if assistant != nil {
		if err := startAssistantSessions(loops, assistant, logger); err != nil {
			return err
		}
	}
	if checker != nil {
		loops.Go(func(ctx context.Context) { checker.Run(ctx) })
	}
	if cfg.PersonalKeyRoot == "" { // the load of a person's own computer is nobody else's business
		loops.Go(func(ctx context.Context) { hostworker.ReportLoad(ctx, machineLoad(state), link, logger) })
	}
	if lane != nil {
		loops.Go(func(ctx context.Context) {
			if err := serveLane(ctx); err != nil && ctx.Err() == nil {
				logger.WarnContext(ctx, "local work lane stopped", slog.Any("error", err))
			}
		})
		loops.Go(func(ctx context.Context) { lane.build(ctx, cfg, link, state, worker.Generation, worker, logger) })
	}
	isolatedLive := !cfg.Fake && isolation != nil
	if isolatedLive {
		loops.Go(func(ctx context.Context) { worker.RetryUnavailable(ctx, 15*time.Second) })
	}
	if cfg.PersonalKeyRoot != "" && !cfg.Fake {
		loops.Go(func(ctx context.Context) { worker.RetryProbes(ctx, hostworker.ProbePause) })
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		current, status, code := routes, "ok", http.StatusOK
		if isolatedLive {
			current = registeredRoutes(routes, worker.Ready(), worker.RegisteredVersions)
			if current == nil {
				status, code = "starting", http.StatusServiceUnavailable
			}
		}
		machinehttp.WriteJSON(w, code, map[string]any{"status": status, "host": cfg.HostID, "fake": cfg.Fake, "launcherConfigured": isolation != nil, "nativeToolsReadiness": "per-job-guard", "concurrency": cfg.Concurrency, "routes": current})
	})
	health := &http.Server{
		Addr: cfg.HealthAddr, ReadHeaderTimeout: 5 * time.Second,
		Handler:     mux,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	failures := make(chan error, 2)
	restart := make(chan int, 1)
	report := func(err error) {
		select {
		case failures <- err:
		default:
		}
	}
	loops.Go(func(context.Context) {
		if err := health.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			report(err)
		}
	})
	loops.Go(func(ctx context.Context) {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		_ = health.Shutdown(shutdownCtx)
	})
	loops.Go(func(ctx context.Context) {
		if err := worker.Run(ctx); err != nil {
			report(err)
		}
	})
	if len(installs.Jobs) > 0 {
		// After the registration the missing CLI copies are installed one by one and announced again without a restart.
		installs.Ready, installs.Reannounce = worker.Ready(), worker.Register
		loops.Go(installs.Run)
	}
	// The work core stops with the worker; a work core that cannot start leaves the worker as it was.
	if workCore != nil {
		loops.Go(workCore.Run)
	}
	// A restart that a safe moment or the scope watch asked for ends the process with 75 after the shutdown order (IMPL-059 B15c).
	finish := func(code int) {
		select {
		case restart <- code:
		default:
		}
	}
	if workSwitch != nil {
		workSwitch.finish.Store(&finish)
		loops.Go(workSwitch.switcher.Run)
	}
	if cfg.PersonalKeyRoot != "" && cfg.SharedKeyRoot == "" && startedByShim {
		// Providers chosen in «My computer» take effect by themselves: the shim restarts the program with the new set (D-173 item 7).
		loops.Go(hostworker.ScopeWatch{
			Read: func(ctx context.Context) (hostworker.ScopeReading, error) {
				out, err := readApprovedScope(ctx, machine)
				if err == nil && out.State == "active" {
					pollSignIns(ctx, machine, state)
				}
				return hostworker.ScopeReading{Executors: out.Executors, State: out.State}, err
			},
			// The running set is what the launcher started the program with: HOST_PERSONAL_EXECUTOR. Seeded with it, a launcher that
			// fell back to its cached set is caught by the first reading, and restarts for one target are bounded across restarts.
			Baseline: cfg.PersonalExecutors(), Seeded: cfg.PersonalExecutors() != nil, Attempts: &fileScopeAttempts{path: filepath.Join(state, "scope-restart")},
			Gate: gate, Assistant: assistant, Sessions: workSessions, Unscoped: sessionsUnscopedHere(true), Finish: finish, Wake: scopeWake, Log: logger,
		}.Run)
	}
	if layout != nil {
		if err := startPersonalUpdates(loops, updateWake, *layout, gate, assistant, workSessions, sessionsUnscopedHere(cfg.PersonalKeyRoot != ""), finish, logger); err != nil {
			// The loops that already run end before the journal closes (the same order as a stop).
			loops.Stop()
			loops.Join()
			return err
		}
		// The release of this start is confirmed only after the worker is ready and the listener is bound (IMPL-059 B2).
		confirmer := personalupdate.Confirmer{Layout: *layout, Refs: liveVersions(workSessions), InUse: commandsInUse(cfg), Started: started}
		loops.Go(func(ctx context.Context) {
			err := hostworker.ConfirmWhenReady(ctx, worker.Ready(), listening, confirmer.Execute)
			if err != nil && ctx.Err() == nil {
				logger.WarnContext(ctx, "release not confirmed; the shim counts this start", slog.Any("error", err))
			}
		})
	}
	logger.Info("hostworker started", slog.String("host", cfg.HostID), slog.Bool("fake", cfg.Fake), slog.Bool("launcher_configured", isolation != nil), slog.Any("routes", routes), slog.String("health", cfg.HealthAddr))
	var runErr error
	var code int
	select {
	case runErr = <-failures:
	case <-ctx.Done():
	case code = <-restart:
	}
	// The order of a stop: cancel every loop, wait for each of them, and only then return. The journal closes after this.
	loops.Stop()
	loops.Join()
	if runErr != nil {
		return runErr
	}
	if code != 0 {
		return exitStatus(code)
	}
	return nil
}

// registeredRoutes reflects the fresh CLI probe made at registration. A cold start can time out on
// --version, and a later registration can also withdraw a CLI that passed the initial probe.
func registeredRoutes(startup map[string]string, ready <-chan struct{}, registered func() map[string]string) map[string]string {
	select {
	case <-ready:
	default:
		return nil
	}
	routes := make(map[string]string, len(startup))
	for name, status := range startup {
		routes[name] = "unavailable"
		if strings.HasPrefix(status, "blocked: ") {
			routes[name] = status
		}
	}
	for name, version := range registered() {
		if version != "" {
			routes[name] = "ok " + version
		}
	}
	return routes
}

// probeRoutes is the startup probe of each live executor for the initial versions and
// the log: "ok <version>", "blocked: <reason>" or "unavailable". It calls no
// model. The worker probes again before every turn.
func probeRoutes(ctx context.Context, executors map[string]ports.CLIExecutor, fake bool) (routes, versions map[string]string, verified map[string]ports.Capabilities) {
	verified = make(map[string]ports.Capabilities)
	routes, versions = map[string]string{}, map[string]string{}
	if fake {
		// The fake agent writes the journals of both CLIs (worksession.FakeVersion).
		for name := range executors {
			versions[name] = worksession.FakeVersion
		}
		return routes, versions, verified
	}
	for name, e := range executors {
		probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		caps, err := e.Probe(probeCtx)
		cancel()
		switch {
		case err != nil:
			routes[name] = "unavailable"
		case caps.Blocked != "":
			routes[name] = "blocked: " + caps.Blocked
		default:
			routes[name] = "ok " + caps.CLIVersion
			versions[name] = caps.CLIVersion
			verified[name] = caps
		}
	}
	return routes, versions, verified
}

// processRunner implements [ports.ProcessRunner] with adapters/processhost:
// one process group, TERM then KILL after Grace, RSS watchdog and bounded
// output, with the explicit environment of the turn. With isolation the
// command runs as a systemd unit of the agent user through sudo and the
// launcher (adapters/agentlauncher), which also delivers every TERM/KILL.
// On a personal computer without isolation, groups records each run's process group (IMPL-059 B15b).
type processRunner struct {
	isolation *agentlauncher.Launcher
	groups    *processhost.Registry
	// cli lets the owner's CLI run in place of a copy that is not installed yet (D-181); nil leaves every path as it is.
	cli *cliFallbacks
	// digests keeps the digest of a CLI file only root can change; nil reads the file at every call.
	digests *digestCache
	// turnMemoryKB is the memory of a turn that names no limit of its own; zero is the 2 GB of a shared host.
	turnMemoryKB int
}

var (
	_ ports.ProcessRunner = processRunner{}
	_ ports.SessionRunner = processRunner{}
)

// Start implements [ports.SessionRunner] with the same launcher and limits
// as Run; the interactive session of a login never becomes a terminal.
func (r processRunner) Start(ctx context.Context, p ports.Process) (ports.Session, error) {
	return r.StartWithFiles(ctx, p, nil)
}

// StartWithFiles starts an ordinary interactive provider session.
func (r processRunner) StartWithFiles(ctx context.Context, p ports.Process, files []*os.File) (ports.Session, error) {
	return r.startSession(ctx, p, files, false)
}

// StartTracked runs pinned CLI bytes and enables proof of descendant shutdown.
func (r processRunner) StartTracked(ctx context.Context, p ports.Process, files []*os.File) (ports.Session, error) {
	if ctx.Err() != nil || r.isolation != nil || p.Executable.Path == "" || p.Executable.Digest == "" || p.Executable.LauncherTarget != "" {
		return nil, ports.ErrNotStarted
	}
	p.WorkspaceCLI = p.Executable
	return r.startSession(ctx, p, files, true)
}

// startSession is the shared spawn path for interactive sessions.
func (r processRunner) startSession(ctx context.Context, p ports.Process, files []*os.File, track bool) (ports.Session, error) {
	if r.isolation != nil && len(files) != 0 {
		return nil, ports.ErrNotStarted
	}
	if len(p.Argv) == 0 {
		return nil, ports.ErrNotStarted
	}
	if r.isolation != nil && (p.Executable.LauncherTarget != "" || p.WorkspaceCLI.Path != "") {
		return nil, errors.Join(ports.ErrNotStarted, errors.New("profile launcher requires the owner's process runner"))
	}
	if r.isolation != nil && p.LoginBind == "claude" && p.LauncherTurn != "" && p.Executable.Path != "" {
		// Recheck the exact file of the approved session spec at spawn, not a possibly retargeted alias.
		current, err := r.Resolve(p.Argv[0])
		if err != nil || current != p.Executable || current.Digest == "" {
			return nil, errors.Join(ports.ErrNotStarted, errors.New("isolated Claude executable changed"))
		}
	}
	if err := programPresent(p); err != nil {
		return nil, err
	}
	cleanup, err := pinClaudeLauncher(&p)
	if err != nil {
		return nil, errors.Join(ports.ErrNotStarted, err)
	}
	keepLauncher := false
	defer func() {
		if cleanup != nil && !keepLauncher {
			cleanup()
		}
	}()
	grace := p.Grace
	if grace <= 0 {
		grace = 2 * time.Second
	}
	maxOutput := p.MaxOutput
	if maxOutput <= 0 {
		maxOutput = 64 << 10
	}
	cfg := processhost.Config{Command: p.Argv, Grace: grace, MaxOutput: maxOutput, MaxLine: p.MaxLineBytes, MaxRSSKB: 1 << 20, Env: p.Env, Dir: p.Dir, TrackTree: track}
	if track {
		// The tree also runs the owner's own commands, such as a build or a local server. The turn bounds them; the memory of a model client does not.
		cfg.MaxRSSKB = 0
	}
	var turn string
	if r.isolation != nil {
		// The unit id of a process that names one (Process.LauncherTurn: a model run, an assistant server) is that id; any other process gets a random one.
		turn = p.LauncherTurn
		if turn == "" {
			turn = agentlauncher.NewTurnID()
		}
		argv, env, err := r.isolation.Command(p, turn, 1<<20)
		if err != nil {
			return nil, errors.Join(ports.ErrNotStarted, err)
		}
		cfg.Command, cfg.Env, cfg.Dir = argv, env, "/"
		cfg.Signal = func(sig syscall.Signal) { r.isolation.Signal(sig, turn) }
	}
	if r.isolation == nil {
		cfg.Registry, cfg.LauncherTurn = r.groups, p.LauncherTurn
	}
	if track && ctx.Err() != nil {
		return nil, errors.Join(ports.ErrNotStarted, ctx.Err())
	}
	session, err := processhost.StartWithFiles(ctx, cfg, files)
	if err != nil {
		return nil, errors.Join(ports.ErrNotStarted, err)
	}
	if r.isolation != nil {
		return r.isolation.Session(session, turn), nil
	}
	if cleanup != nil {
		keepLauncher = true
		return &launcherSession{Session: session, cleanup: cleanup}, nil
	}
	return session, nil
}

// isolatedRun is the cycle every isolated process takes, provider turns and the
// quota probe alike: the launcher prepares one unit, the process host runs it, and
// the output returns only after the launcher's root completion proof. The unit is
// signalled through the launcher, so no process escapes its cgroup. A refused
// proof returns ports.ErrCredentialRecovery and the caller must not treat the probe as finished.
//
// The model run of an attempt runs under the unit id derived from it (Process.LauncherTurn;
// every other process gets a random one). After the command is assembled and before anything
// is spawned, the Assembled hook tells the journal that the unit may exist; a hook that fails
// starts nothing and returns ports.ErrNotStarted, so the attempt is a no-send.
func isolatedRun(ctx context.Context, isolation *agentlauncher.Launcher, cfg processhost.Config, p ports.Process) ([]byte, error) {
	// The model run of an attempt carries the unit id derived from it (IMPL-059 B7); every other
	// isolated process keeps a random one and is never proven by the host after a restart.
	turn := p.LauncherTurn
	if turn == "" {
		turn = agentlauncher.NewTurnID()
	}
	argv, env, stdin, err := isolation.TurnCommand(p, turn, cfg.MaxRSSKB)
	if err != nil {
		return nil, errors.Join(ports.ErrNotStarted, err)
	}
	if p.Assembled != nil {
		// The journal learns that the unit may exist before anything is spawned; when it cannot
		// record that, nothing is started and the attempt is a proven no-send.
		if err := p.Assembled(); err != nil {
			return nil, errors.Join(ports.ErrNotStarted, err)
		}
	}
	cfg.Command, cfg.Env, cfg.Dir = argv, env, "/"
	cfg.Signal = func(sig syscall.Signal) { isolation.Signal(sig, turn) }
	out, err := processhost.Run(ctx, cfg, stdin)
	// The one completion this run asks for. Its answer is the only evidence of "not started": the
	// launcher also answers 127 for a record an earlier call consumed, so a second question after a
	// failed completion (which may have consumed the record before it failed) proves nothing.
	noRecord, cleanupErr := isolation.CompleteRun(turn)
	if cleanupErr != nil {
		if noRecord && launcherRefused(err) {
			// The launcher refused the run before it made any record of the unit (exit 126: a second
			// launch of a live turn, a session root already reserved, a root it will not use, a suspect
			// login-folder marker), and this completion was answered "no record" with the absence mark
			// written, so the unit can never start: nothing ran and nothing was sent. The attempt is a
			// no_send, not an unknown end. Any other completion error is an unproven end: possible send.
			return nil, errors.Join(ports.ErrNotStarted, launcherRefusal{err})
		}
		return nil, errors.Join(err, cleanupErr)
	}
	return out, err
}

// launcherRefusal is the end of a run the root launcher refused before the CLI started. It says that the exit status inside it is the launcher's, so
// the receipt does not call it a crash of the CLI (hostworker.notStartedCode).
type launcherRefusal struct{ cause error }

// Error is the text of the refusal as the process host reported it.
func (e launcherRefusal) Error() string { return e.cause.Error() }

// Unwrap returns the exit of the launcher.
func (e launcherRefusal) Unwrap() error { return e.cause }

// LauncherRefused reports that the launcher refused the run and no CLI ran.
func (launcherRefusal) LauncherRefused() bool { return true }

// launcherRefused reports whether err is the exit status 126 of the root launcher's run verb, the
// status of a refusal before any change. A CLI that ended with a high status of its own has the
// same status, which is why the caller also needs the launcher's "no record" answer to its one
// completion of the unit.
func launcherRefused(err error) bool {
	exit, ok := errors.AsType[*processhost.ExitError](err)
	return ok && exit.Code == 126
}

func (r processRunner) Resolve(executable string) (ports.Binary, error) {
	executable, checked, err := r.cli.resolve(executable)
	if err != nil {
		return ports.Binary{}, err
	}
	path, err := exec.LookPath(executable)
	if err != nil {
		return ports.Binary{}, err
	}
	// Resolve decides the profile type for both the named profile aliases and ordinary aliases to a launcher.
	path, err = filepath.Abs(path)
	if err != nil {
		return ports.Binary{}, err
	}
	bin := ports.Binary{Path: path}
	target, resolveErr := filepath.EvalSymlinks(path)
	profileName := clisupport.IsClaudeWorkExecutable(executable)
	launcherTarget := resolveErr == nil && clisupport.IsClaudeWorkExecutable(target)
	if profileName && !launcherTarget {
		return ports.Binary{}, errors.New("claude-work must resolve to the selected profile launcher")
	}
	if resolveErr == nil && !profileName {
		bin.Path = target // An ordinary alias has always run with the canonical name.
	}
	file := bin.Path
	if launcherTarget {
		bin.LauncherTarget = target
		file = target
	}
	digest, err := r.digests.of(file)
	if err != nil {
		return ports.Binary{}, err
	}
	if checked != "" && digest != checked {
		// The owner's CLI is not the file whose version was checked a moment ago: nothing runs on it. The next call checks it again.
		return ports.Binary{}, errors.New("the CLI of this computer changed while it was checked")
	}
	bin.Digest = digest
	return bin, nil
}

// programPresent looks at the files of the program of a turn by their own paths, before a launcher copies them: a missing one is then known as the
// program (exec.Error) and not as some file of the turn, so the owner reads that the program is not on the computer (IMPL-119).
func programPresent(p ports.Process) error {
	for _, program := range []string{p.Argv[0], p.WorkspaceCLI.Path} {
		if program == "" {
			continue
		}
		if _, err := os.Stat(program); err != nil {
			return errors.Join(ports.ErrNotStarted, &exec.Error{Name: program, Err: err})
		}
	}
	return nil
}

func (r processRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	if p.NativeTools && r.isolation == nil {
		return nil, errors.Join(ports.ErrNotStarted, errors.New("native fallback requires protected launcher"))
	}
	if len(p.Argv) == 0 {
		return nil, ports.ErrNotStarted
	}
	if r.isolation != nil && (p.Executable.LauncherTarget != "" || p.WorkspaceCLI.Path != "") {
		return nil, errors.Join(ports.ErrNotStarted, errors.New("profile launcher requires the owner's process runner"))
	}
	if err := programPresent(p); err != nil {
		return nil, err
	}
	cleanup, err := pinClaudeLauncher(&p)
	if err != nil {
		return nil, errors.Join(ports.ErrNotStarted, err)
	}
	if cleanup != nil {
		defer cleanup()
	}
	grace := p.Grace
	if grace <= 0 {
		grace = 2 * time.Second
	}
	maxOutput := p.MaxOutput
	if maxOutput <= 0 {
		maxOutput = 4 << 20
	}
	rss := p.MaxRSSKB
	if rss <= 0 {
		rss = cmp.Or(r.turnMemoryKB, minTurnMemoryKB)
	}
	cfg := processhost.Config{Command: p.Argv, Grace: grace, MaxOutput: maxOutput, MaxRSSKB: rss, Env: p.Env, Dir: p.Dir, ImageAllowance: p.ImageAllowance, ImageBytes: p.ImageBytes}
	observeCLIProcess(&cfg, p, r.isolation != nil || p.Executable.LauncherTarget != "")
	var out []byte
	if r.isolation != nil {
		if shareErr := r.isolation.Share(p.Dir); shareErr != nil {
			return nil, errors.Join(ports.ErrNotStarted, shareErr)
		}
		out, err = isolatedRun(ctx, r.isolation, cfg, p)
	} else {
		cfg.Registry, cfg.LauncherTurn = r.groups, p.LauncherTurn
		out, err = processhost.Run(ctx, cfg, p.Stdin)
	}
	if err != nil {
		// The output of a failed CLI carries its own report of why.
		return out, fmt.Errorf("process %s: %w", filepath.Base(p.Argv[0]), err)
	}
	return out, nil
}

// codexPrincipals lists the ids of the shared host's Codex principals with a CLI login, in order.
// They are the principals whose login is the one credential file bound into each run.
func codexPrincipals(principals []ports.PrincipalInfo) []string {
	var ids []string
	for _, p := range principals {
		if p.Provider == "codex" && p.AuthMode == "cli_login" {
			ids = append(ids, p.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// claudeRefreshTick is how often the host checks the Claude logins: a login is refreshed when its
// access token expires within an hour, so a few minutes of delay are harmless.
const claudeRefreshTick = 5 * time.Minute

// claudePrincipals lists the ids of the host's Claude CLI-login principals in order.
func claudePrincipals(principals []ports.PrincipalInfo) []string {
	var ids []string
	for _, p := range principals {
		if p.Provider == "claude" && p.AuthMode == "cli_login" {
			ids = append(ids, p.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// claudeHostLoginFiles maps each Claude principal to the name of its login file (the first of its
// auth files), which the login folder store keeps in the principal's host folder.
func claudeHostLoginFiles(principals []ports.PrincipalInfo, loginFiles map[string][]string) map[string]string {
	out := map[string]string{}
	for _, id := range claudePrincipals(principals) {
		if names := loginFiles[id]; len(names) > 0 {
			out[id] = names[0]
		}
	}
	return out
}

// codexCredentialFiles maps each Codex principal (codexPrincipals) to the name of its login file,
// the first of its auth files; the login folder store keeps that file in the principal's
// credential folder.
func codexCredentialFiles(principals []ports.PrincipalInfo, loginFiles map[string][]string) map[string]string {
	out := map[string]string{}
	for _, id := range codexPrincipals(principals) {
		if names := loginFiles[id]; len(names) > 0 {
			out[id] = names[0]
		}
	}
	return out
}

// sortedKeys lists the principal ids of homes in order.
func sortedKeys(homes map[string]hostworker.PrincipalHome) []string {
	ids := make([]string, 0, len(homes))
	for id := range homes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// legacyPrincipals is the registry of the retired vault's auth file names per principal.
func legacyPrincipals(loginFiles map[string][]string) map[string]credentialvault.Principal {
	out := make(map[string]credentialvault.Principal, len(loginFiles))
	for id, names := range loginFiles {
		out[id] = credentialvault.Principal{File: names[0], Optional: names[1:]}
	}
	return out
}

func writeHostTurnStage(ctx context.Context, tel *telemetry.Telemetry, log *slog.Logger, stage hostworker.TurnStage) {
	ctx = telemetry.ContextFromTraceparent(ctx, stage.Traceparent)
	tel.TurnStage(ctx, log, telemetry.TurnStageFields{
		Surface: stage.Surface, Route: stage.Route, Stage: stage.Stage, TaskID: stage.TaskID, JobID: stage.JobID,
		SinceAcceptMs: stage.Since.Milliseconds(), Attrs: stage.Attrs,
	})
}
