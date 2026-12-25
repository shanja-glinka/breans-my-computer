package orchestration

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/answerpassport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// WorkSessionStore is the durable registry of work sessions (concept 09 §4:
// Orchestrator owns the record, host placement, generations and the
// reconciliation of stop). Every method decides authority inside the same
// transaction that changes state.
type WorkSessionStore interface {
	// CreateWorkSession places a new session on a permitted host with
	// capacity, records the initiator's rights and enqueues the start
	// command. A repeated RequestKey returns the existing session (replayed).
	CreateWorkSession(ctx context.Context, s orch.WorkSessionStart) (session orch.WorkSession, replayed bool, err error)
	// WorkSessionFor reads one session with the actor's rights; a session
	// the actor may not view is [orch.ErrNotFound]. On a shared host the
	// rights hold only while the actor is an administrator (08 §7).
	WorkSessionFor(ctx context.Context, id string, actor orch.WorkSessionActor) (orch.WorkSession, error)
	// ListWorkSessions lists up to limit sessions the actor may view,
	// newest first, strictly after the cursor when one is given; the ended
	// sessions the actor dismissed only when the query includes them.
	ListWorkSessions(ctx context.Context, actor orch.WorkSessionActor, q orch.WorkSessionQuery, limit int, after *orch.WorkSessionCursor) ([]orch.WorkSession, error)
	// DismissWorkSession removes an ended or failed session from the actor's
	// own list ([orch.ErrWorkSessionState] while it is active); repeating is a
	// no-op. Other viewers keep it.
	DismissWorkSession(ctx context.Context, id string, actor orch.WorkSessionActor) (orch.WorkSession, error)
	// WorkSessionSummary counts the actor's active viewable sessions per
	// conversation, newest start first, at most limit conversations.
	WorkSessionSummary(ctx context.Context, actor orch.WorkSessionActor, limit int) ([]orch.WorkConversationSummary, error)
	// RequestWorkSessionStop durably records the stop, revokes the writer and
	// enqueues the host stop command; a repeated stop is a no-op.
	RequestWorkSessionStop(ctx context.Context, id string, actor orch.WorkSessionActor, ttl time.Duration) (orch.WorkSession, error)
	// RequestWorkSessionInterrupt enqueues one Ctrl+C for the session pane.
	RequestWorkSessionInterrupt(ctx context.Context, id string, actor orch.WorkSessionActor, ttl time.Duration) (orch.WorkSession, error)
	// GrantWorkSessionAttach stores a one-use ticket digest; with control it
	// first makes the actor the single writer of a new generation.
	GrantWorkSessionAttach(ctx context.Context, id string, actor orch.WorkSessionActor, control bool, digest []byte, expires time.Time) (orch.WorkSession, error)
	// RedeemWorkSessionTicket consumes a ticket of actorID once.
	RedeemWorkSessionTicket(ctx context.Context, digest []byte, actor orch.WorkSessionActor, control bool) (session orch.WorkSession, generation int64, err error)
	// SetWorkSessionAccess changes another person's rights; only the
	// initiator may call it. On a shared host every right also requires
	// the administrator role at the moment of use.
	SetWorkSessionAccess(ctx context.Context, id string, actor orch.WorkSessionActor, personID string, a orch.WorkSessionAccess) (orch.WorkSession, error)
	// ReportHostWorkSessions reconciles the live tmux sessions of a host and
	// returns the keys the host must stop (ended or stopping in the registry)
	// and the sessions whose state or phase changed.
	ReportHostWorkSessions(ctx context.Context, hostID string, live []orch.LiveWorkSession) (stop []string, changed []orch.WorkSession, err error)
	// RecordedLoginRefusals returns, of the refusals of provider logins a host reported by key, those now stored on the active session of
	// that key: written by its report or already the same. A refusal the store skipped (the session ended, another reason) is absent, so the
	// host keeps it and its pane (IMPL-087 sessions v1, code review R6).
	RecordedLoginRefusals(ctx context.Context, hostID string, reported map[string]string) (map[string]string, error)
	// ActiveHostWorkSessions lists the active sessions of a host (writer resync).
	ActiveHostWorkSessions(ctx context.Context, hostID string) ([]orch.WorkSession, error)
	// WorkSessionCommandReported applies a host report of a work session command.
	WorkSessionCommandReported(ctx context.Context, cmd HostCommand) error
	// TouchWorkSessionsAttached records that terminals are attached now.
	TouchWorkSessionsAttached(ctx context.Context, ids []string) error
	// StopDetachedWorkSessions stops running sessions without an attach for
	// ttl (excluding attached ones) and returns them.
	StopDetachedWorkSessions(ctx context.Context, ttl, commandTTL time.Duration, attached []string) ([]orch.WorkSession, error)
	// ChangedWorkSessions lists sessions changed after since plus every
	// active one, with the people who may view them (state feed).
	ChangedWorkSessions(ctx context.Context, since time.Time) ([]WorkSessionChange, error)
	// OpenWorkShell opens the read-only terminal of a work (IMPL-071 Z5): the live shell of the same owner, work, computer and binding is
	// returned (replayed); a live shell of another computer or binding is revoked and a new one is placed. A computer without
	// work_shell_v1, one that is not the owner's, or one with the most shells open is [orch.ErrWorkShellUnsupported],
	// [orch.ErrWorkSessionForbidden] or [orch.ErrWorkSessionUnavailable].
	OpenWorkShell(ctx context.Context, in orch.WorkShellOpen) (session orch.WorkSession, replayed bool, err error)
	// SyncWorkShells revokes the live shells of the owner's work whose computer or binding is no longer the current one and returns them
	// with their host stop commands queued; the stop reaches the old computer when it is back.
	SyncWorkShells(ctx context.Context, in orch.WorkShellSync) ([]orch.WorkSession, error)
	// LiveWorkShells lists at most limit live shells (starting, running or awaiting input), oldest first, for the reconciliation of Core.
	LiveWorkShells(ctx context.Context, limit int) ([]orch.WorkSession, error)
	// SweepWorkSessions ends starts whose command expired or failed and
	// re-enqueues stops whose command expired; it returns touched sessions.
	SweepWorkSessions(ctx context.Context, ttl time.Duration) (int, error)
}

// WorkSessionInputStore is the durable registry of chat inputs typed into
// main sessions (owner decision, 5 Oct 2026). Every method decides
// authority inside the transaction that changes state.
type WorkSessionInputStore interface {
	// SubmitWorkSessionInput queues a chat message on the main session of its
	// conversation, resuming a stopped one, or reports that the message is an
	// ordinary chat turn ([orch.WorkSessionInputOutcome]). A repeated
	// CommandID returns the queued outcome again (Replayed);
	// [orch.ErrIdempotencyConflict] when it names another message.
	SubmitWorkSessionInput(ctx context.Context, in orch.WorkSessionInputStart) (orch.WorkSessionInputOutcome, error)
	// UnrelayedWorkSessionInputs lists up to limit inputs whose latest change
	// Messenger has not confirmed, oldest change first.
	UnrelayedWorkSessionInputs(ctx context.Context, limit int) ([]orch.WorkSessionInput, error)
	// MarkWorkSessionInputsRelayed records that Messenger applied these
	// versions; a later change is relayed again.
	MarkWorkSessionInputsRelayed(ctx context.Context, inputs []orch.WorkSessionInput) error
}

// WorkSessionInputSink delivers input changes to Messenger, which publishes
// the agent's answer as a reply to the source message exactly once.
type WorkSessionInputSink interface {
	WorkSessionInputs(ctx context.Context, inputs []orch.WorkSessionInput) error
}

// Clock reads the wall clock of the work session use cases.
type Clock interface{ Now() time.Time }

// WorkSessionChange is one session state for the feed and its viewers.
type WorkSessionChange struct {
	Session orch.WorkSession
	Viewers []string
}

// TerminalNotifier is the in-process terminal relay (adapters/orchapi): it
// learns writer, state and phase changes and host wake-ups and reports
// attached sessions.
type TerminalNotifier interface {
	WriterChanged(s orch.WorkSession)
	// StateChanged tells the open terminals of s its new state and phase.
	StateChanged(s orch.WorkSession)
	// Revoked closes the open terminals of a shell the work's binding left and refuses any further input to it.
	Revoked(s orch.WorkSession)
	Wake(hostID string)
	Attached() []string
}

// WorkSessionStateSink delivers session state changes to the people who
// may view them (Messenger's realtime leg); it carries no terminal bytes.
type WorkSessionStateSink interface {
	WorkSessionStates(ctx context.Context, changes []WorkSessionChange) error
}

// WorkSessionSpec is the host-side launch of one tmux session with a fixed argv, an explicit environment,
// and a directory under the host's allowed root.
type WorkSessionSpec struct {
	Key  string
	Dir  string
	Argv []string
	Env  []string
	// ToolTokenFile is the private MCP payload consumed by the shared session launcher.
	ToolTokenFile string
	// LoginShell starts a real computer session through the owner's clean login shell after argv validation.
	LoginShell bool
	Cols, Rows int
	// Input is typed into the new session (the task); it never travels in argv.
	Input []byte
	// Kept are directories of the session tree outside the login folder
	// (its journal, and Codex's own packages and ~/.local); with agent
	// isolation each is bound over the same-named directory of the CLI's
	// login folder (owner decision, 5 Oct 2026).
	Kept []string
	// Principal names the principal whose login folder the session's CLI runs in; the
	// launcher refuses any other folder (D-92 item 9).
	Principal string
	// LoginBind names the provider whose login the launcher binds into the unit as one file
	// (IMPL-059 B2b; only "codex"). HOME is then the session home and CODEX_HOME the CLI folder
	// <home>/.codex that the session keeps for its life; Kept are bound into that folder
	// (sessions, projects, packages) or the home (.local), never into the principal's folder.
	LoginBind string
	// ProfileSettings is the Claude settings file of a worker profile (IMPL-059 B8d2a), as the launch
	// made it: one JSON object. With agent isolation the isolation installs it into the session root
	// before the CLI can start; without isolation a non-empty value refuses the start.
	ProfileSettings []byte
	// ProfileMCP is the MCP configuration of the profile's servers (IMPL-059 B8d2c), installed beside the settings by the
	// same call; empty when the launch has no servers. It never reaches argv and never goes into the session home.
	ProfileMCP []byte
}

// TerminalAttachment is one PTY client of a tmux session: Read yields the
// rendered terminal bytes, Write sends keys, Resize changes the client size.
type TerminalAttachment interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
}

// WorkSessionRuntime is the tmux owner of a host (adapters/worksession).
// Start refuses an existing key with [ErrWorkSessionExists] and never
// reuses or recreates a session under another meaning (MT-A01).
type WorkSessionRuntime interface {
	Start(ctx context.Context, spec WorkSessionSpec) error
	List(ctx context.Context) ([]orch.LiveWorkSession, error)
	Interrupt(ctx context.Context, key string) error
	Stop(ctx context.Context, key string) error
	Capture(ctx context.Context, key string) ([]byte, error)
	ResizeWindow(ctx context.Context, key string, cols, rows int) error
	Attach(ctx context.Context, key string, readOnly bool, cols, rows int) (TerminalAttachment, error)
	// Pending lists sessions whose start input waits for the CLI, with the
	// moment it was queued.
	Pending(ctx context.Context) (map[string]time.Time, error)
	// Readiness reads the session's screen: ready for input, an interactive
	// question (folder trust, update) or still starting.
	Readiness(ctx context.Context, key string) (InputReadiness, error)
	// Deliver types the queued input once; it is removed before it is typed,
	// so it is never typed twice.
	Deliver(ctx context.Context, key string) error
	// DropPending forgets a queued input that will not be typed.
	DropPending(key string)
	// Type pastes input into the session's pane and submits it with Enter,
	// like the start task; [ErrInputClosed] when the shell has the pane.
	Type(ctx context.Context, key string, input []byte) error
}

// ToolTokenSweeper is a [WorkSessionRuntime] that keeps one-shot product-tool token files of the
// starts it was given (IMPL-058 tail, IMPL-059 B7). A start that died between the launch
// and the pane leaves such a file; the host asks the runtime at startup to remove the files of
// every key that has no live pane.
type ToolTokenSweeper interface {
	// SweepToolTokens removes the token files of keys not in live and returns how many.
	SweepToolTokens(live map[string]bool) (int, error)
}

// InputReadiness is what the screen of a session shows to its start input.
type InputReadiness int

// Readiness values. InputClosed: the agent CLI already exited and the
// session's shell has the pane; a queued start task is never typed there.
// InputBusy: the CLI shows its prompt but works on a turn (Codex and Claude
// draw "esc to interrupt" while they do).
const (
	InputStarting InputReadiness = iota
	InputReady
	InputQuestion
	InputClosed
	InputBusy
)

// Runtime errors of [WorkSessionRuntime].
var (
	// ErrWorkSessionExists reports an already running tmux session of a key.
	ErrWorkSessionExists = errors.New("work session already exists")
	// ErrWorkSessionMissing reports that no tmux session has the key.
	ErrWorkSessionMissing = errors.New("work session not found")
	// ErrInputClosed refuses typing the start task: the agent CLI exited and
	// the session's shell has the pane.
	ErrInputClosed = errors.New("work session agent exited: the shell never gets the start task")
)

// ErrIsolationRequired refuses a real provider session on a shared host
// without the separate agent user (concept 09 §8): only a personal machine
// of its owner may run one as the host user.
var ErrIsolationRequired = errors.New("work session needs agent isolation on a shared host")

// WorkSessionIsolation runs a session's CLI as the separate agent user in
// its own unit (adapters/agentlauncher) and ends that unit's whole cgroup.
type WorkSessionIsolation interface {
	// Prepare opens the session tree of dir to the agent user.
	Prepare(dir string) error
	// Wrap returns the launcher invocation of p as the unit of key; kept are
	// session directories the unit binds over the same-named directories of
	// its credential home.
	Wrap(key string, p Process, kept []string) (argv, env []string, err error)
	// InstallProfileSettings writes settings (one JSON object) as the settings file of the session root
	// of dir, for the Claude CLI of principal, after Prepare and before Wrap (IMPL-059 B8d2a). mcp, when not empty,
	// is the MCP configuration file beside it (IMPL-059 B8d2c). The root launcher refuses anything that is not a
	// Claude principal of that session root.
	InstallProfileSettings(ctx context.Context, dir, principal string, settings, mcp []byte) error
	// Stop kills the unit of key with every process in its cgroup and
	// proves it. An error means the proof is unknown: the caller must treat the
	// session as still running and may retry.
	Stop(key string) error
}

// InteractiveLaunch is the command of one interactive agent CLI.
type InteractiveLaunch struct {
	Argv []string
	Env  []string
	// ToolTokenFile names a private launch payload; its contents never become tmux arguments.
	ToolTokenFile string
	// LoginShell is set only for a real session of the owner's personal computer.
	LoginShell bool
	// Input is the first message typed into the session: the task, and for
	// a CLI without an instructions file also the delimited instructions.
	Input []byte
	// CredentialHomeEnv names the variable that receives the login folder of a
	// cli_login principal (the CLI home); empty for fake sessions.
	CredentialHomeEnv string
	// ProfileSettings is the Claude settings file of a worker profile (IMPL-059 B8d2a); empty when the
	// launch has none (every personal and non-profile session).
	ProfileSettings []byte
	// ProfileMCP is the MCP configuration file of the profile's servers (IMPL-059 B8d2c); empty when there is none.
	ProfileMCP []byte
	// CLIVersion is the version of the CLI this launch runs, when the launcher knows it from the very choice of the executable (the
	// program's own copy or the owner's CLI, D-181); empty when it does not, and the host's own reading applies.
	CLIVersion string
	// Verify, when set, is called right before the session starts: it checks that the executable is still what was chosen, and
	// returns the version that is run; an error refuses the start. It is what keeps a CLI replaced after the choice from starting.
	Verify func() (version string, err error)
}

// InteractiveLauncher builds the interactive command of one executor in
// the work folder dir with the session home home; it refuses an executor it
// cannot start with the required behavior. The command runs the agent and,
// after it exits, a shell in the same pane (owner decision, 5 Oct 2026).
type InteractiveLauncher interface {
	// Launch builds the command in the work folder dir with the session home
	// home; journal is the session's journal directory (the fake agent writes
	// there; a real CLI writes into its own home).
	Launch(args worksessionv1.StartArgs, dir, home, journal string) (InteractiveLaunch, error)
	// PrivateFiles are the launch files (instructions) a session may have in
	// its home; the host removes them whenever the session stops or fails to
	// start, by path, so a restarted host worker removes them too.
	PrivateFiles(home string) []string
}

// LaunchAccount is the provider login of the computer a new pane runs on (IMPL-087 sessions v1). CLI is the executable that starts it:
// the private snapshot of a command login, kept under the name it is invoked by; empty runs the launcher's own executable (the default
// login). ClaudeConfigDir is the Claude configuration folder the CLI of that login named itself (claude auth status), where the one-time
// consent of the computer session is accepted; empty keeps the launcher's own.
type LaunchAccount struct {
	CLI             string
	ClaudeConfigDir string
}

// AccountLauncher is an [InteractiveLauncher] that starts a session on a given provider login of the computer.
type AccountLauncher interface {
	InteractiveLauncher
	// LaunchAs is Launch on the executable and the Claude configuration folder of as.
	LaunchAs(args worksessionv1.StartArgs, dir, home, journal string, as LaunchAccount) (InteractiveLaunch, error)
}

// LoginProfile is what the CLI of a command login names as its own folders, before a session starts on it (IMPL-087 sessions v1).
// ConfigDir is the configuration folder (Claude), JournalRoot the folder its session journals go to: projectsDirectory of Claude,
// CODEX_HOME/sessions of Codex. LoggedOut is true when the CLI itself says it is not signed in (claude auth status: loggedIn false).
type LoginProfile struct {
	ConfigDir   string
	JournalRoot string
	LoggedOut   bool
}

// ErrProfileUnproven is returned when the command of a login does not name the folders it runs with: a wrapper that starts the CLI by an
// absolute path past the probe, or an answer without absolute, existing folders.
var ErrProfileUnproven = errors.New("the folders of the login command are not proven")

// LoginProfileProber asks the command of a login, without starting a session, which folders it runs with.
type LoginProfileProber interface {
	// Prove runs bin, the snapshot of a command login of executor, with env, the environment of the sessions, and returns its folders, or
	// ErrProfileUnproven.
	Prove(ctx context.Context, executor, bin string, env []string) (LoginProfile, error)
}

// SessionTurn is one turn of the agent in a CLI's session journal: the
// person's message (typed in the terminal or from the chat), whether the
// turn ended or was interrupted, and the agent's final answer to it.
type SessionTurn struct {
	// Runtime is explicit supported journal evidence for this exact turn.
	Runtime *answerpassport.NativeRuntime
	// ID is the CLI's turn id (Codex) or the id of the person's entry (Claude).
	ID string
	// User is the person's message as the CLI recorded it.
	User string
	// Done is true once the CLI recorded the end of the turn.
	Done bool
	// Aborted is true when the turn was interrupted before an answer.
	Aborted bool
	// Reply is the agent's final answer to the message.
	Reply string
	// Usage is the token usage the CLI recorded for the turn, when it did.
	Usage *SessionTurnUsage
	// Failure is the refusal of the login the CLI recorded as the end of the turn, in a journal version whose refusal shape is verified
	// (clisupport.RefusalEvidence); empty otherwise. A refused turn is Done with no Reply (IMPL-087 sessions v1).
	Failure clisupport.RefusalKind
}

// SessionTurnUsage is the token usage of one turn.
type SessionTurnUsage struct {
	InputTokens, CachedInputTokens, OutputTokens int64
}

// JournalTracker reads one session journal incrementally from an offset
// (complete lines only). It is not safe for concurrent use.
type JournalTracker interface {
	// Read parses what was written since the last call; changed reports
	// whether anything new was read. A missing file reads nothing.
	Read() (changed bool, err error)
	// Turns are the turns that started after the first offset, oldest first.
	Turns() []SessionTurn
	// Open reports whether the last turn has not ended.
	Open() bool
	// AbortOpen ends the open turn as interrupted (a CLI that records no end
	// when it is interrupted before its first answer).
	AbortOpen()
	// Offset is the first byte not read yet.
	Offset() int64
	// Version is the CLI version the lines read so far record ("" when none).
	Version() string
}

// SessionJournals reads the session journals CLIs write (adapters/worksession):
// where they are, which CLI versions were verified, and their turns. A
// version that was not verified is never guessed.
type SessionJournals interface {
	// Supported reports whether the journal of executor written by CLI
	// version is a verified format.
	Supported(executor, version string) bool
	// Version is the CLI version a journal records ("" when none): the
	// version the parser is chosen by, whatever binary started the session.
	Version(executor, path string) string
	// Dir is the subdirectory of a CLI home with its journals; "" for an
	// executor without one.
	Dir(executor string) string
	// Find returns the journal of a native session under root (a Dir of a
	// CLI home).
	Find(executor, root, nativeID string) (string, error)
	// Discover finds the journal of a new session the CLI named itself:
	// started in the folder dir no earlier than since, not in taken.
	Discover(executor, root, dir string, since time.Time, taken map[string]bool) (nativeID, path string)
	// Track starts reading path at offset.
	Track(executor, path string, offset int64) (JournalTracker, error)
}

// TerminalConn is one open WebSocket of the terminal data plane.
type TerminalConn interface {
	Read(ctx context.Context) (worksessionv1.Frame, error)
	Write(ctx context.Context, f worksessionv1.Frame) error
	Close(reason string) error
}

// TerminalLink dials the host's single outbound terminal link.
type TerminalLink interface {
	Dial(ctx context.Context) (TerminalConn, error)
}

// WorkInputInvalidator persists source invalidation and exact host control in
// one transaction, independently of browser terminal stop rights.
type WorkInputInvalidator interface {
	InvalidateWorkInput(context.Context, orch.WorkInputInvalidation) error
}
