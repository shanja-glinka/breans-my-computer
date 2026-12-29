package worksessionv1

import (
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workerprofilev1"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Control routes served by Orchestrator to Messenger (route class
// [RouteClass], issuer breans.messenger).
const (
	StartPath = wire.MachinePathPrefix + "work-sessions:start"
	ListPath  = wire.MachinePathPrefix + "work-sessions:list"
	// ActionPathFormat takes the session id and a verb: stop, interrupt,
	// attach, access or dismiss.
	ActionPathFormat = wire.MachinePathPrefix + "work-sessions/%s:%s"
	// SummaryPath reports the actor's active sessions per conversation (the
	// conversation list preview, 08 §1).
	SummaryPath = wire.MachinePathPrefix + "work-sessions:summary"
	// InputPath types a chat message of a personal conversation into the
	// conversation's main session (owner decision, 5 Oct 2026): it queues
	// the input, resumes a stopped main session or tells Messenger to answer
	// with an ordinary chat turn.
	InputPath = wire.MachinePathPrefix + "work-sessions:input"
	// RouteClass is the assertion route of the control routes.
	RouteClass = "work_session"
)

// StatesPath is served by Messenger to Orchestrator (route class
// [RouteClass], issuer breans.orchestrator): session state changes for the
// realtime leg of the people who may view them.
const StatesPath = wire.MachinePathPrefix + "work-sessions:states"

// InputsPath is served by Messenger to Orchestrator (route class
// [RouteClass], issuer breans.orchestrator): the progress and final answer
// of chat inputs typed into main sessions.
const InputsPath = wire.MachinePathPrefix + "work-sessions:inputs"

// StateChange is one session state for its viewers; no terminal bytes.
type StateChange struct {
	SessionID        string   `json:"sessionId"`
	ConversationID   string   `json:"conversationId"`
	State            string   `json:"state"`
	Reason           string   `json:"reason,omitempty"`
	WriterGeneration int64    `json:"writerGeneration"`
	UpdatedAt        string   `json:"updatedAt"`
	Viewers          []string `json:"viewers"`
	// Phase is what the session pane runs: [PhaseAgent] or [PhaseShell].
	Phase string `json:"phase,omitempty"`
	// Kind is [KindShell] for the read-only terminal of a work (empty: agent).
	Kind string `json:"kind,omitempty"`
	// AgentExitCode is the exit code of the agent CLI while Phase is shell.
	AgentExitCode *int `json:"agentExitCode,omitempty"`
	// StartedAt is when the host confirmed the process; empty before. The
	// session's conversation counts it as activity (08 §1, owner 5 Oct 2026).
	StartedAt string `json:"startedAt,omitempty"`
}

// StatesRequest carries a batch of state changes (at most 500).
type StatesRequest struct {
	wire.Header
	Changes []StateChange `json:"changes"`
}

// CodeUnavailable refuses a start no permitted host, principal, slot or
// capacity can take now (HTTP 409 through machinehttp).
const CodeUnavailable wire.Code = "work_session_unavailable"

// Action verbs of [ActionPathFormat].
const (
	VerbStop      = "stop"
	VerbInterrupt = "interrupt"
	VerbAttach    = "attach"
	VerbAccess    = "access"
	// VerbDismiss removes an ended session from the actor's own list.
	VerbDismiss = "dismiss"
)

// ActionPath returns the route of one verb on one session.
func ActionPath(sessionID, verb string) string {
	return fmt.Sprintf(ActionPathFormat, sessionID, verb)
}

// Terminal data-plane routes of Orchestrator (WebSocket upgrades).
const (
	// HostLinkPathFormat is the one outbound link of a host; it takes the host id.
	HostLinkPathFormat = wire.MachinePathPrefix + "hosts/%s/terminal:link"
	// AttachPath is the BFF leg of one browser attach.
	AttachPath = wire.MachinePathPrefix + "work-sessions:terminal"
	// TerminalRouteClass is the assertion route of the BFF upgrade; the host
	// link is signed with the host route class of its machine key.
	TerminalRouteClass = "terminal"
	// IssuerBFF names the BFF→Orchestrator machine pair (key BFF_ORCH_KEY).
	IssuerBFF = "breans.bff"
)

// HostLinkPath returns the link route of a host.
func HostLinkPath(hostID string) string { return fmt.Sprintf(HostLinkPathFormat, hostID) }

// Host command kinds delivered through the existing host command inbox.
const (
	CommandStart     = "work_session_start"
	CommandInterrupt = "work_session_interrupt"
	CommandStop      = "work_session_stop"
	// CommandInput types one chat message into a main session ([InputArgs]);
	// the host reports its progress and the agent's final answer as the
	// command's result ([InputResult]).
	CommandInput = "work_session_input"
	// CommandInputCancel invalidates one exact product input, never another turn.
	CommandInputCancel = "work_session_input_cancel"
	// CommandStartShell starts the read-only terminal of a work ([ShellStartArgs], IMPL-071 Z5). It is a command of its own: a host
	// that does not know it cannot start it as an ordinary session, and [StartArgs] carries no work.
	CommandStartShell = "work_shell_start"
)

// Session kinds. A shell session has no agent, no principal and no CLI: it is an interactive bash inside the sandbox of a
// work folder, read only (IMPL-071 Z5).
const (
	KindAgent = "agent"
	KindShell = "shell"
	// KindComputer is the personal computer terminal, without a work binding.
	KindComputer = "computer"
)

// Routes of the read-only terminal of a work, served by Orchestrator to Messenger (route class [RouteClass]).
const (
	// ShellOpenPath opens the terminal of a work or returns the one already open for the same binding.
	ShellOpenPath = wire.MachinePathPrefix + "work-shells:open"
	// ShellSyncPath tells Orchestrator the current binding of a work: a live shell of another computer or generation is revoked.
	ShellSyncPath = wire.MachinePathPrefix + "work-shells:sync"
	// ShellRevokePath is Core's call when the binding of a work changes (a move to another computer, a new generation): the live
	// terminals of the work that do not belong to the new binding are revoked at once, their open connections included.
	ShellRevokePath = wire.MachinePathPrefix + "work-shells:revoke"
	// ShellLivePath lists the live terminals, for the periodic reconciliation Core runs as the safety net of a revoke it could not deliver.
	ShellLivePath = wire.MachinePathPrefix + "work-shells:live"
)

// CodeShellRevoked refuses attach and input to a shell of a binding the work no longer has (HTTP 409 through machinehttp).
const CodeShellRevoked wire.Code = "work_shell_revoked"

// Reasons of a refused or ended shell.
const (
	// ReasonRevoked: the work was bound elsewhere or its folder changed; the shell is closed for the person.
	ReasonRevoked = "revoked"
	// ReasonGenerationChanged is the host's refusal of a start whose folder binding is not the one the command named.
	ReasonGenerationChanged = "generation_changed"
)

// MaxShellsPerHost bounds the live shell sessions of one computer.
const MaxShellsPerHost = 2

// ShellOpenRequest asks Orchestrator for the terminal of a work. The binding (computer and generations) is what Core holds
// for the owner's work, never what a conversation record says. RequestKey makes a repeat return the same session.
type ShellOpenRequest struct {
	// Kind is computer for the owner's home terminal; empty means the existing work shell.
	Kind string `json:"kind,omitempty"`
	wire.Header
	Actor          Actor  `json:"actor"`
	RequestKey     string `json:"requestKey"`
	ConversationID string `json:"conversationId"`
	WorkID         string `json:"workId"`
	HostID         string `json:"hostId"`
	// ContainerID is Core's container of the work: the computer finds the folder by it. WorkID stays the key of authorization.
	ContainerID string `json:"containerId"`
	// BindingGeneration is the worker generation of the binding in Core; FolderGeneration is the generation of the folder binding
	// on the computer when Core knows it (zero: the computer reads its own and keeps it steady while it starts).
	BindingGeneration int64 `json:"bindingGeneration"`
	FolderGeneration  int64 `json:"folderGeneration,omitempty"`
}

// ShellSyncRequest reports the current binding of a work to Orchestrator. An empty HostID means the work has no computer.
type ShellSyncRequest struct {
	wire.Header
	Actor             Actor  `json:"actor"`
	WorkID            string `json:"workId"`
	HostID            string `json:"hostId"`
	BindingGeneration int64  `json:"bindingGeneration"`
}

// ShellRevokeRequest is Core's report of the binding a work has now (ShellRevokePath). The owner is named by Core, which is the authority
// of the binding. An empty HostID means the work has no computer. The answer is a [ShellSyncResponse].
type ShellRevokeRequest struct {
	wire.Header
	OwnerID           string `json:"ownerId"`
	WorkID            string `json:"workId"`
	HostID            string `json:"hostId"`
	BindingGeneration int64  `json:"bindingGeneration"`
}

// ShellLiveRequest asks for the live terminals (ShellLivePath).
type ShellLiveRequest struct{ wire.Header }

// LiveShell is one live terminal as Orchestrator holds it: its owner, work and the binding it was opened for.
type LiveShell struct {
	OwnerID           string `json:"ownerId"`
	WorkID            string `json:"workId"`
	HostID            string `json:"hostId"`
	BindingGeneration int64  `json:"bindingGeneration"`
}

// MaxLiveShells bounds the answer of ShellLivePath.
const MaxLiveShells = 500

// ShellLiveResponse lists at most [MaxLiveShells] live terminals, oldest first.
type ShellLiveResponse struct {
	wire.Header
	Shells []LiveShell `json:"shells"`
}

// ShellSyncResponse reports how many live shells the call revoked.
type ShellSyncResponse struct {
	wire.Header
	Revoked int `json:"revoked"`
}

// ShellStartArgs are the args of [CommandStartShell]. The computer takes the folder from its own binding of WorkID, never from
// the command; FolderGeneration, when set, is the generation the command expects of that binding.
type ShellStartArgs struct {
	// Kind is computer for the owner's home terminal; empty means the existing work shell.
	Kind string `json:"kind,omitempty"`
	// ConversationID is the conversation the terminal is opened from; its access is asked for by it (IMPL-125).
	ConversationID string `json:"conversationId,omitempty"`
	SessionID      string `json:"sessionId"`
	Key            string `json:"key"`
	WorkID         string `json:"workId"`
	// ContainerID is Core's container of the work: the id the computer resolves the folder by (the work id is not it).
	ContainerID      string `json:"containerId"`
	FolderGeneration int64  `json:"folderGeneration,omitempty"`
}

// Session phases: what the pane of a running session runs. After the agent
// CLI exits the same pane continues as an interactive shell in the same
// folder and sandbox until the person leaves it (owner decision, 5 Oct 2026).
const (
	PhaseAgent = "agent"
	PhaseShell = "shell"
)

// Session states (08 §8). Unreachable is never stored: it is derived at
// read time when the host has not reported the session recently.
const (
	StateStarting      = "starting"
	StateRunning       = "running"
	StateAwaitingInput = "awaiting_input"
	StateUnreachable   = "unreachable"
	StateStopping      = "stopping"
	StateEnded         = "ended"
	StateStartFailed   = "start_failed"
)

// Actor is the verified browser actor as Messenger saw it.
type Actor struct {
	// Kind is system_signal only for a trusted internal computer-card input.
	Kind string `json:"kind,omitempty"`
	ID   string `json:"id"`
	Role string `json:"role"`
}

// StartRequest asks Orchestrator to place one new session. RequestKey makes
// a repeated request return the same session. SystemPrompt is the private
// behavior instruction of the agent; it reaches only the host command.
type StartRequest struct {
	// Computer requests the owner's unsandboxed personal computer session.
	Computer bool `json:"computer,omitempty"`
	wire.Header
	Actor          Actor  `json:"actor"`
	RequestKey     string `json:"requestKey"`
	ConversationID string `json:"conversationId"`
	AgentID        string `json:"agentId"`
	AgentName      string `json:"agentName"`
	BehaviorDigest string `json:"behaviorDigest"`
	// BehaviorVersion is the pinned published version; 0 (omitted) is unknown.
	BehaviorVersion int64  `json:"behaviorVersion,omitempty"`
	SystemPrompt    string `json:"systemPrompt"`
	Executor        string `json:"executor"`
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	HostID          string `json:"hostId,omitempty"`
	Project         string `json:"project,omitempty"`
	Profile         string `json:"profile,omitempty"`
	Task            string `json:"task"`
	// Context goes before the task in the first input, as data; it is no part of the task or of its summary.
	Context string `json:"context,omitempty"`
	// LookupOnly returns the session an earlier request with this RequestKey placed, or not found; it never places one.
	LookupOnly bool `json:"lookupOnly,omitempty"`
	// FenceOnMiss, with LookupOnly, fences the request key when no session holds it, so a later start with it is refused.
	FenceOnMiss bool `json:"fenceOnMiss,omitempty"`
}

// Session is the public projection of one session for an actor.
type Session struct {
	// Private is the permanent conversation privacy scope; browsers cannot change it.
	Private          bool   `json:"private,omitempty"`
	ID               string `json:"id"`
	ConversationID   string `json:"conversationId"`
	AgentID          string `json:"agentId"`
	AgentName        string `json:"agentName"`
	HostID           string `json:"hostId"`
	Personal         bool   `json:"personal"`
	InitiatorID      string `json:"initiatorId"`
	Executor         string `json:"executor"`
	Model            string `json:"model"`
	Effort           string `json:"effort"`
	Project          string `json:"project"`
	Profile          string `json:"profile"`
	State            string `json:"state"`
	Reason           string `json:"reason,omitempty"`
	WriterGeneration int64  `json:"writerGeneration"`
	WriterID         string `json:"writerId,omitempty"`
	CanView          bool   `json:"canView"`
	CanInput         bool   `json:"canInput"`
	CanStop          bool   `json:"canStop"`
	CreatedAt        string `json:"createdAt"`
	UpdatedAt        string `json:"updatedAt"`
	EndedAt          string `json:"endedAt,omitempty"`
	// Phase is [PhaseAgent] or [PhaseShell] (empty from an older peer: agent).
	Phase string `json:"phase,omitempty"`
	// Kind is [KindAgent] (empty from an older peer) or [KindShell]; WorkID is the work of a shell.
	Kind   string `json:"kind,omitempty"`
	WorkID string `json:"workId,omitempty"`
	// Revoked is true for a shell whose binding the work no longer has: nothing attaches to it.
	Revoked bool `json:"revoked,omitempty"`
	// AgentExitCode is the agent CLI's exit code while Phase is shell.
	AgentExitCode *int `json:"agentExitCode,omitempty"`
	// DismissedAt is when the reading actor removed the ended session from
	// their list; empty while it is listed.
	DismissedAt string `json:"dismissedAt,omitempty"`
	// TaskSummary is the first line of the starting task (≤120 characters).
	TaskSummary string `json:"taskSummary"`
	// StartedAt is when the host first confirmed the process; empty before.
	StartedAt string `json:"startedAt,omitempty"`
	// Main is true for the main session of its conversation: chat messages
	// of the personal conversation are typed into it (owner, 5 Oct 2026).
	Main bool `json:"main,omitempty"`
	// Cursor is the opaque list position after this session.
	Cursor string `json:"cursor,omitempty"`
}

// SessionResponse carries one session.
type SessionResponse struct {
	wire.Header
	Session  Session `json:"session"`
	Replayed bool    `json:"replayed,omitempty"`
}

// ListRequest lists the sessions the actor may view, optionally of one
// conversation, newest first.
type ListRequest struct {
	wire.Header
	Actor          Actor  `json:"actor"`
	ConversationID string `json:"conversationId,omitempty"`
	ActiveOnly     bool   `json:"activeOnly,omitempty"`
	// IncludeDismissed also lists the ended sessions the actor dismissed.
	IncludeDismissed bool `json:"includeDismissed,omitempty"`
	Limit            int  `json:"limit"`
	// After is the opaque EndCursor of the previous page.
	After string `json:"after,omitempty"`
}

// ListResponse is one page of sessions.
type ListResponse struct {
	wire.Header
	Sessions    []Session `json:"sessions"`
	EndCursor   string    `json:"endCursor,omitempty"`
	HasNextPage bool      `json:"hasNextPage"`
}

// SummaryRequest asks for the actor's active viewable sessions per conversation.
type SummaryRequest struct {
	wire.Header
	Actor Actor `json:"actor"`
}

// ConversationSummary counts the actor's active viewable sessions of one
// conversation. LatestStartedAt is the newest confirmed start (empty while
// every one of them is still starting).
type ConversationSummary struct {
	ConversationID  string `json:"conversationId"`
	Count           int    `json:"count"`
	LatestStartedAt string `json:"latestStartedAt,omitempty"`
}

// SummaryResponse lists the conversations with active sessions (at most
// [MaxSummaryConversations]).
type SummaryResponse struct {
	wire.Header
	Conversations []ConversationSummary `json:"conversations"`
}

// MaxSummaryConversations bounds one summary response.
const MaxSummaryConversations = 500

// ActionRequest is the body of stop, interrupt and dismiss.
type ActionRequest struct {
	wire.Header
	Actor Actor `json:"actor"`
}

// AttachRequest asks for a one-use terminal ticket. Control takes the
// single writer role: the session's writer generation grows and every
// earlier writer becomes a viewer.
type AttachRequest struct {
	// Private is supplied only by Messenger after checking the conversation.
	Private bool `json:"private,omitempty"`
	wire.Header
	Actor   Actor `json:"actor"`
	Control bool  `json:"control"`
}

// AttachResponse carries the ticket the browser presents to the BFF
// terminal route; it expires quickly and is consumed once.
type AttachResponse struct {
	// Private is authenticated by the opaque ticket digest.
	Private bool `json:"private,omitempty"`
	wire.Header
	Ticket           string  `json:"ticket"`
	ExpiresAt        string  `json:"expiresAt"`
	Control          bool    `json:"control"`
	WriterGeneration int64   `json:"writerGeneration"`
	Session          Session `json:"session"`
}

// AccessRequest grants or changes another person's rights on a session;
// only the initiator may call it.
type AccessRequest struct {
	wire.Header
	Actor    Actor  `json:"actor"`
	PersonID string `json:"personId"`
	View     bool   `json:"view"`
	Input    bool   `json:"input"`
	Stop     bool   `json:"stop"`
}

// StartArgs are the args of [CommandStart]. Key is the opaque tmux session
// key; the host never accepts a key, path or command from a browser.
type StartArgs struct {
	// SignalOnly forbids every fresh-session fallback on an internal resume.
	SignalOnly bool `json:"signalOnly,omitempty"`
	// HelpOwner is set by Orchestrator only for the owner on a personal host.
	HelpOwner              bool   `json:"helpOwner,omitempty"`
	HelpAddress, HelpToken string `json:"-"`
	// Computer requests the owner's unsandboxed personal computer session.
	Computer bool `json:"computer,omitempty"`
	// ConversationID is the conversation of the session; a personal computer asks for its access by it (IMPL-125).
	ConversationID string `json:"conversationId,omitempty"`
	// ProductMCP is host-local launch configuration; bearer is never wire persisted.
	ProductMCPAddress string `json:"-"`
	ProductMCPToken   string `json:"-"`
	ProductMCPFile    string `json:"-"`
	RequireProductMCP bool   `json:"-"`
	SessionID         string `json:"sessionId"`
	Key               string `json:"key"`
	Executor          string `json:"executor"`
	Model             string `json:"model"`
	Effort            string `json:"effort"`
	AgentName         string `json:"agentName"`
	SystemPrompt      string `json:"systemPrompt"`
	Task              string `json:"task"`
	// Context goes before the task in the first input, as data (the memory of the conversation). It is kept apart from Task so the host
	// bounds each by its own limit and a session opened without a task still gets its own greeting. Only a host that announces
	// [CapabilityStartContextV1] for the executor gets it; an older host ignores the field, so the Orchestrator joins the context to
	// the task within the task's old bound for it, or leaves it out (review R4-01).
	Context string `json:"context,omitempty"`
	Project string `json:"project,omitempty"`
	Profile string `json:"profile,omitempty"`
	// Workspace is the opaque key of the session tree (work folder, home and
	// journal) the session uses; empty is Key. A resumed main session keeps
	// the workspace of the session it continues (same folder, owner 5 Oct 2026).
	Workspace string `json:"workspace,omitempty"`
	// ResumeNativeID continues this native CLI session (codex resume <id>,
	// claude --resume <id>) instead of starting a new one; the private
	// instructions are not typed again.
	ResumeNativeID string `json:"resumeNativeId,omitempty"`
	// NewNativeID is the id a new Claude session gets (--session-id); Codex
	// chooses its own id and the host reports it ([LiveSession.NativeID]).
	NewNativeID string `json:"newNativeId,omitempty"`
	// ResumeLoginID and ResumeLoginGeneration are the provider login of the computer, and its generation, the native session to resume
	// ran on, as the host reported it with that native id (IMPL-087 sessions v1). A host with provider logins resumes only on that login,
	// while it may still run; empty starts a new native session. An older Orchestrator never sends them.
	ResumeLoginID         string `json:"resumeLoginId,omitempty"`
	ResumeLoginGeneration int64  `json:"resumeLoginGeneration,omitempty"`
	// WorkerProfile names the worker profile snapshot the session runs under (IMPL-059 B8c). It carries references
	// only: the host fetches the document and the secret values over its signed channel, never from this command.
	WorkerProfile *workerprofilev1.Ref `json:"workerProfile,omitempty"`
}

// KeyArgs are the args of [CommandInterrupt] and [CommandStop].
type KeyArgs struct {
	SessionID string `json:"sessionId"`
	Key       string `json:"key"`
	// Workspace is the session tree of the key ([StartArgs.Workspace]).
	Workspace string `json:"workspace,omitempty"`
}

// ComputerInputResume authorizes recovering one existing owner-computer native session on its own host and principal.
// A recovery uses the same native journal and carries no product-tool credentials.
type ComputerInputResume struct {
	PrincipalID  string `json:"principalId"`
	NativeID     string `json:"nativeId"`
	Model        string `json:"model"`
	Effort       string `json:"effort"`
	AgentName    string `json:"agentName"`
	SystemPrompt string `json:"systemPrompt"`
}

// InputArgs are the args of [CommandInput]: one chat message for the main
// session Key. CommandID is Messenger's id of the input (its task id): the
// host types it at most once and answers only for it.
type InputArgs struct {
	// ComputerResume is set only for a human owner's input to this exact private computer session.
	ComputerResume *ComputerInputResume `json:"computerResume,omitempty"`
	// StopForSuccession lets the host fall back to chat if the terminal is idle.
	StopForSuccession bool `json:"stopForSuccession,omitempty"`
	// CredentialGeneration fences input-scoped signals against personal worker credential rotation.
	CredentialGeneration int64 `json:"credentialGeneration,omitempty"`
	// ActorRole is the authenticated role accepted by the session input owner.
	ActorRole string `json:"actorRole"`
	// ToolScope pins the source-owned product catalog for this automatic input.
	ToolScope *toolv1.WorkScopeRef `json:"toolScope,omitempty"`
	// ConversationID is the conversation of the session, for a session started before the computer kept it.
	ConversationID  string `json:"conversationId,omitempty"`
	SessionID       string `json:"sessionId"`
	Key             string `json:"key"`
	Workspace       string `json:"workspace,omitempty"`
	Executor        string `json:"executor"`
	CommandID       string `json:"commandId"`
	SourceMessageID string `json:"sourceMessageId"`
	Text            string `json:"text"`
}

// Input statuses: queued in the host's session queue, typed into the
// terminal, the agent answers it (its journal shows the turn), answered
// (final answer recorded), undelivered (Reason says why).
const (
	InputQueued      = "queued"
	InputTyped       = "typed"
	InputAnswering   = "answering"
	InputAnswered    = "answered"
	InputUndelivered = "undelivered"
)

// Input notes: how the main session took the input.
const (
	// NoteResumed: the stopped main session was resumed for the input.
	NoteResumed = "session_resumed"
	// NoteRenewed: a new main session replaced the old one (its CLI version
	// changed and it was untouched for more than 21 days, or the input names
	// another model than the stopped session was bound to).
	NoteRenewed = "session_renewed"
	// NoteRestarted: resuming failed, a new session took the input.
	NoteRestarted = "session_restarted"
)

// InputUsage is the token usage of the turn that answered an input, as the
// CLI journal recorded it.
type InputUsage struct {
	InputTokens       int64 `json:"inputTokens"`
	CachedInputTokens int64 `json:"cachedInputTokens,omitempty"`
	OutputTokens      int64 `json:"outputTokens"`
}

// InputResult is the host's report of a [CommandInput] (the command's
// result): Status, the native session that answered, the final answer Text
// of an answered input and an optional Note.
type InputResult struct {
	// ReportedRuntime is explicit journal evidence, never configured launch settings.
	ReportedRuntime *wire.NativeRuntime `json:"reportedRuntime,omitempty"`
	// NativeTurnID, ScopeDigest and ToolTraces are bounded enforcement receipts.
	NativeTurnID string         `json:"nativeTurnId,omitempty"`
	ScopeDigest  string         `json:"scopeDigest,omitempty"`
	ToolTraces   []toolv1.Trace `json:"toolTraces,omitempty"`
	Status       string         `json:"status"`
	NativeID     string         `json:"nativeId,omitempty"`
	Text         string         `json:"text,omitempty"`
	Usage        *InputUsage    `json:"usage,omitempty"`
	Note         string         `json:"note,omitempty"`
}

// MaxInputTextRunes bounds one chat input (the Messenger message limit).
const MaxInputTextRunes = 8000

// MaxReplyBytes bounds the final answer a host reports for one input.
const MaxReplyBytes = 256 << 10

// InputRequest asks Orchestrator to type a chat message into the main
// session of a personal conversation. CommandID makes a repeat return the
// same outcome. The behavior fields start a resumed session.
type InputRequest struct {
	ExpectedHostID     string `json:"expectedHostId,omitempty"`
	ExpectedGeneration int64  `json:"expectedGeneration,omitempty"`
	// ToolScope pins the source-owned product catalog for this automatic input.
	ToolScope *toolv1.WorkScopeRef `json:"toolScope,omitempty"`
	wire.Header
	Actor          Actor  `json:"actor"`
	CommandID      string `json:"commandId"`
	ConversationID string `json:"conversationId"`
	AgentID        string `json:"agentId"`
	AgentName      string `json:"agentName"`
	BehaviorDigest string `json:"behaviorDigest"`
	// BehaviorVersion is the pinned published version; 0 (omitted) is unknown.
	BehaviorVersion int64  `json:"behaviorVersion,omitempty"`
	SystemPrompt    string `json:"systemPrompt"`
	Executor        string `json:"executor"`
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	SourceMessageID string `json:"sourceMessageId"`
	Text            string `json:"text"`
}

// Input outcomes: queued into a main session; no main session (the
// message is an ordinary chat turn); fallback (an ordinary chat turn with
// Reason shown to the person).
const (
	OutcomeQueued   = "queued"
	OutcomeNoMain   = "no_main"
	OutcomeFallback = "fallback"
)

// Fallback reasons of [OutcomeFallback] (safe codes).
const (
	FallbackHostUnavailable = "session_host_unavailable"
	FallbackNotResumable    = "session_not_resumable"
	FallbackShell           = "session_shell"
	FallbackStopping        = "session_stopping"
	FallbackExecutorChanged = "session_executor_changed"
	// FallbackModelChanged: the input names another model than the active
	// session; that session is stopped and the next input starts a new one.
	FallbackModelChanged = "session_model_changed"
	// FallbackBehaviorChanged: the input pins another behavior version than
	// the active session; the same stop and restart as for a model change.
	FallbackBehaviorChanged = "session_behavior_changed"
	FallbackForbidden       = "session_forbidden"
)

// InputResponse is the outcome of an [InputRequest].
type InputResponse struct {
	wire.Header
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason,omitempty"`
	Note      string `json:"note,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Replayed  bool   `json:"replayed,omitempty"`
}

// InputChange is one input's progress for Messenger; Version grows with
// every change, so a repeated delivery is recognized.
type InputChange struct {
	// Delivery retains only compact exact-input metadata across result relay.
	Delivery        *wire.NativeDelivery `json:"delivery,omitempty"`
	CommandID       string               `json:"commandId"`
	SessionID       string               `json:"sessionId"`
	ConversationID  string               `json:"conversationId"`
	SourceMessageID string               `json:"sourceMessageId"`
	Status          string               `json:"status"`
	Reason          string               `json:"reason,omitempty"`
	Note            string               `json:"note,omitempty"`
	NativeID        string               `json:"nativeId,omitempty"`
	Text            string               `json:"text,omitempty"`
	Usage           *InputUsage          `json:"usage,omitempty"`
	Version         int64                `json:"version"`
}

// InputsRequest carries a batch of input changes (at most 100).
type InputsRequest struct {
	wire.Header
	Changes []InputChange `json:"changes"`
}

// Frame types. Browser↔BFF↔Orchestrator frames carry no AttachID; the host
// link multiplexes attaches by AttachID.
const (
	// FrameAttach is the first browser frame: Ticket, Control, Cols, Rows.
	FrameAttach = "attach"
	// FrameInput carries Data, WriterGeneration and CommandID. Data is the
	// exact key data of the terminal emulator (xterm onData): printable text
	// and every control sequence — Enter, Tab, Esc, Ctrl+<key> (C0 bytes such
	// as \x03), arrows and function keys (CSI/SS3), Alt (ESC prefix) and
	// bracketed paste. JSON escapes the control characters; the host writes
	// the decoded UTF-8 bytes to the pane unchanged.
	FrameInput = "input"
	// FrameScreen carries an owner-only screen request or response on a private computer attach.
	FrameScreen = "screen"
	// FrameResize carries Cols and Rows.
	FrameResize = "resize"
	// FrameControl carries Action: interrupt, detach or stop.
	FrameControl = "control"
	// FrameOutput carries Data as base64 terminal bytes.
	FrameOutput = "output"
	// FrameReplay carries Data as base64 of the current screen and bounded
	// history (tmux capture-pane), sent once before the first output.
	FrameReplay = "replay"
	// FrameState reports State, Reason, Phase, AgentExitCode, Mode, Writer
	// and WriterGeneration. It is sent when the attach opens and again on
	// every change: the writer, the phase (agent → shell after the CLI exits,
	// shell → agent after the person runs it again) and the state (ended when
	// the person left the shell or the session was stopped).
	FrameState = "state"
	// FrameInputAck reports Status accepted/rejected of one CommandID.
	FrameInputAck = "input_ack"
	// FrameClosed ends an attach with Reason.
	FrameClosed = "closed"
	// FrameError reports a refused request with Reason; the attach stays.
	FrameError = "error"

	// FrameOpen (orchestrator→host) opens AttachID on Key.
	FrameOpen = "open"
	// FrameWriter (orchestrator→host) sets the current WriterGeneration of Key.
	FrameWriter = "writer"
	// FrameWake (orchestrator→host) asks the host to poll its commands now.
	FrameWake = "wake"
	// FrameSessions (host→orchestrator) lists the live sessions of the host.
	FrameSessions = "sessions"
	// FrameRefusalsRecorded (orchestrator→host) answers a FrameSessions whose report the Orchestrator stored: its Sessions name, by Key and
	// LoginRefused, the refusals of the panes' logins that are now stored on their active sessions. Only then may the host stop such a pane
	// (IMPL-087 sessions v1). An empty one opens every link: it announces that this Orchestrator answers; a host that never gets it talks to
	// an older Orchestrator and counts a sent refusal as reported.
	FrameRefusalsRecorded = "refusals_recorded"
	// FrameOpened (host→orchestrator) confirms an attach.
	FrameOpened = "opened"
)

// Control actions of [FrameControl].
const (
	ActionInterrupt = "interrupt"
	ActionDetach    = "detach"
	ActionStop      = "stop"
)

// Attach modes and writer relations of [FrameState].
const (
	ModeView    = "view"
	ModeControl = "control"
	WriterSelf  = "self"
	WriterOther = "other"
	WriterNone  = "none"
)

// Input acknowledgement statuses: accepted means the bytes reached the
// terminal, never that the agent accepted the instruction (08 §4).
const (
	InputAccepted = "accepted"
	InputRejected = "rejected"
)

// Refusal and close reasons of frames.
const (
	ReasonStaleWriter = "stale_writer"
	ReasonReadOnly    = "read_only"
	// ReasonReauth is sent only when BFF_TERMINAL_INPUT_FRESHNESS is set;
	// by default control needs no recent sign-in (owner, 5 Oct 2026).
	ReasonReauth        = "reauth_required"
	ReasonTicket        = "ticket_invalid"
	ReasonDetached      = "detached"
	ReasonSessionEnded  = "session_ended"
	ReasonHostOffline   = "host_unreachable"
	ReasonSlowClient    = "slow_client"
	ReasonForbidden     = "forbidden"
	ReasonInvalidFrame  = "invalid_frame"
	ReasonAttachFailed  = "attach_failed"
	ReasonSessionLost   = "session_lost"
	ReasonUnauthorized  = "unauthenticated"
	ReasonServerClosing = "server_closing"
	ReasonTooManyViews  = "too_many_attaches"
)

// LiveSession is one tmux session a host reports.
type LiveSession struct {
	Key string `json:"key"`
	// Alive is false when the pane's program (the shell after the agent, or
	// a program without one) exited and only its final screen remains.
	Alive bool `json:"alive"`
	// AwaitingInput is true only when the program itself confirmed it waits
	// for input; it is never guessed from screen contents.
	AwaitingInput bool `json:"awaitingInput,omitempty"`
	// Reason is awaiting_user while a CLI question blocks the start task,
	// task_not_delivered when the task was never typed.
	Reason string `json:"reason,omitempty"`
	// Phase is [PhaseShell] after the agent CLI exited and the session's
	// shell took the pane, otherwise [PhaseAgent] (empty from an older host).
	Phase string `json:"phase,omitempty"`
	// AgentExitCode is the CLI's exit code while Phase is shell.
	AgentExitCode *int `json:"agentExitCode,omitempty"`
	// NativeID is the CLI's own session id (Codex rollout id, Claude session
	// id) once the host knows it.
	NativeID string `json:"nativeId,omitempty"`
	// LoginID and LoginGeneration are the provider login of the computer, and its generation, the pane of NativeID runs on (IMPL-087
	// sessions v1): read together with NativeID, empty while the host has not proven that the native session belongs to this pane.
	LoginID         string `json:"loginId,omitempty"`
	LoginGeneration int64  `json:"loginGeneration,omitempty"`
	// LoginRefused is the reason the provider refused the login of the pane ("login_refused:<cause>" or "provider_limit:<moment>"): the
	// pane stops, and the next session of its conversation starts new, never resumes this native session.
	LoginRefused string `json:"loginRefused,omitempty"`
}

// Frame is one terminal frame of any leg.
type Frame struct {
	// Devices says in a host report that the computer opens full access, terminals and the screen only by a signature of an approved device.
	Devices bool `json:"devices,omitempty"`
	// Variables advertises a computer that accepts encrypted registry changes.
	Variables bool `json:"variables,omitempty"`
	// ConversationID names, in an open frame, the conversation of the session: a session started before the computer kept it is bound to it.
	ConversationID string `json:"conversationId,omitempty"`
	// Screen advertises display support on host reports and selects the display instead of the PTY on a verified open.
	Screen bool `json:"screen,omitempty"`
	// ScreenOS identifies the host of a private screen reply, independently of the viewing device.
	ScreenOS string `json:"screenOS,omitempty"`
	// Private is supplied by Orchestrator on the redeemed attach state; browsers cannot set it.
	Private   bool   `json:"private,omitempty"`
	Type      string `json:"type"`
	AttachID  string `json:"attachId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Key       string `json:"key,omitempty"`
	Ticket    string `json:"ticket,omitempty"`
	// Page is the id of the page a browser's attach comes from (D-167 item 2): it travels in the first frame, never in the URL.
	// BFF reads it to judge a private terminal's unlock for that page and does not forward it.
	Page    string `json:"page,omitempty"`
	ActorID string `json:"actorId,omitempty"`
	// Role is the actor's role as BFF resolved it; browsers never set it.
	Role             string        `json:"role,omitempty"`
	Control          bool          `json:"control,omitempty"`
	Data             string        `json:"data,omitempty"`
	WriterGeneration int64         `json:"writerGeneration,omitempty"`
	CommandID        string        `json:"commandId,omitempty"`
	Cols             int           `json:"cols,omitempty"`
	Rows             int           `json:"rows,omitempty"`
	Action           string        `json:"action,omitempty"`
	Status           string        `json:"status,omitempty"`
	Reason           string        `json:"reason,omitempty"`
	State            string        `json:"state,omitempty"`
	Phase            string        `json:"phase,omitempty"`
	AgentExitCode    *int          `json:"agentExitCode,omitempty"`
	Mode             string        `json:"mode,omitempty"`
	Writer           string        `json:"writer,omitempty"`
	Sessions         []LiveSession `json:"sessions,omitempty"`
}

// Bounds of the terminal data plane.
const (
	// MaxFrameBytes bounds one decoded frame from a browser or the BFF.
	MaxFrameBytes = 64 << 10
	// MaxInputBytes bounds the Data of one input frame.
	MaxInputBytes = 16 << 10
	// MaxLinkFrameBytes bounds one host link frame (output chunks, replay).
	MaxLinkFrameBytes = 1 << 20
	// MinCols bounds terminal width from below.
	MinCols = 20
	// MaxCols bounds terminal width from above.
	MaxCols = 400
	// MinRows bounds terminal height from below.
	MinRows = 5
	// MaxRows bounds terminal height from above.
	MaxRows = 200
)

// ValidSize reports whether cols×rows is an accepted terminal size.
func ValidSize(cols, rows int) bool {
	return cols >= MinCols && cols <= MaxCols && rows >= MinRows && rows <= MaxRows
}

// InvalidateInputPath is origin-authorized source invalidation, not terminal access.
const InvalidateInputPath = wire.MachinePathPrefix + "work-sessions:invalidate-input"

// InputInvalidationRequest names the immutable Messenger task/input identity.
type InputInvalidationRequest struct {
	wire.Header
	ConversationID  string `json:"conversationId"`
	CommandID       string `json:"commandId"`
	SourceMessageID string `json:"sourceMessageId"`
	Reason          string `json:"reason"`
}

// InputCancelArgs instructs a host to fence one exact input. A control receipt
// does not claim that an already typed turn or its external effects stopped.
type InputCancelArgs struct {
	SessionID       string `json:"sessionId"`
	Key             string `json:"key"`
	Workspace       string `json:"workspace,omitempty"`
	CommandID       string `json:"commandId"`
	SourceMessageID string `json:"sourceMessageId"`
	Reason          string `json:"reason"`
}

// PrivateTicket reports the private marker bound into the stored digest of an opaque terminal ticket.
// Changing or stripping the marker makes redemption fail.
func PrivateTicket(ticket string) bool { return strings.HasPrefix(ticket, "private.") }

// PrivateConversationPath registers a permanent terminal privacy scope; only Messenger calls it.
const PrivateConversationPath = wire.MachinePathPrefix + "work-session-private-conversation"

// PrivateConversationRequest registers a conversation before Messenger marks it private.
type PrivateConversationRequest struct {
	wire.Header
	ConversationID string `json:"conversationId"`
}

// CapabilityStartContextV1 is the executor feature of a host that reads [StartArgs.Context] apart from the task and bounds each part
// by its own limit (review R4-01). It is a protocol marker of the host, never a capability a grant or a role can name.
const CapabilityStartContextV1 = "work_session_start_context_v1"

// OpenSessionGreeting is what a Codex session opened without a task types alone: one word back, then the agent waits for the person.
// It carries no memory; the next input from the conversation does (R5-01). English and short so it fits any conversation language. Only
// the host's launcher uses this text.
const OpenSessionGreeting = "Reply with one word: Ready. Then wait for my messages."
