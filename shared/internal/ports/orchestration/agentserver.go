package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Errors of an [AgentServer].
var (
	// ErrSteerUnsupported leaves a running SDK request untouched. A later input waits its turn.
	ErrSteerUnsupported = errors.New("active turn does not support steering")
	// ErrNoActiveTurn reports a steer that found no running turn, or a turn other than the expected one: the turn has ended, and
	// the caller starts a new turn with the same input instead.
	ErrNoActiveTurn = errors.New("no active turn to steer")
	// ErrNativeImageUnavailable reports that the selected runtime account cannot start native image generation.
	ErrNativeImageUnavailable = errors.New("native image generation is unavailable for the selected account")
	// ErrThreadNotFound reports a thread the server does not know (a resume of a thread whose rollout is gone).
	ErrThreadNotFound = errors.New("thread not found")
	// ErrServerExited reports a call to a server whose process has ended; every pending call returns it too.
	ErrServerExited = errors.New("agent server exited")
)

// AgentServerLauncher starts one long-lived agent server process (Codex `app-server` over stdio, IMPL-083): one process per
// principal home serves many threads. The process runs until [AgentServer.Close] or until it exits by itself.
type AgentServerLauncher interface {
	Launch(ctx context.Context, spec AgentServerSpec) (AgentServer, error)
}

// AgentServerSpec describes the process of an agent server: the resolved binary, the environment (CODEX_HOME and HOME of the
// principal, PATH), the working directory and the principal of the launcher (D-92 item 9). It never carries a service key.
type AgentServerSpec struct {
	// RequireTurnAcknowledgment keeps SDK work queued until the loop has durably saved the turn id.
	RequireTurnAcknowledgment bool
	// Executable retains the resolved identity when Bin is a profile launcher.
	Executable Binary
	Bin        string
	Env        []string
	Dir        string
	Principal  string
	// LoginBind names the provider whose login the launcher binds into the server's run as one file (IMPL-059 B2b); empty keeps
	// the server on its own home. Journals are the kept directories of that run, one --journal each. An isolated host sets both
	// for a principal, with Dir and the environment inside the launcher's session tree (IMPL-083 F01).
	LoginBind string
	Journals  []string
	// LauncherTurn is the launcher unit id of the server's run: 32 lower-case hex characters, or empty for a random one. An isolated
	// host names it when the CLI folder of the run is attempts/<turn>/cli, because the launcher refuses a CLI folder of another turn
	// (IMPL-083 F01).
	LauncherTurn string
	// ClientName and ClientVersion identify the host to the server in initialize.
	ClientName    string
	ClientVersion string
	// Settings are the CLI's -c key=value settings of the process (the execution profile of a chat turn, IMPL-083 Assignment), passed as
	// argv after "app-server".
	Settings []string
	// ToolCalls answers the server's requests for the dynamic tools of a thread (item/tool/call). The adapter calls it in its own
	// goroutine per request and writes the result as the response; a nil handler, a handler error or a panic answers
	// {success:false}. Initialize always asks for the experimental API, which dynamic tools need (codex-cli 0.174.0).
	ToolCalls func(ctx context.Context, call ToolCall) ToolResult
	// NativeCalls decides whether a provider's native call is permitted. A nil handler denies every call.
	NativeCalls func(ctx context.Context, call NativeCall) NativeVerdict
	// SkillRoots lists the owner's skill directories the provider can expose to a computer thread.
	SkillRoots []string
}

// NativeCall identifies a provider-native request and the thread and turn asking for approval.
type NativeCall struct {
	ThreadID       string
	ParentThreadID string
	TurnID         string
	CallID         string
	// Tool is the provider's original tool name.
	Tool string
	// Class is command, files, web_page, web_search or unknown.
	Class string
}

// NativeVerdict returns the permission decision and the machine-readable code and model-facing text of a refusal.
type NativeVerdict struct {
	Allow bool
	Code  string
	Text  string
}

// DynamicTool is one tool a thread declares to the model (thread/start dynamicTools): the host serves its calls itself.
type DynamicTool struct {
	Name        string
	Description string
	// InputSchema is the JSON Schema of the arguments.
	InputSchema json.RawMessage
}

// ToolCall is one call of a dynamic tool by the model. ThreadID, TurnID and CallID are the server's own ids of the call, stable
// for the call: together they are the idempotency key of its effect (IMPL-083 F1).
type ToolCall struct {
	ThreadID  string
	TurnID    string
	CallID    string
	Tool      string
	Arguments json.RawMessage
	// Searched says that the provider searched the web in this thread before the call. The event of the search comes on another channel and may
	// be read after the call.
	Searched bool
	// SearchedNow reports a provider search in this turn, even if its event is still queued.
	SearchedNow bool
}

// ToolResult is the answer to a [ToolCall]: Text goes back to the model as the tool output; Success false with Text tells the
// model the call was refused and why.
type ToolResult struct {
	Success bool
	Text    string
	// Image carries the encoded image of an image-reading tool.
	Image []byte
	// Foreign marks an answer with another person's words; the host remembers that the thread has read them (D-227 item 4). It is not sent on.
	Foreign bool
}

// AgentServer is one running agent server. All methods are safe for concurrent use; requests are matched to responses by id.
// Events of every thread arrive on one channel, in the order the server wrote them; the channel is closed when the process
// exits, after which every method returns [ErrServerExited].
type AgentServer interface {
	// StartThread opens a new thread and returns its id.
	StartThread(ctx context.Context, spec ThreadSpec) (threadID string, err error)
	// ResumeThread loads a thread kept by the server (its rollout on disk) with the same spec; [ErrThreadNotFound] when it is gone.
	ResumeThread(ctx context.Context, threadID string, spec ThreadSpec) error
	// StartTurn starts a turn with one user input and returns the turn id.
	StartTurn(ctx context.Context, threadID string, in TurnInput) (turnID string, err error)
	// SteerTurn adds one user input to the running turn expectedTurnID; [ErrNoActiveTurn] when that turn is not running.
	SteerTurn(ctx context.Context, threadID, expectedTurnID string, in TurnInput) (turnID string, err error)
	// InterruptTurn stops a running turn; an ended turn is not an error.
	InterruptTurn(ctx context.Context, threadID, turnID string) error
	// UserMessages lists the user messages of a thread that carry a client id, with the turn each belongs to and that turn's
	// status, newest last. It reads the server's own history (thread/items or thread/turns), so a host restart can tell an input
	// the model already saw from one it never got.
	UserMessages(ctx context.Context, threadID string) ([]ThreadUserMessage, error)
	// Events delivers the notifications of all threads.
	Events() <-chan AgentEvent
	// Done is closed when the process has exited.
	Done() <-chan struct{}
	// Close ends the process (TERM, then KILL after its grace) and waits for it.
	Close() error
}

// ThreadSpec is the fixed configuration of a thread: the system prompt, model and effort, sandbox and approval policy, working
// directory, and extra server configuration (MCP servers of the session, as the CLI's -c keys: mcp_servers.<name>.url and so on).
type ThreadSpec struct {
	Cwd              string
	BaseInstructions string
	Model            string
	Effort           string
	// Sandbox is read-only, workspace-write or danger-full-access; ApprovalPolicy is never for an unattended host.
	Sandbox        string
	ApprovalPolicy string
	Config         map[string]any
	// Ephemeral threads keep no rollout and cannot be resumed; a live assistant session is never ephemeral.
	Ephemeral bool
	// DynamicTools are the host-served tools of the thread.
	DynamicTools []DynamicTool
	// GenerateImages admits generation in a dedicated thread for one authorized image request.
	GenerateImages bool
	// Hands enables provider-native calls subject to the host's approval handler.
	Hands bool
}

// TurnInput is one user input of a turn. ClientMessageID is the idempotency key the server stores with the message
// (userMessage.clientId): the host passes the id of the input command, so [AgentServer.UserMessages] can find it after a restart.
// Images are local paths the server reads.
type TurnInput struct {
	// ProviderAPIKey is present only in memory for an admitted own-key SDK turn.
	ProviderAPIKey  string `json:"-"`
	ClientMessageID string
	Text            string
	Images          []string
	// Audio is the staged recording for an executor that accepts local audio.
	Audio string
	// ImagePrompt is the exact current human request admitted by the product, without conversation history.
	ImagePrompt string
	// Effort and Model override the thread's values for this turn when not empty.
	Effort string
	Model  string
}

// ThreadUserMessage is one user message of a thread as the server keeps it.
type ThreadUserMessage struct {
	ClientMessageID string
	TurnID          string
	// TurnStatus is the server's status of the turn: inProgress, completed, interrupted or failed.
	TurnStatus string
}

// WebSearchTool is the name the tool events of Codex give its hosted web search.
const WebSearchTool = "web_search"

// AgentEventKind names an [AgentEvent].
type AgentEventKind string

// Kinds of [AgentEvent].
const (
	// AgentTurnStarted: a turn of ThreadID began (TurnID).
	AgentTurnStarted AgentEventKind = "turn_started"
	// AgentTurnCompleted: the turn ended; Status is completed, interrupted or failed, Error the server's message for a failure.
	AgentTurnCompleted AgentEventKind = "turn_completed"
	// AgentMessageCompleted: the model finished one message of its own (Text) outside tools.
	AgentMessageCompleted AgentEventKind = "agent_message"
	// AgentImageCompleted carries one validated JPEG from the provider's completed image output.
	AgentImageCompleted AgentEventKind = "agent_image"
	// AgentNativeUnasked reports a native call that succeeded without the host's approval.
	AgentNativeUnasked AgentEventKind = "native_unasked"
	// AgentUserMessageCompleted: a user input became part of the turn (ClientMessageID): the model sees it from now on.
	AgentUserMessageCompleted AgentEventKind = "user_message"
	// AgentToolCallStarted and AgentToolCallCompleted: an MCP or dynamic tool call of the turn (Tool names server.tool for MCP,
	// the tool name for a dynamic tool).
	AgentToolCallStarted   AgentEventKind = "tool_started"
	AgentToolCallCompleted AgentEventKind = "tool_completed"
	// AgentTokenUsage: the thread's token counters changed (Usage).
	AgentTokenUsage AgentEventKind = "token_usage"
	// AgentServerError: the server reported an error not tied to a request (Error).
	AgentServerError AgentEventKind = "error"
)

// AgentEvent is one notification of the server, reduced to what the host acts on. Raw keeps nothing: texts the model wrote
// are in Text only for [AgentMessageCompleted].
type AgentEvent struct {
	Kind            AgentEventKind
	ThreadID        string
	TurnID          string
	ClientMessageID string
	Text            string
	Image           []byte
	Tool            string
	Status          string
	Error           string
	// ErrorKind is the kind of the failure the host acts on (see [ErrorKind]); it is set for a failed turn_completed and for an
	// error event, and is empty otherwise.
	ErrorKind ErrorKind
	// LimitUntil is the reset the provider gave with ErrorKindRateLimit; zero when it gave none.
	LimitUntil time.Time
	Usage      *AgentUsage
	At         time.Time
}

// AgentUsage is the token usage the server reports for a thread: totals so far and those of the last turn.
type AgentUsage struct {
	InputTokens       int64
	CachedInputTokens int64
	OutputTokens      int64
}
