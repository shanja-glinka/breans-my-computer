package hostworker

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// WorkSessionsConfig describes the interactive sessions of one host.
type WorkSessionsConfig struct {
	Speech   *Speech
	Runtime  ports.WorkSessionRuntime
	Launcher ports.InteractiveLauncher
	Link     ports.TerminalLink
	// Root is the only directory sessions work in: a session gets
	// Root/sessions/<key>, or Root/<project> when it names an existing project.
	Root string
	// Env is the base environment of every session (PATH, locale); it never
	// carries service keys.
	Env []string
	// OwnLogin is set on a personal machine (owner model 4): the CLI runs
	// with the owner's existing login — HOME and provider config come from
	// Env unchanged — and no login folder replaces them. Shared hosts run the
	// CLI in the principal's login folder (D-92 item 9) and keep their session home.
	OwnLogin bool
	// ComputerHome is the system account home, supplied only in personal mode; on the stand's fake personal host it is a
	// folder of the host's own state (FakeComputer).
	ComputerHome string
	// FakeComputer admits the sessions and the terminal of the computer itself (D-153) on the stand's fake personal host
	// (HOST_FAKE with a personal key), which has no own login: its fake agent and the terminal work in ComputerHome, a folder
	// of the host's state, never in the account home. A real host never sets it; there OwnLogin alone admits them.
	FakeComputer bool
	// Principals are the host's principals; a cli_login one needs Credentials.
	Principals  []ports.PrincipalInfo
	Credentials ports.CredentialStore
	// LegacyLeaseRoot is the tmpfs directory where an earlier version of this worker kept
	// its credential leases (HOST_PROVIDER_CREDENTIAL_RUNTIME). Once every session that ran
	// on a lease is proven stopped, the leftover "lease-…" directories, which hold plaintext
	// copies of logins, are removed. Empty skips the cleanup.
	LegacyLeaseRoot string
	// Report is how often the live sessions are reported over the link.
	Report  time.Duration
	Backoff time.Duration
	// ListTimeout bounds every listing of the runtime; a listing that does not answer in time is
	// an unknown state (default 10s). It keeps a hung tmux server from holding the reconciliation
	// lock, and with it every start and stop.
	ListTimeout time.Duration
	// Gate is the admission barrier of the worker (IMPL-059 B15c): a session transition, a queued message and a tool call
	// are admitted through it, so a personal update waits for them. Nil admits everything.
	Gate *Gate
	// Cols and Rows are the initial window size of a new session.
	Cols, Rows int
	// InputTimeout bounds how long a start task waits for the CLI's prompt;
	// QuestionGrace is how long a screen without a prompt counts as starting
	// before the session asks the user to answer it.
	InputTimeout, QuestionGrace time.Duration
	// Versions are the CLI versions of this host's executors (the probe's);
	// a chat message is typed only into a session whose journal format was
	// verified for its version (worksession.JournalSupported).
	Versions map[string]string
	// VersionNow, when set, tells the CLI version an executor runs at this moment: it can change while the host runs (the
	// program's own copy replaces the owner's CLI, D-181), so the version of a session is the one read when it starts, not the
	// probe of the host's start. Empty answers fall back to Versions.
	VersionNow func(executor string) string
	// Reports stores the progress and answers of chat inputs (the host link).
	Reports ports.CommandReporter
	// JournalGroup is the group of the agent user on a host with agent
	// isolation: session journal directories are shared with it (setgid
	// 2770) so the CLI writes there inside its unit; -1 or 0 keeps them 0700.
	JournalGroup int
	// TypingIdle is how long the person must not have typed into the
	// terminal before a chat message is typed there (default 3s).
	TypingIdle time.Duration
	// Journals reads the CLIs' session journals; nil types no chat message.
	Journals ports.SessionJournals
	// WorkTools binds a fixed catalog to the current automatic native turn.
	WorkTools ports.WorkToolServerFactory
	ToolLink  ports.WorkToolLink
	// Profiles gives the snapshot of the worker profile a session records (IMPL-059 B8c, B8d2b). A start of a session whose
	// snapshot adds something refuses with worker_profile_unavailable while it is nil.
	Profiles ports.WorkSessionProfileSource
	// RouteRecoveryBackoff is the wait before the second installation of the external routes of a restored worker profile
	// session; each later wait doubles, up to 30s (IMPL-059 B8d3). Zero means 2s.
	RouteRecoveryBackoff time.Duration
	// Shells runs the read-only terminal of a work (IMPL-071 Z5); nil refuses the command.
	Shells *ShellSupport
	// Logins, LoginExecutor, LoginSnapshot and LoginProfiles put the sessions of the owner's computer on its provider logins (IMPL-087
	// sessions v1); set by [WorkSessions.UseLogins]. Nil Logins keeps every session on the program's CLI, as before.
	Logins        SessionLogins
	LoginExecutor func(providerlogins.Login) (ports.CLIExecutor, bool)
	LoginSnapshot func(providerlogins.Login) string
	LoginProfiles ports.LoginProfileProber
}

// WorkSessions runs the host side of work sessions (concept 09 §5–7): the
// start, interrupt and stop commands of the inbox and the terminal link.
// Input is written only for an attach of the current writer generation the
// Orchestrator announced (MT-A02); terminal bytes are never logged.
type WorkSessions struct {
	stopConversationHands func(context.Context, string, string) error
	screen                ComputerScreen
	// devices are the accesses the owner's approved devices opened; devicesMu makes one look at them at a time (IMPL-125).
	variables ComputerVariables
	devices   DeviceAccess
	devicesMu sync.Mutex
	// notEnded are the sessions of a closed access whose stop is not proven yet, under devicesMu.
	notEnded map[string]bool
	// inputMu orders automatic inputs, exact cancellation and manual byte writes.
	inputMu sync.Mutex
	// launchMu serializes lookup, private payload creation and runtime start, and
	// the stop of a session with them.
	launchMu sync.Mutex
	// toolSweepPending is set by Run until the leftover sweep of the product-tool key files has
	// seen one successful listing of the runtime; the reconcile tick retries it meanwhile.
	toolSweepPending atomic.Bool
	// legacyStopped is set by retireLegacy once every lease session is proven stopped: only then
	// may [WorkSessions.SweepLegacyLeases] remove the lease directories.
	legacyStopped atomic.Bool
	// vanishedTried is when the host last tried to stop the unit of a remembered session whose
	// tmux server is gone, and reconciling is set while such a pass runs (guarded by mu).
	vanishedTried map[string]time.Time
	// vanishedHeld marks the sessions whose principal is already held for their unit.
	vanishedHeld map[string]bool
	reconciling  bool
	// tracked holds the goroutines that Run owns beyond its loops: reconciliation passes and attachment pumps. Run joins it
	// before it returns (IMPL-059 B15c). stopping is set under mu before the join, so no pass starts after it.
	tracked  sync.WaitGroup
	stopping bool
	// reconcileMu makes detecting a vanished session and holding its principal one step; busyKeys
	// counts the starts, restarts and stops in progress per key (guarded by mu; a mark begins
	// under reconcileMu and ends without it, so ending never waits for a listing).
	reconcileMu sync.Mutex
	busyKeys    map[string]int

	cfg  WorkSessionsConfig
	log  *slog.Logger
	wake chan struct{}

	mu       sync.Mutex
	out      chan ws1.Frame
	attaches map[string]*hostAttach
	writers  map[string]int64
	// reasons are the per-key reasons reported with live sessions:
	// awaiting_user while a question blocks the start task.
	reasons map[string]string
	// keys are the sessions this host started: their session tree, native
	// session and journal (persisted under Root/keys).
	keys map[string]*keyState
	// starts keep what a resumed session started with, to start it anew when
	// the CLI cannot resume (in memory: a restarted worker does not retry).
	starts map[string]startArgs
	// keyed is when the person last typed into each session's terminal.
	keyed map[string]time.Time
	// inputs are the chat messages for main sessions (persisted under Root/inputs).
	inputs map[string]*hostInput
	// idle follows each session's journal to know whether a turn runs.
	idle map[string]*idleJournal
	// copies end the live copy registration of each Claude session's login (guarded by mu).
	copies map[string]func()
	// selfDirs is the version directory of the program that started each session in this process (guarded by mu). A session
	// without an entry was started by an earlier process, and its version is unknown (IMPL-059 B15c, Sol N1).
	selfDirs  map[string]string
	toolMu    sync.Mutex
	tools     map[string]*workToolTransport
	toolReads map[string]*toolReads
	// recoveries counts the background installations of restored worker profile routes (IMPL-059 B8d3); Run waits for them.
	recoveries sync.WaitGroup
	// stateMu orders every write of a key's state file: the state is copied and written under it (see persistKey). Lock order:
	// stateMu, toolMu, mu.
	stateMu sync.Mutex
	// life is the lifetime context of Run: a route recovery started by a report or a reconcile pass runs on it, never on the
	// caller's context, which a dropped terminal link cancels (guarded by mu).
	life context.Context
	// recovering marks the keys whose external routes have a recovery running; agentEnded marks the keys whose routes were closed
	// because their agent exited, so they come back when it runs again (both guarded by mu, IMPL-059 B8d3).
	recovering map[string]bool
	agentEnded map[string]bool
	// shells are the live read-only terminals of works this computer runs, by key (guarded by mu, IMPL-071 Z5).
	shells map[string]shellState
	// loginTurns count the typed messages on the login of their pane, by command; refusals are the recent refusals of a key's login or
	// start; refusedNatives are the native sessions whose pane stopped for a refused login; watch follows the journals of panes on a login
	// for a refusal typed in the terminal; releases are the trial releases the registry file did not take yet, by owner and login, tried
	// again at every tick (all guarded by mu, IMPL-087 sessions v1).
	loginTurns     map[string]loginTurn
	refusals       map[string]refusalNote
	refusedNatives map[string]time.Time
	watch          map[string]*idleJournal
	releases       map[string]LoginRoute
	// sweepPending is set while the start's sweep of lost trials waits for the registry file (guarded by mu).
	sweepPending bool
	// trials is held for reading by a start from its choice of a login to the record of its pane (remember) or the release of its trial,
	// and for writing by the sweep of lost trials: a sweep never sees a trial chosen but not yet remembered (code review R4, round 4).
	trials sync.RWMutex
	// refusalAcks is true once the Orchestrator of the current link announced that it answers stored refusals (FrameRefusalsRecorded):
	// only then do new panes choose provider logins (guarded by mu, code review R6, round 4).
	refusalAcks bool
}

type hostAttach struct {
	viewer  *screenViewer
	id, key string
	control bool
	att     ports.TerminalAttachment
	once    sync.Once
}

// NewWorkSessions builds the host side; the Root directory is created.
func NewWorkSessions(cfg WorkSessionsConfig, log *slog.Logger) (*WorkSessions, error) {
	if cfg.Runtime == nil || cfg.Launcher == nil || cfg.Link == nil || !filepath.IsAbs(cfg.Root) {
		return nil, errors.New("work sessions need a runtime, launcher, link and absolute root")
	}
	if err := os.MkdirAll(filepath.Join(cfg.Root, "sessions"), 0o700); err != nil {
		return nil, err
	}
	if cfg.Report <= 0 {
		cfg.Report = 5 * time.Second
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = time.Second
	}
	if cfg.Cols <= 0 || cfg.Rows <= 0 {
		cfg.Cols, cfg.Rows = 120, 36
	}
	if cfg.InputTimeout <= 0 || cfg.QuestionGrace <= 0 {
		return nil, errors.New("work sessions need a positive input timeout and question grace")
	}
	if cfg.TypingIdle <= 0 {
		cfg.TypingIdle = 3 * time.Second
	}
	if cfg.RouteRecoveryBackoff <= 0 {
		cfg.RouteRecoveryBackoff = defaultRouteRecoveryBackoff
	}
	if cfg.ListTimeout <= 0 {
		cfg.ListTimeout = defaultListTimeout
	}
	m := &WorkSessions{
		cfg: cfg, log: log, wake: make(chan struct{}, 1),
		attaches: map[string]*hostAttach{}, writers: map[string]int64{}, reasons: map[string]string{}, recovering: map[string]bool{}, agentEnded: map[string]bool{}, vanishedTried: map[string]time.Time{}, vanishedHeld: map[string]bool{}, busyKeys: map[string]int{},
		keys: map[string]*keyState{}, starts: map[string]startArgs{}, keyed: map[string]time.Time{}, inputs: map[string]*hostInput{}, idle: map[string]*idleJournal{}, tools: map[string]*workToolTransport{}, toolReads: map[string]*toolReads{},
		selfDirs: map[string]string{}, shells: map[string]shellState{},
		loginTurns: map[string]loginTurn{}, refusals: map[string]refusalNote{}, refusedNatives: map[string]time.Time{}, watch: map[string]*idleJournal{},
		releases: map[string]LoginRoute{}, notEnded: map[string]bool{},
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

// UseShells turns on the read-only terminal of a work (IMPL-071 Z5) before Run; nil leaves it off, and the command is refused.
func (m *WorkSessions) UseShells(s *ShellSupport) { m.cfg.Shells = s }

// Wake signals that the command inbox has new work (the Orchestrator's
// link hint); the worker polls at once instead of waiting its interval.
func (m *WorkSessions) Wake() <-chan struct{} { return m.wake }

// Handles reports whether kind is a work session command.
func Handles(kind string) bool {
	return kind == ws1.CommandStart || kind == ws1.CommandStartShell || kind == ws1.CommandInterrupt || kind == ws1.CommandStop || kind == ws1.CommandInput || kind == ws1.CommandInputCancel
}

// Handle implements [ports.CommandHandler] for work session commands.
func (m *WorkSessions) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	fail := func(reason string) { report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: reason}) }
	done := func(result any) {
		raw, _ := json.Marshal(result)
		report(ports.HostCommandUpdate{State: ports.CommandCompleted, Result: raw})
	}
	// The transition is accepted work until the call returns, so a personal update waits for it (IMPL-059 B15c). The command
	// that asked for it holds the gate, which admits this continuation.
	ticket, err := m.cfg.Gate.Continue("session")
	if err != nil {
		fail("host_draining")
		return
	}
	defer ticket.Leave()
	switch cmd.Kind {
	case ws1.CommandStart:
		var args ws1.StartArgs
		if json.Unmarshal(cmd.Args, &args) != nil {
			fail("invalid_args")
			return
		}
		if reason := m.start(ctx, cmd.PrincipalID, args); reason != "" {
			m.noteStartRefusal(args.Key, reason)
			fail(reason)
			return
		}
		done(map[string]string{"key": args.Key})
	case ws1.CommandStartShell:
		var args ws1.ShellStartArgs
		if json.Unmarshal(cmd.Args, &args) != nil {
			fail("invalid_args")
			return
		}
		if reason := m.startShell(ctx, args); reason != "" {
			fail(reason)
			return
		}
		done(map[string]string{"key": args.Key})
	case ws1.CommandInput:
		var args ws1.InputArgs
		if json.Unmarshal(cmd.Args, &args) != nil || args.ComputerResume != nil {
			fail("invalid_args")
			return
		}
		m.queueInput(ctx, cmd.ID, args, report)
		return
	case ws1.CommandInputCancel:
		var args ws1.InputCancelArgs
		if json.Unmarshal(cmd.Args, &args) != nil {
			fail("invalid_args")
			return
		}
		if reason := m.cancelInput(ctx, args); reason != "" {
			fail(reason)
			return
		}
		done(map[string]string{"outcome": "requested"})
		return
	case ws1.CommandInterrupt, ws1.CommandStop:
		var args ws1.KeyArgs
		if json.Unmarshal(cmd.Args, &args) != nil || !orch.ValidWorkKey(args.Key) {
			fail("invalid_args")
			return
		}
		if cmd.Kind == ws1.CommandInterrupt {
			err := m.cfg.Runtime.Interrupt(ctx, args.Key)
			if errors.Is(err, ports.ErrWorkSessionMissing) {
				fail("session_not_found")
				return
			}
			if err != nil {
				fail("interrupt_failed")
				return
			}
			done(map[string]bool{"sent": true})
			return
		}
		if err := m.stopWith(ctx, args.Key, args.Workspace); err != nil {
			m.log.WarnContext(ctx, "work session stop failed", slog.String("session", args.SessionID), slog.Any("error", err))
			fail("stop_failed")
			return
		}
		if m.isShell(args.Key) {
			m.forgetShell(args.Key, args.SessionID)
		}
		done(map[string]bool{"stopped": true})
	default:
		fail("unsupported_command")
	}
	m.report(ctx)
}

func (m *WorkSessions) principal(id string) (ports.PrincipalInfo, bool) {
	for _, p := range m.cfg.Principals {
		if p.ID == id {
			return p, true
		}
	}
	return ports.PrincipalInfo{}, false
}

// workDir resolves the session directory under Root: Root/sessions/<key>
// with its own work and home (the tree the agent isolation shares), or
// Root/<project> when the session names an existing project, which is
// never a link out of Root.
func (m *WorkSessions) workDir(args ws1.StartArgs) (dir, home, reason string) {
	session := filepath.Join(m.cfg.Root, "sessions", workspace(args.Key, args.Workspace))
	home = m.sessionHome(workspace(args.Key, args.Workspace))
	dir = filepath.Join(session, "work")
	for _, d := range []string{home, dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", "workspace_unavailable"
		}
	}
	if args.Project == "" && m.cfg.OwnLogin {
		// On the owner's computer sessions share the worker's own folder, so
		// a CLI's one-time folder trust is answered once, not per session.
		dir = filepath.Join(m.cfg.Root, "work")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", "", "workspace_unavailable"
		}
		return dir, home, ""
	}
	if args.Project == "" {
		return dir, home, ""
	}
	if !orch.ValidWorkProject(args.Project) {
		return "", "", "project_invalid"
	}
	dir = filepath.Join(m.cfg.Root, args.Project)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", "", "project_not_found"
	}
	return dir, home, ""
}

// computerAllowed reports whether this host runs sessions and the terminal of the computer itself: the owner's own login on a
// personal machine, or the stand's fake personal host (FakeComputer). A shared host never does.
func (m *WorkSessions) computerAllowed() bool { return m.cfg.OwnLogin || m.cfg.FakeComputer }

// sessionHome is the home of a session's tree: Root/sessions/<key>/home.
func (m *WorkSessions) sessionHome(key string) string {
	return filepath.Join(m.cfg.Root, "sessions", key, "home")
}

// workspace is the session tree of key: its own, or the one it continues.
func workspace(key, ws string) string {
	if ws != "" {
		return ws
	}
	return key
}

// start launches one session; it returns a safe reason code on refusal.
// An existing key is the same session (a lost ack), never a second process.
// A resume whose native session has no journal here starts a new session
// at once (session_restarted, owner decision 5 Oct 2026).
func (m *WorkSessions) start(ctx context.Context, principalID string, args ws1.StartArgs) string {
	if args.SignalOnly {
		return "signal_session_denied"
	}
	if args.Computer {
		return "computer_session_denied"
	}
	if !orch.ValidWorkKey(args.Key) || args.SessionID == "" || utf8.RuneCountInString(args.Task) > orch.MaxWorkTaskRunes || utf8.RuneCountInString(args.Context) > orch.MaxWorkContextRunes ||
		(args.Profile != orch.WorkProfileRead && args.Profile != orch.WorkProfileWrite) ||
		(args.Workspace != "" && !orch.ValidWorkKey(args.Workspace)) ||
		(args.ResumeNativeID != "" && !orch.ValidNativeID(args.ResumeNativeID)) || (args.NewNativeID != "" && !orch.ValidNativeID(args.NewNativeID)) {
		return "invalid_args"
	}
	p, ok := m.principal(principalID)
	if !ok || !slices.Contains(p.Executors, args.Executor) {
		return "principal_executor_mismatch"
	}
	if m.computerAllowed() {
		// The text that came with the command is typed at a prompt on the owner's computer: a control sequence in it could end the paste and
		// type on (IMPL-125).
		args.Task, args.Context = typeable(args.Task), typeable(args.Context)
	}
	if reason := m.startConsent(args); reason != "" {
		return reason
	}
	if m.loginsOn(args) {
		// The owner's computer with provider logins: the pane resumes on the login of its native session or starts on the one chosen now
		// (IMPL-087 sessions v1).
		return m.startOnLogin(ctx, principalID, p, args)
	}
	note := ""
	if args.ResumeNativeID != "" {
		// Without its journal on this host the native session cannot resume.
		if m.cfg.Journals == nil {
			if args.SignalOnly {
				return "signal_resume_unavailable"
			}
			args, note = freshArgs(args), ws1.NoteRestarted
		} else if _, err := m.cfg.Journals.Find(args.Executor, m.journalRoot(args.Executor, workspace(args.Key, args.Workspace)), args.ResumeNativeID); err != nil {
			if args.SignalOnly {
				return "signal_resume_unavailable"
			}
			args, note = freshArgs(args), ws1.NoteRestarted
		}
	}
	return m.launch(ctx, principalID, p, args, note)
}

// freshArgs is a start without resume: a new native session in the same
// session tree, with a new id for Claude.
func freshArgs(args ws1.StartArgs) ws1.StartArgs {
	args.ResumeNativeID, args.NewNativeID = "", ""
	if args.Executor == executorClaude {
		args.NewNativeID = newSessionID()
	}
	return args
}

// launch starts the tmux session of args in its principal's login folder.
func (m *WorkSessions) launch(ctx context.Context, principalID string, p ports.PrincipalInfo, args ws1.StartArgs, note string) string {
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	return m.launchLocked(ctx, principalID, p, args, note, nil)
}

// launchLocked is launch for a caller that already holds launchMu, so that a
// stop of the key cannot run between its own steps and this start. acct is the provider login the pane runs on (IMPL-087 sessions v1),
// nil for a session without one.
func (m *WorkSessions) launchLocked(ctx context.Context, principalID string, p ports.PrincipalInfo, args ws1.StartArgs, note string, acct *sessionAccount) string {
	defer m.beginKey(args.Key)()
	live, err := m.listLive(ctx)
	if err != nil {
		return "start_failed"
	}
	for _, session := range live {
		if session.Key == args.Key && session.Alive {
			return ""
		}
	}
	// Every new pane passes here, a resume and a restart included: the access is asked for again right before it (IMPL-125).
	if reason := m.startConsent(args); reason != "" {
		return reason
	}
	dir, home, reason := m.workDir(args)
	if reason != "" {
		return reason
	}
	// The profile is read before the launch payloads and the listener are made, so a refused snapshot leaves no token or
	// route behind (IMPL-059 B8d2b). The read runs under launchMu with its own deadline.
	plan, reason := m.workerPlanFor(ctx, args)
	if reason != "" {
		return reason
	}
	if _, ok := m.cfg.Launcher.(workerLauncher); plan != nil && !ok {
		return reasonWorkerProfileUnavailable
	}
	ws := workspace(args.Key, args.Workspace)
	journal, err := m.journalDir(args.Executor, ws)
	if err != nil {
		// The session still starts; its CLI keeps the journal in its own home.
		m.log.WarnContext(ctx, "session journal directory unavailable", slog.Any("error", err))
		journal = ""
	}
	// The lookup above proves that no live session of this key exists, so a
	// reserved payload already present is a leftover of an attempt that died
	// before its start. Clear it first; every payload of this attempt is then
	// removed again on refusal.
	private := m.cfg.Launcher.PrivateFiles(home)
	m.removePrivateFiles(home, private)
	dispatched := false
	defer func() {
		if !dispatched {
			m.removePrivateFiles(home, private)
		}
	}()
	defer func() {
		if !dispatched {
			// A start that did not reach a pane leaves no product transport, no token and no
			// tool-sessions/<key>.json behind (IMPL-058 tail, IMPL-059 B7). A pane that may exist
			// keeps them: it reads them until it stops. A refused profile start closes its listener here too.
			m.closeWorkTool(args.Key)
		}
	}()
	toolConfigured, reason := m.configureWorkTools(&args, home, plan)
	if reason != "" {
		return reason
	}
	if args.RequireProductMCP && !toolConfigured {
		return "session_tools_unavailable"
	}
	var launch ports.InteractiveLaunch
	if acct != nil && plan == nil {
		// The pane runs the executable of its login and accepts the consent of the computer in the folder its CLI named (M1).
		al, ok := m.cfg.Launcher.(ports.AccountLauncher)
		if !ok {
			return reasonUnverified
		}
		if err := acct.verify(); err != nil {
			// LaunchAs accepts the consent of the computer in the login's folder: the snapshot is checked before it, and again right before
			// the start (code review R2).
			m.log.WarnContext(ctx, "work session login command is not what was added", slog.String("session", args.SessionID), slog.Any("error", err))
			return reasonUnverified
		}
		launch, err = al.LaunchAs(args, dir, home, journal, acct.launch)
		if err == nil && acct.command {
			launch.CLIVersion = acct.version
		}
	} else {
		launch, err = m.launchSession(args, dir, home, journal, plan)
	}
	if errors.Is(err, ports.ErrIsolationRequired) {
		return "isolation_required"
	}
	if err != nil {
		if plan != nil {
			return reasonWorkerProfileUnavailable
		}
		return "executor_unverified"
	}
	toolDispatched := false
	defer func() {
		if !toolDispatched && launch.ToolTokenFile != "" {
			_ = os.Remove(launch.ToolTokenFile)
		}
	}()
	env := append([]string{}, m.cfg.Env...)
	if !m.cfg.OwnLogin {
		env = append(env, "HOME="+home)
	}
	bound := ""
	var untrackCopy func()
	if launch.CredentialHomeEnv != "" && !m.cfg.OwnLogin {
		// A session runs in its own home with a CLI folder it keeps for its life; the launcher binds
		// Codex's one login file into it, and a Claude session gets the host's copy of the login
		// without the refresh token (IMPL-059 B2b, B2b-2). The principal's folder is never the home.
		cli, untrack, reason := "", func() {}, ""
		switch args.Executor {
		case executorCodex:
			cli, reason = m.codexLogin(ctx, principalID, p, home, dir)
		case executorClaude:
			cli, untrack, reason = m.claudeLogin(ctx, principalID, p, home, dir)
		default:
			reason = "credential_home_unavailable"
		}
		if reason != "" {
			return reason
		}
		// A start that does not reach a pane leaves no copy in the live registry.
		defer func() {
			if !dispatched {
				untrack()
			}
		}()
		env = append(env, launch.CredentialHomeEnv+"="+cli)
		bound, untrackCopy = args.Executor, untrack
	}
	env = append(env, launch.Env...)
	spec := ports.WorkSessionSpec{
		Key: args.Key, Dir: dir, Argv: launch.Argv, Env: env, ToolTokenFile: launch.ToolTokenFile,
		LoginShell: launch.LoginShell, Cols: m.cfg.Cols, Rows: m.cfg.Rows, Input: launch.Input, Principal: principalID,
		LoginBind: bound, ProfileSettings: launch.ProfileSettings, ProfileMCP: launch.ProfileMCP,
	}
	if bound != "" {
		// The journal (and Codex's own packages) are bound into the CLI's folder inside
		// its unit only; for a bound session that folder is its own, <home>/.codex or <home>/.claude.
		if spec.Kept, err = m.keptDirs(args.Executor, ws, journal); err != nil {
			return "workspace_unavailable"
		}
	}
	if err := acct.verify(); err != nil {
		// The snapshot of the login is checked again at the last moment: a copy replaced since it was chosen does not start (D-181).
		m.log.WarnContext(ctx, "work session login command is not what was added", slog.String("session", args.SessionID), slog.Any("error", err))
		return reasonUnverified
	}
	if launch.Verify != nil {
		// The executable is checked again at the last moment: a CLI replaced since it was chosen does not start (D-181).
		version, verr := launch.Verify()
		if verr != nil {
			m.log.WarnContext(ctx, "work session CLI is not what was chosen", slog.String("session", args.SessionID), slog.Any("error", verr))
			return "executor_unverified"
		}
		if version != "" {
			launch.CLIVersion = version
		}
	}
	// The start time is taken before the CLI can run: a new Codex session is
	// found by its rollout's start time, which must not be earlier than this.
	started := time.Now()
	var opening *keyState
	if m.fullAccess(dir) {
		opening = &keyState{Key: args.Key, ConversationID: args.ConversationID, Workspace: ws, Executor: args.Executor, Dir: dir, Started: started.UnixMilli()}
		if err := m.recordOpening(opening); err != nil {
			m.log.WarnContext(ctx, "a session with full access is not started: its record is not saved", slog.String("session", args.SessionID), slog.Any("error", err))
			return "start_failed"
		}
	}
	err = m.cfg.Runtime.Start(ctx, spec)
	if err == nil {
		m.recordSelf(args.Key, spec.Argv)
	}
	// A live pane of this key may still read its current payload, so a
	// duplicate keeps the token and private files it was started with.
	kept := err == nil || errors.Is(err, ports.ErrWorkSessionExists)
	toolDispatched = kept
	dispatched = kept
	switch {
	case errors.Is(err, ports.ErrWorkSessionExists):
		// The live session of this key keeps the copy registered when it started.
		if untrackCopy != nil {
			untrackCopy()
		}
		return ""
	case err != nil:
		m.log.WarnContext(ctx, "work session start failed", slog.String("session", args.SessionID), slog.Any("error", err))
		if opening != nil {
			m.dropOpening(ctx, opening)
		}
		// A refused start may have created the pane and then failed to end it: the stop of
		// its unit is not proven, so the principal is held before the refusal is returned (G5).
		m.holdPrincipal(ctx, principalID, err)
		if errors.Is(err, ports.ErrNativeIsolationUnavailable) {
			return "native_isolation_unavailable"
		}
		return "start_failed"
	}
	native := args.ResumeNativeID
	if native == "" {
		native = args.NewNativeID
	}
	k := &keyState{
		Key: args.Key, ConversationID: args.ConversationID, Workspace: ws, Executor: args.Executor, NativeID: native, NativeOwned: native != "", Dir: dir, Started: started.UnixMilli(), CLIVersion: m.launchVersion(launch, args.Executor),
		Resume: args.ResumeNativeID != "", Note: note, Journal: m.cfg.OwnLogin || journal != "", ProductTools: toolConfigured,
		Profile: snapshotOf(args, plan), Opening: len(launch.Input) > 0 && args.ResumeNativeID == "",
	}
	if acct != nil {
		// The pane keeps its login to the end, read with its native id under one lock (IMPL-087 sessions v1). A resumed session was found
		// in the login's folder, so its native id belongs to the login; a new one proves it with its first turn.
		k.LoginID, k.LoginGeneration, k.TrialOwner = acct.route.Login.ID, acct.route.Login.Generation, acct.route.Owner
		k.JournalRoot, k.CommandLogin, k.Resumed, k.BindingProven = acct.journalRoot, acct.command, acct.resumed, acct.resumed
	}
	if bound != "" {
		k.Principal = principalID
	}
	m.remember(k, startArgs{args: args, principal: principalID})
	if untrackCopy != nil {
		m.trackCopy(args.Key, untrackCopy)
	}
	return ""
}

// removePrivateFiles removes only named launch payloads beneath the session
// home. Descriptor-rooted removal cannot follow a replaced parent outside it;
// leaf symlinks are unlinked, and nonempty directories are preserved.
func (m *WorkSessions) removePrivateFiles(home string, files []string) {
	managed, err := os.OpenRoot(m.cfg.Root)
	if err != nil {
		return
	}
	defer func() { _ = managed.Close() }()
	relHome, err := filepath.Rel(m.cfg.Root, home)
	if err != nil || !filepath.IsLocal(relHome) || relHome == "." {
		return
	}
	root, err := managed.OpenRoot(relHome)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	for _, f := range files {
		rel, err := filepath.Rel(home, f)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			continue
		}
		_ = root.Remove(rel)
	}
}

// stop ends the session and removes its launch payloads.
func (m *WorkSessions) stop(ctx context.Context, key string) error { return m.stopWith(ctx, key, "") }

// stopWith is stop for a session working in the session tree ws (empty:
// the one this host remembers, or the key's own).
func (m *WorkSessions) stopWith(ctx context.Context, key, ws string) error {
	// Serialized with launch: a stop between the payload writes and remember of
	// a start would miss its payloads. launch never calls stop.
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	return m.stopLocked(ctx, key, ws)
}

// stopLocked is stopWith for a caller that holds launchMu.
func (m *WorkSessions) stopLocked(ctx context.Context, key, ws string) error {
	defer m.beginKey(key)()
	if err := m.cfg.Runtime.Stop(ctx, key); err != nil {
		m.holdUnproven(ctx, key, err)
		return err
	}
	m.mu.Lock()
	state := m.keys[key]
	delete(m.watch, key)
	for _, a := range m.attaches {
		if a.key == key && a.viewer != nil {
			a.viewer.cancel()
		}
	}
	delete(m.writers, key)
	delete(m.reasons, key)
	delete(m.agentEnded, key)
	delete(m.keyed, key)
	delete(m.idle, key)
	delete(m.starts, key)
	m.mu.Unlock()
	if ws == "" && state != nil {
		ws = state.Workspace
	}
	ws = workspace(key, ws)
	// A pane that stops ends the counts of its messages on its login and the trial it still holds (Sol r4 M3).
	m.endKeyTurns(key)
	m.releaseKeyTrial(state)
	m.forget(key)
	// By path, not from memory: a restarted host worker removes them too.
	home := m.sessionHome(ws)
	m.removePrivateFiles(home, m.cfg.Launcher.PrivateFiles(home))
	return nil
}

// vanishedRetry spaces the attempts to prove the unit of a vanished session.
const vanishedRetry = 30 * time.Second

// beginKey marks key as being started, restarted or stopped and returns the mark's end. Marking
// takes reconcileMu, so it waits for a reconciliation that is already detecting and then keeps the
// next ones away from the key. Callers hold launchMu; reconcileMu is never held across launchMu.
// The wait is bounded by the listing deadline (listLive). The end of the mark takes only mu: a
// reconciliation decides on the busy set it copied (busySnapshot) when it took reconcileMu, so a
// mark that ends meanwhile only makes it skip the key once more, and ending never waits for it.
func (m *WorkSessions) beginKey(key string) (end func()) {
	m.reconcileMu.Lock()
	m.mu.Lock()
	m.busyKeys[key]++
	m.mu.Unlock()
	m.reconcileMu.Unlock()
	return func() {
		m.mu.Lock()
		m.busyKeys[key]--
		if m.busyKeys[key] <= 0 {
			delete(m.busyKeys, key)
		}
		m.mu.Unlock()
	}
}

// busySnapshot is the set of keys with a start, restart or stop in progress. Called under
// reconcileMu, it names every key that can be mid-transition during the listing taken under the
// same hold: nothing can begin while it is held.
func (m *WorkSessions) busySnapshot() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	busy := make(map[string]bool, len(m.busyKeys))
	for key := range m.busyKeys {
		busy[key] = true
	}
	return busy
}

// LiveCount is the number of work sessions this host keeps alive for principal (IMPL-059 B10b). A
// session belongs to the principal it was started for: keyState.Principal when its CLI ran in a bound
// login folder, otherwise the principal the start recorded. Personal sessions are not bound, so their
// principal is the one of the start. A session with no principal recorded (a restored session after a
// restart) counts for any principal; a personal host has one principal, so there it counts every
// session. A shared host never asks: its logins are not personal. It reads memory only, under mu, and
// counts what is remembered: the reconcile loop forgets a session whose pane is gone.
func (m *WorkSessions) LiveCount(principal string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for key, state := range m.keys {
		owner := state.Principal
		if owner == "" {
			owner = m.starts[key].principal
		}
		if owner == "" || owner == principal {
			count++
		}
	}
	return count
}

// RuntimeCount is the number of work sessions that the runtime holds now (IMPL-059 B15c). known is false when the runtime
// cannot be read in time; then nothing may be decided on the count. A nil host has no sessions.
func (m *WorkSessions) RuntimeCount(ctx context.Context) (n int, known bool) {
	if m == nil {
		return 0, true
	}
	live, err := m.listLive(ctx)
	if err != nil {
		return 0, false
	}
	return len(live), true
}

// Idle reports whether the live work sessions are idle (IMPL-059 B15c, Sol B3): no message is queued or in progress, no start
// task waits for delivery, no session turn runs and no tool call is active. known is false when a state cannot be read: the
// runtime, the readiness of a session, or the journal of a session at its prompt. A session that shows it works, or waits for
// the person, is busy and never idle; a state that cannot be told apart from a running turn is unknown, and nothing is idle
// then. The answer holds for a moment only when the gate has drained, since then nothing new is admitted. A nil host has no
// sessions and is idle.
func (m *WorkSessions) Idle(ctx context.Context) (idle, known bool) {
	if m == nil {
		return true, true
	}
	live, err := m.listLive(ctx)
	if err != nil {
		return false, false
	}
	pending, err := m.cfg.Runtime.Pending(ctx)
	if err != nil {
		return false, false
	}
	if len(pending) > 0 || m.cfg.Gate.Active() > 0 {
		return false, true
	}
	m.mu.Lock()
	for _, in := range m.inputs {
		if !terminalInput(in.Status) {
			m.mu.Unlock()
			return false, true
		}
	}
	m.mu.Unlock()
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	for _, l := range live {
		readiness, err := m.cfg.Runtime.Readiness(ctx, l.Key)
		if err != nil {
			return false, false
		}
		// A key typed into a moment ago may have started a turn that the screen does not show yet.
		m.mu.Lock()
		typed := m.keyed[l.Key]
		m.mu.Unlock()
		if time.Since(typed) < m.cfg.TypingIdle {
			return false, true
		}
		switch readiness {
		case ports.InputClosed:
			// The CLI exited and no turn runs in the session.
		case ports.InputReady:
			path, known := m.journalState(l.Key)
			if !known {
				return false, false
			}
			// turnRunning reports a turn that it cannot read as running, so an unreadable journal is never idle.
			if path != "" && m.turnRunning(l.Key, path, readiness) {
				return false, true
			}
		default:
			// The CLI works on a turn, waits for the person, or is still starting: busy or not known to be idle.
			return false, true
		}
	}
	return true, true
}

// journalState returns the journal of a session and whether its state is known. A session without a native id has no journal
// yet, which is known: the prompt of such a session shows that no turn runs. A journal lookup that fails leaves the state
// unknown, so that a busy session whose journal cannot be read is never taken for an idle one.
func (m *WorkSessions) journalState(key string) (path string, known bool) {
	k := m.key(key)
	if k == nil || m.cfg.Journals == nil {
		return "", false
	}
	native := m.nativeID(key)
	if native == "" {
		return "", true
	}
	found, err := m.cfg.Journals.Find(k.Executor, m.keyJournalRoot(k), native)
	if err != nil {
		return "", false
	}
	return found, true
}

// LiveVersions returns the version directories that the live work sessions run from (IMPL-059 B15c, Sol N1). known is
// false when the runtime cannot be read, or when a live session has no recorded start in this process: then no version
// may be removed. A nil host runs no sessions, so nothing is held.
func (m *WorkSessions) LiveVersions(ctx context.Context) (dirs []string, known bool, err error) {
	if m == nil {
		return nil, true, nil
	}
	live, err := m.listLive(ctx)
	if err != nil {
		return nil, false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range live {
		dir, ok := m.selfDirs[l.Key]
		if !ok {
			return nil, false, nil
		}
		dirs = append(dirs, dir)
	}
	return dirs, true, nil
}

// recordSelf keeps the version directory that a started session runs from: the directory of its first argument, which is the
// program (IMPL-059 B15c). An argument that is not absolute records nothing.
func (m *WorkSessions) recordSelf(key string, argv []string) {
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.selfDirs[key] = filepath.Dir(argv[0])
}

// defaultListTimeout is the deadline of a runtime listing when none is configured.
const defaultListTimeout = 10 * time.Second

// listLive lists the runtime under the configured deadline: a listing that does not answer in time
// fails, which every caller treats as an unknown state.
func (m *WorkSessions) listLive(ctx context.Context) ([]orch.LiveWorkSession, error) {
	timeout := m.cfg.ListTimeout
	if timeout <= 0 {
		timeout = defaultListTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return m.cfg.Runtime.List(ctx)
}

// rememberedKeys is the set of sessions this host remembers. It is read BEFORE the runtime is
// listed, so a session that started after the snapshot is never taken for a vanished one.
func (m *WorkSessions) rememberedKeys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.keys))
	for key := range m.keys {
		keys = append(keys, key)
	}
	return keys
}

// reconcileLoop lists the runtime on its own clock, so a remembered session that vanished or has
// a dead pane is reconciled whether or not the terminal link is up.
func (m *WorkSessions) reconcileLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.reconcileLoopOnce(ctx)
	}
}

// reconcileLoopOnce is one tick of reconcileLoop: a failed listing is an unknown state and
// changes nothing.
func (m *WorkSessions) reconcileLoopOnce(ctx context.Context) {
	if m.toolSweepPending.Load() {
		m.retryToolSweep(ctx)
	}
	remembered := m.rememberedKeys()
	if len(remembered) == 0 {
		return
	}
	m.reconcileVanishedAsync(ctx, remembered)
}

// reconcileVanishedAsync handles the remembered sessions that are confirmed gone (the runtime
// lists a successful state without them) or whose pane is dead: a dead wrapper does not prove
// the unit stopped. It is called only with a successful listing; an unknown state (a list error)
// never reaches it. The principal of each such session is held SYNCHRONOUSLY, before the caller
// publishes the absence, for the session's unit; a detached pass then stops the unit through
// the stop-and-prove path, and the hold lifts only on the proof. At most one pass runs.
//
// Detection and hold are one step under reconcileMu, with a listing taken inside it: a second
// caller waits for the first to have recorded its hold before it returns (and so before it
// publishes anything), and a key whose start, restart or stop is in progress (busyKeys, marked
// under the same mutex) is skipped, so a transient absence between a restart's stop and its
// start never holds a principal or makes the launcher declare the key absent.
//
// It returns the listing that decided the holds and whether that listing may be published as the
// host's state: false for an unknown state (the list failed or timed out) and when a busy key is
// missing from it or listed with a dead pane, since the state of a key in the middle of a restart
// is not a fact.
func (m *WorkSessions) reconcileVanishedAsync(ctx context.Context, remembered []string) (listed []orch.LiveWorkSession, ok bool) {
	m.reconcileMu.Lock()
	busy := m.busySnapshot()
	live, err := m.listLive(ctx)
	if err != nil {
		m.reconcileMu.Unlock()
		m.log.WarnContext(ctx, "work session list failed", slog.Any("error", err))
		return nil, false // unknown state: nothing is held, stopped, forgotten or published
	}
	ok = true
	var gone []string
	for _, key := range remembered {
		if m.key(key) == nil {
			continue
		}
		if busy[key] {
			// A busy key that is missing or listed with a dead pane is mid-transition: neither is
			// a fact to publish (the Orchestrator would end a session whose stop is unproven), and
			// no hold is placed before the transition's own stop-and-prove path has run.
			if !slices.ContainsFunc(live, func(l orch.LiveWorkSession) bool { return l.Key == key && l.Alive }) {
				ok = false
			}
			continue
		}
		// The external routes of a session end with its agent or its pane (IMPL-059 B8d3). Busy keys were skipped above, so
		// no start in progress installs routes that this pass could close: the closing runs under reconcileMu.
		if slices.ContainsFunc(live, func(l orch.LiveWorkSession) bool { return l.Key == key && l.Alive }) {
			if slices.ContainsFunc(live, func(l orch.LiveWorkSession) bool {
				return l.Key == key && l.Alive && l.Phase == orch.WorkPhaseShell
			}) {
				// The agent exited and the shell took the pane: no CLI can call the routes any more.
				m.endAgentRoutes(key)
			} else {
				// The agent runs in the pane: routes closed when it exited come back from the snapshot (IMPL-059 B8d3).
				m.resumeAgentRoutes(ctx, key)
			}
			m.mu.Lock()
			delete(m.vanishedHeld, key) // seen running: a later disappearance is a new obligation
			m.mu.Unlock()
			continue
		}
		m.closeWorkExternal(key)
		gone = append(gone, key)
	}
	for _, key := range gone {
		m.mu.Lock()
		held := m.vanishedHeld[key]
		m.mu.Unlock()
		if held {
			continue
		}
		m.holdUnproven(ctx, key, &ports.RecoveryError{Turn: key})
		m.mu.Lock()
		m.vanishedHeld[key] = true // only once the hold is recorded
		m.mu.Unlock()
	}
	m.reconcileMu.Unlock()
	m.mu.Lock()
	gone = slices.DeleteFunc(gone, func(key string) bool { return time.Since(m.vanishedTried[key]) < vanishedRetry })
	if len(gone) == 0 || m.reconciling || m.stopping {
		m.mu.Unlock()
		return live, ok
	}
	m.reconciling = true
	m.tracked.Add(1)
	// The pass outlives the caller's context, but not the run: its context is the run's lifetime (IMPL-059 B15c).
	life := m.life
	if life == nil {
		life = context.Background()
	}
	m.mu.Unlock()
	go func() {
		defer m.tracked.Done()
		pass, cancel := context.WithTimeout(life, 2*time.Minute)
		defer cancel()
		defer func() { m.mu.Lock(); m.reconciling = false; m.mu.Unlock() }()
		m.reconcileVanished(pass, gone)
	}()
	return live, ok
}

// reconcileVanished stops, through the usual stop-and-prove path, the unit of every remembered
// session in keys whose tmux server is gone (a crash or a reboot): the server's absence says
// nothing of the unit, which may still run in the principal's login folder. A proof that is
// missing holds the principal (holdUnproven) and the state stays for the next attempt; a proven
// stop cleans the state. The session is looked up again under launchMu, so a start in progress is
// never stopped, and a session that came back is left alone.
func (m *WorkSessions) reconcileVanished(ctx context.Context, keys []string) {
	for _, key := range keys {
		m.launchMu.Lock()
		m.stopVanishedLocked(ctx, key)
		m.launchMu.Unlock()
	}
}

func (m *WorkSessions) stopVanishedLocked(ctx context.Context, key string) {
	live, err := m.listLive(ctx)
	if err != nil || slices.ContainsFunc(live, func(l orch.LiveWorkSession) bool { return l.Key == key && l.Alive }) {
		return
	}
	state := m.key(key)
	if state == nil {
		return
	}
	m.mu.Lock()
	m.vanishedTried[key] = time.Now()
	m.mu.Unlock()
	if err := m.stopLocked(ctx, key, state.Workspace); err != nil {
		m.log.WarnContext(ctx, "vanished work session not proven stopped", slog.String("session", key), slog.String("reason", "stop_unproven"))
		return
	}
	m.mu.Lock()
	delete(m.vanishedTried, key)
	delete(m.vanishedHeld, key)
	m.mu.Unlock()
	m.log.InfoContext(ctx, "vanished work session: unit stopped and state cleaned", slog.String("session", key))
}

// holdUnproven puts the principal of key under a recovery hold when the stop of its
// session is not proven: the CLI may still run in the principal's folder (D-92 item 9).
func (m *WorkSessions) holdUnproven(ctx context.Context, key string, err error) {
	m.mu.Lock()
	principal := m.starts[key].principal
	if state := m.keys[key]; state != nil && state.Principal != "" {
		principal = state.Principal
	}
	m.mu.Unlock()
	m.holdPrincipal(ctx, principal, err)
}

// holdPrincipal puts principal under a recovery hold when err reports an unproven stop.
func (m *WorkSessions) holdPrincipal(ctx context.Context, principal string, err error) {
	holder, ok := m.cfg.Credentials.(RecoveryHolder)
	if !ok || principal == "" || !errors.Is(err, ports.ErrCredentialRecovery) {
		return
	}
	holder.Unproven(ctx, principal, err)
}

// RetireLegacy is the synchronous startup stage that stops the sessions of an earlier
// version (see retireLegacy). The host runs it to completion before it migrates a login,
// serves a turn, a probe or a session, so nothing is admitted next to a lease session whose
// stop is unproven; its holds are recorded by then. It returns the keys it stopped. It leaves
// the lease directories: [WorkSessions.SweepLegacyLeases] removes them after the login import.
func (m *WorkSessions) RetireLegacy(ctx context.Context) []string { return m.retireLegacy(ctx) }

// retireLegacy runs the startup retirement for both old kinds of agent pane.
func (m *WorkSessions) retireLegacy(ctx context.Context) []string {
	return m.retireLegacyPanes(ctx, true)
}

// retireLegacyPanes stops agent panes in the account home and, at startup, panes running on retired credentials.
// A session's journal stays in its session tree. Human terminals are stored separately.
func (m *WorkSessions) retireLegacyPanes(ctx context.Context, includeLeases bool) []string {
	m.mu.Lock()
	var legacy []*keyState
	for _, k := range m.keys {
		if includeLeases && k.Lease != "" || m.fullAccess(k.Dir) {
			legacy = append(legacy, k)
		}
	}
	m.mu.Unlock()
	slices.SortFunc(legacy, func(a, b *keyState) int { return cmp.Compare(a.Key, b.Key) })
	var stopped []string
	leasesStopped := true
	for _, k := range legacy {
		m.launchMu.Lock()
		if m.key(k.Key) != k {
			m.launchMu.Unlock()
			continue
		}
		err := m.stopLocked(ctx, k.Key, k.Workspace)
		m.launchMu.Unlock()
		if err != nil {
			leasesStopped = leasesStopped && k.Lease == ""
			m.log.WarnContext(ctx, "legacy work session not stopped", slog.String("session", k.Key), slog.String("reason", "stop_unproven"))
			continue
		}
		m.log.InfoContext(ctx, "legacy work session stopped", slog.String("session", k.Key))
		stopped = append(stopped, k.Key)
	}
	// The lease directories are not removed here: an unsealed lease can hold a newer login than the
	// sealed generation, and the vault import (a later step of the startup stage) compares them.
	if includeLeases {
		m.legacyStopped.Store(leasesStopped)
	}
	return stopped
}

// SweepLegacyLeases removes the lease directories of the retired vault, once every session that
// ran on a lease is proven stopped (see retireLegacy). The startup stage calls it after the vault
// import has chosen and written the Claude login: until then the unsealed copies must stay, or an
// import would take the old, possibly spent, sealed token. Without a proven stop it removes nothing.
func (m *WorkSessions) SweepLegacyLeases(ctx context.Context) {
	if m.legacyStopped.Load() {
		m.sweepLegacyLeases(ctx)
	}
}

// legacyLease is the name of a credential lease directory of an earlier version.
var legacyLease = regexp.MustCompile(`^lease-[A-Za-z0-9_-]{20,64}$`)

// sweepLegacyLeases removes the lease directories of the retired vault from the credential
// runtime, through a handle that follows no link out of it. A directory the host cannot
// remove (the agent made an entry in it) is logged and left.
func (m *WorkSessions) sweepLegacyLeases(ctx context.Context) {
	if m.cfg.LegacyLeaseRoot == "" || ctx.Err() != nil {
		return
	}
	root, err := os.OpenRoot(m.cfg.LegacyLeaseRoot)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, e := range entries {
		if !legacyLease.MatchString(e.Name()) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if err := root.RemoveAll(e.Name()); err != nil {
			m.log.WarnContext(ctx, "legacy credential lease not removed", slog.String("reason", "lease_cleanup_failed"))
			continue
		}
		m.log.InfoContext(ctx, "legacy credential lease removed")
	}
}

// runJoinBound bounds how long Run waits for its loops after they were cancelled (IMPL-059 B15c).
const runJoinBound = 30 * time.Second

// Run keeps the terminal link open until ctx ends, reconnecting with backoff.
func (m *WorkSessions) Run(ctx context.Context) {
	// Every loop of this run runs on loops, which ends with the run: Run returns only after its loops, its reconciliation
	// passes and its attachment pumps have stopped (bounded by runJoinBound, IMPL-059 B15c).
	loops, stopLoops := context.WithCancel(ctx)
	m.mu.Lock()
	m.life = loops
	m.mu.Unlock()
	// A key file with no live pane is a leftover of a start that died; it goes before restore reads it.
	// A listing that fails leaves the sweep pending and the reconcile tick repeats it. The sweep
	// lists the runtime (a process per session server), so it runs beside the terminal link, never
	// in front of it: a person who attaches while the host restarts must find the link as soon as
	// it was before the sweep existed (IMPL-059 B7 fix, the phone criterion).
	m.toolSweepPending.Store(true)
	var children sync.WaitGroup
	children.Go(func() { m.startupWorkTools(loops) })
	children.Go(func() { m.deliverLoop(loops) })
	children.Go(func() { m.inputLoop(loops) })
	children.Go(func() { m.reconcileLoop(loops) })
	m.loadShells()
	children.Go(func() { m.shellWatchLoop(loops) })
	children.Go(func() { m.devicesLoop(loops) })
	// The transports restoreWorkTools opens are closed only after every loop has stopped, and the background route recoveries
	// end with them: their context is loops, which is done here.
	defer func() {
		m.mu.Lock()
		m.stopping = true
		m.mu.Unlock()
		stopLoops()
		if !joinWithin(runJoinBound, &children, &m.tracked) {
			m.log.WarnContext(context.Background(), "work session loops did not stop in time; the transports close anyway")
		}
		m.recoveries.Wait()
		m.closeWorkTools()
	}()
	m.runLink(ctx)
}

func (m *WorkSessions) runLink(ctx context.Context) {
	for {
		conn, err := m.cfg.Link.Dial(ctx)
		if err == nil {
			m.serve(ctx, conn)
		} else if ctx.Err() == nil {
			m.log.WarnContext(ctx, "terminal link unavailable", slog.Any("error", err))
		}
		if !sleep(ctx, m.cfg.Backoff) {
			return
		}
	}
}

// Start task reasons reported with a live session.
const (
	// ReasonAwaitingUser: a question of the CLI (folder trust, update)
	// waits for the user; the start task is typed after it (08 §8).
	ReasonAwaitingUser = "awaiting_user"
	// ReasonTaskNotDelivered: the CLI never showed its prompt in time; the
	// start task was not typed.
	ReasonTaskNotDelivered = "task_not_delivered"
)

// reason is the reason a live session reports. A session marked external_tools_unavailable keeps that reason for the rest of its
// life, whatever the task reasons (awaiting_user, task_not_delivered) set meanwhile (IMPL-059 B8d3); otherwise it is the task reason.
func (m *WorkSessions) reason(key string) string {
	if m.externalMarked(key) {
		return reasonExternalToolsUnavailable
	}
	return m.taskReason(key)
}

// taskReason is the reason set by the task of key, without the permanent external mark.
func (m *WorkSessions) taskReason(key string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reasons[key]
}

func (m *WorkSessions) setReason(ctx context.Context, key, reason string) {
	m.mu.Lock()
	changed := m.reasons[key] != reason
	if reason == "" {
		delete(m.reasons, key)
	} else {
		m.reasons[key] = reason
	}
	m.mu.Unlock()
	if changed {
		m.report(ctx)
	}
}

// deliverLoop types each queued start task once, when its CLI shows the
// input prompt; never into a question the user has to answer.
func (m *WorkSessions) deliverLoop(ctx context.Context) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pending, err := m.cfg.Runtime.Pending(ctx)
		if err != nil {
			continue
		}
		for key, since := range pending {
			m.deliver(ctx, key, time.Since(since))
		}
	}
}

func (m *WorkSessions) deliver(ctx context.Context, key string, waited time.Duration) {
	if waited > m.cfg.InputTimeout {
		m.cfg.Runtime.DropPending(key)
		m.setReason(ctx, key, ReasonTaskNotDelivered)
		return
	}
	readiness, err := m.cfg.Runtime.Readiness(ctx, key)
	switch {
	case errors.Is(err, ports.ErrWorkSessionMissing):
		m.cfg.Runtime.DropPending(key)
	case err != nil:
	case readiness == ports.InputClosed:
		// The CLI exited before its prompt: the shell never gets the task.
		m.cfg.Runtime.DropPending(key)
		m.setReason(ctx, key, ReasonTaskNotDelivered)
	case readiness == ports.InputReady:
		// The task is typed only under a gate ticket: once the gate drained, it stays pending and the session is not idle
		// (IMPL-059 B15c).
		ticket, gerr := m.cfg.Gate.Enter("deliver")
		if gerr != nil {
			return
		}
		err := m.cfg.Runtime.Deliver(ctx, key)
		ticket.Leave()
		switch {
		case errors.Is(err, ports.ErrInputClosed):
			// The CLI exited between its prompt and the paste.
			m.setReason(ctx, key, ReasonTaskNotDelivered)
			return
		case err != nil:
			m.log.WarnContext(ctx, "work session task not typed", slog.Any("error", err))
			// A paste that ended its session took the stop path: an unproven stop holds the principal.
			m.holdUnproven(ctx, key, err)
		}
		m.setReason(ctx, key, "")
	case readiness == ports.InputBusy:
		// The CLI works on a turn already (a resumed session): the start task waits.
	case readiness == ports.InputQuestion, waited > m.cfg.QuestionGrace:
		m.setReason(ctx, key, ReasonAwaitingUser)
	}
}

// send queues a link frame; false when the link is gone or overloaded.
func (m *WorkSessions) send(f ws1.Frame) bool {
	m.mu.Lock()
	out := m.out
	m.mu.Unlock()
	if out == nil {
		return false
	}
	select {
	case out <- f:
		return true
	default:
		return false
	}
}

// report sends the live tmux sessions; the Orchestrator reconciles them.
func (m *WorkSessions) report(ctx context.Context) {
	remembered := m.rememberedKeys()
	// The holds of the vanished are recorded before their absence is published, and the published
	// state is the very listing that decided them: an unknown state or a key in the middle of a
	// restart publishes nothing.
	live, ok := m.reconcileVanishedAsync(ctx, remembered)
	if !ok {
		return
	}
	frame := ws1.Frame{Type: ws1.FrameSessions, Screen: m.cfg.OwnLogin && m.screen != nil, Devices: m.devices != nil && m.computerAllowed(), Variables: m.variables != nil, Sessions: make([]ws1.LiveSession, 0, len(live))}
	for _, l := range live {
		reason := m.reason(l.Key)
		awaiting := m.taskReason(l.Key) == ReasonAwaitingUser
		live := ws1.LiveSession{Key: l.Key, Alive: l.Alive, AwaitingInput: l.AwaitingInput || awaiting, Reason: reason, Phase: ws1.PhaseAgent, NativeID: m.nativeID(l.Key)}
		m.withLogin(&live)
		if m.isShell(l.Key) {
			// The pane of a read-only terminal runs its shell from the first byte and never asks a CLI question.
			live.Phase, live.AwaitingInput, live.Reason = ws1.PhaseShell, false, ""
		}
		if l.Phase == orch.WorkPhaseShell {
			// The shell waits for no start task and asks no CLI question.
			live.Phase, live.AgentExitCode, live.AwaitingInput = ws1.PhaseShell, l.AgentExitCode, false
			if live.Reason == ReasonAwaitingUser {
				live.Reason = ""
			}
		}
		frame.Sessions = append(frame.Sessions, live)
	}
	// A refusal counts as reported only once the Orchestrator answers that it stored it (FrameRefusalsRecorded), never when it is sent.
	m.send(frame)
}

// withLogin adds to the report of a pane the provider login it runs on, read under the same lock as its native id: only once the native
// session is proven to be this pane's (Sol r4 B4), and the refusal that ended the pane.
func (m *WorkSessions) withLogin(live *ws1.LiveSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.keys[live.Key]
	if k == nil || k.LoginID == "" {
		return
	}
	if k.BindingProven && k.NativeID != "" && k.NativeID == live.NativeID {
		live.LoginID, live.LoginGeneration = k.LoginID, k.LoginGeneration
	}
	live.LoginRefused = k.Refused
}

// markRefusalsReported records the refusals the Orchestrator answered as stored (FrameRefusalsRecorded): only then may such a pane stop,
// so the Orchestrator starts the next session new. A report lost on the way, or one the Orchestrator failed to store, gets no answer: the
// refusal stays unreported, also across a restart of the host, and is sent again with the next report (Sol r4 R6, code review R6).
func (m *WorkSessions) markRefusalsReported(sessions []ws1.LiveSession) {
	var changed []*keyState
	m.mu.Lock()
	for _, l := range sessions {
		if k := m.keys[l.Key]; k != nil && l.LoginRefused != "" && k.Refused == l.LoginRefused && !k.RefusedReported {
			k.RefusedReported = true
			changed = append(changed, k)
		}
	}
	m.mu.Unlock()
	for _, k := range changed {
		m.saveKey(k)
	}
}

func (m *WorkSessions) serve(parent context.Context, conn ports.TerminalConn) {
	// All requests are joined before the next link can announce registry readiness.
	var changes variableRequests
	ctx, cancel := context.WithCancel(parent)
	out := make(chan ws1.Frame, 512)
	if m.variables != nil {
		// Queue the settlement barrier before a concurrent terminal report
		// can see this link. The server requires it to be the first report.
		out <- ws1.Frame{Type: ws1.FrameRegistryReady, Devices: m.devices != nil, Variables: true}
	}
	m.mu.Lock()
	m.out = out
	// Every link learns again whether its Orchestrator answers stored refusals (an older one never does): until it says so, new panes
	// choose no provider login (code review R6, round 4).
	m.refusalAcks = false
	m.mu.Unlock()
	var wg sync.WaitGroup
	defer func() {
		cancel()
		m.mu.Lock()
		// The announcement belongs to this link: once it is closed, a start accepted meanwhile (the HTTP command poll runs on its own) chooses
		// no provider login until the next link announces again (code review R6, round 5).
		if m.out == out {
			m.out = nil
			m.refusalAcks = false
		}
		attaches := m.attaches
		m.attaches = map[string]*hostAttach{}
		m.mu.Unlock()
		for _, a := range attaches {
			a.close()
		}
		_ = conn.Close("host link closed")
		wg.Wait()
	}()
	wg.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case f := <-out:
				wctx, stop := context.WithTimeout(ctx, 10*time.Second)
				err := conn.Write(wctx, f)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	})
	if m.variables != nil {
		wg.Go(func() { m.reportVariables(ctx) })
	}
	wg.Go(func() {
		if m.cfg.Runtime == nil {
			return
		}
		t := time.NewTicker(m.cfg.Report)
		defer t.Stop()
		for {
			m.report(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
	for {
		f, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if f.Type == ws1.FrameVariableCancel || f.Type == ws1.FrameVariables {
			changes.handle(ctx, m, f, &wg, cancel)
			continue
		}
		if m.cfg.Runtime != nil || f.Type == ws1.FrameDevices {
			m.frame(ctx, f)
		}
	}
}

func (m *WorkSessions) attach(id string) *hostAttach {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.attaches[id]
}

// observeWriter raises the known writer generation of key; an older value
// (an open frame built before a concurrent take-control) never lowers it.
func (m *WorkSessions) observeWriter(key string, generation int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observeWriterLocked(key, generation)
}

func (m *WorkSessions) observeWriterLocked(key string, generation int64) {
	if generation > m.writers[key] {
		m.writers[key] = generation
		for _, a := range m.attaches {
			if a.key == key && a.viewer != nil && a.viewer.generation < generation {
				a.viewer.cancel()
			}
		}
	}
}

func (m *WorkSessions) writer(key string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writers[key]
}

func (a *hostAttach) close() {
	a.once.Do(func() {
		if a.viewer != nil {
			a.viewer.cancel()
		}
		if a.att != nil {
			_ = a.att.Close()
		}
	})
}

func (m *WorkSessions) ack(id, commandID, status, reason string) {
	m.send(ws1.Frame{Type: ws1.FrameInputAck, AttachID: id, CommandID: commandID, Status: status, Reason: reason})
}

// frame applies one Orchestrator frame.
func (m *WorkSessions) frame(ctx context.Context, f ws1.Frame) {
	switch f.Type {
	case ws1.FrameWriter:
		if orch.ValidWorkKey(f.Key) {
			m.observeWriter(f.Key, f.WriterGeneration)
		}
	case ws1.FrameRefusalsRecorded:
		// The first one, empty, opens the link: the Orchestrator answers stored refusals from now on, and new panes choose provider logins.
		m.mu.Lock()
		m.refusalAcks = true
		m.mu.Unlock()
		m.markRefusalsReported(f.Sessions)
	case ws1.FrameWake:
		select {
		case m.wake <- struct{}{}:
		default:
		}
	case ws1.FrameOpen:
		m.open(ctx, f)
	case ws1.FrameInput:
		a := m.attach(f.AttachID)
		switch {
		case a == nil:
			m.ack(f.AttachID, f.CommandID, ws1.InputRejected, ws1.ReasonSessionLost)
		case !a.control || a.viewer != nil:
			m.ack(a.id, f.CommandID, ws1.InputRejected, ws1.ReasonReadOnly)
		case m.consent(m.conversationOf(a.key, "")) != "":
			m.ack(a.id, f.CommandID, ws1.InputRejected, ws1.ReasonDeviceConsent)
		case f.WriterGeneration != m.writer(a.key):
			// The host checks the generation of every frame itself (MT-A02).
			m.ack(a.id, f.CommandID, ws1.InputRejected, ws1.ReasonStaleWriter)
		case f.Data == "" || len(f.Data) > ws1.MaxInputBytes:
			m.ack(a.id, f.CommandID, ws1.InputRejected, ws1.ReasonInvalidFrame)
		default:
			// The bytes are typed under the admission barrier (IMPL-059 B15c): a closed gate refuses them, so no turn starts in a
			// session that a drain has proved idle and the update or restart is about to end.
			ticket, gerr := m.cfg.Gate.Enter("input")
			if gerr != nil {
				m.ack(a.id, f.CommandID, ws1.InputRejected, ws1.ReasonServerClosing)
				return
			}
			m.inputMu.Lock()
			if _, err := io.WriteString(a.att, f.Data); err != nil {
				m.inputMu.Unlock()
				ticket.Leave()
				m.ack(a.id, f.CommandID, ws1.InputRejected, ws1.ReasonSessionLost)
				return
			}
			m.mu.Lock()
			m.keyed[a.key] = time.Now()
			m.mu.Unlock()
			m.inputMu.Unlock()
			ticket.Leave()
			// Accepted means the bytes reached the terminal, not that the
			// agent accepted an instruction (08 §4).
			m.ack(a.id, f.CommandID, ws1.InputAccepted, "")
		}
	case ws1.FrameDevices:
		m.handleDevices(ctx, f)
	case ws1.FrameScreen:
		m.screenRequest(f)
	case ws1.FrameResize:
		a := m.attach(f.AttachID)
		if a == nil || a.viewer != nil || !ws1.ValidSize(f.Cols, f.Rows) {
			return
		}
		_ = a.att.Resize(f.Cols, f.Rows)
		if a.control && f.WriterGeneration == m.writer(a.key) {
			// Only the writer sizes the window; viewers only their own view.
			_ = m.cfg.Runtime.ResizeWindow(ctx, a.key, f.Cols, f.Rows)
		}
	case ws1.FrameClosed:
		m.mu.Lock()
		a := m.attaches[f.AttachID]
		delete(m.attaches, f.AttachID)
		m.mu.Unlock()
		if a != nil {
			a.close()
		}
	case ws1.FrameControl:
		if f.Action == ws1.ActionStop && orch.ValidWorkKey(f.Key) {
			if err := m.stop(ctx, f.Key); err != nil {
				m.log.WarnContext(ctx, "orphan work session stop failed", slog.Any("error", err))
			}
		}
	}
}

// open attaches a PTY client, sends the replay of the current screen and
// then streams the rendered output until the client or session ends.
func (m *WorkSessions) open(ctx context.Context, f ws1.Frame) {
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	closed := func(reason string) { m.send(ws1.Frame{Type: ws1.FrameClosed, AttachID: f.AttachID, Reason: reason}) }
	if f.AttachID == "" || !orch.ValidWorkKey(f.Key) || !ws1.ValidSize(f.Cols, f.Rows) || m.attach(f.AttachID) != nil {
		closed(ws1.ReasonInvalidFrame)
		return
	}
	if m.consent(m.conversationOf(f.Key, f.ConversationID)) != "" {
		// On the owner's computer every terminal is the owner's own shell once its agent exits, so any of them needs the access, a sandboxed
		// session included; the screen needs it to be looked at as well.
		closed(ws1.ReasonDeviceConsent)
		return
	}
	if f.Screen {
		if !m.cfg.OwnLogin || m.screen == nil || f.WriterGeneration < m.writer(f.Key) {
			closed(ws1.ReasonForbidden)
			return
		}
		viewerCtx, cancel := context.WithCancel(ctx)
		a := &hostAttach{id: f.AttachID, key: f.Key, control: f.Control, viewer: &screenViewer{generation: f.WriterGeneration, cancel: cancel, requests: make(chan ws1.Frame, 2)}}
		m.mu.Lock()
		m.attaches[a.id] = a
		m.observeWriterLocked(a.key, f.WriterGeneration)
		m.mu.Unlock()
		m.tracked.Go(func() {
			live, err := m.listLive(viewerCtx)
			if err != nil || !slices.ContainsFunc(live, func(l orch.LiveWorkSession) bool { return l.Key == a.key && l.Alive }) {
				a.viewer.cancel()
				closed(ws1.ReasonSessionLost)
				return
			}
			m.send(ws1.Frame{Type: ws1.FrameOpened, AttachID: a.id})
			m.serveScreen(viewerCtx, a)
		})
		return
	}
	att, err := m.cfg.Runtime.Attach(ctx, f.Key, !f.Control, f.Cols, f.Rows)
	if err != nil {
		reason := ws1.ReasonAttachFailed
		if errors.Is(err, ports.ErrWorkSessionMissing) {
			reason = ws1.ReasonSessionLost
		}
		closed(reason)
		return
	}
	a := &hostAttach{id: f.AttachID, key: f.Key, control: f.Control, att: att}
	m.mu.Lock()
	m.attaches[a.id] = a
	m.observeWriterLocked(a.key, f.WriterGeneration)
	m.mu.Unlock()
	if screen, err := m.cfg.Runtime.Capture(ctx, f.Key); err == nil && len(screen) > 0 {
		m.send(ws1.Frame{Type: ws1.FrameReplay, AttachID: a.id, Data: base64.StdEncoding.EncodeToString(screen)})
	}
	m.send(ws1.Frame{Type: ws1.FrameOpened, AttachID: a.id})
	m.tracked.Go(func() { m.pump(a) })
}

// pump streams one attachment's output in bounded chunks; a full link
// queue ends the attach for resync instead of buffering without bound.
func (m *WorkSessions) pump(a *hostAttach) {
	buf := make([]byte, 32<<10)
	reason := ws1.ReasonSessionEnded
	for {
		n, err := a.att.Read(buf)
		if n > 0 && !m.send(ws1.Frame{Type: ws1.FrameOutput, AttachID: a.id, Data: base64.StdEncoding.EncodeToString(buf[:n])}) {
			reason = ws1.ReasonSlowClient
			break
		}
		if err != nil {
			break
		}
	}
	m.mu.Lock()
	_, current := m.attaches[a.id]
	delete(m.attaches, a.id)
	m.mu.Unlock()
	a.close()
	if current {
		m.send(ws1.Frame{Type: ws1.FrameClosed, AttachID: a.id, Reason: reason})
	}
}

// CommandRouter sends worker transfer commands to Transfers, work session
// commands to WorkSessions and every other command to the existing credential
// handler. Transfers is routed first and does not depend on WorkSessions, so
// a host with work sessions disabled still serves transfers.
type CommandRouter struct {
	// Loops serves the commands of the assistant sessions (IMPL-083); nil leaves them to Default, which refuses them.
	Loops        ports.CommandHandler
	Desktop      ports.CommandHandler
	Transfers    ports.CommandHandler
	WorkSessions ports.CommandHandler
	// Telegram serves the Telegram login the owner's window asks for (IMPL-084 9.12); nil leaves it to Default, which refuses it.
	Telegram ports.CommandHandler
	// Logins serves the provider logins operations of the owner's window (IMPL-084 D-192); nil leaves them to Default, which refuses them.
	Logins ports.CommandHandler
	// Work turns Work on by the owner's command from the site (IMPL-119); nil leaves it to Default, which refuses it.
	Work    ports.CommandHandler
	Default ports.CommandHandler
}

// Handle implements [ports.CommandHandler].
func (r CommandRouter) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	if (cmd.Kind == "desktop_install" || cmd.Kind == "desktop_permissions" || cmd.Kind == "desktop_check") && r.Desktop != nil {
		r.Desktop.Handle(ctx, cmd, report)
		return
	}
	if HandlesLoop(cmd.Kind) && r.Loops != nil {
		r.Loops.Handle(ctx, cmd, report)
		return
	}
	if IsTransferCommand(cmd.Kind) && r.Transfers != nil {
		r.Transfers.Handle(ctx, cmd, report)
		return
	}
	if Handles(cmd.Kind) && r.WorkSessions != nil {
		r.WorkSessions.Handle(ctx, cmd, report)
		return
	}
	if cmd.Kind == ports.CommandTelegramLoginStart && r.Telegram != nil {
		r.Telegram.Handle(ctx, cmd, report)
		return
	}
	if cmd.Kind == ports.CommandProviderLoginsSet && r.Logins != nil {
		r.Logins.Handle(ctx, cmd, report)
		return
	}
	if cmd.Kind == ports.CommandWorkEnable && r.Work != nil {
		r.Work.Handle(ctx, cmd, report)
		return
	}
	if r.Default != nil {
		r.Default.Handle(ctx, cmd, report)
		return
	}
	report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "unsupported_command"})
}
