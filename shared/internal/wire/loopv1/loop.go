// Package loopv1 is the contract of the assistant loop (IMPL-083, D-189): an owner's agent answers in a live session of its CLI
// on the owner's computer, and acts through tools the core serves. Messenger asks Orchestrator to deliver each input of a
// conversation into the session; Orchestrator queues it for the pinned host as a command and relays the input's progress back;
// the host serves the agent's tool calls by asking Orchestrator, which asks Messenger, to apply them.
//
// Idempotency (D-189 item 3): an input is keyed by its command id (the Messenger task id); an action of the agent by
// [ActionKey] (the server's thread, turn and call ids), so a repeated delivery, call or restart applies nothing twice.
package loopv1

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// RouteClass is the assertion route of every Messenger and Orchestrator route of the loop.
const RouteClass = "assistant_loop"

// Routes served by Orchestrator to Messenger (issuer breans.messenger).
const (
	// InputPath queues one input of a conversation into its assistant session, or answers fallback.
	InputPath = wire.MachinePathPrefix + "loops:input"
	// InvalidatePath withdraws a queued input whose source or quoted message changed (D-145), or cancels the task of an input:
	// a delivered input of a running turn interrupts the turn when it is the first input of that turn.
	InvalidatePath = wire.MachinePathPrefix + "loops:invalidate"
	// ForgetPath tells the hosts that the owner erased something the threads of a conversation read ([ForgetRequest]).
	ForgetPath = wire.MachinePathPrefix + "loops:forget"
)

// Routes served by Messenger to Orchestrator (issuer breans.orchestrator).
const (
	// InputsPath carries input changes ([InputsRequest]).
	InputsPath = wire.MachinePathPrefix + "loops:inputs"
	// ActPath applies one action of the agent ([ActRequest]).
	ActPath = wire.MachinePathPrefix + "loops:act"
	// WritePath decides one write of a session's operation under the conversation lock, and records its completion on the same
	// call ([WriteRequest]); Orchestrator is its only caller (IMPL-083 phase 1c §2).
	WritePath = wire.MachinePathPrefix + "loops:write"
	// ReadPath serves one text read tool call of the agent for the input it was offered for ([ScopedReadRequest]); Orchestrator is its
	// only caller (IMPL-083 phase 1c §3).
	ReadPath = wire.MachinePathPrefix + "loops:read"
)

// Host routes served by Orchestrator to the pinned host (host protocol authority).
const (
	// HostActPathFormat takes the host id: the host forwards one tool call of a session it holds.
	HostActPathFormat = wire.MachinePathPrefix + "hosts/%s/loops:act"
	// HostWritePathFormat takes the host id: the host asks Orchestrator for permission to write one operation, and repeats the call
	// with the outcome of that write (IMPL-083 phase 1c §2).
	HostWritePathFormat = wire.MachinePathPrefix + "hosts/%s/loops:write"
	// HostReadPathFormat takes the host id: the host asks Orchestrator for one text read tool call (IMPL-083 phase 1c §3).
	HostReadPathFormat = wire.MachinePathPrefix + "hosts/%s/loops:read"
)

// HostActPath returns the act route of a host.
func HostActPath(hostID string) string { return fmt.Sprintf(HostActPathFormat, hostID) }

// HostWritePath returns the write route of a host.
func HostWritePath(hostID string) string { return fmt.Sprintf(HostWritePathFormat, hostID) }

// HostReadPath returns the read route of a host.
func HostReadPath(hostID string) string { return fmt.Sprintf(HostReadPathFormat, hostID) }

// Host command kinds of the loop.
const (
	// CommandInputTools delivers an input with the write barrier and the frozen tool catalogue.
	CommandInputTools = "loop_input_tools_v1"
	// CommandInterrupt stops the running turn of a session ([InterruptArgs]).
	CommandInterrupt = "loop_interrupt"
)

// Capability is what a host announces when it runs assistant sessions: a Codex of the registry's app-server versions (D-152,
// IMPL-083 F12).
const Capability = "assistant_loop_v1"

const (
	// CapabilityWriteFence is the executor's ability to enforce the write barrier on actual CLI I/O.
	CapabilityWriteFence = "assistant_loop_write_fence_v1"
	// CapabilityTools is the executor's ability to serve the frozen live tool catalogue.
	CapabilityTools = "assistant_loop_tools_v1"
)

// RequiredCapabilities returns the executor capabilities needed at intake and claim. A nil
// result denotes an unrecognized command kind, which is ineligible for delivery.
func RequiredCapabilities(kind string) []string {
	switch kind {
	case CommandInputTools:
		return []string{Capability, CapabilityWriteFence, CapabilityTools}
	case CommandInputAssignment:
		return []string{Capability, CapabilityWriteFence, CapabilityTools, CapabilityAssignment}
	default:
		return nil
	}
}

// Input kinds.
const (
	// KindMessage is a message of the owner.
	KindMessage = "message"
	// KindReaction is the final state of people's reactions on the agent's messages after a quiet pause (D-188 item 7, F17).
	KindReaction = "reaction"
	// KindAssignment is a run of the agent's own assignment plan (D-187 item 4).
	KindAssignment = "assignment"
	// KindCommission is a scheduled run of the owner's commission (D-158).
	KindCommission = "commission"
)

// Bounds of the contract.
const (
	// MaxTextBytes bounds the text of one input.
	MaxTextBytes = 64 << 10
	// MaxCatchUpBytes bounds the messages after the session's last seen position an input carries (F8).
	MaxCatchUpBytes = 8 << 10
	// MaxBootstrapBytes bounds the opening pack of a new thread.
	MaxBootstrapBytes = 16 << 10
	// MaxSystemPromptBytes bounds the system prompt of a session.
	MaxSystemPromptBytes = 96 << 10
	// MaxArgumentsBytes bounds the arguments of one action.
	MaxArgumentsBytes = 64 << 10
	// MaxInputsBatch bounds the changes of one [InputsRequest].
	MaxInputsBatch = 100
	// MaxReceiptsQuery bounds the command ids of one loop lookup.
	MaxReceiptsQuery = 32
)

// Manifest is the fixed configuration of a session's thread: the system prompt (the agent's behaviour, the assistant layer and
// the format canon, assembled by the server; the host adds nothing), the runtime, and a digest over both and the tool list.
// A different digest starts a new thread.
type Manifest struct {
	SystemPrompt    string `json:"systemPrompt"`
	Digest          string `json:"digest"`
	BehaviorVersion int64  `json:"behaviorVersion,omitempty"`
	// BehaviorDigest identifies the frozen behavior snapshot.
	BehaviorDigest string `json:"behaviorDigest,omitempty"`
	Executor       string `json:"executor"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	// Generation counts the owner's erasures of the pair's memory and mood (F7): a new value starts a new thread. It is the pair
	// generation of [Basis].
	Generation int64 `json:"generation"`
	// BindingGeneration is the member's generation even when Role is nil.
	BindingGeneration int64 `json:"bindingGeneration,omitempty"`
	// Role is the owner's pinned role of the chat, frozen with the rest of the manifest (IMPL-083 phase 1c §1); nil when the chat has no
	// role. Only a new-format input may carry it (see [CheckInput]).
	Role *ManifestRole `json:"role,omitempty"`
	// Tools is the full dynamic tool catalogue, in the order sent to the CLI.
	Tools []ManifestTool `json:"tools,omitempty"`
	// WebSearch permits hosted public search for a new direct chat manifest.
	WebSearch bool `json:"webSearch,omitempty"`
	// GenerateImages admits a dedicated thread for the current person's explicit image request.
	GenerateImages bool `json:"generateImages,omitempty"`
	// ToolProfile identifies the checked Chat capability used to assemble Tools.
	ToolProfile string `json:"toolProfile,omitempty"`
	// HelperTextLimitRunes is the effective maxChars of the frozen Chat result
	// spec for a computer tool profile. Messenger copies ResultLimits.MaxRunes
	// from resultContract of that spec, including its legacy defaults.
	// The digest and InputArgs carry the limit to the host.
	HelperTextLimitRunes int `json:"helperTextLimitRunes,omitempty"`
	// Catalog is the digest of the product catalog the session was assembled with.
	Catalog string `json:"catalog,omitempty"`
	// Hands selects the thread profile that asks the host before native computer calls.
	Hands bool `json:"hands,omitempty"`
}

// Input is one input of a session as the agent reads it. Text is the rendered input (the new message with its reply block, a
// reaction state, or the run of a plan); CatchUp the messages between the session's last seen position and this input that
// reached the conversation by other routes; Bootstrap the opening pack used only when the host starts a new thread.
type Input struct {
	CommandID       string `json:"commandId"`
	Kind            string `json:"kind"`
	Seq             int64  `json:"seq"`
	SourceMessageID string `json:"sourceMessageId,omitempty"`
	SourceRevision  int64  `json:"sourceRevision,omitempty"`
	Position        int64  `json:"position,omitempty"`
	// Basis is the generations the input was admitted at (IMPL-083 phase 1c §1). Every input carries it, zeros included.
	Basis *Basis `json:"basis,omitempty"`
	Text  string `json:"text"`
	// ImagePrompt is the original source revision's exact request without the leading mention.
	ImagePrompt string `json:"imagePrompt,omitempty"`
	CatchUp     string `json:"catchUp,omitempty"`
	Bootstrap   string `json:"bootstrap,omitempty"`
	// Erased is the erasure mark of the pair (D-227 item 1): it goes up when a message is changed or deleted or the conversation is cleared,
	// and the host never goes on in a thread that began under another one. Unlike a generation it withdraws no input already accepted.
	Erased int64 `json:"erased,omitempty"`
	// Since are the notes and assignments of the pair with the time each last changed; an agent that goes on after a pause is told of those
	// that changed meanwhile, instead of the whole bootstrap. At most [MaxSinceNotes].
	Since []SinceNote `json:"since,omitempty"`
	// Card is set on an input that carries entries of its owner's card (D-227 item 3).
	Card *CardBasis `json:"card,omitempty"`
	// WithoutCard marks a run that writes to another person without a press: it never goes on in a thread that was given the card.
	WithoutCard bool `json:"withoutCard,omitempty"`
	// Foreign marks an input that brings another person's words into the session: a forwarded message, an attached picture or the result of a
	// computer task that read foreign content or could not prove otherwise (D-236).
	Foreign bool `json:"foreign,omitempty"`
	// ForeignHere marks another person's words in the message of this input itself: a forwarded message, a quote of one or an attached
	// picture. The report of a computer task of the agent's own helper does not set it (D-240).
	ForeignHere bool `json:"foreignHere,omitempty"`
	// HandsOff is HandsNotAsked when this input cannot authorize native computer calls.
	HandsOff string `json:"handsOff,omitempty"`
	// Assignment is the immutable mode and placement of an input admitted to Assignment.
	Assignment *AssignmentAdmission `json:"f3,omitempty"`
	// Choice carries the question's provenance independently of the accepted answer.
	Choice *ChoiceInput `json:"choice,omitempty"`
	// Initiative carries the evidence and permitted level of the initiative slot.
	Initiative *InitiativeInput `json:"initiative,omitempty"`
	// Watch carries the server context of a scheduled watch run.
	Watch *WatchInput `json:"watch,omitempty"`
	// Images are attachment ids of the input the host fetches by the existing attachment route.
	Images []string `json:"images,omitempty"`
	// SteerTurnID is the provider turn a group reaction froze when it was captured (IMPL-083 phase 5 M03). The host steers that turn only:
	// when its session works in another turn or in none, the input ends undelivered with UndeliveredTurnEnded and starts no turn. Empty
	// for every other input, whose bytes stay as before.
	SteerTurnID string `json:"steerTurnId,omitempty"`
	// SteerThreadID is the provider thread of that frozen turn, when the reaction saw it (IMPL-083 phase 5 R2-M-06): a turn id alone does not
	// prove the same turn in another thread, so the host steers only while its thread still matches. Messenger checks the session itself
	// before the handout. Empty without SteerTurnID.
	SteerThreadID string `json:"steerThreadId,omitempty"`
	// SteerFirstOfTurn is the first input of that frozen turn (IMPL-083 phase 5 R4-M-05): the host steers only while its active turn still began
	// with the same input. Empty without SteerTurnID, and for a reaction that froze no first input.
	SteerFirstOfTurn string `json:"steerFirstOfTurn,omitempty"`
	// Attachments describe the files of the input's source message (IMPL-083 phase 1b): Messenger fills them from Core's description of
	// the files for this command (Core's FetchURL bound to the command id); Orchestrator replaces FetchURL with a locator of its own
	// personal artifact route before the command reaches the host, so no Core bearer leaves it; the host fetches the full images
	// into the session's folder and gives them to the model with the input. A file without content keeps its status and reason only.
	Attachments []Attachment `json:"attachments,omitempty"`
	// TelegramScope is the chat of the Telegram dialog of the assignment a run serves (D-194 item 2). A turn that begins with such an input
	// reads and writes only that chat, and the computer tools are closed to it; empty for every other input.
	TelegramScope string `json:"telegramScope,omitempty"`
	// TelegramAccount is the Telegram account that watches that chat, 0 before its first report: the computer serves the run's Telegram
	// calls only while it is logged into this account, since the same chat reference names another chat in another account.
	TelegramAccount int64 `json:"telegramAccount,omitempty"`
	// TelegramGeneration is the binding of the dialog the run was prepared for; Messenger refuses its writes once the assignment was
	// bound anew. The computer does not use it.
	TelegramGeneration int64 `json:"telegramGeneration,omitempty"`
	// TelegramAssignment is the id of that assignment: the computer reads its chat only while its own latest list of dialogs still holds the
	// assignment with the same chat and binding.
	TelegramAssignment string `json:"telegramAssignment,omitempty"`
	// TelegramUntil is the time limit of the correspondence; the computer serves no Telegram call of the run after it.
	TelegramUntil *time.Time `json:"telegramUntil,omitempty"`
}

// SinceNote is one thing the server holds about the pair, with the time it last changed. Text is data, not an instruction.
type SinceNote struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// MaxSinceNotes and MaxSinceBytes bound the notes of one input.
const (
	MaxSinceNotes = 64
	MaxSinceBytes = 16 << 10
)

// Attachment is one file of an input: as Core described it for the command, the fetch locator excepted.
type Attachment struct {
	Own       bool   `json:"own,omitempty"`
	MediaID   string `json:"mediaId"`
	MessageID string `json:"messageId"`
	Name      string `json:"name,omitempty"`
	MIME      string `json:"mime,omitempty"`
	// Kind is image, document, or audio for one directly delivered recording.
	Kind string `json:"kind"`
	// Status is full, partial, unsupported or unreadable; only full and partial carry FetchURL.
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	// FetchURL is Core's signed locator in Messenger and Orchestrator, and Orchestrator's personal artifact locator on the host.
	FetchURL string `json:"fetchUrl,omitempty"`
}

// MaxInputAttachments bounds the files of one input; Messenger falls back to Chat for an input with more.
const MaxInputAttachments = 16

// InputRequest asks Orchestrator to deliver one input into the assistant session of (conversation, agent). A repeated
// CommandID returns the first outcome; another body under the same id is a conflict.
type InputRequest struct {
	wire.Header
	// CommandKind selects the accepted format; an empty kind names no format and is refused.
	CommandKind    string   `json:"commandKind,omitempty"`
	OwnerID        string   `json:"ownerId"`
	ConversationID string   `json:"conversationId"`
	AgentID        string   `json:"agentId"`
	AgentName      string   `json:"agentName"`
	Manifest       Manifest `json:"manifest"`
	Input          Input    `json:"input"`
	// Authority, BudgetOwnerID, RequesterID, ProductReservationKey, AuthorityEpoch and DeadlineAt are those of a chat turn's
	// orchv1.SubmitRequest for the same task: Orchestrator picks the host by the authority's route and asks Core for the permit of
	// this input exactly as for a chat turn (MSA-A01, D-92 item 8, D-151).
	Authority             *wire.ProviderAuthority `json:"providerAuthority,omitempty"`
	BudgetOwnerID         string                  `json:"budgetOwnerId"`
	RequesterID           string                  `json:"requesterId,omitempty"`
	ProductReservationKey string                  `json:"productReservationKey"`
	AuthorityEpoch        int64                   `json:"authorityEpoch"`
	DeadlineAt            time.Time               `json:"deadlineAt"`
	// Trace is the traceparent of the Messenger task (phase 0); the server keeps it with the input and never trusts a host's.
	Trace string `json:"trace,omitempty"`
}

// Input outcomes.
const (
	OutcomeQueued   = "queued"
	OutcomeFallback = "fallback"
)

// Fallback reasons (safe codes shown with the ordinary chat turn).
const (
	FallbackHostUnavailable = "loop_host_unavailable"
	FallbackForbidden       = "loop_forbidden"
	FallbackPermitDenied    = "loop_permit_denied"
	FallbackBasisChanged    = "message_basis_changed"

	// Named placement refusals (IMPL-084 phase 2-2d): each says why a loop input has no host, and the task ends blocked with it.
	FallbackHostUpdateRequired     = "host_update_required"
	FallbackExecutorUnsupported    = "executor_unsupported"
	FallbackCommandKindUnsupported = "command_kind_unsupported"
	FallbackProfileDenied          = "profile_denied"
	FallbackHostCommandUnsupported = "host_command_unsupported"
	FallbackHostCapabilityMissing  = "host_capability_missing"
	// UndeliveredTurnEnded is the reason a group reaction ends undelivered when the provider turn it froze is no longer the session's
	// active turn (IMPL-083 phase 5 M03): the reaction keeps only its state and wakes no new turn.
	UndeliveredTurnEnded = "turn_ended"
	// UndeliveredCLICrashed is the reason an input ends undelivered when the program of the agent ended under its turn and the turn had done
	// nothing: no action began and nothing reached the person, so the message may be repeated at once and holds no later one.
	UndeliveredCLICrashed = "cli_crashed"
	// UndeliveredTurnFailed is the reason an input ends undelivered when the provider failed its turn for a cause without a word of its own and
	// the turn had done nothing, as with [UndeliveredCLICrashed].
	UndeliveredTurnFailed = "turn_failed"
	// ReasonReplyRefused is the reason the inputs of a turn end outcome_unknown when the server refused the turn's say (or another visible
	// action) definitely and nothing else reached the person (IMPL-087 live r3): Messenger ends the task failed with it, and the chat shows the
	// cause and what to do instead of silence.
	ReasonReplyRefused = "reply_refused"
)

// InputResponse is the outcome of an [InputRequest].
type InputResponse struct {
	wire.Header
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Replayed  bool   `json:"replayed,omitempty"`
}

// InvalidateRequest withdraws or cancels the input of CommandID; Reason is message_basis_changed or cancelled.
type InvalidateRequest struct {
	wire.Header
	// BeforeWrite is Messenger's proof that cancellation closed the protected write gate before its first grant.
	BeforeWrite    bool   `json:"beforeWrite,omitempty"`
	CommandID      string `json:"commandId"`
	ConversationID string `json:"conversationId"`
	Reason         string `json:"reason"`
}

// InvalidateResponse says what became of the input: withdrawn (never delivered), interrupted (its turn was stopped),
// unknown (it may already have been seen).
type InvalidateResponse struct {
	wire.Header
	Outcome string `json:"outcome"`
}

// Invalidate outcomes.
const (
	InvalidateWithdrawn   = "withdrawn"
	InvalidateInterrupted = "interrupted"
	InvalidateUnknown     = "unknown"
)

// ForgetRequest names the pairs of a conversation whose threads must go and the mark each thread must have been started under to stay.
type ForgetRequest struct {
	wire.Header
	ConversationID string       `json:"conversationId"`
	Pairs          []ForgetPair `json:"pairs"`
}

// ForgetPair is one agent of the conversation with its newest erasure mark.
type ForgetPair struct {
	AgentID string `json:"agentId"`
	Below   int64  `json:"below"`
}

// Validate reports ErrInvalid unless the request names a conversation and at least one pair with a mark.
func (r ForgetRequest) Validate() error {
	if r.ConversationID == "" || len(r.Pairs) == 0 || len(r.Pairs) > MaxInputsBatch {
		return ErrInvalid
	}
	for _, p := range r.Pairs {
		if p.AgentID == "" || p.Below < 1 {
			return ErrInvalid
		}
	}
	return nil
}

// ForgetThread drops the thread of a session that began under a lower erasure mark, with the files the CLI keeps of it.
type ForgetThread struct {
	Below int64 `json:"below"`
}

// InputArgs are the arguments shared by the input command kinds. SessionKey names the session on the host; ThreadID is the thread the
// server last recorded (empty before the first). ExpiresAt bounds delivery: an input the host has not yet given to the agent
// by then is not given (F5). An input carries no bearer token: the rights of a call come from its input and its turn (IMPL-083 phase 1c §3).
type InputArgs struct {
	// OwnKey requests per-attempt key delivery after a protected handout. Never carries a key.
	OwnKey         bool      `json:"ownKey,omitempty"`
	SessionKey     string    `json:"sessionKey"`
	ConversationID string    `json:"conversationId"`
	AgentID        string    `json:"agentId"`
	AgentName      string    `json:"agentName"`
	ThreadID       string    `json:"threadId,omitempty"`
	Manifest       Manifest  `json:"manifest"`
	Input          Input     `json:"input"`
	ExpiresAt      time.Time `json:"expiresAt"`
	Trace          string    `json:"trace,omitempty"`
	// MaxInputBytes is the signed input-byte bound of the input's checked permit (Authority.Bounds.MaxInputBytes), filled by
	// Orchestrator at the claim: the host charges the rendered input, document texts and encoded images against it as a Chat turn
	// does, and a file past it becomes a status line (IMPL-083 review F1B-23). Zero: no files are staged.
	MaxInputBytes int64 `json:"maxInputBytes,omitempty"`
	// Basis is the generations of the input, as [Input.Basis] carries them (IMPL-083 phase 1c §1); nil for a legacy input.
	Basis *Basis `json:"basis,omitempty"`
	// HostCommandID is the actual inbox command ID, filled by Orchestrator at
	// protected claim. Input.CommandID retains the Messenger input ID.
	HostCommandID string `json:"hostCommandId,omitempty"`
	// Fence is the positive fence of the checked permit, filled by Orchestrator
	// at protected claim even when the input has no attachments.
	Fence int64 `json:"fence,omitempty"`
	// StrictOrder marks a protected input whose host keeps the order of its session: the host gives it only after PriorCommandID
	// is settled (IMPL-083 phase 5 R3-03). Orchestrator sets it at every handout of a protected input (IMPL-084 phase 4-ORD); a protected input without it
	// is refused by the host.
	StrictOrder bool `json:"strictOrder,omitempty"`
	// PriorCommandID is the input of the same session the strict input waits for; empty when none is open.
	PriorCommandID string `json:"priorCommandId,omitempty"`
}

// InboxWithdrawal identifies a session even if cleanup overtakes the original delivery.
// Only a committed withdrawal before the first write can carry this proof.
type InboxWithdrawal struct {
	ConversationID string `json:"conversationId"`
	AgentID        string `json:"agentId"`
}

// InterruptArgs stop a running turn, clear an inbox entry withdrawn before its first write, or drop the thread of the session (Forget).
type InterruptArgs struct {
	Forget     *ForgetThread    `json:"forget,omitempty"`
	Withdrawal *InboxWithdrawal `json:"withdrawal,omitempty"`
	SessionKey string           `json:"sessionKey"`
	CommandID  string           `json:"commandId"`
	Reason     string           `json:"reason"`
}

// Input statuses the host reports.
const (
	// StatusQueued: the host holds the input (order or parallelism bound).
	StatusQueued = "queued"
	// StatusDelivered: the input started a turn.
	StatusDelivered = "delivered"
	// StatusSteered: the input joined a running turn.
	StatusSteered = "steered"
	// StatusDone: the turn that carried the input ended.
	StatusDone = "done"
	// StatusUndelivered: the input never reached the agent (Reason says why).
	StatusUndelivered = "undelivered"
	// StatusOutcomeUnknown: the input may have reached the agent, but its turn's end is not known (a crash, an expiry after
	// acceptance, F2, F5).
	StatusOutcomeUnknown = "outcome_unknown"
)

// Stages are the host's times of an input in milliseconds since the host took the command (phase 0); zero is not reached.
type Stages struct {
	DeliveredMS   int64 `json:"deliveredMs,omitempty"`
	TurnStartedMS int64 `json:"turnStartedMs,omitempty"`
	FirstActMS    int64 `json:"firstActMs,omitempty"`
	FirstSayMS    int64 `json:"firstSayMs,omitempty"`
	DoneMS        int64 `json:"doneMs,omitempty"`
}

// Usage is the token usage of a turn. It is reported only with the first input of the turn; inputs that joined the turn
// carry none and settle their permit at zero (F6).
type Usage struct {
	// IncludesImageGeneration keeps measured tokens without applying a text-only price to an image SKU.
	IncludesImageGeneration bool  `json:"includesImageGeneration,omitempty"`
	InputTokens             int64 `json:"inputTokens"`
	CachedInputTokens       int64 `json:"cachedInputTokens,omitempty"`
	OutputTokens            int64 `json:"outputTokens"`
}

// InputResult is the result of a [CommandInputTools] the host reports with the command update.
type InputResult struct {
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	ThreadID string `json:"threadId,omitempty"`
	TurnID   string `json:"turnId,omitempty"`
	// FirstOfTurn is the command id of the input that started the turn this input belongs to.
	FirstOfTurn string  `json:"firstOfTurn,omitempty"`
	Stages      Stages  `json:"stages"`
	Usage       *Usage  `json:"usage,omitempty"`
	Runtime     *string `json:"runtime,omitempty"`
	// Inbox is the receipt of a strict input the host holds durably; it is sent only with a queued result (IMPL-083 phase 5 R3-03).
	Inbox *InboxReceipt `json:"inbox,omitempty"`
	// Hands reports the turn's native computer access.
	Hands *HandsOutcome `json:"hands,omitempty"`
}

// InputChange is one input's progress for Messenger; Version grows with every change.
type InputChange struct {
	CommandID      string `json:"commandId"`
	SessionID      string `json:"sessionId"`
	ConversationID string `json:"conversationId"`
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"`
	ThreadID       string `json:"threadId,omitempty"`
	TurnID         string `json:"turnId,omitempty"`
	FirstOfTurn    string `json:"firstOfTurn,omitempty"`
	Usage          *Usage `json:"usage,omitempty"`
	Version        int64  `json:"version"`
	Trace          string `json:"trace,omitempty"`
	// Hands reports the turn's native computer access.
	Hands *HandsOutcome `json:"hands,omitempty"`
}

// InputsRequest carries a batch of input changes (at most [MaxInputsBatch]).
type InputsRequest struct {
	wire.Header
	Changes []InputChange `json:"changes"`
}

// Tools of the assistant session (dynamic tools of the thread, F1).
const (
	ToolSay         = "say"
	ToolReact       = "react"
	ToolMood        = "mood"
	ToolRemember    = "remember"
	ToolAssignments = "assignments"
	// ToolComputerTask starts a helper run on the owner's computer, or asks for the state of one ([ComputerTaskArgs]).
	ToolComputerTask = "computer_task"
)

// ActionKey is the idempotency key of one tool call: the server's thread, turn and call ids.
func ActionKey(threadID, turnID, callID string) string {
	return threadID + ":" + turnID + ":" + callID
}

// ActRequest applies one tool call of the agent. CommandIDs are the inputs of the turn the call belongs to, first one first;
// the first is the task an action is recorded under. Arguments are the tool's arguments as the model wrote them.
type ActRequest struct {
	wire.Header
	// SessionID is the session key the host received in [InputArgs].SessionKey; Orchestrator resolves the session by it and
	// checks that it is pinned to the calling host.
	SessionID      string          `json:"sessionId"`
	ConversationID string          `json:"conversationId"`
	AgentID        string          `json:"agentId"`
	CommandIDs     []string        `json:"commandIds"`
	ActionKey      string          `json:"actionKey"`
	Tool           string          `json:"tool"`
	Arguments      json.RawMessage `json:"arguments"`
	// VariableAddresses is the intersection from the computer's report, set by Orchestrator for display only.
	// Nil means unknown. An empty list means no network.
	VariableAddresses []string `json:"variableAddresses,omitzero"`
	// HelperTextLimitRunes is the Chat result limit copied from the input's frozen computer tool profile.
	HelperTextLimitRunes int `json:"helperTextLimitRunes,omitempty"`
	// HelperTextLimitBytes is the UTF-8 byte limit derived from that rune limit and ComputerResultMaxBytes.
	HelperTextLimitBytes int `json:"helperTextLimitBytes,omitempty"`
	// TurnExpiresAt is the stored current-turn deadline attached by Orchestrator to a signed computer_task call.
	TurnExpiresAt *time.Time `json:"turnExpiresAt,omitempty"`
	// Kind is the kind of the turn's first input: mood and react are refused in assignment and commission turns (D-188 item 3).
	Kind string `json:"kind"`
	// HostFinal is set by the host itself, never from the model's arguments, on the one [ToolSay] it sends for the final text of a
	// turn that made no visible action (IMPL-083 F16), under the action key threadId:turnId:final. Messenger publishes such a text as
	// plain text when its format is refused, instead of refusing it.
	HostFinal bool   `json:"hostFinal,omitempty"`
	Trace     string `json:"trace,omitempty"`
	// TelegramAccount is set by the host on a [ToolAssignments] call: the Telegram account the computer is logged into, 0 when none. A
	// Telegram dialog the call binds is bound to it (D-194 item 2).
	TelegramAccount int64 `json:"telegramAccount,omitempty"`
	// OwnWord reports whether the host has a current owner instruction for an assignments call.
	OwnWord bool `json:"ownWord,omitempty"`
	// ReadForeign is set by the host itself, never from the model's arguments: whether the running model session has read another person's
	// words (D-227 item 4). Nil comes from a computer that does not keep the mark yet.
	ReadForeign *bool `json:"readForeign,omitempty"`
	// ReadOwnFiles marks a turn that has read the owner's files, including through the computer tools.
	ReadOwnFiles bool `json:"readOwnFiles,omitempty"`
	// ReadForeignNow is set by the host when this turn has read another person's words. Nil comes from a computer that does not keep the turn mark yet.
	ReadForeignNow *bool `json:"readForeignNow,omitempty"`
	// ForeignServiceID identifies the only connection whose data the host has read this turn. An empty value permits no exception.
	ForeignServiceID string `json:"foreignServiceId,omitempty"`
}

// Act statuses.
const (
	ActApplied = "applied"
	ActRefused = "refused"
	// ActWorking asks the host to poll the same action key without telling the model or recording a receipt.
	ActWorking = "working"
)

// ActReceipt is the answer to an [ActRequest]. A repeated ordinary action returns the first receipt.
// For computer_task, after current access and the stored argument digest are verified, a repeat returns
// the same helper ID with fresh status. Remarks tell the agent what to
// fix when a message was refused by its check (D-189 item 4); Text is what the tool returns to the model.
type ActReceipt struct {
	wire.Header
	Status    string   `json:"status"`
	Code      string   `json:"code,omitempty"`
	MessageID string   `json:"messageId,omitempty"`
	Position  int64    `json:"position,omitempty"`
	Remarks   []string `json:"remarks,omitempty"`
	Text      string   `json:"text"`
	Replayed  bool     `json:"replayed,omitempty"`
	// TraceCommandID is the input whose trace parents the publication of an applied say (IMPL-083 D4); empty for other tools.
	TraceCommandID string `json:"traceCommandId,omitempty"`
	// HelperTaskID names the helper run a computer_task call started or asked about (IMPL-083 phase 1c §3).
	HelperTaskID string `json:"helperTaskId,omitempty"`
	// HelperStatus is the helper run's status as the receipt last recorded it: [HelperPending], [HelperUnknown], [HelperCompleted]
	// or [HelperFailed].
	HelperStatus string `json:"helperStatus,omitempty"`
	// HelperReadForeign marks the report of the whole computer task. Older servers leave it absent.
	HelperReadForeign *bool `json:"helperReadForeign,omitempty"`
	// Summary mirrors Text for a completed helper, including its sources.
	Summary string `json:"summary,omitempty"`
	// HelperTextLimitBytes echoes the frozen limit of the original computer_task request.
	HelperTextLimitBytes int `json:"helperTextLimitBytes,omitempty"`
	// ReceiptIDs name the external effects the helper run reported, as the trusted runner gave them; the model never supplies them.
	ReceiptIDs []string `json:"receiptIds,omitempty"`
	// Reason is a bounded code that says why a helper run has no result, for example an unavailable source.
	Reason string `json:"reason,omitempty"`
	// BarrierReason identifies an active send barrier when the outcome is unknown.
	BarrierReason string `json:"barrierReason,omitempty"`
	// RetryAt is the next eligible time of an assignment notice retained during quiet hours.
	RetryAt time.Time `json:"retryAt,omitzero"`
	// TelegramGrantID names the one-time grant of an applied Telegram write tool; empty for every other receipt.
	TelegramGrantID string `json:"telegramGrantId,omitempty"`
	// TelegramEffectKey is the logical key of the effect the Telegram grant covers.
	TelegramEffectKey string `json:"telegramEffectKey,omitempty"`
	// TelegramEffectFence is the fence the report of the Telegram effect must match.
	TelegramEffectFence int64 `json:"telegramEffectFence,omitempty"`
	// TelegramRandomID is the Telegram random id of the write; a retry of the same call reuses it, so Telegram drops the duplicate.
	TelegramRandomID int64 `json:"telegramRandomId,omitempty"`
	// TelegramCardID names the card a Telegram write waits on: nothing was sent, and the host keeps the call until the owner presses.
	TelegramCardID string `json:"telegramCardId,omitempty"`
	// ForeignServiceID identifies a single connection that supplied this discovery or read result.
	ForeignServiceID string `json:"foreignServiceId,omitempty"`
	// Foreign marks a text another person wrote: the host remembers that the model session has read it (D-227 item 4).
	Foreign bool `json:"foreign,omitempty"`
}

// SayArgs are the arguments of [ToolSay]. ReplyTo is the bracket number of the message answered (0: the last input of the
// turn, F19; in a person–agent conversation 0 is a plain message without a quote). Emotion is a word of affect/v1 and Intensity 0–3 (D-188 item 8); NotifyOnReaction asks for one turn on people's
// reaction to this message (D-188 item 7).
type SayArgs struct {
	Text             string `json:"text"`
	ReplyTo          int64  `json:"replyTo,omitempty"`
	Emotion          string `json:"emotion,omitempty"`
	Intensity        int    `json:"intensity,omitempty"`
	NotifyOnReaction bool   `json:"notifyOnReaction,omitempty"`
	// Choices contains the visible options of an Assignment question.
	Choices []SayChoice `json:"choices,omitempty"`
	// Proposal is the typed scope displayed for an Assignment assignment offer.
	Proposal *ProposalScope `json:"proposal,omitempty"`
	// Sheet is the window the person answers in the chat, as the agent sent it (see [SaySheetSchema]); the messenger checks and keeps it.
	Sheet json.RawMessage `json:"sheet,omitempty"`
}

// ReactArgs are the arguments of [ToolReact]: a single emoji on the message of a person numbered Position; an empty Emoji
// removes the agent's reaction there.
type ReactArgs struct {
	Position int64  `json:"position"`
	Emoji    string `json:"emoji,omitempty"`
}

// MoodArgs are the arguments of [ToolMood] (D-188 item 2): Op is set or clear; Position names a person by a message of theirs
// for a note about that person, 0 for the agent's general mood.
type MoodArgs struct {
	Op       string `json:"op"`
	Position int64  `json:"position,omitempty"`
	Note     string `json:"note,omitempty"`
}

// RememberArgs are the arguments of [ToolRemember]: memory operations of D-157 in the form of the chat result (add, revise,
// delete with sourcePosition), decoded by Messenger with the same rules.
type RememberArgs struct {
	Ops json.RawMessage `json:"ops"`
}

// AssignmentsArgs are the arguments of [ToolAssignments]: assignment operations of D-187 in the form of the chat result.
type AssignmentsArgs struct {
	Ops json.RawMessage `json:"ops"`
}

// ValidSessionKey reports whether s is a session key the host may use as a file name: 1 to 128 of [a-z0-9-].
func ValidSessionKey(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	return strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
}
