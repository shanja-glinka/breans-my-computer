package orchestration

import (
	"errors"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/answerpassport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// Work session errors (concept 08 §7–8, 09 §5–8).
var (
	// ErrWorkSessionForbidden refuses an actor without the scoped right: a
	// non-administrator without an own machine, someone else's personal
	// machine, or a session the actor was not granted.
	ErrWorkSessionForbidden = errors.New("work session forbidden")
	// ErrWorkSessionUnavailable means no permitted host or principal can run
	// the session now (offline, capacity, executor or credential missing).
	ErrWorkSessionUnavailable = errors.New("work session host unavailable")
	// ErrWorkSessionState refuses an action the current state does not admit.
	ErrWorkSessionState = errors.New("work session state does not allow this")
	// ErrWorkSessionTicket refuses an unknown, used, expired or foreign ticket.
	ErrWorkSessionTicket = errors.New("work session ticket invalid")
	// ErrWorkSessionStaleWriter refuses a control ticket whose writer
	// generation was superseded before it was redeemed.
	ErrWorkSessionStaleWriter = errors.New("work session writer superseded")
)

// WorkSessionState is a stored state of 08 §8. Unreachable is derived.
type WorkSessionState string

// Work session states.
const (
	WorkSessionStarting      WorkSessionState = "starting"
	WorkSessionRunning       WorkSessionState = "running"
	WorkSessionAwaitingInput WorkSessionState = "awaiting_input"
	WorkSessionUnreachable   WorkSessionState = "unreachable"
	WorkSessionStopping      WorkSessionState = "stopping"
	WorkSessionEnded         WorkSessionState = "ended"
	WorkSessionStartFailed   WorkSessionState = "start_failed"
)

// Active reports whether the state still holds a host resource.
func (s WorkSessionState) Active() bool {
	switch s {
	case WorkSessionStarting, WorkSessionRunning, WorkSessionAwaitingInput, WorkSessionStopping:
		return true
	}
	return false
}

// Work session phases: the agent CLI, then the shell of the same pane after
// the CLI exited (owner decision, 5 Oct 2026).
const (
	WorkPhaseAgent = "agent"
	WorkPhaseShell = "shell"
)

// Work session end reasons (safe codes, never terminal output).
const (
	WorkReasonStopped       = "stopped"
	WorkReasonProcessExited = "process_exited"
	WorkReasonSessionLost   = "session_lost"
	WorkReasonStartExpired  = "start_expired"
	WorkReasonDetachedTTL   = "detached_ttl"
	// WorkReasonAwaitingUser: a CLI question (folder trust, update) waits
	// for the user; the start task is typed after it is answered.
	WorkReasonAwaitingUser = "awaiting_user"
	// WorkReasonTaskNotDelivered: the CLI never showed its prompt in time.
	WorkReasonTaskNotDelivered = "task_not_delivered"
	// WorkReasonExternalToolsUnavailable: the external MCP servers of the session's worker profile could not
	// be restored after a host restart; product tools keep working (IMPL-059 B8d3).
	WorkReasonExternalToolsUnavailable = "external_tools_unavailable"
)

// Work session profiles: what the agent CLI may do in its project (08 §2).
const (
	WorkProfileRead  = "read"
	WorkProfileWrite = "write"
)

// WorkSessionAccess are the separate server-side rights of one person.
type WorkSessionAccess struct {
	View  bool
	Input bool
	Stop  bool
}

// WorkSessionActor is the verified browser actor relayed by Messenger.
type WorkSessionActor struct {
	// Kind separates trusted system signals from every human/admin action.
	Kind string
	// PrivateTicket is set only by the terminal-ticket issuer and authenticates the opaque private marker.
	PrivateTicket bool
	ID            string
	Admin         bool
}

// RoleAdmin is the administrator role of the browser actor (D-26).
const RoleAdmin = "admin"

// NewWorkSessionActor is the single place a role becomes administrator rights.
func NewWorkSessionActor(id, role string) WorkSessionActor {
	return WorkSessionActor{ID: id, Admin: role == RoleAdmin}
}

// WorkSessionCursor is the position after which a list page continues
// (created_at DESC, id DESC).
type WorkSessionCursor struct {
	CreatedAt time.Time
	ID        string
}

// WorkSessionQuery selects the sessions of a list: one conversation or all
// (empty ConversationID), only active ones, and whether the ended sessions
// the actor dismissed are included.
type WorkSessionQuery struct {
	ConversationID   string
	ActiveOnly       bool
	IncludeDismissed bool
}

// WorkSession is one interactive agent session under tmux on a host.
// Key is the opaque tmux key; it is never an authorization by itself.
type WorkSession struct {
	// Computer requests the owner's unsandboxed personal computer session.
	Computer bool `json:"computer,omitempty"`
	// LoginID and LoginGeneration are the provider login of the computer the pane of NativeID ran on, as the host reported them with it
	// (IMPL-087 sessions v1); empty when unknown. LoginRefused is the reason the provider refused that login, which ended the pane.
	LoginID         string `json:"-"`
	LoginGeneration int64  `json:"-"`
	LoginRefused    string `json:"-"`
	// Private is the permanent private-conversation scope of this session.
	Private        bool
	ID             string
	Key            string
	RequestKey     string
	HostID         string
	PrincipalID    string
	Personal       bool
	InitiatorID    string
	ConversationID string
	AgentID        string
	AgentName      string
	Executor       string
	Model          string
	Effort         string
	BehaviorDigest string
	// BehaviorVersion is the published agent behavior version the session
	// started with; 0 when unknown (stored before the version was recorded).
	BehaviorVersion int64
	Project         string
	Profile         string
	// WorkerProfile is the worker profile snapshot the session runs under (IMPL-059 B8c): the profile, the version of its
	// own document and the digest of the resolved document. Nil for a personal session and for one stored before the
	// snapshot existed. It is not Profile, which is the read or write mode of the session.
	WorkerProfile    *WorkerProfileRef
	State            WorkSessionState
	Reason           string
	WriterGeneration int64
	WriterID         string
	LastReportAt     *time.Time
	// TaskSummary is the first line of the starting task (≤120 characters).
	TaskSummary string
	// StartedAt is when the host first confirmed the running process.
	StartedAt *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
	EndedAt   *time.Time
	// Kind is [WorkKindAgent] or [WorkKindShell]: a shell is the read-only terminal of a work (IMPL-071 Z5). It has no principal, no
	// agent and no CLI; WorkID names its work and BindingGeneration and FolderGeneration the binding it was opened for.
	Kind              string
	WorkID            string
	BindingGeneration int64
	FolderGeneration  int64
	// Phase is [WorkPhaseAgent] or [WorkPhaseShell] as the host last reported.
	Phase string
	// AgentExitCode is the agent CLI's exit code while Phase is shell.
	AgentExitCode *int
	// Access is the reading actor's rights; zero for host-side reads.
	Access WorkSessionAccess
	// DismissedAt is when the reading actor removed the ended session from
	// their own list; nil while listed and for host-side reads.
	DismissedAt *time.Time
	// NativeID is the CLI's own session id once known (Claude: chosen at
	// the start, Codex: reported by the host).
	NativeID string
	// CLIVersion is the version of the executor's CLI on the host when the
	// session started.
	CLIVersion string
	// Workspace is the key of the session tree the session works in; it is
	// Key unless the session continues another one.
	Workspace string
	// ResumeOf is the session this one resumed; empty for a new session.
	ResumeOf string
	// Main is true while the session is the main session of its conversation.
	Main bool
}

// WorkspaceKey is the session tree of the session (its own key by default).
func (s WorkSession) WorkspaceKey() string {
	if s.Workspace != "" {
		return s.Workspace
	}
	return s.Key
}

// Dismissible reports whether the session may leave a viewer's list: only
// an ended or failed session holds no host resource any more.
func (s WorkSession) Dismissible() bool {
	return s.State == WorkSessionEnded || s.State == WorkSessionStartFailed
}

// Display is the state shown to people: an active session the host has not
// reported within stale is unreachable ("No connection to the server"), never
// silently "running".
func (s WorkSession) Display(now time.Time, stale time.Duration) WorkSessionState {
	if !s.State.Active() {
		return s.State
	}
	seen := s.CreatedAt
	if s.LastReportAt != nil {
		seen = *s.LastReportAt
	}
	if now.Sub(seen) > stale {
		return WorkSessionUnreachable
	}
	return s.State
}

// Attachable reports whether a terminal may attach: viewing while the
// process lives, control only while it runs.
func (s WorkSession) Attachable(control bool) bool {
	if control {
		return s.State == WorkSessionRunning || s.State == WorkSessionAwaitingInput
	}
	return s.State == WorkSessionRunning || s.State == WorkSessionAwaitingInput || s.State == WorkSessionStarting
}

// MayStartOn is the start rule of 08 §7 and the owner model (4 Oct): an
// administrator starts on shared hosts; the owner of a personal machine
// starts only on that machine; nobody starts on another person's machine.
func MayStartOn(actor WorkSessionActor, personal bool, machineOwner string) bool {
	if actor.ID == "" || actor.Kind == "system_signal" {
		return false
	}
	if personal {
		return machineOwner == actor.ID
	}
	return actor.Admin
}

// MayStartConversationOn reports whether a conversation's main work session may
// start on a host the person named (IMPL-059 B3, D-92 item 2): only the actor's
// own computer. An administrator may not name a shared host for a conversation;
// a platform start names no host and the balancer picks the worker.
func MayStartConversationOn(actor WorkSessionActor, personal bool, machineOwner string) bool {
	return actor.Kind != "system_signal" && actor.ID != "" && personal && machineOwner == actor.ID
}

// MayGrant reports whether rights may be given to a person: on a personal
// machine only its owner may ever hold them; on a shared host anyone may be
// named, and [Effective] still requires the administrator role at use.
func MayGrant(s WorkSession, machineOwner, personID string) bool {
	return !s.Personal || personID == machineOwner
}

// Effective narrows stored rights to the actor's current role: a shared
// host's terminal is open only to administrators, so a demoted person
// loses view, input and stop at once (08 §7, 09 §8).
func Effective(s WorkSession, stored WorkSessionAccess, actor WorkSessionActor) WorkSessionAccess {
	if !s.Personal && !actor.Admin {
		return WorkSessionAccess{}
	}
	return stored
}

var (
	nativeIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{7,63}$`)
	workKeyPattern     = regexp.MustCompile(`^[a-z0-9]{16,64}$`)
	workProjectPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// ValidNativeID reports whether id can be a CLI's own session id (a UUID of
// Codex or Claude); it travels in argv, so nothing else is accepted — never
// a word that starts like an option.
func ValidNativeID(id string) bool { return nativeIDPattern.MatchString(id) }

// ValidWorkKey reports whether key is an opaque session key of this
// contract; hosts refuse any other value before touching tmux.
func ValidWorkKey(key string) bool { return workKeyPattern.MatchString(key) }

// ValidWorkProject reports whether project names one directory directly
// under the host's allowed root (no path separators, no dot names).
func ValidWorkProject(project string) bool {
	return project == "" || workProjectPattern.MatchString(project) && project != "." && project != ".."
}

// Work session text bounds.
const (
	MaxWorkTaskRunes = 8000
	// MaxWorkContextRunes bounds the data that goes before the task in the first input (the memory of a conversation: at most 40 entries,
	// 6 KiB of text, rendered with their marks as JSON strings). The worst admitted memory is 6144 bytes that the JSON string doubles
	// (12288 runes), 40 marks of at most 126 runes (5040) and a heading under 300: 17628, so 20000 is the bound everywhere
	// (conversations.maxWorkSessionContextRunes, the host's check of the start command).
	MaxWorkContextRunes = 20000
	MaxWorkPromptBytes  = 64 << 10
)

// WorkSessionStart is a validated start request.
type WorkSessionStart struct {
	// Computer requests the owner's unsandboxed personal computer session.
	Computer       bool `json:"computer,omitempty"`
	Actor          WorkSessionActor
	RequestKey     string
	ConversationID string
	AgentID        string
	AgentName      string
	BehaviorDigest string
	// BehaviorVersion is the pinned published version; 0 when unknown.
	BehaviorVersion int64
	SystemPrompt    string
	Executor        string
	Model           string
	Effort          string
	HostID          string
	Project         string
	Profile         string
	Task            string
	// Context goes before the task in the first input, as data (the memory of the conversation); it is no part of the task or of its summary.
	Context string
	// LookupOnly returns the session an earlier request with this RequestKey placed, or [ErrNotFound]; it never places one.
	LookupOnly bool
	// FenceOnMiss, with LookupOnly, fences the RequestKey when no session holds it: a start with that key that commits later is
	// refused. The recovery of a start whose admission Core revoked sets it, so its not-found is final (review r4-computer U03).
	FenceOnMiss bool
	// Key is the new opaque tmux key; the caller generates it.
	Key string
	// NewNativeID is the native id a new Claude session gets (--session-id);
	// the caller generates it, and Codex sessions ignore it.
	NewNativeID string
	// PerHostLimit bounds active sessions of one host.
	PerHostLimit int
	// SeenWithin is how recently a host must have been seen to receive work.
	SeenWithin time.Duration
	// CommandTTL bounds how long the start command waits for the host.
	CommandTTL time.Duration
}

// Validate checks the request shape; authority is decided by the store.
func (s WorkSessionStart) Validate() error {
	// The computer's chat has no memory (D-153): a start of it carries no context (R6-03).
	if s.Computer && (s.HostID == "" || s.ConversationID == "" || s.Project != "" || s.Context != "") {
		return ErrWorkSessionForbidden
	}
	n := utf8.RuneCountInString(s.Task)
	if s.Actor.ID == "" || s.RequestKey == "" || len(s.RequestKey) > 300 || s.ConversationID == "" || s.AgentID == "" ||
		s.Executor == "" || n > MaxWorkTaskRunes || utf8.RuneCountInString(s.Context) > MaxWorkContextRunes || len(s.SystemPrompt) > MaxWorkPromptBytes ||
		!ValidWorkKey(s.Key) || !ValidWorkProject(s.Project) || s.PerHostLimit < 1 ||
		(s.NewNativeID != "" && !ValidNativeID(s.NewNativeID)) ||
		(s.Profile != WorkProfileRead && s.Profile != WorkProfileWrite) || (s.FenceOnMiss && !s.LookupOnly) {
		return ErrInvalid
	}
	return nil
}

// LiveWorkSession is one tmux session a host reports.
type LiveWorkSession struct {
	Key           string
	Alive         bool
	AwaitingInput bool
	// Reason is the host's safe reason code of a running session.
	Reason string
	// Phase is [WorkPhaseShell] after the agent CLI exited into the shell,
	// otherwise [WorkPhaseAgent].
	Phase string
	// AgentExitCode is the CLI's exit code while Phase is shell.
	AgentExitCode *int
	// NativeID is the CLI's own session id once the host knows it.
	NativeID string
	// LoginID and LoginGeneration are the provider login of the computer the pane of NativeID runs on (IMPL-087 sessions v1), empty while
	// the host has not proven it; they are recorded with NativeID, never apart from it.
	LoginID         string
	LoginGeneration int64
	// LoginRefused is the canonical reason the provider refused the login of the pane ([LoginReason]); the next session starts new.
	LoginRefused string
}

// WorkConversationSummary counts one conversation's active sessions an
// actor may view; LatestStartedAt is the newest confirmed start.
type WorkConversationSummary struct {
	ConversationID  string
	Count           int
	LatestStartedAt *time.Time
}

// MainSessionRenewAge is how long a main session must stay untouched before
// a changed CLI version starts a new session instead of resuming it (owner
// decision, 5 Oct 2026).
const MainSessionRenewAge = 21 * 24 * time.Hour

// MainSessionPlan is how a chat message reaches a stopped main session.
type MainSessionPlan int

// Plans of [PlanMainSession].
const (
	// PlanResume continues the stopped native session.
	PlanResume MainSessionPlan = iota
	// PlanRenew starts a new session instead (version changed and untouched
	// for more than [MainSessionRenewAge]).
	PlanRenew
	// PlanNotResumable: there is no native session to continue.
	PlanNotResumable
	// PlanFresh starts a new session because the input names another model
	// than the stopped session was bound to ([PlanForInput]); the native id
	// of the old session is unavailable under the input runtime.
	PlanFresh
)

// PlanMainSession is the single rule of the owner decision of 5 Oct 2026: a
// stopped main session is resumed; only when the host's CLI version differs
// from the session's and the session was untouched for more than
// [MainSessionRenewAge] does a new session replace it. A session whose
// native id was never learned cannot be resumed, except one that never
// started (start_failed): it has no conversation to lose, so the next input
// starts a new session instead of leaving the chat without its session for
// good (IMPL-077: a computer's chat stayed «agent unavailable» after one
// refused start).
func PlanMainSession(main WorkSession, hostVersion string, lastTouched, now time.Time) MainSessionPlan {
	if main.CLIVersion != "" && hostVersion != "" && main.CLIVersion != hostVersion && now.Sub(lastTouched) > MainSessionRenewAge {
		return PlanRenew
	}
	if main.NativeID == "" {
		if main.State == WorkSessionStartFailed {
			return PlanFresh
		}
		return PlanNotResumable
	}
	return PlanResume
}

// ModelChanged reports whether the input's model contradicts the bound
// session's. An empty model on either side means unknown (a session stored
// before its model was recorded, or an input without a model), never a
// change: only two non-empty, different models count.
func ModelChanged(bound, model string) bool {
	return bound != "" && model != "" && bound != model
}

// BehaviorVersionChanged reports whether the input's pinned behavior version
// contradicts the bound session's. Version 0 on either side means unknown (a
// session stored before the version was recorded, or an input without one),
// never a change: only two known, different versions count.
func BehaviorVersionChanged(bound, version int64) bool {
	return bound > 0 && version > 0 && bound != version
}

// inputChanged reports whether an input contradicts the bound session in its
// model or its behavior version.
func inputChanged(bound WorkSession, model string, version int64) bool {
	return ModelChanged(bound.Model, model) || BehaviorVersionChanged(bound.BehaviorVersion, version)
}

// PlanForInput is the plan of [PlanMainSession] adjusted to the input: a
// changed behavior version or model starts a fresh session. A model's
// successor keeps the session when the host's CLI version supports the
// transition, even when a CLI upgrade and an old session would normally
// require renewal. Unknown or unchanged fields keep the original plan.
func PlanForInput(plan MainSessionPlan, bound WorkSession, model string, version int64, resumeSuccessor bool) MainSessionPlan {
	if plan == PlanRenew && bound.NativeID != "" && resumeSuccessor &&
		!BehaviorVersionChanged(bound.BehaviorVersion, version) && models.Inherits(bound.Model, model) {
		return PlanResume
	}
	if plan != PlanResume {
		return plan
	}
	if BehaviorVersionChanged(bound.BehaviorVersion, version) ||
		(ModelChanged(bound.Model, model) && (!resumeSuccessor || !models.Same(bound.Model, model))) {
		return PlanFresh
	}
	return plan
}

// StopsForInput reports whether an input naming model and behavior version
// stops the bound session instead of reaching it: a running (not yet
// stopping) session whose model or behavior version is known and differs from
// the input's. The stop is the usual one; the input becomes a chat turn. An
// unknown model or version on either side never stops a session.
func StopsForInput(bound WorkSession, model string, version int64) bool {
	return inputChanged(bound, model, version) && bound.State.Active() && bound.State != WorkSessionStopping
}

// Work session input states (the chat → main session route).
const (
	InputQueued      = "queued"
	InputTyped       = "typed"
	InputAnswering   = "answering"
	InputAnswered    = "answered"
	InputUndelivered = "undelivered"
)

// InputTerminal reports whether an input state admits no further change.
func InputTerminal(state string) bool { return state == InputAnswered || state == InputUndelivered }

// inputRank orders the non-terminal input states; a late report never moves
// an input back.
func inputRank(state string) int {
	switch state {
	case InputQueued:
		return 1
	case InputTyped:
		return 2
	case InputAnswering:
		return 3
	case InputAnswered, InputUndelivered:
		return 4
	}
	return 0
}

// InputAdvances reports whether next is a forward move from current.
func InputAdvances(current, next string) bool {
	return !InputTerminal(current) && inputRank(next) > inputRank(current)
}

// WorkSessionInputStart is a validated chat input for the main session of
// a conversation, with the agent behavior a resumed session starts with.
type WorkSessionInputStart struct {
	// ExpectedHostID pins an internal signal to its computer, never a newly selected host.
	ExpectedHostID     string
	ExpectedGeneration int64
	// ToolScope pins the source-owned product catalog for this automatic input.
	ToolScope      *producttools.WorkScopeRef `json:"toolScope,omitempty"`
	Actor          WorkSessionActor
	CommandID      string
	ConversationID string
	AgentID        string
	AgentName      string
	BehaviorDigest string
	// BehaviorVersion is the pinned published version of the agent; 0 when unknown.
	BehaviorVersion int64
	SystemPrompt    string
	Executor        string
	Model           string
	Effort          string
	SourceMessageID string
	Text            string
	// Key is a new opaque tmux key for a resumed session; the caller generates it.
	Key string
	// NewNativeID is the native id a new Claude session gets.
	NewNativeID string
	// PerHostLimit, SeenWithin and CommandTTL bound a resumed session's
	// start like [WorkSessionStart]; InputTTL bounds the input command.
	PerHostLimit int
	SeenWithin   time.Duration
	CommandTTL   time.Duration
	InputTTL     time.Duration
	// Now is the decision time of [PlanMainSession].
	Now time.Time
}

// Validate checks the request shape; authority is decided by the store.
func (s WorkSessionInputStart) Validate() error {
	if (s.Actor.Kind != "" && s.Actor.Kind != "system_signal") || (s.Actor.Kind == "system_signal" && (s.ExpectedHostID == "" || s.ExpectedGeneration <= 0 || s.Actor.Admin)) {
		return ErrInvalid
	}
	if r := s.ToolScope; r != nil && (r.TaskID != s.CommandID || r.Digest == "" || r.Deadline.IsZero() || r.InputBytes != int64(len(s.Text)) || r.InputBytes <= 0 || r.InputBytes+producttools.ToolFramingBytes >= producttools.MainReadBytes) {
		return ErrInvalid
	}
	if s.Actor.ID == "" || s.CommandID == "" || len(s.CommandID) > 128 || s.ConversationID == "" || s.AgentID == "" ||
		s.Executor == "" || s.SourceMessageID == "" || s.Text == "" || utf8.RuneCountInString(s.Text) > MaxWorkTaskRunes ||
		len(s.SystemPrompt) > MaxWorkPromptBytes || !ValidWorkKey(s.Key) || s.PerHostLimit < 1 || s.InputTTL <= 0 ||
		(s.NewNativeID != "" && !ValidNativeID(s.NewNativeID)) {
		return ErrInvalid
	}
	return nil
}

// WorkSessionInputOutcome is how a chat input was taken: queued into a main
// session (SessionID, Note), no main session, or an ordinary chat turn with
// a shown Reason.
type WorkSessionInputOutcome struct {
	Outcome   string
	Reason    string
	Note      string
	SessionID string
	Replayed  bool
	// HostID is the host to wake when the input was queued.
	HostID string
}

// Input outcomes of [WorkSessionInputOutcome].
const (
	InputOutcomeQueued   = "queued"
	InputOutcomeNoMain   = "no_main"
	InputOutcomeFallback = "fallback"
)

// WorkSessionInput is one chat input's progress as Orchestrator stores it.
type WorkSessionInput struct {
	// Delivery survives host-command body purge and binds exact native evidence.
	Delivery        *answerpassport.NativeDelivery
	CommandID       string
	SessionID       string
	ConversationID  string
	SourceMessageID string
	State           string
	Reason          string
	Note            string
	NativeID        string
	Reply           string
	Usage           *WorkInputUsage
	Version         int64
}

// WorkInputUsage is the token usage of the turn that answered an input.
type WorkInputUsage struct {
	InputTokens, CachedInputTokens, OutputTokens int64
}

// WorkInputInvalidation is a signed product-origin source mutation. A missing
// input is fenced too, so a racing Submit cannot queue old text afterwards.
type WorkInputInvalidation struct {
	ConversationID, CommandID, SourceMessageID, Reason string
	TTL                                                time.Duration
}
