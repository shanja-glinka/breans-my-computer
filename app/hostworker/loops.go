package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// The assistant loop on the host (IMPL-083, D-189). An owner's agent lives in a long-lived thread of a Codex app-server; each
// input of its conversation is given to that thread in order: a new turn when none runs, otherwise it joins the running turn
// (turn/steer), so a message of the owner reaches the agent while it works. The agent acts through dynamic tools the host serves
// by asking Orchestrator, which asks Messenger. One app-server process per principal serves the threads of every session; the
// sessions advance in parallel, bounded by MaxActive running turns.
//
// Each session is one state machine run by its own goroutine: the server's notifications are queued to it and applied between its
// own calls, so a turn's end never overtakes the answer to a steer that joined it (review F02).
//
// Idempotency (D-189 item 3, review F2, F03–F05): an input is marked given, durably, before it is sent and is never sent again unless
// the thread conclusively shows it never arrived (no userMessage with its client id) and Messenger holds no receipt of an action
// under it. An action is keyed by the server's thread, turn and call ids.

// Defaults of [AssistantLoopsConfig].
const (
	defaultLoopMaxActive = 4
	defaultLoopTurnMax   = 15 * time.Minute
	loopTick             = 500 * time.Millisecond
	// loopDoneKeep is how long a finished input's command id is remembered, so a repeated delivery of its command starts nothing.
	loopDoneKeep = 24 * time.Hour
	// loopActTries bounds the host's own retries of one tool call over a failing transport; the key keeps them one action.
	loopActTries = 3
	// loopCompactTokens starts the server's own compaction of a long thread (review F9; IMPL-083 records the value).
	loopCompactTokens = 60000
	// loopNewThreadMark opens a bootstrap that asks for a new thread (an overflowing catch-up, review F8).
	loopNewThreadMark = "#new-thread"
	// loopReportEvery spaces the repeated sends of a report Orchestrator has not confirmed (review F14).
	loopReportEvery = 2 * time.Second
	// loopTurnInputs bounds the inputs of one turn: an action names them all, and Orchestrator takes at most this many (F16).
	loopTurnInputs = loopv1.MaxReceiptsQuery
	// loopTurnEndWait is how long a turn the server said had ended waits for its end notice.
	loopTurnEndWait = 3 * time.Second
	// loopInterruptWait bounds one request to stop a turn: an unanswered one is asked again at the next step (review F09).
	loopInterruptWait = 5 * time.Second
)

// Notes the agent reads with an input that crossed a gap of order (design F4).
const (
	loopNoteGap  = "(An earlier message of this conversation may arrive after this one.)"
	loopNoteLate = "(This message was written before the one you read last.)"
)

// AssistantLoopsConfig wires the assistant sessions of a host.
type AssistantLoopsConfig struct {
	ComputerHome string
	Devices      DeviceAccess
	HandsServer  HandsServerFunc
	HandsLost    func(executor, digest string)
	ThreadFiles  func(ThreadRef, string) []string
	// ProviderKeys only serves platform SDK commands billed to a user's own key.
	ProviderKeys ports.ProviderKeySource
	// Launcher and Server are the Codex backend (the executor of a manifest that names none, or "codex").
	Launcher ports.AgentServerLauncher
	// Server builds the process spec of the app-server of a principal (binary, environment with its private home, the
	// execution profile as settings) and a release of what it prepared. ToolCalls of the spec is set by the runtime.
	Server func(ctx context.Context, principal string) (ports.AgentServerSpec, func() error, error)
	// Backends are the backends of other executors by the executor's name (Claude, IMPL-083 phase 1b); one for "codex" replaces
	// Launcher and Server.
	Backends map[string]AssistantBackend
	Link     ports.LoopLink
	// WriteFence checks whether an executor can bound the physical write and its protected profile is ready.
	WriteFence func(executor string) bool
	// Fetcher reads input files through the personal artifact route.
	Fetcher ports.AttachmentFetcher
	// Report sends the update of a host command; the runtime retries it until Orchestrator confirms it.
	Report func(ctx context.Context, commandID string, u ports.HostCommandUpdate) error
	// Check returns what is wrong with the markdown of a message as the product would show it (the rich_check rules); nil or
	// empty when it passes.
	Check func(markdown string) []string
	// WorkDir is the directory of a session's thread inside the session tree of its server (the principal's, or the session's with ServerPerSession); nil keeps Root/loop-cwd/<key>.
	// The launcher binds only the server's own session root into its unit, so an isolated system host names a directory there (IMPL-083 F01).
	WorkDir func(principal, key string) string
	// PrepareWorkDir readies a thread directory made for a session, before its thread starts (the launcher's Share of an isolated
	// run); nil does nothing.
	PrepareWorkDir func(dir string) error
	// ServerPerSession gives every session its own agent server, keyed by executor, principal and session key, built by
	// SessionServer. A system host serves many owners through one principal, and a server shared by the sessions of a principal
	// would let one owner's thread be read from another owner's unit (IMPL-083 F01). False keeps one server per executor and
	// principal, as on a personal computer.
	ServerPerSession bool
	// System marks the loops of a system host, which serves many owners. It refuses the tools of a personal computer (the computer
	// helper and Telegram) whatever catalogue an input carries (D-92 item 8, IMPL-084 phase 4-SHW); the Orchestrator already refuses such a
	// catalogue on a shared route, so this is the host's own backstop.
	System bool
	// SessionServer builds the process spec of the server of one session of a principal and a release of what it prepared. It
	// is used only with ServerPerSession, and only for Codex.
	SessionServer func(ctx context.Context, principal, sessionKey string) (ports.AgentServerSpec, func() error, error)
	// ServerIdle closes the server of a session with ServerPerSession once the session has run no turn and holds no open input for
	// this long. The session keeps its state, and its next input starts a server that resumes its thread. Zero never closes one;
	// a shared server is never closed for the idleness of one session.
	ServerIdle time.Duration
	// ProtectedIdle is the same for a protected session, whose next input resumes its kept thread, or opens a new one from the recap
	// it carries. It is longer, so a person who comes back soon is answered by the same process. Zero never closes one.
	ProtectedIdle time.Duration
	// ThreadRoots names the directories where the CLI keeps the files of the threads of a session. With it a conversation goes on in its kept
	// thread after its process closed or the host restarted (D-227 item 1); nil starts every new process with a new thread.
	ThreadRoots func(ThreadRef) []string
	// ThreadKeep is how long a thread is kept after its last turn (7 days), ThreadBytes the space all of them may take (1 GiB): past it the
	// oldest go first.
	ThreadKeep  time.Duration
	ThreadBytes int64
	// LoginVersion names the login of a principal of a shared host: a thread is not continued on another login. Nil where the owner's own
	// login is used.
	LoginVersion func(ctx context.Context, principal string) (string, error)
	// Root is the host directory of the loop state; it holds the owner's inputs (0700).
	Root      string
	MaxActive int
	// TurnMax bounds one turn: a longer one is interrupted and its inputs are reported with the reason (review F09).
	TurnMax time.Duration
	// TurnEndWait is how long a turn the server said had ended waits for its end notice before it is settled as lost.
	TurnEndWait time.Duration
	Now         func() time.Time
	// TurnUnits lists the names of the turn units of the host's launcher that are alive, and whether the listing worked. It is nil on a host
	// without the launcher, where a restart has no unit to wait for. A session that a restart found with an open turn waits for a listing
	// that shows none (IMPL-084 C1).
	TurnUnits func() (units []string, ok bool)
	Log       *slog.Logger
}

// AssistantBackend is the agent server of one executor: its launcher and the builder of its process spec for a principal.
type AssistantBackend struct {
	// Versions marks a session with a per-process credential copy.
	Versions LoginVersions
	// SessionServer keeps this executor in a separate unit per session on shared hosts.
	SessionServer func(ctx context.Context, principal, sessionKey string) (ports.AgentServerSpec, func() error, error)
	Launcher      ports.AgentServerLauncher
	Server        func(ctx context.Context, principal string) (ports.AgentServerSpec, func() error, error)
}

// loopExecutorCodex is the executor of a manifest that names none: the sessions before phase 1b ran only on Codex.
const loopExecutorCodex = "codex"

// executorOf normalises the executor of a manifest or a kept state.
func executorOf(executor string) string {
	if executor == "" {
		return loopExecutorCodex
	}
	return executor
}

// AssistantLoops runs the assistant sessions of one host. It implements [ports.CommandHandler] for the loop command kinds.
type AssistantLoops struct {
	speech *Speech
	// Protected checks outgoing data against variables used on this computer.
	Protected   VariableProtection
	variables   VariableRegistry
	runVariable VariableRunner
	// principals maps a session key to the principal its session was made for; workDir reads it, so the callers of workDir keep its
	// key-only signature (IMPL-083 F01).
	principals sync.Map
	// logins and loginServer give the live conversations the provider logins of the computer (WithLogins); nil keeps every conversation on
	// the default login. liveSeq numbers the releases of reserved trials.
	logins      LoginRoutes
	loginServer LoginServerFunc
	liveSeq     atomic.Uint64
	// turnStage reports the stages of the turns of the loops (started, first_output) once WithStage set it.
	turnStage     func(context.Context, TurnStage)
	stageDispatch workStageDispatch
	stageDropped  func()

	// keepAwake holds the computer from sleep while a turn runs (WithKeepAwake); nil on a host that is nobody's own computer.
	keepAwake func() (release func())

	cfg AssistantLoopsConfig
	ctx context.Context //nolint:containedctx // the runtime's lifetime, set by Start

	// sessions counts the goroutines of the sessions, readers those of the servers' events; Close waits for the first, closes every
	// server, then waits for the second, so nothing writes the state after it and no server started at the end is left running.
	sessionsWG sync.WaitGroup
	readers    sync.WaitGroup

	mu sync.Mutex
	// launched are all the servers the runtime started, so Close ends each of them whatever became of its place in servers.
	launched []*loopServer
	servers  map[string]*loopServer
	// starting holds the launch in progress of each executor and principal; it is closed when the launch ends.
	starting map[string]chan struct{}
	sessions map[string]*loopSession
	threads  map[string]*loopSession
	active   int
	started  bool
	// attachmentRemovals retains paths whose files could not be removed yet.
	attachmentRemovals map[string]struct{}
	removeStagedDir    func(string) error
	syncState          func(*os.File) error
	// telegram answers the Telegram tools of a turn; telegramGate is its write gate, the loop's own.
	telegram *TelegramTools
	// telegramCards keeps the Telegram actions that wait for the owner's press (D-227 item 4); nil without Telegram.
	telegramCards *TelegramCards
	// telegramWatch is the watcher of the Telegram dialogs of this computer; a run of a dialog reads its chat only while the watcher's latest
	// list still holds it (D-194 item 2). Nil closes the chat to every run of a dialog.
	telegramWatch interface {
		ReadContext(ctx context.Context, assignmentID, peer string, generation int64) (context.Context, context.CancelFunc, bool)
	}
	telegramGate *loopTelegramGate
	// skills finds and reads the skills of this computer for the owner's turns (IMPL-085); nil serves only the server skills.
	skills *LocalSkills
}

// backend is the backend of executor, or an error when this host has none for it.
func (l *AssistantLoops) backend(executor string) (AssistantBackend, error) {
	executor = executorOf(executor)
	if b, ok := l.cfg.Backends[executor]; ok && b.Launcher != nil && (l.cfg.ServerPerSession && b.SessionServer != nil || !l.cfg.ServerPerSession && b.Server != nil) {
		return b, nil
	}
	if executor == loopExecutorCodex && l.cfg.Launcher != nil && (l.cfg.Server != nil || l.cfg.ServerPerSession && l.cfg.SessionServer != nil) {
		return AssistantBackend{Launcher: l.cfg.Launcher, Server: l.cfg.Server}, nil
	}
	return AssistantBackend{}, fmt.Errorf("no assistant backend for executor %q", executor)
}

type loopServer struct {
	skillDigest            string
	handsProofMu           sync.Mutex
	handsProven            bool
	handsSession           *loopSession
	hands                  bool
	executor, binaryDigest string
	versions               LoginVersions
	loginVersion           string
	// key is the executor and the principal the server runs for: one server per executor and principal, or per session with
	// ServerPerSession.
	key     string
	srv     ports.AgentServer
	release func() error
	loaded  map[string]bool
	// retired is set when the server left the pool because the provider refused the sign-in the program read when it started: the next turn starts a
	// new program, which reads the sign-in as it is then, and this one ends with its last use. users counts the turns that run on the server or are
	// about to start, from the moment it is handed out ([loopSession.holdServer]), and the reads of its history. Both are guarded by the mu of the loops.
	retired bool
	users   int
	// gone is closed when the exit of the server has been handled: its release ran and its sessions were told. Nil for a server
	// that no reader serves.
	gone chan struct{}
}

type loopSession struct {
	voices          voiceJobs
	variableCall    *variableCall
	variableParents map[string]variableParent
	handsUpdate     bool
	handsStopMu     sync.Mutex
	handsLaunchMu   sync.Mutex
	handsServers    []*loopServer
	handsStopping   bool
	handsEnding     string
	handsEpoch      uint64
	handsStopReason string
	// handsSince is since when the messages of the session wait for the proof of native approvals (see waitsForHands).
	handsSince time.Time
	// attachmentDirs are used by the session goroutine and removed after the turn.
	attachmentDirs []string
	generatedImage []byte
	key            string
	wake           chan struct{}
	reportWake     chan struct{}

	mu        sync.Mutex
	st        loopState
	principal string
	server    *loopServer
	// liveChoice is the login the next input of the session runs on, and liveTurn the login the running turn runs on, with the end of its
	// count (IMPL-084 D-192 §8); both are nil without provider logins.
	liveChoice *LoginRoute
	liveTurn   *liveRun
	// liveLeave is the login a requeued turn left (IMPL-087): the next input does not stay on it, so it opens a new thread on the next login.
	liveLeave string
	// liveClosed is the typed cause of a refused live turn whose circle of logins closed (IMPL-087 r3 N02): its inputs end with it.
	liveClosed string
	events     []loopEvent
	usage      ports.AgentUsage
	turnUsage  ports.AgentUsage
	seen       map[string]bool
	holdsSlot  bool
	// letSleep ends the hold of the computer's sleep the turn of the slot has; nil when it has none.
	letSleep func()
	// slotOn is the server the turn of the slot runs on or is about to start on, guarded by the mu of the loops.
	slotOn *loopServer
	// resumed is set from the load of a kept thread into a new process to the end of its first turn there.
	resumed bool
	// expire are the threads the sweep chose to drop; dropAt is when the files of the dropped threads are tried again.
	expire []string
	dropAt time.Time

	// idleSince is the last step the session was busy, or the start of its server; closeIdle closes a per-session server once
	// ServerIdle or ProtectedIdle has passed since it (IMPL-083 F01).
	idleSince time.Time

	// outputSeen is set when the active turn of the session has reported its first output, and cleared when a turn starts.
	outputSeen bool

	// interrupting is the turn the runtime asked to stop for its length; asked once.
	interrupting string
	// refusedTurn and refusedAt name a running turn the server said had ended (a refused steer): no input joins it, and its end
	// is awaited for loopTurnEndWait before it is settled without the server's notice.
	refusedTurn string
	// replyRefused names the turn a say or another visible action of which the server refused definitely (IMPL-087 live r3).
	replyRefused string
	// sayTried names the turn in which the agent tried to say something this computer returned to it for a fix: whatever the turn ends
	// with, it is no decision to stay quiet (D-219).
	sayTried string
	// calledTurn names the last turn that called a tool of this host: with it the end of a program is no proof that the turn did nothing.
	calledTurn string
	refusedAt  time.Time
	tried      map[string]time.Time
}

// loopEvent is one queued event of a session: a notice of the server, or the exit of the server named by gone (review R3-01).
type loopEvent struct {
	ports.AgentEvent
	gone *loopServer
}

// loopState is what a session keeps on disk.
type loopState struct {
	// VariableSkillThread has seen a command requiring the signed role path.
	VariableSkillThread string `json:"variableSkillThread,omitempty"`
	VariableQuestion    string `json:"variableQuestion,omitempty"`
	VariableDigest      string `json:"variableDigest,omitempty"`
	VariableBoot        string `json:"variableBoot,omitempty"`
	handsState
	Key            string `json:"key"`
	ConversationID string `json:"conversationId"`
	AgentID        string `json:"agentId"`
	Principal      string `json:"principal"`
	ThreadID       string `json:"threadId,omitempty"`
	// Executor is the executor of the thread's manifest; empty in a state kept before phase 1b, which means Codex.
	Executor string `json:"executor,omitempty"`
	// Opened is set once an input was sent into the thread: until then its opening request still carries the system prompt, which
	// the input-byte bound is charged with (review round 7, F1B-23).
	Opened    bool   `json:"opened,omitempty"`
	Protected bool   `json:"protected,omitempty"`
	Digest    string `json:"digest,omitempty"`
	// LoginID and LoginGeneration name the provider login the thread runs on (IMPL-084 D-192 §8). Both are empty for the default login and for a
	// state kept before the logins, which is the default login at its first generation with the paths it always had.
	LoginID         string `json:"loginId,omitempty"`
	LoginGeneration int64  `json:"loginGeneration,omitempty"`
	Generation      int64  `json:"generation"`
	// LoginVersion is the login the thread runs on at a shared host, Erased the erasure mark of the conversation its thread began under and
	// ForgetBelow the newest mark the owner's erasures reached: a thread below it is dropped. LastTurn is the end of the thread's last turn
	// and Usage its tokens so far.
	LoginVersion string           `json:"loginVersion,omitempty"`
	Erased       int64            `json:"erased,omitempty"`
	ForgetBelow  int64            `json:"forgetBelow,omitempty"`
	LastTurn     time.Time        `json:"lastTurn,omitzero"`
	Usage        ports.AgentUsage `json:"threadUsage,omitzero"`
	// Dropped are the threads the session no longer uses whose files are still to be removed.
	Dropped []droppedThread `json:"dropped,omitempty"`
	// Talk marks the thread of the talk itself, opened by a message of the owner; Aside is that thread while a run of another kind has the
	// session.
	Talk        bool         `json:"talk,omitempty"`
	Aside       *asideThread `json:"aside,omitempty"`
	LastSeq     int64        `json:"lastSeq"`
	ActiveTurn  string       `json:"activeTurn,omitempty"`
	TurnStarted time.Time    `json:"turnStarted,omitzero"`
	TurnInputs  []string     `json:"turnInputs,omitempty"`
	TurnKind    string       `json:"turnKind,omitempty"`
	TurnVisible bool         `json:"turnVisible,omitempty"`
	// TurnPending counts the say and react calls of the turn whose answer has not come back yet (review R2-03).
	TurnPending int                   `json:"turnPending,omitempty"`
	LastText    string                `json:"lastText,omitempty"`
	Inputs      map[string]*loopInput `json:"inputs"`
	Done        map[string]time.Time  `json:"done"`
	// RecoveredLive is set when a restart found the session with an open turn: the turn's unit may still run, so the turn stays open
	// (ActiveTurn is kept) and no input is given until a listing after the restart shows no live turn unit (IMPL-084 C1).
	RecoveredLive bool `json:"recoveredLive,omitempty"`
	// ComputerSkills is set once the thread was given the text of a skill of this computer (IMPL-085): a run of a Telegram correspondence
	// never resumes such a thread, so another person's words never meet that text.
	ComputerSkills bool `json:"computerSkills,omitempty"`
	// SkillReads are the skill_read calls of the thread that returned a skill (IMPL-085): a computer task names a skill by its ref and
	// the computer adds the read that proves it was read in this session. A new thread starts without them.
	SkillReads []loopv1.SkillReadProof `json:"skillReads,omitempty"`
	// SkillDelivered is, per skill ref, the fingerprint of the text the thread was given (IMPL-085 review F10): a second read of the
	// same unchanged revision is answered with a short reminder instead of the text again.
	SkillDelivered map[string]string `json:"skillDelivered,omitempty"`
	// OwnerCard is set once the thread was given the card of its owner (D-227 item 3): a run of a Telegram correspondence never goes on in it.
	OwnerCard bool `json:"ownerCard,omitempty"`
	// OwnWordsThread is the thread that has read nothing but the owner's and the product's words. Any other thread, one kept from an older version
	// included, counts as having read another person's (D-227 item 4), so the mark lives as long as the model session remembers.
	OwnWordsThread string `json:"ownWordsThread,omitempty"`
	// ForeignTurn names the most recent turn of this thread that received foreign words.
	ForeignTurn string `json:"foreignTurn,omitempty"`
	// ForeignServiceID identifies the only service that supplied foreign text in ForeignTurn.
	ForeignServiceID string `json:"foreignServiceId,omitempty"`
}

// loopInput is one input the host holds.
type loopInput struct {
	// handsSteer is the active turn to which this pending delivery may grant a fresh owner word.
	handsSteer string
	Hands      *loopv1.HandsOutcome `json:"hands,omitempty"`
	Args       loopv1.InputArgs     `json:"args"`
	// Given is set, durably, before the input is sent to the thread (F2, F05).
	Given bool `json:"given"`
	// ForeignContext records that this delivery includes foreign words, even before the provider names the turn.
	ForeignContext bool `json:"foreignContext,omitempty"`
	// Check asks to find out whether the given input reached the agent before it may be given again.
	Check    bool          `json:"check,omitempty"`
	Status   string        `json:"status"`
	Reason   string        `json:"reason,omitempty"`
	TurnID   string        `json:"turnId,omitempty"`
	ThreadID string        `json:"threadId,omitempty"`
	Writes   []loopWrite   `json:"writes,omitempty"`
	First    string        `json:"firstOfTurn,omitempty"`
	Usage    *loopv1.Usage `json:"usage,omitempty"`
	Taken    time.Time     `json:"taken"`
	Stages   loopv1.Stages `json:"stages"`
	Reported string        `json:"reported,omitempty"`
	// ReportedTurn is the turn of the status Orchestrator confirmed. A turn carried to the next login is delivered again under a new thread and
	// turn: the status is the same, the turn is not, and the new one is reported (IMPL-087 live r4).
	ReportedTurn string `json:"reportedTurn,omitempty"`
	// ArgsDigest is the canonical digest of the arguments the host received; the receipt of a strict input names it (IMPL-083 phase 5 R3-03).
	ArgsDigest string `json:"argsDigest,omitempty"`
	// LoginRetries counts the times a turn of the input failed on a provider login before it did anything and the input went back to the
	// queue for the next login (IMPL-087); it is bounded by the most logins an executor holds.
	LoginRetries int `json:"loginRetries,omitempty"`
	// RetryFrom is how many entries of Writes the earlier attempts on other logins left (IMPL-087 r2): Messenger holds those transport writes
	// already, so a transport operation they used is sent again on the next login under a fresh basis check, never as a second window.
	RetryFrom int `json:"retryFrom,omitempty"`
	// RetryOps are the transport operations this attempt sent again that way; each is sent once per attempt.
	RetryOps []string `json:"retryOps,omitempty"`
	// priorRetired caches an authoritative ordering decision without changing the signed handout or its digest.
	priorRetired   bool
	nextPriorCheck time.Time
	// nextTry holds the input back after an attempt that could not start, and failures counts those (see later).
	nextTry  time.Time
	failures int
	// unsaved marks an input taken while the state could not be written: it is neither given nor reported until it is (review R2-04).
	unsaved bool
}

// WithStage observes stages on a separate goroutine. Call it before Start.
func (l *AssistantLoops) WithStage(f func(context.Context, TurnStage)) *AssistantLoops {
	l.turnStage = f
	return l
}

// WithStageDrops counts discarded stages. The callback must not wait for log output.
func (l *AssistantLoops) WithStageDrops(count func()) *AssistantLoops {
	l.stageDropped = count
	return l
}

// WithKeepAwake holds the computer from sleep while a turn of the sessions runs. Call it before Start.
func (l *AssistantLoops) WithKeepAwake(hold func() (release func())) *AssistantLoops {
	l.keepAwake = hold
	return l
}

// loopStage snapshots the fields of the input while its session lock is held.
func (l *AssistantLoops) loopStage(stage, id string, in *loopInput) TurnStage {
	return TurnStage{
		Surface: "loop", Route: "loop", Stage: stage, TaskID: id, Traceparent: in.Args.Trace,
		Since: time.Duration(l.sinceTaken(in)) * time.Millisecond,
	}
}

func (l *AssistantLoops) reportStage(ctx context.Context, stage TurnStage) {
	if l.turnStage == nil || stage.Stage == "" {
		return
	}
	if !l.stageDispatch.enqueue(workStageRecord{ctx: ctx, stage: stage}, l.turnStage) && l.stageDropped != nil {
		l.stageDropped()
	}
}

// firstOutput marks the first message or tool call of the active turn. The caller holds s.mu.
func (l *AssistantLoops) firstOutput(s *loopSession) TurnStage {
	if s.outputSeen || l.turnStage == nil {
		return TurnStage{}
	}
	s.outputSeen = true
	id := firstOf(s.st.TurnInputs)
	if in := s.st.Inputs[id]; in != nil {
		stage := l.loopStage("first_output", id, in)
		stage.Attrs = []slog.Attr{slog.Int64("start_to_first_output_ms", max(0, stage.Since.Milliseconds()-in.Stages.DeliveredMS))}
		return stage
	}
	return TurnStage{}
}

// WithProviderKeys wires the attempt-bound source before the runtime starts.
func (l *AssistantLoops) WithProviderKeys(keys ports.ProviderKeySource) {
	if l.cfg.System {
		l.cfg.ProviderKeys = keys
	}
}

// NewAssistantLoops builds the runtime; Start begins it.
func NewAssistantLoops(cfg AssistantLoopsConfig) *AssistantLoops {
	if cfg.MaxActive <= 0 {
		cfg.MaxActive = defaultLoopMaxActive
	}
	if cfg.TurnMax <= 0 {
		cfg.TurnMax = defaultLoopTurnMax
	}
	if cfg.TurnEndWait <= 0 {
		cfg.TurnEndWait = loopTurnEndWait
	}
	if cfg.ThreadKeep <= 0 {
		cfg.ThreadKeep = defaultThreadKeep
	}
	if cfg.ThreadBytes <= 0 {
		cfg.ThreadBytes = defaultThreadBytes
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	l := &AssistantLoops{
		cfg: cfg, servers: map[string]*loopServer{}, starting: map[string]chan struct{}{},
		sessions: map[string]*loopSession{}, threads: map[string]*loopSession{},
		attachmentRemovals: map[string]struct{}{}, removeStagedDir: os.RemoveAll, syncState: (*os.File).Sync,
	}
	l.telegramGate = newLoopTelegramGate(l)
	l.telegram = NewTelegramTools(nil, l.telegramGate)
	return l
}

// UseTelegram gives the owner's personal assistant the Telegram account of this computer (IMPL-084 phase 3-T4a). The reads run on the host; every
// write is authorized by Messenger through Orchestrator and its outcome is reported back, see [loopTelegramGate]. pusher pushes the QR logins
// the assistant starts to Orchestrator (may be nil). Call it before Start; without it every Telegram tool answers as not configured.
func (l *AssistantLoops) UseTelegram(client ports.TelegramClient, pusher *TelegramLoginPusher) {
	l.telegram = NewTelegramTools(client, l.telegramGate).WithLoginPusher(pusher)
	l.telegramCards = newTelegramCards(client, filepath.Join(l.cfg.Root, loopTelegramCardsDir), l.writeDurable, l.cfg.Now, l.cfg.Log)
}

// TelegramCards are the Telegram actions of this computer that wait for the owner's press; nil without Telegram.
func (l *AssistantLoops) TelegramCards() *TelegramCards { return l.telegramCards }

// UseTelegramWatcher gives the runs of Telegram dialogs the watcher of this computer, whose latest list tells whether a dialog is still bound to
// the chat a run was prepared for. Call it before Start.
func (l *AssistantLoops) UseTelegramWatcher(w *TelegramWatcher) {
	if w != nil {
		l.telegramWatch = w
	}
}

// Start loads the kept sessions, marks every input given before the stop for a check (its server died with the host) and starts
// the sessions. It returns at once; the runtime ends with ctx.
func (l *AssistantLoops) Start(ctx context.Context) error {
	if err := os.MkdirAll(l.stateDir(), 0o700); err != nil {
		return fmt.Errorf("loop state: %w", err)
	}
	l.mu.Lock()
	l.ctx, l.started = ctx, true
	l.mu.Unlock()
	l.clearRestartedLoopAttachments()
	l.sessionsWG.Go(func() { l.runLoopAttachmentCleanup(ctx) })
	if l.keepsThreads() {
		l.sessionsWG.Go(func() { l.runThreadSweep(ctx) })
	}
	// A Telegram write authorized before the stop and never reported is reported as unknown; it is not sent again.
	l.telegramGate.recover(ctx)
	return l.loadState(ctx)
}

func (l *AssistantLoops) loadState(ctx context.Context) error {
	dir := l.stateDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("loop state: %w", err)
	}
	for _, e := range entries {
		key, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !loopv1.ValidSessionKey(key) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // The validated session key is a single path component.
		if err != nil {
			l.cfg.Log.WarnContext(ctx, "loop state unreadable", slog.String("session", key), slog.Any("error", err))
			continue
		}
		var st loopState
		if json.Unmarshal(raw, &st) != nil || st.Key != key {
			l.cfg.Log.WarnContext(ctx, "loop state invalid", slog.String("session", key))
			continue
		}
		writeChanged, dropped := false, 0
		if st.VariableBoot != "" && differentBoot(st.VariableBoot, systemBootID()) {
			st.VariableBoot = ""
			writeChanged = true
		}
		for id, in := range st.Inputs {
			// A record without its input cannot be given or reported; it is dropped (review F25).
			if in == nil || in.Args.Input.CommandID != id {
				l.cfg.Log.WarnContext(ctx, "loop state entry dropped", slog.String("session", key), slog.String("command", id))
				delete(st.Inputs, id)
				continue
			}
			// An input admitted before the basis existed belongs to a retired command kind. Migration 00060 refused to run while such a
			// command was not terminal, so Orchestrator has settled it: the host drops the record and reports nothing.
			if in.Args.Basis == nil {
				delete(st.Inputs, id)
				dropped++
				writeChanged = true
				continue
			}
			if !validRestoredWrites(key, in) {
				l.cfg.Log.WarnContext(ctx, "loop write journal invalid", slog.String("session", key), slog.String("command", id))
				in.Given, in.Check, in.Writes = true, false, nil
				in.Status, in.Reason, in.Reported = loopv1.StatusOutcomeUnknown, "invalid_write_journal", ""
				st.ThreadID, st.Digest = "", ""
				st.LastSeq = max(st.LastSeq, in.Args.Input.Seq)
				writeChanged = true
				continue
			}
			if in.Given && !loopTerminal(in.Status) {
				in.Check = true
			}
			for i := range in.Writes {
				if in.Writes[i].Request.Outcome == "" {
					in.Writes[i].Request.Outcome = loopv1.WriteUnknown
					writeChanged = true
				}
			}
		}
		if dropped > 0 {
			l.cfg.Log.InfoContext(ctx, "loop state inputs without basis dropped", slog.String("session", key), slog.Int("count", dropped))
		}
		// A turn that was open at the stop may still run its unit (IMPL-084 C1). With the launcher it stays open until a listing after the
		// restart shows no turn unit (settleRecovered); without it there is no unit to wait for, and the turn is settled as before.
		if st.ActiveTurn != "" {
			writeChanged = true
		}
		if st.ActiveTurn != "" && (st.TurnHands || st.HandsStop != "") {
			reason := st.HandsStop
			if reason == "" {
				reason = "turn_cut"
			}
			recovered := &loopSession{st: st}
			l.settleCutHands(recovered, reason)
			st = recovered.st
			st.HandsStop = ""
		}
		if st.ActiveTurn != "" && l.cfg.TurnUnits != nil {
			st.RecoveredLive = true
		} else {
			st.ActiveTurn, st.TurnStarted, st.TurnInputs, st.TurnKind, st.TurnVisible, st.LastText = "", time.Time{}, nil, "", false, ""
			st.RecoveredLive = false
		}
		if writeChanged {
			if err := l.writeDurable(filepath.Join(l.stateDir(), e.Name()), func() ([]byte, error) { return json.Marshal(st) }); err != nil {
				return fmt.Errorf("loop write recovery: %w", err)
			}
		}
		l.session(key, st)
	}
	return nil
}

// Handle implements [ports.CommandHandler] for the protected inputs [loopv1.CommandInputTools] and [loopv1.CommandInputAssignment], and
// for [loopv1.CommandInterrupt].
func (l *AssistantLoops) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	switch cmd.Kind {
	case loopv1.CommandInputTools, loopv1.CommandInputAssignment:
		// The digest is taken over the bytes Orchestrator delivered, before any field is filled in (IMPL-083 phase 5 R3-03).
		digest, digestErr := loopv1.ArgsDigest(cmd.Args)
		var args loopv1.InputArgs
		if digestErr != nil || json.Unmarshal(cmd.Args, &args) != nil || !loopv1.ValidSessionKey(args.SessionKey) || args.Input.CommandID == "" ||
			len(args.Input.Attachments) > loopv1.MaxInputAttachments || args.ValidateClaim(cmd.Kind, cmd.ID) != nil || args.ValidateStrictOrder(cmd.Kind) != nil {
			report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "invalid_args"})
			return
		}
		if !l.SupportsWriteFence(args.Manifest.Executor) {
			report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: loopWriteBarrierUnavailable})
			return
		}
		l.queue(cmd.PrincipalID, args, digest)
	case loopv1.CommandInterrupt:
		var args loopv1.InterruptArgs
		if json.Unmarshal(cmd.Args, &args) != nil || !loopv1.ValidSessionKey(args.SessionKey) {
			report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "invalid_args"})
			return
		}
		var outcome string
		if args.Forget != nil {
			outcome = l.forget(args)
		} else {
			outcome = l.interrupt(ctx, cmd.PrincipalID, args)
		}
		result, _ := json.Marshal(map[string]string{"outcome": outcome})
		report(ports.HostCommandUpdate{State: ports.CommandCompleted, Result: result})
	default:
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "unsupported_command"})
	}
}

// loopWriteBarrierUnavailable refuses a protected input whose write barrier this host cannot enforce (IMPL-083 phase 1c §2).
const loopWriteBarrierUnavailable = "write_barrier_unavailable"

// HandlesLoop reports whether kind is a command of the loop: the protected inputs and the interrupt.
func HandlesLoop(kind string) bool {
	switch kind {
	case loopv1.CommandInputTools, loopv1.CommandInputAssignment, loopv1.CommandInterrupt:
		return true
	}
	return false
}

// SupportsWriteFence reports whether this executor has both the protected transport and the barrier route.
func (l *AssistantLoops) SupportsWriteFence(executor string) bool {
	if l == nil || l.cfg.WriteFence == nil || !l.cfg.WriteFence(executorOf(executor)) {
		return false
	}
	_, ok := l.cfg.Link.(ports.LoopBarrierLink)
	return ok
}

// Serves reports whether this host has a backend for executor, so an assistant session of that executor can run here (IMPL-083 F01).
// A nil host serves none.
func (l *AssistantLoops) Serves(executor string) bool {
	if l == nil {
		return false
	}
	_, err := l.backend(executor)
	return err == nil
}

func (l *AssistantLoops) stateDir() string { return filepath.Join(l.cfg.Root, "loop-state") }

func (l *AssistantLoops) workRoot() string { return filepath.Join(l.cfg.Root, "loop-cwd") }

// threadDir is the directory of the thread of a session key under principal: a system host names it, and a personal computer keeps it
// in its loop-cwd root (IMPL-083 F01).
func (l *AssistantLoops) threadDir(principal, key string) string {
	if l.cfg.WorkDir != nil {
		return l.cfg.WorkDir(principal, key)
	}
	return filepath.Join(l.workRoot(), key)
}

// workDir is the directory of the thread of a session key: its principal is the one the session was made for (IMPL-083 F01).
func (l *AssistantLoops) workDir(key string) string {
	principal, _ := l.principals.Load(key)
	name, _ := principal.(string)
	return l.threadDir(name, key)
}

// session returns the session of key, creating it with st (for a new key) and starting its goroutine.
func (l *AssistantLoops) session(key string, st loopState) *loopSession {
	l.mu.Lock()
	defer l.mu.Unlock()
	if s, ok := l.sessions[key]; ok {
		return s
	}
	if st.Inputs == nil {
		st.Inputs = map[string]*loopInput{}
	}
	if st.Done == nil {
		st.Done = map[string]time.Time{}
	}
	s := &loopSession{key: key, wake: make(chan struct{}, 1), reportWake: make(chan struct{}, 1), st: st, principal: st.Principal, seen: map[string]bool{}, tried: map[string]time.Time{}}
	l.principals.Store(key, st.Principal)
	l.sessions[key] = s
	if st.ThreadID != "" {
		l.threads[st.ThreadID] = s
	}
	if l.started {
		l.sessionsWG.Go(func() { l.run(s) })
		l.sessionsWG.Go(func() { l.runProtectedReports(s) })
	}
	return s
}

func (s *loopSession) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (l *AssistantLoops) sessionSnapshot() []*loopSession {
	l.mu.Lock()
	all := make([]*loopSession, 0, len(l.sessions))
	for _, s := range l.sessions {
		all = append(all, s)
	}
	l.mu.Unlock()
	return all
}

func (l *AssistantLoops) pokeAll() {
	for _, s := range l.sessionSnapshot() {
		s.poke()
	}
}

// queue takes one input. A command id already held or finished is reported as it stands: a repeated delivery starts nothing.
func (l *AssistantLoops) queue(principal string, args loopv1.InputArgs, digest string) {
	s := l.session(args.SessionKey, loopState{Key: args.SessionKey, ConversationID: args.ConversationID, AgentID: args.AgentID, Principal: principal})
	s.mu.Lock()
	id := args.Input.CommandID
	if in, ok := s.st.Inputs[id]; ok {
		// An exact repeat (the same digest) asks for its report again. Another body under the same command id is not a repeat: the
		// recorded report stays as it stands (IMPL-083 phase 5 F09).
		if in.ArgsDigest == digest {
			in.Reported = ""
		}
		s.mu.Unlock()
		s.poke()
		return
	}
	if _, done := s.st.Done[id]; done {
		s.mu.Unlock()
		return
	}
	if s.principal == "" {
		s.principal, s.st.Principal = principal, principal
	}
	in := &loopInput{Args: args, Status: loopv1.StatusQueued, Taken: l.cfg.Now(), ArgsDigest: digest}
	s.st.Inputs[id] = in
	if err := l.save(s); err != nil {
		// Not on disk yet: the input is held in memory, neither given nor reported, and the write is tried again by the session's
		// steps (review R2-04); the command, already claimed, is not delivered again by Orchestrator.
		in.unsaved = true
	}
	s.mu.Unlock()
	s.poke()
}

// interrupt withdraws an input not yet given, or stops the turn it started.
func (l *AssistantLoops) interrupt(ctx context.Context, principal string, args loopv1.InterruptArgs) string {
	if w := args.Withdrawal; w != nil {
		if args.Reason != "cancelled" || args.CommandID == "" || w.ConversationID == "" || w.AgentID == "" {
			return loopv1.InvalidateUnknown
		}
		s := l.session(args.SessionKey, loopState{Key: args.SessionKey, ConversationID: w.ConversationID, AgentID: w.AgentID, Principal: principal})
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.st.ConversationID != w.ConversationID || s.st.AgentID != w.AgentID {
			return loopv1.InvalidateUnknown
		}
		// The claims run concurrently. Record completion under the same lock as queue, even
		// if the original command has not arrived yet and the session cannot currently run.
		if in := s.st.Inputs[args.CommandID]; in != nil {
			if in.Given || in.Check {
				return loopv1.InvalidateUnknown
			}
			in.Status, in.Reason = loopv1.StatusUndelivered, args.Reason
		} else {
			s.st.Done[args.CommandID] = l.cfg.Now()
		}
		s.poke()
		if err := l.save(s); err != nil {
			return loopv1.InvalidateUnknown
		}
		return loopv1.InvalidateWithdrawn
	}
	l.mu.Lock()
	s := l.sessions[args.SessionKey]
	l.mu.Unlock()
	if s == nil {
		return loopv1.InvalidateUnknown
	}
	s.mu.Lock()
	in := s.st.Inputs[args.CommandID]
	switch {
	case in == nil:
		s.mu.Unlock()
		return loopv1.InvalidateUnknown
	case !in.Given && !in.Check:
		in.Status, in.Reason = loopv1.StatusUndelivered, args.Reason
		_ = l.save(s)
		s.mu.Unlock()
		s.poke()
		return loopv1.InvalidateWithdrawn
	case s.st.ActiveTurn != "" && firstOf(s.st.TurnInputs) == args.CommandID && s.server != nil:
		s.voices.stop()
		srv, thread, turn := s.server.srv, s.st.ThreadID, s.st.ActiveTurn
		hands := s.st.Hands
		s.mu.Unlock()
		if hands {
			if l.stopHands(ctx, s, handsOwnerStop) != nil {
				return loopv1.InvalidateUnknown
			}
			return loopv1.InvalidateInterrupted
		}
		if err := srv.InterruptTurn(ctx, thread, turn); err != nil {
			return loopv1.InvalidateUnknown
		}
		return loopv1.InvalidateInterrupted
	default:
		s.mu.Unlock()
		return loopv1.InvalidateUnknown
	}
}

// run advances one session until the runtime ends; it is the only writer of the session's turn state.
func (l *AssistantLoops) run(s *loopSession) {
	t := time.NewTicker(loopTick)
	defer t.Stop()
	for {
		l.step(s)
		select {
		case <-l.ctx.Done():
			return
		case <-s.wake:
		case <-t.C:
		}
	}
}

// step does what the session can do now: apply the server's events, expire, re-report, bound the turn, recover, then give.
func (l *AssistantLoops) step(s *loopSession) {
	ctx := l.ctx
	l.applyEvents(s)
	l.settleRecovered(s)
	s.mu.Lock()
	now := l.cfg.Now()
	changed := false
	for _, in := range s.st.Inputs {
		if !in.Given && !in.Check && !loopTerminal(in.Status) && !in.Args.ExpiresAt.IsZero() && now.After(in.Args.ExpiresAt) {
			in.Status, in.Reason = loopv1.StatusUndelivered, "expired"
			changed = true
		}
	}
	unsaved := false
	for _, in := range s.st.Inputs {
		unsaved = unsaved || in.unsaved
	}
	if changed || unsaved {
		if err := l.save(s); err == nil {
			for _, in := range s.st.Inputs {
				in.unsaved = false
			}
		}
	}
	lostEnd := s.st.ActiveTurn != "" && s.refusedTurn == s.st.ActiveTurn && now.Sub(s.refusedAt) > l.cfg.TurnEndWait
	lostTurn := s.st.ActiveTurn
	hands := s.st.Hands
	turnMax := l.cfg.TurnMax
	if hands {
		turnMax = loopv1.HandsTurnMax
	}
	long := s.st.ActiveTurn != "" && s.interrupting != s.st.ActiveTurn && !s.st.TurnStarted.IsZero() && now.Sub(s.st.TurnStarted) > turnMax
	var srv ports.AgentServer
	thread, turn := s.st.ThreadID, s.st.ActiveTurn
	if long && !hands && s.server != nil {
		s.interrupting, srv = turn, s.server.srv
	}
	retryStop := s.handsStopping && s.handsStopReason != loopv1.HandsAccessClosed
	stopReason := s.handsStopReason
	if !s.handsStopping {
		stopReason = loopv1.HandsTurnLimit
		if s.handsUpdate {
			stopReason = loopv1.HandsProgramUpdated
		}
	}
	s.mu.Unlock()
	stopRequired := long && hands || retryStop
	if stopRequired {
		if stopReason == "" {
			stopReason = loopv1.HandsTurnLimit
		}
		if err := l.stopHands(ctx, s, stopReason); err != nil {
			l.cfg.Log.WarnContext(ctx, "computer work not proven stopped", slog.String("session", s.key), slog.Any("error", err))
			return
		}
		l.applyEvents(s)
	}
	if lostEnd && !stopRequired {
		// The server said the turn ended but its end notice never came: the turn is settled as lost.
		l.finishTurn(s, ports.AgentEvent{Kind: ports.AgentTurnCompleted, ThreadID: thread, TurnID: lostTurn, Status: "lost"})
	}
	if srv != nil {
		// A turn past its bound is stopped (review F09); its end comes as an interrupted turn.
		call, cancel := context.WithTimeout(ctx, loopInterruptWait)
		err := srv.InterruptTurn(call, thread, turn)
		cancel()
		if err != nil {
			l.cfg.Log.WarnContext(ctx, "loop turn not interrupted", slog.String("session", s.key), slog.Any("error", err))
			// Asked again at the next step (review F09).
			s.mu.Lock()
			if s.interrupting == turn {
				s.interrupting = ""
			}
			s.mu.Unlock()
		}
	}
	l.prune(s)
	if l.recoverProtected(ctx, s) {
		return
	}
	l.dropUnwanted(s)
	for l.giveNext(ctx, s) {
		l.applyEvents(s)
	}
	// A status the gives or the events of this step changed wakes the protected reports now, not at the next tick.
	s.pokeReports()
	l.closeIdle(s)
	l.removeDropped(ctx, s)
}

// settleRecovered settles the open turn that a restart found (RecoveredLive) once a listing taken after the restart shows no live turn
// unit: the unit of the old process is gone, so the turn ends as a lost turn and its inputs are checked as turnLost checks them. A failed
// listing, or one that still shows a unit, keeps the session waiting. The listing runs without the session lock (IMPL-084 C1).
func (l *AssistantLoops) settleRecovered(s *loopSession) {
	s.mu.Lock()
	recovered := s.st.RecoveredLive
	s.mu.Unlock()
	if !recovered || l.cfg.TurnUnits == nil {
		return
	}
	if units, ok := l.cfg.TurnUnits(); !ok || len(units) != 0 {
		return
	}
	l.clearLoopAttachments(s)
	s.mu.Lock()
	s.st.RecoveredLive = false
	for _, in := range s.st.Inputs {
		if in.Given && !loopTerminal(in.Status) {
			in.Check = true
		}
	}
	s.st.ActiveTurn, s.st.TurnStarted, s.st.TurnInputs, s.st.TurnKind, s.st.TurnVisible, s.st.LastText, s.st.TurnPending = "", time.Time{}, nil, "", false, "", 0
	_ = l.save(s)
	run := s.liveTaken()
	s.mu.Unlock()
	l.liveEnded(run, s.key, "recovered", providerlogins.Outcome{Kind: providerlogins.OutcomeUnknown})
	l.dropSlot(s)
}

// closeIdle closes the server of a session with ServerPerSession once the session has run no turn, holds no open input and has no
// unapplied event for ServerIdle. It runs in the session's own goroutine at the end of a step. The server is closed through its exit
// path: Close ends the process and waits for it, the reader of its events then releases its session tree, and only after that the
// session forgets the server, so its next input starts one that resumes the thread: the server's home keeps the thread. No input is
// marked lost, since none is open. A close that does not end the process leaves the server in use, and the next step asks again.
//
// A protected session waits for ProtectedIdle and until it holds no input at all: prune lets an input go only when its end was reported and every write it made was acknowledged. An
// input that arrives during the close only joins the queue; this goroutine gives it to a new server after the close (IMPL-118).
func (l *AssistantLoops) closeIdle(s *loopSession) {
	now := l.cfg.Now()
	s.mu.Lock()
	if !l.cfg.ServerPerSession && !s.st.Hands || s.handsStopping {
		s.mu.Unlock()
		return
	}
	busy, limit := s.st.ActiveTurn != "" || len(s.events) > 0 || hasOpenInput(s.st.Inputs), l.cfg.ServerIdle
	if s.st.Protected {
		busy, limit = busy || s.st.RecoveredLive || len(s.st.Inputs) > 0, l.cfg.ProtectedIdle
	}
	if busy {
		s.idleSince = now
	}
	srv := s.server
	idle := srv != nil && !busy && limit > 0 && now.Sub(s.idleSince) >= limit
	s.mu.Unlock()
	if !idle {
		return
	}
	l.closeSessionServer(s, srv)
}

// closeSessionServer releases the isolated unit before opening its replacement.
func (l *AssistantLoops) closeSessionServer(s *loopSession, srv *loopServer) {
	var closeErr error
	if srv.hands {
		closeErr = l.closeHandsServer(l.ctx, s, srv)
		if closeErr != nil {
			l.cfg.Log.WarnContext(l.ctx, "computer server not proven stopped", slog.Any("error", closeErr))
			return
		}
	} else {
		closeErr = srv.srv.Close()
	}
	if err := closeErr; err != nil {
		l.cfg.Log.WarnContext(l.ctx, "session loop server not closed", slog.String("session", s.key), slog.Any("error", err))
		select {
		case <-srv.srv.Done():
			// The process is gone and only its clean-up failed: a session that kept it would give its next input to nobody (IMPL-118).
		default:
			return
		}
	}
	if srv.gone != nil {
		<-srv.gone
	}
	l.mu.Lock()
	l.launched = slices.DeleteFunc(l.launched, func(other *loopServer) bool { return other == srv })
	l.mu.Unlock()
	s.mu.Lock()
	if s.server == srv {
		s.server = nil
	}
	s.mu.Unlock()
}

// hasOpenInput reports whether an input of a session is not settled yet.
func hasOpenInput(inputs map[string]*loopInput) bool {
	for _, in := range inputs {
		if !loopTerminal(in.Status) {
			return true
		}
	}
	return false
}

func (s *loopSession) pokeReports() {
	select {
	case s.reportWake <- struct{}{}:
	default:
	}
}

// reportAll sends every status Orchestrator has not confirmed: a new status at once, a repeat of an unconfirmed one at most every
// loopReportEvery (review F14).
func (l *AssistantLoops) reportAll(s *loopSession) {
	s.mu.Lock()
	now := l.cfg.Now()
	var ids []string
	for id, in := range s.st.Inputs {
		key := id + "|" + in.Status + "|" + in.TurnID
		if !in.unsaved && in.unreported() && now.Sub(s.tried[key]) >= loopReportEvery {
			s.tried[key] = now
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	slices.Sort(ids)
	for _, id := range ids {
		l.report(s, id)
	}
}

// runProtectedReports owns protected transport replay separately from processing the next input.
func (l *AssistantLoops) runProtectedReports(s *loopSession) {
	tick := time.NewTicker(loopReportEvery)
	defer tick.Stop()
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-s.reportWake:
		case <-tick.C:
		}
		l.replayWrites(l.ctx, s)
		l.reportAll(s)
	}
}

// prune drops finished inputs that were reported and old done marks.
func (l *AssistantLoops) prune(s *loopSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, changed := l.cfg.Now(), false
	for id, in := range s.st.Inputs {
		if s.prunable(in) {
			delete(s.st.Inputs, id)
			for key := range s.tried {
				if strings.HasPrefix(key, id+"|") {
					delete(s.tried, key)
				}
			}
			s.st.Done[id] = now
			changed = true
		}
	}
	// An input already in the inbox may wait for a slot across the cleanup boundary.
	for id, at := range s.st.Done {
		if now.Sub(at) > loopDoneKeep && !s.needsPrior(id) {
			delete(s.st.Done, id)
			changed = true
		}
	}
	if changed {
		_ = l.save(s)
	}
}

func (s *loopSession) needsPrior(id string) bool {
	for _, in := range s.st.Inputs {
		if in.Status == loopv1.StatusQueued && in.Args.PriorCommandID == id {
			return true
		}
	}
	return false
}

// later holds back an input whose attempt could not start. What failed a moment ago fails again, a released slot wakes this very session, and
// each attempt can cost a small computer a copy of the CLI. The pause grows to a quarter of a minute; the deadline of the input still holds.
func (l *AssistantLoops) later(s *loopSession, in *loopInput) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in.nextTry = l.cfg.Now().Add(min(time.Second<<min(in.failures, 4), 15*time.Second))
	in.failures++
}

// giveNext gives the next input of the session to its thread; it reports whether it gave one.
func (l *AssistantLoops) giveNext(ctx context.Context, s *loopSession) bool {
	s.mu.Lock()
	now := l.cfg.Now()
	if s.st.RecoveredLive || s.handsStopping || s.st.HandsStop != "" {
		// The turn a restart found may still run its unit: nothing starts in this session until settleRecovered sees no live unit.
		s.mu.Unlock()
		return false
	}
	in, note := s.next()
	if in == nil {
		waiting := s.firstQueued()
		if waiting != nil && !waiting.priorRetired && waiting.Args.PriorCommandID != "" && !s.priorSettled(waiting) && s.st.Inputs[waiting.Args.PriorCommandID] == nil && !now.Before(waiting.nextPriorCheck) {
			waiting.nextPriorCheck = now.Add(loopReportEvery)
			args := waiting.Args
			s.mu.Unlock()
			return l.recheckPrior(ctx, s, waiting, args)
		}
		s.mu.Unlock()
		return false
	}
	args := in.Args
	epoch := s.handsEpoch
	if args.Manifest.Hands && !l.handsAvailable() {
		s.mu.Unlock()
		return l.writeFailure(s, in, loopWriteRefused{reason: loopv1.FallbackHostCapabilityMissing})
	}
	if now.Before(in.nextTry) {
		s.mu.Unlock()
		return false
	}
	if !args.ExpiresAt.IsZero() && now.After(args.ExpiresAt) {
		// The deadline is checked again right before a send, also after a recovery took the given mark back (review F06).
		in.Status, in.Reason = loopv1.StatusUndelivered, "expired"
		_ = l.save(s)
		s.mu.Unlock()
		return true
	}
	// A thread of another executor is never resumed by this one, whatever the digest says (review F1B-09).
	running := s.st.ActiveTurn != ""
	if !running {
		l.takeBack(s, args)
	}
	fresh := args.Manifest.GenerateImages || loopThreadFresh(s.st, args)
	background := args.Input.Kind == loopv1.KindAssignment || args.Input.Kind == loopv1.KindCommission ||
		loopv1.IsAssignmentBackground(args.Input.Kind) || loopv1.IsAssignmentBackground(s.st.TurnKind)
	afterReaction := s.st.TurnKind == loopv1.KindReaction && args.Input.Kind == loopv1.KindMessage
	// The idle turn of a group burst runs under its own member's right: it waits for a running turn rather than joining it (D-200 item 5).
	burst := args.Input.Kind == loopv1.KindReaction && args.Input.SteerTurnID == "" && args.Manifest.ToolProfile == loopv1.ToolProfileGroupText
	if running && (wire.APIExecutor(args.Manifest.Executor) || fresh || background || afterReaction || burst || len(s.st.TurnInputs) >= loopTurnInputs || s.refusedTurn == s.st.ActiveTurn) {
		// It waits for the running turn: an input for another manifest never joins the old thread, a plan's run gets a turn of its
		// own so its tools follow its kind (review F24), and a turn names at most loopTurnInputs inputs (F16).
		s.mu.Unlock()
		return false
	}
	if !running && !l.takeSlot(s) {
		s.mu.Unlock()
		return false
	}
	// Includes earlier attempts and time waiting for a slot. The remaining
	// durations describe only this attempt, without changing delivery state.
	waitMS := max(0, now.Sub(in.Taken).Milliseconds())
	s.mu.Unlock()
	setupStart := time.Now()
	var setup loopSetup
	if !running && args.Input.TelegramScope == "" {
		l.mu.Lock()
		local := l.skills
		l.mu.Unlock()
		if local != nil {
			local.refresh(ctx, true)
			if args.Manifest.Hands {
				setup.local = local
				setup.skills, _ = local.Visible()
				setup.skillDigest = skillSetDigest(setup.skills)
			}
		}
	}
	rebound, err := l.chooseLive(s, args.Manifest.Executor, fresh)
	loginDuration := time.Since(setupStart)
	if rebound {
		// The thread's login is limited, signed out or gone: the conversation goes on in a new thread on the next login, with its bootstrap.
		fresh = true
	}
	var srv *loopServer
	if err == nil {
		srv, err = l.serverForProfile(ctx, s, args.Manifest.Executor, false, &setup, args.Manifest.Hands)
	}
	if args.Manifest.Hands && l.waitsForHands(s, in, err) {
		l.liveRelease(s)
		l.dropSlot(s)
		return false
	}
	if errors.Is(err, ErrHandsUnavailable) || errors.Is(err, ErrHandsChecking) {
		l.liveRelease(s)
		l.dropSlot(s)
		return l.writeFailure(s, in, loopWriteRefused{reason: loopv1.FallbackHostCapabilityMissing})
	}
	if errors.Is(err, errNoLiveLogin) {
		l.liveRelease(s)
		l.dropSlot(s)
		l.endWithoutLogin(s, args.Input.CommandID)
		return true
	}
	if err != nil {
		l.later(s, in)
		l.liveRelease(s)
		l.dropSlot(s)
		l.cfg.Log.WarnContext(ctx, "loop server unavailable", slog.String("session", s.key), slog.Any("error", err))
		return false
	}
	s.mu.Lock()
	before := s.st.ThreadID
	principal := s.principal
	s.mu.Unlock()
	callCtx := ctx
	var cancel context.CancelFunc
	wall := time.Now()
	callCtx, cancel = context.WithDeadline(ctx, wall.Add(args.ExpiresAt.Sub(wall)))
	defer cancel()
	if guarded, ok := srv.srv.(interface{ SupportsProtectedWrites() bool }); !ok || !guarded.SupportsProtectedWrites() {
		l.dropSlot(s)
		return l.writeFailure(s, in, loopWriteRefused{loopWriteBarrierUnavailable})
	}
	callCtx = l.writeContext(callCtx, s, in)
	l.mu.Lock()
	loaded := srv.loaded[before]
	taken := len(srv.loaded) > 0 && (fresh || !loaded)
	l.mu.Unlock()
	// One login-bound Claude unit runs exactly one CLI thread. Another thread, a new one or the one of the talk that was set aside, needs a
	// new attempt folder and a freshly checked login.
	if !running && srv.versions != nil {
		current, versionErr := srv.versions.Version(ctx, principal)
		if versionErr != nil || current != srv.loginVersion || taken {
			l.closeSessionServer(s, srv)
			l.dropSlot(s)
			return false
		}
	}
	// A new process goes on in the kept thread when nothing it rests on changed (D-227 item 1); otherwise the thread starts anew.
	resume := !fresh && !loaded && !running && l.resumable(ctx, s, args.Manifest.Executor)
	fresh = fresh || !loaded && !resume
	if fresh && !args.Manifest.GenerateImages && args.MaxInputBytes > 0 &&
		int64(len(joinInput(note, strings.TrimSpace(strings.TrimPrefix(args.Input.Bootstrap, loopNewThreadMark)), args.Input.CatchUp, args.Input.Text))+len(args.Manifest.SystemPrompt)) > args.MaxInputBytes {
		s.mu.Lock()
		in.Status, in.Reason = loopv1.StatusUndelivered, loopInputTooLarge
		_ = l.save(s)
		s.mu.Unlock()
		l.dropSlot(s)
		return true
	}
	if l.frozenTurnEnded(s, in, args.Input.SteerTurnID) {
		// No thread is opened for a group reaction whose turn is gone (IMPL-083 phase 5 M03).
		return true
	}
	// confirm runs the basis check of this input once: a second call returns the answer of the first, so an input whose thread is opened
	// in threadFor is not checked twice.
	setupDuration := time.Since(setupStart)
	var basisDuration time.Duration
	checked := false
	confirm := func() error {
		if checked {
			return nil
		}
		checked = true
		start := time.Now()
		proceed, more := l.confirmBasis(ctx, s, in, args)
		basisDuration = time.Since(start)
		if !proceed {
			return basisWithdrawn{more: more}
		}
		return nil
	}
	// A fresh thread is opened by a protected write, which marks the input given (loops_writes.go): the basis is confirmed before that
	// write, so a failed check leaves the input queued and no thread started (IMPL-084 phase 1b-A, F11). The load of a kept thread is one too.
	if fresh || resume {
		if err := confirm(); err != nil {
			return basisMore(err)
		}
	}
	// Count an authority check made inside threadFor once, apart from thread setup.
	basisBeforeThread := basisDuration
	threadStart := time.Now()
	thread, text, err := l.threadFor(callCtx, s, srv, args, fresh, confirm, &setup)
	if err != nil && resume && resumeFailed(callCtx, err) {
		// The same input opens a new thread at the next step of this loop: the person sees only the answer.
		l.abandonResume(s, srv, in, err)
		return true
	}
	if err == nil {
		err = l.awaitWriteCompletion(callCtx, s, in)
	}
	threadDuration := time.Since(threadStart) - (basisDuration - basisBeforeThread)
	if err != nil {
		if fresh && srv.versions != nil && !running {
			// A refused dispatch can leave a permanent absence marker for
			// this unit. Even a retry before the first write needs a new id.
			l.closeSessionServer(s, srv)
		}
		if errors.As(err, new(basisWithdrawn)) {
			return basisMore(err)
		}
		l.liveRelease(s)
		l.dropSlot(s)
		if errors.Is(err, ports.ErrNativeImageUnavailable) {
			s.mu.Lock()
			in.Status, in.Reason = loopv1.StatusUndelivered, loopv1.UndeliveredImageUnavailable
			_ = l.save(s)
			s.mu.Unlock()
			return true
		}
		if l.writeFailure(s, in, err) {
			return true
		}
		s.mu.Lock()
		given := in.Given
		s.mu.Unlock()
		if given {
			l.lost(s, args.Input.CommandID, err)
			return false
		}
		l.later(s, in)
		l.cfg.Log.WarnContext(ctx, "loop thread unavailable", slog.String("session", s.key), slog.Any("error", err))
		return false
	}
	if note != "" && !args.Manifest.GenerateImages {
		text = joinInput(note, text)
	}
	id := args.Input.CommandID
	budget := max(0, args.MaxInputBytes) - int64(len(text))
	s.mu.Lock()
	opened := thread == before && s.st.Opened
	s.mu.Unlock()
	if !opened && args.Manifest.GenerateImages {
		budget -= int64(len(loopNativeImageInstructions))
	} else if !opened {
		// The opening request of a thread carries its system prompt too, until an input was sent into it (review rounds 4 and 7, F1B-23).
		budget -= int64(len(args.Manifest.SystemPrompt))
	}
	if args.MaxInputBytes > 0 && budget < 0 {
		// The input with the opening prompt of its thread is past the signed bound itself (review round 6, F1B-23): it never reaches
		// the CLI; Messenger ends the task as undelivered and releases its reservation.
		s.mu.Lock()
		in.Status, in.Reason = loopv1.StatusUndelivered, loopInputTooLarge
		_ = l.save(s)
		s.mu.Unlock()
		l.dropSlot(s)
		return true
	}
	files := args.Input.Attachments
	if args.Manifest.GenerateImages {
		files = nil
	}
	spent := args.MaxInputBytes > 0 && budget <= 0
	if spent {
		// A positive bound already spent by the input itself leaves no room for a single file line (review round 5, F1B-23); a zero
		// bound keeps the status lines only, as before.
		files = slices.DeleteFunc(slices.Clone(files), func(f loopv1.Attachment) bool { return f.Kind != "audio" })
	}
	images, audio, attachments, dir := l.prepareLoopAttachments(ctx, s.key, files, budget)
	if spent {
		attachments = ""
	}
	defer func() { l.removeLoopAttachmentDir(dir) }()
	if !fresh {
		// An existing thread is loaded without a protected write, so the input's basis is confirmed right before it is marked given
		// (unless threadFor confirmed it already when it had to open a thread).
		if err := confirm(); err != nil {
			return basisMore(err)
		}
	}
	s.mu.Lock()
	if in.Status != loopv1.StatusQueued || in.Check || s.handsEpoch != epoch || s.handsStopping {
		s.mu.Unlock()
		l.dropSlot(s)
		return true
	}
	if !args.ExpiresAt.IsZero() && !l.cfg.Now().Before(args.ExpiresAt) {
		// The deadline holds at the send itself, after the server and the thread were made ready (review F06).
		in.Status, in.Reason = loopv1.StatusUndelivered, "expired"
		_ = l.save(s)
		s.mu.Unlock()
		l.dropSlot(s)
		return true
	}
	previousGiven, previousThread := in.Given, in.ThreadID
	previousContext, previousForeignTurn, previousService := in.ForeignContext, s.st.ForeignTurn, s.st.ForeignServiceID
	in.Given, in.ThreadID = true, thread
	here := foreignInputHere(args.Input)
	in.ForeignContext = !args.Manifest.GenerateImages && (here || args.Input.Foreign && (fresh || strings.TrimSpace(args.Input.CatchUp) != ""))
	if s.st.ActiveTurn != "" && privateInput(args.Input) {
		s.markPrivateRead(s.st.ActiveTurn)
	}
	if in.ForeignContext && s.st.ActiveTurn != "" {
		s.st.ForeignTurn, s.st.ForeignServiceID = s.st.ActiveTurn, ""
	}
	if args.Input.Foreign || here {
		s.st.OwnWordsThread = ""
	}
	if here && args.Manifest.Hands {
		s.pauseHandsForRead()
	}
	s.st.OwnerCard = s.st.OwnerCard || args.Input.Card != nil
	if err := l.save(s); err != nil {
		// The given mark is not on disk: nothing is sent (review F05).
		in.Given, in.ThreadID = previousGiven, previousThread
		in.ForeignContext, s.st.ForeignTurn, s.st.ForeignServiceID = previousContext, previousForeignTurn, previousService
		s.mu.Unlock()
		l.later(s, in)
		l.dropSlot(s)
		return false
	}
	if !args.ExpiresAt.IsZero() && !l.cfg.Now().Before(args.ExpiresAt) {
		// The write itself may cross the deadline: the input is not sent then (review F06, round 3).
		in.Given, in.Status, in.Reason = false, loopv1.StatusUndelivered, "expired"
		_ = l.save(s)
		s.mu.Unlock()
		l.dropSlot(s)
		return true
	}
	expected := s.st.ActiveTurn
	if frozen := args.Input.SteerTurnID; frozen != "" && (expected != frozen || args.Input.SteerThreadID != "" && args.Input.SteerThreadID != thread ||
		args.Input.SteerFirstOfTurn != "" && args.Input.SteerFirstOfTurn != firstOf(s.st.TurnInputs) ||
		args.Input.SteerFirstOfTurn == "" && args.Manifest.ToolProfile == loopv1.ToolProfileGroupText) {
		// A group reaction steers the turn it froze only, in the thread it froze it in; it never starts a turn of its own (IMPL-083 phase 5 M03,
		// R2-M-06), and only a turn that began with the input it froze (IMPL-083 phase 5 R4-M-05); a group reaction that names no first input of
		// its turn is refused the same way, as the wire refuses it (FIN-MSG-08).
		in.Given, in.Status, in.Reason = false, loopv1.StatusUndelivered, loopv1.UndeliveredTurnEnded
		_ = l.save(s)
		s.mu.Unlock()
		l.dropSlot(s)
		return true
	}
	if args.Manifest.Hands && handsWord(args.Input) != "" {
		in.handsSteer = expected
	}
	s.mu.Unlock()
	input := ports.TurnInput{ClientMessageID: id, Text: joinInput(text, attachments), Images: images, Audio: audio, ImagePrompt: args.Input.ImagePrompt, Model: args.Manifest.Model, Effort: args.Manifest.Effort}
	if expected != "" {
		turn, err := srv.srv.SteerTurn(callCtx, thread, expected, input)
		if dir != "" && !errors.Is(err, ports.ErrNoActiveTurn) {
			s.attachmentDirs = append(s.attachmentDirs, dir)
			dir = ""
		}
		if err == nil {
			s.mu.Lock()
			in.Status, in.TurnID, in.First = loopv1.StatusSteered, turn, firstOf(s.st.TurnInputs)
			s.st.Opened = true
			in.Stages.DeliveredMS = l.sinceTaken(in)
			s.st.TurnInputs = append(s.st.TurnInputs, id)
			s.st.LastSeq = max(s.st.LastSeq, args.Input.Seq)
			_ = l.save(s)
			s.mu.Unlock()
			return true
		}
		if errors.Is(err, ports.ErrSteerUnsupported) {
			l.unGive(s, id)
			return false
		}
		if !errors.Is(err, ports.ErrNoActiveTurn) {
			if l.writeFailure(s, in, err) {
				return true
			}
			l.lost(s, id, err)
			return false
		}
		if args.Input.SteerTurnID != "" {
			// The frozen turn of a group reaction ended before the steer: the reaction ends undelivered and starts no turn (IMPL-083 phase 5 M03).
			s.mu.Lock()
			in.Given, in.Status, in.Reason = false, loopv1.StatusUndelivered, loopv1.UndeliveredTurnEnded
			_ = l.save(s)
			s.mu.Unlock()
			l.dropSlot(s)
			return true
		}
		// The turn ended before the steer: its end is awaited (applied from the queue), then the input starts a turn of its own.
		l.unGive(s, id)
		s.mu.Lock()
		s.refusedTurn, s.refusedAt = expected, l.cfg.Now()
		s.stopTurnVariable(expected)
		s.mu.Unlock()
		return false
	}
	if args.OwnKey {
		key, ok := l.sdkTurnKey(callCtx, args)
		if !ok {
			l.liveRelease(s)
			l.dropSlot(s)
			return l.writeFailure(s, in, loopWriteRefused{reason: "own_key_unavailable"})
		}
		input.ProviderAPIKey = key
	}
	s.mu.Lock()
	writes := len(in.Writes)
	s.mu.Unlock()
	turnStart := time.Now()
	turn, err := srv.srv.StartTurn(callCtx, thread, input)
	turnDuration := time.Since(turnStart)
	input.ProviderAPIKey = ""
	s.mu.Lock()
	written := len(in.Writes) != writes
	s.mu.Unlock()
	if !fresh && thread == before && errors.Is(err, ports.ErrThreadNotFound) && (!written || l.sendAgain(s, in)) {
		// The program has no such conversation any more and refused the message for it, so no turn began: the same input opens a new thread at
		// the next step of this loop.
		l.abandonResume(s, srv, in, err)
		return true
	}
	if !fresh && srv.versions != nil && errors.Is(err, ports.ErrNotStarted) {
		l.unGive(s, id)
		l.closeSessionServer(s, srv)
		l.dropSlot(s)
		return false
	}
	if dir != "" {
		s.attachmentDirs = append(s.attachmentDirs, dir)
		dir = ""
	}
	if err != nil {
		l.liveRelease(s)
		l.dropSlot(s)
		if l.writeFailure(s, in, err) {
			return true
		}
		l.lost(s, id, err)
		return false
	}
	s.mu.Lock()
	l.liveBegin(s, args.Manifest.Executor)
	s.st.ActiveTurn, s.st.TurnStarted, s.st.TurnInputs, s.st.TurnKind, s.st.TurnVisible, s.st.LastText = turn, l.cfg.Now(), []string{id}, args.Input.Kind, false, ""
	s.st.TurnPending = 0
	s.st.TurnHands, s.st.HandsRefused, s.handsEnding = false, "", ""
	s.st.HandsWord, s.st.HandsWhy = "", ""
	if args.Manifest.Hands {
		s.st.HandsWord = handsWord(args.Input)
	}
	if args.Manifest.Hands && here {
		s.st.HandsWhy = loopv1.HandsForeignText
	} else if s.st.HandsWord == "" {
		s.st.HandsWhy = loopv1.HandsNotAsked
	}
	s.st.HandsOpen = args.Manifest.Hands && s.st.HandsWord != "" && l.cfg.Devices.Allowed(s.st.ConversationID)
	s.st.HandsCut = false
	if args.Manifest.Hands && epoch != s.handsEpoch {
		s.st.HandsWord, s.st.HandsOpen = "", false
		s.st.HandsStop = s.handsStopReason
		if s.st.HandsStop == "" {
			s.st.HandsStop = handsOwnerStop
		}
		s.events = append(s.events, loopEvent{Kind: ports.AgentTurnCompleted, ThreadID: thread, TurnID: turn, Status: "interrupted"})
	}
	if privateInput(args.Input) {
		s.markPrivateRead(turn)
	}
	if in.ForeignContext {
		s.st.ForeignTurn, s.st.ForeignServiceID = turn, ""
	}
	s.turnUsage, s.seen = s.usage, map[string]bool{}
	s.outputSeen = false
	in.Status, in.TurnID, in.First = loopv1.StatusDelivered, turn, id
	s.st.Opened = true
	in.Stages.DeliveredMS = l.sinceTaken(in)
	s.st.LastSeq = max(s.st.LastSeq, args.Input.Seq)
	stage := l.loopStage("started", id, in)
	stage.Attrs = []slog.Attr{
		slog.Bool("new_thread", thread != before || fresh),
		slog.Bool("resumed_thread", resume),
		slog.Bool("server_reused", setup.reused),
		slog.Int64("host_wait_ms", waitMS),
		slog.Int64("login_select_ms", loginDuration.Milliseconds()),
		slog.Int64("server_spec_ms", setup.spec.Milliseconds()),
		slog.Int64("server_launch_ms", setup.launch.Milliseconds()),
		slog.Int64("thread_dir_ms", setup.directory.Milliseconds()),
		slog.Int64("thread_open_ms", setup.open.Milliseconds()),
		slog.Int64("server_setup_ms", setupDuration.Milliseconds()),
		slog.Int64("basis_check_ms", basisDuration.Milliseconds()),
		slog.Int64("thread_setup_ms", threadDuration.Milliseconds()),
		slog.Int64("turn_start_ms", turnDuration.Milliseconds()),
	}
	saveErr := l.save(s)
	if saveErr != nil && srv.hands {
		markHandsStop(s, handsOwnerStop)
	}
	s.mu.Unlock()
	// A local SDK can reply before the first tool call has a durable turn to
	// bind to. Release its queue only after the active turn is on disk.
	if saveErr != nil && srv.hands {
		_ = l.stopHands(ctx, s, handsOwnerStop)
		return true
	}
	if ack, ok := srv.srv.(interface{ AcknowledgeTurn(string, string) error }); ok {
		if saveErr != nil || ack.AcknowledgeTurn(thread, turn) != nil {
			_ = srv.srv.InterruptTurn(ctx, thread, turn)
			_ = srv.srv.Close()
			return true
		}
	}
	l.reportStage(ctx, stage)
	return true
}

func (s *loopSession) firstQueued() *loopInput {
	var best *loopInput
	for _, in := range s.st.Inputs {
		if in.Given || in.Check || in.unsaved || in.Status != loopv1.StatusQueued {
			continue
		}
		if best == nil || in.Args.Input.Seq < best.Args.Input.Seq || in.Args.Input.Seq == best.Args.Input.Seq && in.Args.Input.CommandID < best.Args.Input.CommandID {
			best = in
		}
	}
	return best
}

// next is the next input to give, in order of seq, with the note it carries when it crosses the order. Every input carries the strict
// order (IMPL-084 phase 4-ORD): an input waits while its prior input is open, and a gap of seq is not waited for here, since the Orchestrator
// hands the inputs out in order and closes the gap there; a late lower seq says so. Caller holds s.mu.
func (s *loopSession) next() (in *loopInput, note string) {
	best := s.firstQueued()
	if best == nil {
		return nil, ""
	}
	seq := best.Args.Input.Seq
	if s.st.ActiveTurn != "" && best.Args.StrictOrder {
		// The server can retire a predecessor after its report deadline. A still-live local turn
		// with an uncertain earlier input nevertheless has to finish before accepting its successor.
		for _, p := range s.st.Inputs {
			if p.Args.Input.Seq < seq && (p.Check || p.Status == loopv1.StatusOutcomeUnknown && (p.TurnID == "" || p.TurnID == s.st.ActiveTurn)) {
				return nil, ""
			}
		}
	}
	if !s.priorSettled(best) {
		// No later input passes the one that is still open (IMPL-083 phase 5 R3-03).
		return nil, ""
	}
	switch {
	case seq <= 0:
		return best, ""
	case seq > s.st.LastSeq+1:
		return best, loopNoteGap
	case seq <= s.st.LastSeq:
		return best, loopNoteLate
	}
	return best, ""
}

// frozenTurnEnded ends a group reaction undelivered when its session no longer works in the turn the reaction froze (IMPL-083 phase 5 M03),
// and reports whether it did. An input without a frozen turn is not touched.
func (l *AssistantLoops) frozenTurnEnded(s *loopSession, in *loopInput, frozen string) bool {
	if frozen == "" {
		return false
	}
	s.mu.Lock()
	if s.st.ActiveTurn == frozen || in.Status != loopv1.StatusQueued || in.Given {
		s.mu.Unlock()
		return false
	}
	in.Status, in.Reason = loopv1.StatusUndelivered, loopv1.UndeliveredTurnEnded
	_ = l.save(s)
	s.mu.Unlock()
	l.dropSlot(s)
	return true
}

// prunable reports whether a finished input may leave the session for a done mark: its end was reported and every write it made was
// acknowledged. An input of an unknown outcome stays while the session works in a turn, as the CLI may still hold it: a done mark would
// settle a strict input that waits for it before the turn ends (IMPL-083 phase 5 R2-ORCH-13). Caller holds s.mu.
func (s *loopSession) prunable(in *loopInput) bool {
	if !loopTerminal(in.Status) || in.Reported != in.Status || slices.ContainsFunc(in.Writes, func(w loopWrite) bool { return !w.Acked }) {
		return false
	}
	return in.Status != loopv1.StatusOutcomeUnknown || s.st.ActiveTurn == ""
}

// priorSettled reports whether the input a strict input waits for has reached the agent, has ended, or is not open any more. An input
// this host does not hold and has not finished keeps the strict input waiting, and an unknown outcome counts only outside the turn of
// the session (IMPL-083 phase 5 F11). Caller holds s.mu.
func (s *loopSession) priorSettled(in *loopInput) bool {
	prior := in.Args.PriorCommandID
	if prior == "" {
		return true
	}
	if _, done := s.st.Done[prior]; done {
		return true
	}
	p := s.st.Inputs[prior]
	switch {
	case p == nil:
		return in.priorRetired
	case p.Status == loopv1.StatusOutcomeUnknown:
		// The CLI may still hold an input of an unknown outcome while the turn runs, so the turn must end first.
		return s.st.ActiveTurn == ""
	default:
		return loopTerminal(p.Status) || (p.Given && !p.Check)
	}
}

// lost handles a send whose arrival is not known: the input stays given and is checked once the turn ends or the server is back.
func (l *AssistantLoops) lost(s *loopSession, id string, err error) {
	l.cfg.Log.WarnContext(l.ctx, "loop input not confirmed", slog.String("session", s.key), slog.String("command", id), slog.Any("error", err))
	s.mu.Lock()
	if in := s.st.Inputs[id]; in != nil {
		in.Check = true
	}
	_ = l.save(s)
	s.mu.Unlock()
}

// unGive returns an input that was marked given but never arrived.
func (l *AssistantLoops) unGive(s *loopSession, id string) {
	s.mu.Lock()
	if in := s.st.Inputs[id]; in != nil {
		in.Given = false
	}
	_ = l.save(s)
	s.mu.Unlock()
}

func (l *AssistantLoops) sinceTaken(in *loopInput) int64 {
	return max(1, l.cfg.Now().Sub(in.Taken).Milliseconds())
}

func firstOf(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

// takeSlot reserves one running turn of the host for s. Caller holds s.mu.
func (l *AssistantLoops) takeSlot(s *loopSession) bool {
	if s.holdsSlot {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active >= l.cfg.MaxActive {
		return false
	}
	l.active++
	s.holdsSlot = true
	if l.keepAwake != nil {
		s.letSleep = l.keepAwake()
	}
	return true
}

// dropSlot releases the slot of s when it holds one and no turn runs, and wakes the sessions that wait for one.
func (l *AssistantLoops) dropSlot(s *loopSession) {
	s.mu.Lock()
	release := s.holdsSlot && s.st.ActiveTurn == ""
	if release {
		s.holdsSlot = false
		if s.letSleep != nil {
			s.letSleep()
			s.letSleep = nil
		}
	}
	s.mu.Unlock()
	if release {
		l.mu.Lock()
		l.active--
		unused := s.holdServer(nil)
		l.mu.Unlock()
		l.closeUnused(s, unused)
		l.pokeAll()
	}
}

// holdServer counts the turn of the slot of s on srv from the moment srv is handed to it, until another server or dropSlot. It returns the server
// this leaves without a use when that one has retired; the caller ends it with closeUnused. The caller holds the mu of the loops, under which a
// server also leaves the pool.
func (s *loopSession) holdServer(srv *loopServer) (unused *loopServer) {
	if s.slotOn == srv {
		return nil
	}
	if s.slotOn != nil {
		unused = s.slotOn.endUse()
	}
	if srv != nil {
		srv.users++
	}
	s.slotOn = srv
	return unused
}

// endUse ends one use of the server and returns it when it has retired and nobody uses it any more. The caller holds the mu of the loops.
func (srv *loopServer) endUse() *loopServer {
	srv.users--
	if srv.retired && srv.users == 0 {
		return srv
	}
	return nil
}

// closeUnused ends a retired program after its last use; srv is nil when there is none.
func (l *AssistantLoops) closeUnused(s *loopSession, srv *loopServer) {
	if srv != nil {
		l.closeSessionServer(s, srv)
	}
}

// loopSetup measures a single attempt. It never lives in the session journal.
type loopSetup struct {
	local                         *LocalSkills
	skills                        []localSkill
	skillDigest                   string
	reused                        bool
	spec, launch, directory, open time.Duration
}

// serverForLogin returns the server with the choice of whose login it serves: the login the session chose for its next input, or with
// fromState the login the state's thread runs on, which is how the history of a thread is read after a restart (IMPL-084 D-192 §8). A
// conversation of the default login, and any state kept before the logins, keeps the key and the paths it had. The server is in use from here on: by
// the slot of s until dropSlot, or with fromState by the caller, who ends the use.
func (l *AssistantLoops) serverForLogin(ctx context.Context, s *loopSession, executor string, fromState bool, setup *loopSetup) (*loopServer, error) {
	s.mu.Lock()
	hands := s.st.Hands
	s.mu.Unlock()
	return l.serverForProfile(ctx, s, executor, fromState, setup, hands)
}

// serverForProfile chooses a server for the profile of the current handout.
func (l *AssistantLoops) serverForProfile(ctx context.Context, s *loopSession, executor string, fromState bool, setup *loopSetup, hands bool) (*loopServer, error) {
	if hands {
		s.handsLaunchMu.Lock()
		defer s.handsLaunchMu.Unlock()
	}
	s.mu.Lock()
	principal, epoch, stopped := s.principal, s.handsEpoch, s.handsStopping
	betweenTurns := !fromState && s.st.ActiveTurn == ""
	s.mu.Unlock()
	if stopped && hands {
		return nil, ports.ErrNotStarted
	}
	b, err := l.backend(executor)
	if err != nil {
		return nil, err
	}
	login, own, err := l.serverLogin(s, executor, fromState)
	if err != nil {
		return nil, err
	}
	key := serverKeyOf(executorOf(executor)+"\x00"+principal, login, own)
	if hands {
		if !l.handsAvailable() {
			return nil, ErrHandsUnavailable
		}
		key += "\x00hands\x00" + s.key
	}
	// An SDK server holds the in-memory history and active turn of one conversation.
	if l.cfg.ServerPerSession || wire.APIExecutor(executor) {
		key += "\x00" + s.key
	}
	var launching chan struct{}
	defer func() {
		if launching != nil {
			l.mu.Lock()
			delete(l.starting, key)
			l.mu.Unlock()
			close(launching)
		}
	}()
	for {
		l.mu.Lock()
		srv, ok := l.servers[key]
		if ok && hands && betweenTurns && srv.skillDigest != setup.skillDigest {
			l.mu.Unlock()
			l.closeSessionServer(s, srv)
			l.mu.Lock()
			stillOpen := l.servers[key] == srv
			l.mu.Unlock()
			if stillOpen {
				return nil, ErrHandsUnavailable
			}
			continue
		}
		if on := s.slotOn; on != nil && on.retired && on.key == key && !fromState {
			// A turn that runs keeps the program it began on.
			srv, ok = on, true
		}
		if ok {
			var unused *loopServer
			if fromState {
				srv.users++
			} else {
				unused = s.holdServer(srv)
			}
			l.mu.Unlock()
			l.closeUnused(s, unused)
			setup.reused = true
			s.mu.Lock()
			s.server = srv
			s.idleSince = l.cfg.Now()
			s.mu.Unlock()
			return srv, nil
		}
		wait, busy := l.starting[key]
		if !busy {
			// One launch per executor and principal at a time (review F1B-08): the others wait for it instead of racing it.
			launching = make(chan struct{})
			l.starting[key] = launching
			l.mu.Unlock()
			break
		}
		l.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var version string
	if b.Versions != nil {
		version, err = b.Versions.Version(ctx, principal)
		if err != nil || version == "" {
			return nil, errors.New("assistant login version unavailable")
		}
	}
	specStart := time.Now()
	var spec ports.AgentServerSpec
	var release func() error
	switch {
	case hands:
		spec, release, err = l.cfg.HandsServer(ctx, executorOf(executor), principal, login, own)
		spec.SkillRoots = nil
		if err == nil && setup.local != nil && len(setup.skills) > 0 {
			root, projectErr := setup.local.projectSkills(ctx, l.cfg.Root, executorOf(executor), setup.skills)
			if projectErr != nil {
				setup.skillDigest = ""
				l.cfg.Log.WarnContext(ctx, "starting the conversation without local skills")
			} else {
				spec.SkillRoots = []string{root}
				release = releaseSkills(root, release)
			}
		}
	case own:
		spec, release, err = l.loginServer(ctx, principal, login)
	default:
		spec, release, err = l.serverSpec(ctx, b, executor, principal, s.key)
	}
	if err != nil {
		return nil, fmt.Errorf("loop server spec: %w", err)
	}
	setup.spec = time.Since(specStart)
	spec.ToolCalls = l.toolCall
	srv := &loopServer{
		hands: hands, skillDigest: setup.skillDigest, executor: executorOf(executor), binaryDigest: spec.Executable.Digest,
		versions: b.Versions, loginVersion: version, key: key, release: release, loaded: map[string]bool{}, gone: make(chan struct{}),
	}
	if hands {
		srv.handsSession = s
		spec.NativeCalls = func(ctx context.Context, call ports.NativeCall) ports.NativeVerdict {
			return l.nativeCall(ctx, srv, call)
		}
	}
	launchStart := time.Now()
	started, err := b.Launcher.Launch(ctx, spec)
	setup.launch = time.Since(launchStart)
	if err != nil {
		if release != nil {
			_ = release()
		}
		return nil, fmt.Errorf("loop server: %w", err)
	}
	srv.srv = started
	if hands {
		s.mu.Lock()
		s.handsServers = append(s.handsServers, srv)
		stale := s.handsStopping || s.handsEpoch != epoch
		s.mu.Unlock()
		if stale {
			_ = l.closeHandsServer(ctx, s, srv)
			if release != nil {
				_ = release()
			}
			return nil, ports.ErrNotStarted
		}
	}
	l.mu.Lock()
	l.launched = append(l.launched, srv)
	other, taken := l.servers[key]
	if !taken {
		l.servers[key], other = srv, srv
	}
	var unused *loopServer
	if fromState {
		other.users++
	} else {
		unused = s.holdServer(other)
	}
	l.mu.Unlock()
	if taken {
		// Another session started it first: this one is closed, the first serves both.
		_ = started.Close()
		if release != nil {
			_ = release()
		}
		srv = other
	} else {
		l.readers.Go(func() { l.consume(srv) })
	}
	l.closeUnused(s, unused)
	s.mu.Lock()
	s.server = srv
	s.idleSince = l.cfg.Now()
	s.mu.Unlock()
	return srv, nil
}

// serverSpec builds the spec of a new server of executor for session key of principal. A per-session server comes from
// the executor’s own builder. A per-session server without it is refused rather than served from
// a tree that the sessions of the principal share (IMPL-083 F01).
func (l *AssistantLoops) serverSpec(ctx context.Context, b AssistantBackend, executor, principal, key string) (ports.AgentServerSpec, func() error, error) {
	if !l.cfg.ServerPerSession {
		return b.Server(ctx, principal)
	}
	if b.SessionServer != nil {
		return b.SessionServer(ctx, principal, key)
	}
	if executorOf(executor) != loopExecutorCodex || l.cfg.SessionServer == nil {
		return ports.AgentServerSpec{}, nil, fmt.Errorf("no per-session agent server for executor %q", executorOf(executor))
	}
	return l.cfg.SessionServer(ctx, principal, key)
}

// threadFor makes sure the session's thread is loaded in srv and returns it with the text of the input: a fresh thread gets the
// bootstrap and the catch-up before the input.
// threadFor returns the thread the input goes into: the session's thread when it loads, otherwise a new one. confirm runs the basis
// check of the input before a new thread is started for it.
func (l *AssistantLoops) threadFor(ctx context.Context, s *loopSession, srv *loopServer, args loopv1.InputArgs, fresh bool, confirm func() error, setup *loopSetup) (thread, text string, err error) {
	s.mu.Lock()
	thread = s.st.ThreadID
	s.mu.Unlock()
	l.mu.Lock()
	loaded := srv.loaded[thread]
	l.mu.Unlock()
	if !fresh && loaded {
		return thread, joinInput(l.sinceLastTurn(s, args), l.handsNote(s, args), args.Input.CatchUp, args.Input.Text), nil
	}
	if err := confirm(); err != nil {
		return "", "", err
	}
	dirStart := time.Now()
	dir := l.workDir(s.key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	if l.cfg.PrepareWorkDir != nil {
		if err := l.cfg.PrepareWorkDir(dir); err != nil {
			return "", "", err
		}
	}
	setup.directory = time.Since(dirStart)
	openStart := time.Now()
	if !fresh {
		err = l.resumeThread(ctx, s, srv, thread, l.threadSpec(l.handsDir(s.key, args.Manifest.Hands), providerLoopManifest(args)))
		setup.open = time.Since(openStart)
		if err != nil {
			return "", "", err
		}
		return thread, joinInput(l.sinceLastTurn(s, args), l.handsNote(s, args), args.Input.CatchUp, args.Input.Text), nil
	}
	// The login is named before the thread starts: a login changed in between makes the thread look older than it is, never newer.
	version, err := l.loginVersion(ctx, s.principalID())
	if err != nil {
		version = ""
	}
	id, err := srv.srv.StartThread(ctx, l.threadSpec(l.handsDir(s.key, args.Manifest.Hands), providerLoopManifest(args)))
	setup.open = time.Since(openStart)
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	l.setAside(s, args)
	s.st.LoginVersion, s.st.Erased, s.st.LastTurn, s.st.Usage = version, args.Input.Erased, time.Time{}, ports.AgentUsage{}
	s.resumed, s.expire = false, nil
	s.st.ThreadID, s.st.Digest, s.st.Generation, s.st.Executor = id, args.Manifest.Digest, args.Manifest.Generation, executorOf(args.Manifest.Executor)
	s.st.LoginID, s.st.LoginGeneration = s.liveStateLogin()
	s.st.Protected = true
	s.st.Hands = args.Manifest.Hands
	s.st.Opened = false
	s.st.ComputerSkills, s.st.OwnerCard = false, false
	s.st.VariableSkillThread = ""
	s.st.SkillReads = nil
	s.st.SkillDelivered = nil
	s.st.OwnWordsThread = id
	s.st.ForeignTurn, s.st.ForeignServiceID = "", ""
	if args.Manifest.WebSearch && wire.APIExecutor(args.Manifest.Executor) {
		s.st.OwnWordsThread = "" // this provider searches the web inside its answer and does not say when
	}
	// A new thread counts its usage from zero (review F13).
	s.usage, s.turnUsage = ports.AgentUsage{}, ports.AgentUsage{}
	err = l.save(s)
	s.mu.Unlock()
	if err != nil {
		return "", "", err
	}
	l.mu.Lock()
	srv.loaded[id] = true
	l.threads[id] = s
	l.mu.Unlock()
	if args.Manifest.GenerateImages {
		return id, args.Input.ImagePrompt, nil
	}
	bootstrap := strings.TrimPrefix(args.Input.Bootstrap, loopNewThreadMark)
	return id, joinInput(strings.TrimSpace(bootstrap), l.handsNote(s, args), args.Input.CatchUp, args.Input.Text), nil
}

// sinceLastTurn is the note of an input that goes on in a kept thread, or after a long pause in a running process.
func (l *AssistantLoops) sinceLastTurn(s *loopSession, args loopv1.InputArgs) string {
	s.mu.Lock()
	last, running, resumed := s.st.LastTurn, s.st.ActiveTurn != "", s.resumed
	s.mu.Unlock()
	now := l.cfg.Now()
	if running || args.Manifest.GenerateImages || !resumed && now.Sub(last) < loopPauseNote {
		return ""
	}
	return pauseNote(last, now, args.Input.Since)
}

func (s *loopSession) principalID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.principal
}

const loopNativeImageInstructions = "Call the built-in image generation tool exactly once to fulfill this current person's image request. " +
	"Use only this request as context. Ask for a single static image. End the turn after the call. " +
	"If the tool is unavailable, do not attempt another tool or render a substitute."

// The text profile retains its full required wire catalogue for existing
// hosts. An opted-in observation is a one-report decision. Never advertise
// the rest of that catalogue to the model on start or resume.
func providerLoopManifest(args loopv1.InputArgs) loopv1.Manifest {
	manifest := args.Manifest
	if args.Input.IsFocusReport() {
		manifest.Tools = slices.DeleteFunc(slices.Clone(manifest.Tools), func(tool loopv1.ManifestTool) bool { return tool.Name != loopv1.ToolSay })
	}
	return manifest
}

// loopSearchProfile reports whether a catalogue profile may carry hosted public search.
func loopSearchProfile(profile string) bool {
	switch profile {
	case loopv1.ToolProfileText, loopv1.ToolProfileComputer, loopv1.ToolProfileGroupText,
		loopv1.ToolProfileAssignmentText, loopv1.ToolProfileAssignmentComputer:
		return true
	}
	return false
}

func (l *AssistantLoops) threadSpec(cwd string, m loopv1.Manifest) ports.ThreadSpec {
	if m.GenerateImages {
		return ports.ThreadSpec{
			Cwd: cwd, Model: m.Model, Effort: m.Effort, ApprovalPolicy: "never",
			BaseInstructions: loopNativeImageInstructions,
			Config:           map[string]any{"web_search": "disabled"}, GenerateImages: true,
		}
	}
	settings := map[string]any{"model_auto_compact_token_limit": loopCompactTokens}
	// Public hosted search is independent of local shell, network and filesystem rights.
	base := m.SystemPrompt
	settings["web_search"] = "disabled"
	// Messenger sets WebSearch on an Assignment catalogue only for a turn of the agent's own initiative or an admitted assignment run (D-223 item 7).
	if m.WebSearch && m.Catalog != "" && loopSearchProfile(m.ToolProfile) {
		settings["web_search"] = "live"
	}
	if wire.APIExecutor(m.Executor) {
		base += "\nYour runtime is a provider SDK. Only the tools explicitly attached to this turn are available. No implicit computer, terminal or filesystem access."
		if m.Executor != wire.KeyProviderDeepSeek || m.Model != models.Role(models.ExecutorDefault, wire.KeyProviderDeepSeek).ID {
			settings["web_search"] = "disabled"
			base += "\nProvider-hosted web search is unavailable. Use an explicitly granted search tool if present."
		}
	}
	var tools []ports.DynamicTool
	if len(m.Tools) == 0 {
		tools = loopTools()
	} else {
		tools = make([]ports.DynamicTool, 0, len(m.Tools))
		for _, t := range m.Tools {
			tools = append(tools, ports.DynamicTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
	}
	return ports.ThreadSpec{
		Cwd: cwd, BaseInstructions: base, Model: m.Model, Effort: m.Effort,
		Sandbox: "read-only", ApprovalPolicy: "never",
		Config:       settings,
		DynamicTools: tools, Hands: m.Hands,
	}
}

func joinInput(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n\n")
}

// consume follows the events of one server until it exits; each event is queued to its session.
func (l *AssistantLoops) consume(srv *loopServer) {
	for ev := range srv.srv.Events() {
		l.mu.Lock()
		s := l.threads[ev.ThreadID]
		l.mu.Unlock()
		if srv.hands && ev.Kind == ports.AgentNativeUnasked {
			s = srv.handsSession
			l.breakHandsGate(srv)
		}
		if s == nil {
			continue
		}
		s.mu.Lock()
		if ev.Kind == ports.AgentUserMessageCompleted && srv.hands && s.server == srv {
			l.confirmHandsSteer(s, ev)
		}
		if ev.Kind == ports.AgentTurnCompleted && srv.hands && s.server == srv && ev.TurnID == s.st.ActiveTurn {
			s.handsEnding = ev.TurnID
			s.stopTurnVariable(ev.TurnID)
		}
		if ev.Kind == ports.AgentToolCallStarted && webSearchTool(ev.Tool) && s.st.ThreadID == ev.ThreadID && s.markForeignTurn(ev.TurnID) {
			_ = l.save(s)
		}
		s.events = append(s.events, loopEvent{AgentEvent: ev})
		s.mu.Unlock()
		s.poke()
	}
	l.serverGone(srv)
}

// loopServerGone is the runtime's own event: the server of the session exited. It is queued after the server's last notices, so a
// turn that ended just before the exit is settled by its own end (review R2-01).
const loopServerGone ports.AgentEventKind = "host_server_gone"

// applyEvents applies the queued events of the session in order; only the session's goroutine calls it.
func (l *AssistantLoops) applyEvents(s *loopSession) {
	for {
		s.mu.Lock()
		if len(s.events) == 0 {
			s.mu.Unlock()
			return
		}
		queued := s.events[0]
		if s.handsStopping && (queued.Kind == ports.AgentTurnCompleted || queued.Kind == loopServerGone) {
			s.mu.Unlock()
			return
		}
		s.events = s.events[1:]
		ev := queued.AgentEvent
		if ev.Kind == loopServerGone {
			current := s.server == queued.gone
			s.mu.Unlock()
			if queued.gone.hands {
				if err := l.closeHandsServer(l.ctx, s, queued.gone); err != nil {
					s.mu.Lock()
					s.events = append([]loopEvent{queued}, s.events...)
					s.mu.Unlock()
					return
				}
			}
			if current {
				// Only the exit of the server the session uses now ends its turn; a replacement started since keeps its own.
				l.serverLost(s)
			}
			continue
		}
		if ev.ThreadID != s.st.ThreadID {
			s.mu.Unlock()
			continue
		}
		var stage TurnStage
		switch ev.Kind {
		case ports.AgentTokenUsage:
			if ev.Usage != nil {
				s.usage = *ev.Usage
			}
		case ports.AgentUserMessageCompleted:
			s.seen[ev.ClientMessageID] = true
		case ports.AgentMessageCompleted:
			if ev.TurnID == s.st.ActiveTurn {
				if l.Protected != nil && l.Protected.Contains([]byte(ev.Text)) {
					s.st.LastText = "[redacted]"
				} else {
					s.st.LastText = ev.Text
				}
				stage = l.firstOutput(s)
			}
		case ports.AgentImageCompleted:
			if ev.TurnID == s.st.ActiveTurn && len(s.generatedImage) == 0 {
				if in := s.st.Inputs[firstOf(s.st.TurnInputs)]; in != nil && in.Args.Manifest.GenerateImages {
					s.generatedImage = ev.Image
					stage = l.firstOutput(s)
				}
			}
		case ports.AgentTurnStarted:
			if ev.TurnID == s.st.ActiveTurn {
				for _, id := range s.st.TurnInputs {
					if in := s.st.Inputs[id]; in != nil && in.Stages.TurnStartedMS == 0 {
						in.Stages.TurnStartedMS = l.sinceTaken(in)
					}
				}
			}
		case ports.AgentToolCallStarted:
			if ev.TurnID == s.st.ActiveTurn {
				if in := s.st.Inputs[firstOf(s.st.TurnInputs)]; in != nil && in.Stages.FirstActMS == 0 {
					in.Stages.FirstActMS = l.sinceTaken(in)
				}
				stage = l.firstOutput(s)
			}
		case ports.AgentTurnCompleted:
			if ev.TurnID == s.st.ActiveTurn && ev.Status == loopTurnLost {
				// The process of the turn ended before it showed which inputs it took (Claude, review F1B-04): no input of the turn is
				// settled from the event; each is checked against the thread's own history and Messenger's receipts first.
				s.mu.Unlock()
				l.turnLost(s)
				continue
			}
			if ev.TurnID == s.st.ActiveTurn {
				s.mu.Unlock()
				l.finishTurn(s, ev)
				continue
			}
		}
		s.mu.Unlock()
		l.reportStage(l.ctx, stage)
	}
}

// finishTurn settles the inputs of the ended turn: those the turn took are done (the first with the turn's usage), a steered
// input the turn's events never showed is checked before anything else happens to it (review F04), and a turn without any
// visible action publishes its final text (F16, review F07).
func (l *AssistantLoops) finishTurn(s *loopSession, ev ports.AgentEvent) {
	l.clearLoopAttachments(s)
	ctx := l.ctx
	s.mu.Lock()
	thread, turn, kind, text := s.st.ThreadID, s.st.ActiveTurn, s.st.TurnKind, strings.TrimSpace(s.st.LastText)
	s.handsEnding = turn
	s.stopTurnVariable(turn)
	if s.st.HandsStop != "" {
		ev.Status = "interrupted"
	}
	visible := s.st.TurnVisible || s.st.TurnPending > 0
	// The server refused a say or another visible action of this turn: if nothing else reached the person, the turn ends with that cause.
	replyRefused := turn != "" && s.replyRefused == turn
	sayTried := turn != "" && s.sayTried == turn
	inputs := slices.Clone(s.st.TurnInputs)
	first := firstOf(inputs)
	imageTurn, focusTurn, quietSignal := false, false, false
	if in := s.st.Inputs[first]; in != nil {
		imageTurn = in.Args.Manifest.GenerateImages
		focusTurn = in.Args.Input.IsFocusReport()
		quietSignal = in.Args.Input.Initiative != nil && in.Args.Input.Initiative.Quiet
	}
	generated := s.generatedImage
	s.generatedImage = nil
	took := s.took(inputs)
	conv, agent, key := s.st.ConversationID, s.st.AgentID, s.key
	s.mu.Unlock()
	finalPublished := false
	imageDeliveryUnknown := false
	if imageTurn && ev.Status == "completed" {
		if len(generated) > 0 && len(took) == 1 {
			args, _ := json.Marshal(loopv1.PublishGeneratedImageArgs{JPEG: generated})
			req := loopv1.ActRequest{
				SessionID: key, ConversationID: conv, AgentID: agent, CommandIDs: took,
				ActionKey: loopv1.ActionKey(thread, turn, "generated-image"), Tool: loopv1.ToolPublishGeneratedImage,
				Arguments: args, Kind: kind, HostFinal: true, Trace: l.traceOf(s, first),
			}
			s.pokeReports()
			err := l.publishFinal(ctx, s, req)
			finalPublished = err == nil
			imageDeliveryUnknown = err != nil && !actRefused(err) && !errors.Is(err, errFinalRefused)
		}
		if !finalPublished {
			text = "Не удалось получить изображение для этой беседы."
		}
	}
	if !focusTurn && !visible && !finalPublished && !imageDeliveryUnknown && text != "" && ev.Status == "completed" {
		s.pokeReports()
		args, _ := json.Marshal(loopv1.SayArgs{Text: text})
		req := loopv1.ActRequest{
			SessionID: key, ConversationID: conv, AgentID: agent, CommandIDs: took, ActionKey: loopv1.ActionKey(thread, turn, "final"),
			Tool: loopv1.ToolSay, Arguments: args, Kind: kind, HostFinal: true, Trace: l.traceOf(s, first),
		}
		if err := l.publishFinal(ctx, s, req); err != nil {
			l.cfg.Log.WarnContext(ctx, "loop final text not published", slog.String("session", key), slog.Any("error", err))
			replyRefused = replyRefused || actRefused(err) || errors.Is(err, errFinalRefused)
		} else {
			finalPublished = true
		}
	}
	s.mu.Lock()
	usage := s.turnSpent()
	usage.IncludesImageGeneration = imageTurn
	status, reason := loopv1.StatusDone, ""
	switch ev.Status {
	case "completed":
		// Unconfirmed or pending calls count as visible for replay protection.
		// Only a turn with no publication attempt can settle the finding as quiet.
		switch {
		case visible || replyRefused:
		case focusTurn && !sayTried:
			reason = loopv1.ReasonFocusQuiet
		case quietSignal && !sayTried:
			reason = loopv1.ReasonInitiativeQuiet
		}
	case "interrupted":
		reason = "turn_interrupted"
	case "lost":
		status, reason = loopv1.StatusOutcomeUnknown, "turn_lost"
	default:
		status, reason = loopv1.StatusOutcomeUnknown, "turn_failed"
	}
	if imageDeliveryUnknown {
		status, reason = loopv1.StatusOutcomeUnknown, "image_delivery_unknown"
	}
	// A turn whose answer the server refused and that showed the person nothing else is no silent success: its inputs end with the cause, and
	// the chat shows it under the message with what to do (IMPL-087 live r3).
	if status == loopv1.StatusDone && !visible && !finalPublished && replyRefused {
		status, reason = loopv1.StatusOutcomeUnknown, loopv1.ReasonReplyRefused
		l.cfg.Log.WarnContext(ctx, "loop turn answer refused", slog.String("session", key), slog.String("turn", turn))
	}
	// A turn the provider refused on its login before it did anything goes back to the queue whole, in its order, for the next login: the
	// inputs steered into it too. A group reaction steers only the turn it froze, which is gone, so it ends undelivered as when its turn ends.
	requeue := !s.st.TurnHands && !imageTurn && reason == "turn_failed" && !visible && text == "" && l.liveRequeue(s, inputs, ev)
	// The circle of logins closed on a turn that did nothing (liveRequeue checked every input of it): nothing reached the person and no action
	// started, so its inputs end undelivered with the typed cause, not with an unknown outcome. An unknown outcome would hold the next strict
	// input of the pair until its deadline and keep the quota hold (IMPL-087 R4-06).
	if !s.st.TurnHands && !requeue && s.liveClosed == "" && !imageTurn && reason == "turn_failed" && !visible && text == "" && untouched(s, inputs) {
		s.liveClosed = refusedCode(ev, l.cfg.Now())
	}
	// The first turn of a kept thread failed before it did anything and not for the login: the same inputs open a new thread (D-227 item 1).
	afresh := !s.st.TurnHands && !requeue && s.resumed && s.liveClosed == "" && !imageTurn && reason == "turn_failed" && !visible && text == "" && untouched(s, inputs)
	requeue = requeue || afresh
	exhausted := !requeue && s.liveClosed != ""
	if exhausted {
		status, reason = loopv1.StatusUndelivered, s.liveClosed
	}
	s.liveClosed = ""
	// A turn that failed for another cause before it did anything leaves nothing to check either: its inputs end undelivered with the cause, as
	// the inputs of a program that ended under its turn (endIdle).
	idle := !s.st.TurnHands && !requeue && !exhausted && !imageTurn && reason == "turn_failed" && !visible && text == "" && s.calledTurn != turn && untouched(s, inputs)
	crashed := idle && ev.ErrorKind == ports.ErrorKindProgramEnded
	switch {
	case crashed:
		exhausted, status, reason = true, loopv1.StatusUndelivered, loopv1.UndeliveredCLICrashed
	case idle:
		exhausted, status, reason = true, loopv1.StatusUndelivered, loopv1.UndeliveredTurnFailed
	}
	cut := s.st.HandsStop
	if cut == "" && s.st.TurnHands && ev.Status != "completed" {
		cut = "turn_cut"
	}
	if cut != "" {
		l.settleCutHands(s, cut)
	}
	for _, id := range inputs {
		in := s.st.Inputs[id]
		if in == nil || cut != "" {
			continue
		}
		s.handsOutcome(in)
		if (requeue || exhausted) && in.Args.Input.SteerTurnID != "" {
			in.Given, in.Status, in.Reason = false, loopv1.StatusUndelivered, loopv1.UndeliveredTurnEnded
			continue
		}
		if exhausted {
			// Every input of the turn ends with the cause, an input steered into it whose message the turn never showed too: the turn did
			// nothing, so there is nothing to check.
			in.Status, in.Reason = status, reason
			in.Stages.DoneMS = l.sinceTaken(in)
			if id == first {
				in.Usage = &usage
			}
			continue
		}
		if requeue {
			in.Given, in.Check, in.Status, in.Reason, in.TurnID, in.First = false, false, loopv1.StatusQueued, "", "", ""
			// Claude names a turn after its input, so the next attempt can carry the same turn id in another thread: it is reported all the same.
			in.ReportedTurn = "requeued"
			in.LoginRetries++
			// The transport writes so far belong to the attempt that was refused: the next one sends them again (loops_writes.go).
			in.RetryFrom, in.RetryOps = len(in.Writes), nil
			// The input is given again in its order, not as a late one.
			if seq := in.Args.Input.Seq; seq > 0 {
				s.st.LastSeq = min(s.st.LastSeq, seq-1)
			}
			continue
		}
		if id != first && !s.seen[id] && !s.st.TurnHands {
			in.Check = true
			continue
		}
		in.Status, in.Reason = status, reason
		in.Stages.DoneMS = l.sinceTaken(in)
		if id == first {
			in.Usage = &usage
		}
	}
	s.st.ActiveTurn, s.st.TurnStarted, s.st.TurnInputs, s.st.TurnKind, s.st.TurnVisible, s.st.LastText = "", time.Time{}, nil, "", false, ""
	s.st.TurnPending = 0
	s.st.HandsWord, s.st.HandsWhy = "", ""
	s.st.TurnHands, s.st.HandsRefused, s.st.HandsStop = false, "", ""
	s.refusedTurn = ""
	s.replyRefused, s.sayTried = "", ""
	s.resumed, s.st.LastTurn, s.st.Usage = false, l.cfg.Now(), s.usage
	srv := s.server
	if afresh || crashed {
		l.dropThread(s)
	}
	_ = l.save(s)
	run := s.liveTaken()
	s.mu.Unlock()
	switch {
	case afresh:
		l.cfg.Log.WarnContext(ctx, "kept thread failed its first turn", slog.String("session", key), slog.String("turn", turn))
		l.replaceServer(s, srv)
	case crashed:
		// The program may have ended because of the thread itself: the next message opens a new one.
		l.cfg.Log.WarnContext(ctx, "agent program ended before the turn did anything", slog.String("session", key), slog.String("turn", turn))
		l.replaceServer(s, srv)
	case idle:
		l.cfg.Log.WarnContext(ctx, "turn failed before it did anything", slog.String("session", key), slog.String("turn", turn), slog.String("cause", ev.Error))
	}
	if !requeue {
		l.liveEndCircle(key)
	}
	// The outcome of the turn reaches the registry, so a limit or a lost sign-in moves the next conversation to the next login.
	outcome := liveOutcome(ev, l.cfg.Now())
	if srv != nil && outcome.Kind == providerlogins.OutcomeNeedsLogin {
		l.mu.Lock()
		if l.servers[srv.key] == srv {
			delete(l.servers, srv.key)
		}
		srv.retired = true
		l.mu.Unlock()
	}
	l.liveEnded(run, key, turn, outcome)
	l.dropSlot(s)
	s.poke()
}

// errFinalRefused is the failure of a final text Messenger answered with a refusal receipt (reply_not_visible, for example): the text was
// not published, whatever the transport said (IMPL-087 R4-04).
var errFinalRefused = errors.New("loop final text refused")

// finalOutcome is the outcome of one try of a final text: published only when Messenger applied it.
func finalOutcome(receipt loopv1.ActReceipt, err error) error {
	switch {
	case err != nil:
		return err
	case receipt.Status != loopv1.ActApplied:
		return fmt.Errorf("%w: %s", errFinalRefused, receipt.Code)
	}
	return nil
}

// publishFinal sends a turn's final text; while Messenger does not know the turn yet (turn_unknown), the statuses of the turn's
// inputs are reported again between the tries, so the report it waits for can go out from this same goroutine (review R2-02). It returns
// nil only when Messenger applied the text (IMPL-087 R4-04): a refusal receipt is errFinalRefused.
func (l *AssistantLoops) publishFinal(ctx context.Context, s *loopSession, req loopv1.ActRequest) error {
	for range loopTurnUnknownTries {
		receipt, err := l.actOnce(ctx, req)
		// A carried turn's final text can reach Messenger before the report of its new turn: it is refused as forbidden and tried again
		// after the report, as a turn Messenger does not know yet (IMPL-087 live r3).
		carriedEarly := actRefused(err) && s.carried(req.CommandIDs)
		if !carriedEarly && (err != nil || receipt.Status != loopv1.ActRefused || receipt.Code != "turn_unknown") {
			return finalOutcome(receipt, err)
		}
		s.mu.Lock()
		for _, in := range s.st.Inputs {
			for key := range s.tried {
				if strings.HasPrefix(key, in.Args.Input.CommandID+"|") {
					delete(s.tried, key)
				}
			}
		}
		s.mu.Unlock()
		s.pokeReports()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
	// The report sent during the last wait may have reached Messenger: one more try under the same key (review R4-02).
	receipt, err := l.actOnce(ctx, req)
	// A text Messenger still does not know the turn of is refused like any other refusal receipt (IMPL-087 r5 R4-04): it was not published,
	// so a turn that showed the person nothing else ends with reply_refused, not as done without an answer.
	return finalOutcome(receipt, err)
}

// serverGone forgets an exited server: the running turns of its sessions are lost, their inputs are checked once a new server runs.
func (l *AssistantLoops) serverGone(srv *loopServer) {
	if srv.gone != nil {
		defer close(srv.gone)
	}
	l.mu.Lock()
	if l.servers[srv.key] == srv {
		delete(l.servers, srv.key)
	}
	affected := make([]*loopSession, 0, len(l.sessions))
	for _, s := range l.sessions {
		affected = append(affected, s)
	}
	l.mu.Unlock()
	if srv.release != nil {
		// The events of a server closed by the host may end before its process: what the process uses goes only after it.
		<-srv.srv.Done()
		_ = srv.release()
	}
	for _, s := range affected {
		s.mu.Lock()
		if s.server == srv {
			s.events = append(s.events, loopEvent{Kind: loopServerGone, gone: srv})
		}
		s.mu.Unlock()
		s.poke()
	}
}

// serverLost applies the exit of the session's server in the session itself: its running turn is lost, and the inputs it was
// given are checked once a new server runs.
// loopInputTooLarge is the reason of an input whose text, with the opening prompt of a new thread, is past its signed input bound.
const loopInputTooLarge = "input_too_large"

// loopTurnLost is the status of a turn whose process ended before the turn showed which inputs it took.
const loopTurnLost = "lost"

// turnLost forgets the running turn of a session whose process ended under it: every given input still open is checked before it is
// settled or given again, as after a lost server; the server itself stays (its next turn starts a new process).
func (l *AssistantLoops) turnLost(s *loopSession) {
	l.clearLoopAttachments(s)
	s.mu.Lock()
	if !l.finishLostHands(s) {
		l.endIdle(s)
	}
	s.generatedImage = nil
	for _, in := range s.st.Inputs {
		if in.Given && !loopTerminal(in.Status) {
			in.Check = true
		}
	}
	turn := s.st.ActiveTurn
	s.st.ActiveTurn, s.st.TurnStarted, s.st.TurnInputs, s.st.TurnPending = "", time.Time{}, nil, 0
	_ = l.save(s)
	run := s.liveTaken()
	s.mu.Unlock()
	l.liveEnded(run, s.key, turn, providerlogins.Outcome{Kind: providerlogins.OutcomeUnknown})
	l.dropSlot(s)
	s.pokeReports()
}

// endIdle ends the inputs of the running turn when its program ended before the turn did anything: no action began, every write of the turn
// is closed and no text came. Every effect of a live turn goes through this host, so that is proven here: the inputs end undelivered with
// the cause, the person can repeat the message at once, and the next one is not held behind an unknown outcome. Otherwise the inputs are
// checked against the thread's own history. The thread of such a turn is not continued. The caller holds s.mu.
func (l *AssistantLoops) endIdle(s *loopSession) {
	inputs := s.st.TurnInputs
	if len(inputs) == 0 || s.st.TurnVisible || s.st.TurnPending > 0 || s.st.LastText != "" || len(s.generatedImage) != 0 ||
		s.calledTurn == s.st.ActiveTurn || !untouched(s, inputs) {
		return
	}
	usage := s.turnSpent()
	for i, id := range inputs {
		in := s.st.Inputs[id]
		in.Status, in.Reason = loopv1.StatusUndelivered, loopv1.UndeliveredCLICrashed
		if i == 0 {
			in.Usage = &usage // the provider counted it all the same
		}
		if in.Args.Input.SteerTurnID != "" {
			in.Given, in.Reason = false, loopv1.UndeliveredTurnEnded
		}
		in.Stages.DoneMS = l.sinceTaken(in)
		s.st.LastSeq = max(s.st.LastSeq, in.Args.Input.Seq)
	}
	l.retireThread(s)
	s.st.ThreadID, s.st.Digest = "", ""
}

func (l *AssistantLoops) serverLost(s *loopSession) {
	l.clearLoopAttachments(s)
	s.mu.Lock()
	if !l.finishLostHands(s) {
		l.endIdle(s)
	}
	s.generatedImage = nil
	s.server = nil
	for _, in := range s.st.Inputs {
		if in.Given && !loopTerminal(in.Status) {
			in.Check = true
		}
	}
	turn := s.st.ActiveTurn
	s.st.ActiveTurn, s.st.TurnStarted, s.st.TurnInputs, s.st.TurnPending = "", time.Time{}, nil, 0
	_ = l.save(s)
	run := s.liveTaken()
	s.mu.Unlock()
	l.liveEnded(run, s.key, turn, providerlogins.Outcome{Kind: providerlogins.OutcomeUnknown})
	l.dropSlot(s)
}

// turnSpent is what the provider counted for the running turn so far. Caller holds s.mu.
func (s *loopSession) turnSpent() loopv1.Usage {
	return loopv1.Usage{
		InputTokens:       max(0, s.usage.InputTokens-s.turnUsage.InputTokens),
		CachedInputTokens: max(0, s.usage.CachedInputTokens-s.turnUsage.CachedInputTokens),
		OutputTokens:      max(0, s.usage.OutputTokens-s.turnUsage.OutputTokens),
	}
}

// took are the inputs of a turn the model was shown: the first and every steered one whose user message came back (review F04).
// Caller holds s.mu.
func (s *loopSession) took(inputs []string) []string {
	out := make([]string, 0, len(inputs))
	for i, id := range inputs {
		if i == 0 || s.seen[id] {
			out = append(out, id)
		}
	}
	return out
}

// Close stops every app-server the runtime started and waits for the runtime's goroutines; call it after the context of Start ended.
// The sessions end first, so no server is started after the servers are closed.
func (l *AssistantLoops) Close() error {
	defer l.stageDispatch.close(l.stageDropped)
	l.sessionsWG.Wait()
	l.mu.Lock()
	servers := slices.Clone(l.launched)
	sessions := make([]*loopSession, 0, len(l.sessions))
	for _, s := range l.sessions {
		sessions = append(sessions, s)
	}
	l.mu.Unlock()
	errs := make([]error, 0, len(servers))
	for _, srv := range servers {
		if srv.hands {
			errs = append(errs, l.closeHandsServer(context.Background(), srv.handsSession, srv))
		} else {
			errs = append(errs, srv.srv.Close())
		}
	}
	l.readers.Wait()
	for _, s := range sessions {
		l.clearLoopAttachments(s)
	}
	l.retryLoopAttachmentRemovals()
	return errors.Join(errs...)
}

// unreported reports whether Orchestrator has not confirmed the status of the input under its current turn.
func (in *loopInput) unreported() bool {
	return in.Reported != in.Status || in.ReportedTurn != in.TurnID
}

// report sends the state of an input with its command update; an unconfirmed one is sent again by reportAll.
func (l *AssistantLoops) report(s *loopSession, id string) {
	s.mu.Lock()
	in := s.st.Inputs[id]
	if in == nil || !in.unreported() {
		s.mu.Unlock()
		return
	}
	status, turn := in.Status, in.TurnID
	// The legacy journal key is the inbox ID. An extra field in a restored
	// record cannot change which command this runtime reports.
	thread, command, parent := in.ThreadID, in.Args.HostCommandID, in.Args.Trace
	result := loopv1.InputResult{Status: status, Reason: in.Reason, ThreadID: thread, TurnID: in.TurnID, FirstOfTurn: in.First, Stages: in.Stages, Usage: in.Usage, Hands: in.Hands}
	if in.Args.StrictOrder && status == loopv1.StatusQueued && !in.unsaved && in.ArgsDigest != "" {
		// The receipt names the input only once it is saved: an input not on disk is held in memory and reports no receipt (IMPL-083 phase 5 R3-03).
		result.Inbox = &loopv1.InboxReceipt{ArgsDigest: in.ArgsDigest, ReceiptID: "inbox-" + in.Args.HostCommandID}
	}
	s.mu.Unlock()
	raw, _ := json.Marshal(result)
	state := ports.CommandRunning
	if loopTerminal(status) {
		state = ports.CommandCompleted
	}
	ctx, cancel := context.WithTimeout(l.ctx, loopWriteRequestTimeout)
	defer cancel()
	ctx = loopTrace(ctx, parent)
	err := l.cfg.Report(ctx, command, ports.HostCommandUpdate{State: state, Result: raw})
	if err != nil && !errors.Is(err, orch.ErrNotFound) && !errors.Is(err, orch.ErrStaleFence) {
		l.cfg.Log.WarnContext(ctx, "loop report not confirmed", slog.String("command", id), slog.Any("error", err))
		return
	}
	s.mu.Lock()
	if in := s.st.Inputs[id]; in != nil && in.Status == status && in.TurnID == turn {
		in.Reported, in.ReportedTurn = status, turn
		_ = l.save(s)
	}
	s.mu.Unlock()
}

// save writes the session's state durably: the file and its directory are synced before the rename is trusted (review F05).
// Caller holds s.mu.
func (l *AssistantLoops) save(s *loopSession) error {
	err := l.writeDurable(filepath.Join(l.stateDir(), s.key+".json"), func() ([]byte, error) { return json.Marshal(s.st) })
	if err != nil {
		l.cfg.Log.WarnContext(l.ctx, "loop state not saved", slog.String("session", s.key), slog.Any("error", err))
	}
	return err
}

// writeDurable replaces path with the bytes of encode through a synced temporary file and a synced directory.
func (l *AssistantLoops) writeDurable(path string, encode func() ([]byte, error)) error {
	raw, err := encode()
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // the path is the runtime's own state file, built from a validated session key
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := l.syncState(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close() //nolint:errcheck // read-only handle
	return l.syncState(dir)
}

func (l *AssistantLoops) traceOf(s *loopSession, id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if in := s.st.Inputs[id]; in != nil {
		return in.Args.Trace
	}
	return ""
}

func loopTerminal(status string) bool {
	return status == loopv1.StatusDone || status == loopv1.StatusUndelivered || status == loopv1.StatusOutcomeUnknown
}

// sdkTurnKey never falls back to the server's own key after a refused reveal.
func (l *AssistantLoops) sdkTurnKey(ctx context.Context, a loopv1.InputArgs) (string, bool) {
	if !l.cfg.System || l.cfg.ProviderKeys == nil || !wire.APIExecutor(a.Manifest.Executor) || a.HostCommandID == "" || a.Fence < 1 {
		return "", false
	}
	key, err := l.cfg.ProviderKeys.ProviderKey(ctx, a.HostCommandID, a.Fence)
	if err != nil || key.Secret == "" || key.Provider != a.Manifest.Executor {
		return "", false
	}
	return key.Secret, true
}
