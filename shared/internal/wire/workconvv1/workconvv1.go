// Package workconvv1 defines the machine routes between Messenger and Core for
// the work conversation (IMPL-067 B5, design revisions 2-3 in the task card):
// Messenger creates the work of a work conversation, hands the owner's messages
// to the work and pulls the representative's replies; Core hints Messenger that
// a work changed. It is not the host bridge: workbridgev1 stays Orchestrator
// only. Messenger-issued requests carry an Authority built by Messenger from
// the verified session, never an owner or an actor in a body. The conversation
// knows its work; Core learns the conversation of a work, and the ids of replies an older Messenger wrote, only from the separate
// route LinkPath, which Messenger calls on a best-effort basis and which no other route depends on.
package workconvv1

import (
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/mediabindv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// Core routes served to Messenger (route class RouteClass, issuer messenger).
const (
	// CreatePath asks Core to create the work of a new work conversation, or its first attempt.
	CreatePath = wire.MachinePathPrefix + "work:create"
	// CreationStatusPath reads the creation state of a work.
	CreationStatusPath = wire.MachinePathPrefix + "work:creations:status"
	// RetryPath starts the next creation attempt of a work whose last attempt failed or expired.
	RetryPath = wire.MachinePathPrefix + "work:creations:retry"
	// ResolvePath resolves an assembly revision to its representative, host availability and workspace need.
	ResolvePath = wire.MachinePathPrefix + "work:assembly:resolve"
	// AcceptPath hands one message of the work owner to the work (the accept_message intake).
	AcceptPath = wire.MachinePathPrefix + "work:accept"
	// CommandsStatusPath reads the states of delivered messages.
	CommandsStatusPath = wire.MachinePathPrefix + "work:commands:status"
	// LinkPath tells Core the conversation a work is run in and, optionally, the id of a reply message an older Messenger wrote
	// (best effort; see LinkBody). It is a route of its own: work:accept is unchanged, so a Messenger that calls it against a Core
	// that does not know it loses nothing but the link.
	LinkPath = wire.MachinePathPrefix + "work:link"
	// StopPath asks Core to stop a work because its owner deleted the conversation of the work (IMPL-072, P9): Core queues the command
	// stop_work for the computer of the work, which delivers it when the computer is online.
	StopPath = wire.MachinePathPrefix + "work:stop"
	// FilesPath registers the files attached to a message of a work conversation before the message is handed over (IMPL-071 P7,
	// stage 4). It is a route of its own and work:accept is unchanged, so an older Core, which strictly refuses a field it does not
	// know, never sees one: it does not know this route either, answers it with a bare 404, and Messenger then refuses the message with
	// files with its own reason (the message without files goes as before). Core keeps the files under the command id of the message;
	// the accept of that command carries their facts to the computer.
	FilesPath = wire.MachinePathPrefix + "work:message-files"
	// ShellBindingPath reads the binding of a work for its terminal (IMPL-071 Z5): the computer, the generation of the binding, the
	// mode of the folder and whether the computer is online and announces the terminal. The owner's only.
	ShellBindingPath = wire.MachinePathPrefix + "work:shell:binding"
	// ReplyFilesPath reads the files the representative attached to replies Messenger has written (IMPL-071 P7, stage 5): which are
	// stored, which are still on their way, and whether any is. It is a route of its own, so an older
	// Core, which does not know it, answers it with a refusal and the reply stays as text.
	ReplyFilesPath = wire.MachinePathPrefix + "work:reply-files"
	// ReplyFilePreparePath prepares the binding of one stored file of a reply to the message Messenger wrote for it
	// (workfiles.PrepareReplyFile): the only way a file of a work reaches a conversation.
	ReplyFilePreparePath = wire.MachinePathPrefix + "work:reply-file-prepare"
	// ReplyContextPath registers the reply block of a message of a work conversation before the message is handed over (IMPL-071 P8,
	// D-145): the chain of the quoted messages Messenger froze when it accepted the message, and the objects of the files of the
	// replied message. It is a route of its own and work:accept is unchanged, so an older Core, which does not know the route and
	// rejects an unknown field of the accept for good, answers it with a bare 404 and the message goes without the block.
	ReplyContextPath = wire.MachinePathPrefix + "work:reply-context"
	// ReplyRevokePath withdraws the reply block of a message already offered (IMPL-071 P8, D-145): Messenger calls it when a message the block
	// quotes is edited or deleted, and Core never hands the block to the computer again. An older Core answers a bare 404.
	ReplyRevokePath = wire.MachinePathPrefix + "work:reply-revoke"
	// RouteClass is the service-pair route class of the Messenger-to-Core routes above.
	RouteClass = "work-conversation"
)

// ReplyFreshPath is served by Messenger (route class RouteClass, issuer core): the synchronous answer to "is the reply block frozen with this
// command still what the messages it quotes say" (IMPL-071 P8, D-145). Core asks it before every hand-out of a command that carries a reply
// block to the computer, the first time and every time again, with a short timeout: "fresh" lets the command go, "changed" makes Core
// withdraw the block (the outcomes of D-145), and an unavailable Messenger holds the command until the next poll.
const ReplyFreshPath = wire.MachinePathPrefix + "work:reply-fresh"

// Answers of ReplyFreshPath.
const (
	// ReplyFresh: every live message the block quotes is still the active message of its conversation at the frozen revision, with its files.
	ReplyFresh = "fresh"
	// ReplyChanged: a message the block quotes was edited, deleted or lost a file, or the block is not readable.
	ReplyChanged = "changed"
)

// ReplyFreshBody names the command whose block is asked about; Messenger knows the message of the command ("msg:" plus its id) and the
// conversation of the work.
type ReplyFreshBody struct {
	OwnerID   string `json:"ownerId"`
	WorkID    string `json:"workId"`
	CommandID string `json:"commandId"`
}

// ReplyFreshRequest is the request of ReplyFreshPath; the issuer is core.
type ReplyFreshRequest struct {
	wire.Header
	ReplyFreshBody
}

// ReplyFreshResponse answers ReplyFreshPath with [ReplyFresh] or [ReplyChanged].
type ReplyFreshResponse struct {
	wire.Header
	Outcome string `json:"outcome"`
}

// Reserved command id prefixes. A command id of the work conversation is "msg:"+messageId; a creation
// request id derived by the system is "create:"+... . The site command mutation refuses a client command
// id that starts with either.
const (
	// CommandIDPrefixMessage starts the command id of a message handed to a work.
	CommandIDPrefixMessage = "msg:"
	// CommandIDPrefixCreate starts the ids reserved for creation requests.
	CommandIDPrefixCreate = "create:"
	// CommandIDPrefixStopWork starts the ids reserved for the stops of works Messenger asks for when the owner deletes the conversation of a
	// work (StopPath); the id of one stop is [StopWorkCommandID].
	CommandIDPrefixStopWork = "stop-work:"
	// MaxStopRounds bounds the chain of old expired stops. Current stops
	// no longer expire. Core and readers must follow the same chain.
	MaxStopRounds = 8
)

// StopWorkCommandID is the command id of the stop of the work in the container (StopPath): CommandIDPrefixStopWork and the container of the
// work, so a repeated deletion meets the same command and the stops of two works of one owner never share an id (the queue is unique by owner
// and id). A stop asked again after the earlier one expired without reaching the computer takes the next round, which is appended from round
// 2 on. A container is a UUID, so the id stays within workbridgev1.MaxCommandIDBytes.
func StopWorkCommandID(containerID string, round int) string {
	if round <= 1 {
		return CommandIDPrefixStopWork + containerID
	}
	return CommandIDPrefixStopWork + containerID + ":" + strconv.Itoa(round)
}

// Bounds of the bodies.
const (
	// MaxIDBytes bounds every opaque id (work, assembly revision, host, question, text).
	MaxIDBytes = 128
	// MaxRequestIDBytes bounds a creation request id.
	MaxRequestIDBytes = 128
	// MaxCommandIDBytes bounds a command id; "msg:" plus a message id fits.
	MaxCommandIDBytes = 64
	// MaxCommandIDs bounds the command ids of one status call.
	MaxCommandIDs = 64
	// MaxTextBytes bounds the text of a work message and of a reply (64 KiB).
	MaxTextBytes = 64 << 10
	// MaxReasonBytes bounds a reason or a refusal detail.
	MaxReasonBytes = 256
	// MaxLabelBytes bounds the participant label of a reply.
	MaxLabelBytes = 128
	// MaxRepliesPerPull bounds the replies one pull returns.
	MaxRepliesPerPull = 64
	// MaxHostIDs bounds the online host ids an assembly resolution lists.
	MaxHostIDs = 16
)

// HostAuto is the empty host id: Core picks the owner's only connected computer.
const HostAuto = ""

// Conversation kinds a work may be created for.
const (
	// KindPersonal is a work conversation of one person and the representative.
	KindPersonal = "personal"
	// KindGroup is a work conversation of several people and the representative.
	KindGroup = "group"
)

// Creation states. CreationRequested is the state Messenger reports while no attempt exists in Core yet
// (its outbox has not been delivered); Core itself answers the other four.
const (
	CreationRequested = "requested"
	CreationPending   = "pending"
	CreationCreated   = "created"
	CreationFailed    = "failed"
	CreationExpired   = "expired"
)

// Outcomes of AcceptResponse. Only OutcomeQueued and OutcomeAlreadyQueued mean the message is in the
// work's queue; OutcomeQueueFull is not terminal and the same command is retried at the head of the
// delivery queue; the others are terminal.
const (
	OutcomeQueued        = "queued"
	OutcomeAlreadyQueued = "already_queued"
	OutcomeInvalid       = "invalid"
	OutcomeConflict      = "conflict"
	OutcomeQueueFull     = "queue_full"
	OutcomeNotFound      = "not_found"
)

// Command states of CommandState, mirroring the work command states of Core. CommandStateUnknown is
// returned for an id Core has no command for.
const (
	CommandStateQueued       = "queued"
	CommandStateDelivered    = "delivered"
	CommandStateAccepted     = "accepted"
	CommandStateRefused      = "refused"
	CommandStateExpired      = "expired"
	CommandStateLostOnRebind = "lost_on_rebind"
	CommandStateUnknown      = "unknown"
)

// Kinds of a reply.
const (
	// ReplyQuestion is a question of a participant to the human.
	ReplyQuestion = "question"
	// ReplyResult is the result of an item of the representative.
	ReplyResult = "result"
	// ReplyProgress is the representative’s text-only update to the owner of a personal Work.
	ReplyProgress = "progress"
	// ReplyUnderstanding is the representative's note to the conversation at the first delegation.
	ReplyUnderstanding = "understanding"
)

// Refusal codes beyond the shared wire codes.
const (
	// CodeCreationClosed: the creation attempt is not pending, expired, or belongs to another host or revision.
	CodeCreationClosed wire.Code = "creation_closed"
	// CodeContinuationUnsupported: the owner asked the new work to continue a note, and the computer of the work does not announce work_note_v1. The
	// attempt is closed with it at once (the stored reason of a failed attempt, read in the creation status), nothing is built, and the owner
	// retries without the continuation or after updating the computer (IMPL-071 step Z7).
	CodeContinuationUnsupported wire.Code = "continuation_unsupported"
	// CodeSessionSettingsUnsupported: the owner set the memory of a task of the new work, or changes it in the settings of a work, and the computer
	// of the work does not announce work_session_settings_v1 (IMPL-072, D-148). A creation attempt is closed with it at once and nothing is built; a
	// change of the limits is refused. The owner updates "My computer" or goes on without the setting.
	CodeSessionSettingsUnsupported wire.Code = "session_settings_unsupported"
	// CodeCreationRequired: the work has creation attempts and a registration came without one.
	CodeCreationRequired wire.Code = "creation_required"
	// CodeComputerUnavailable: the owner has no connected computer for the work.
	CodeComputerUnavailable wire.Code = "computer_unavailable"
	// CodeComputerRequired: the owner has several computers and the request named none.
	CodeComputerRequired wire.Code = "computer_required"
	// CodeWorkCoreOff: the owner turned Work on for the chosen computer (or the only one connected), but its work core is not
	// running, so nobody would take the creation; it ends at once instead of waiting for its deadline (IMPL-067 B5c-2). The
	// owner starts the core on that computer (breans work on) and retries. It is the stored reason of a failed
	// attempt, read by the owner in the creation status.
	CodeWorkCoreOff wire.Code = "work_core_off"
	// CodeWorkOff: the owner has not turned Work on for the computer (IMPL-119, D-221 item 6), so its program would never take the creation;
	// it ends at once. The owner turns Work on from the site (enableComputerWork) or with breans work on. It is the stored
	// reason of a failed attempt.
	CodeWorkOff wire.Code = "work_off"
	// CodeComputerOutdated: the program of the computer is below the release the server admits, or predates Work; the owner updates the
	// program and retries. It is the stored reason of a failed attempt.
	CodeComputerOutdated wire.Code = "computer_outdated"
	// CodeComputerUpdating: the program of the computer is below the release the server admits and its work core runs, so it updates
	// itself. It is never a stored reason and refuses nothing: the creation stays pending, and the site reads this word about it.
	CodeComputerUpdating wire.Code = "computer_updating"
	// CodeConversationDeleted is the stored reason of an attempt closed because the owner deleted the conversation of the work before the work
	// was registered: it reaches no computer and is not continued.
	CodeConversationDeleted wire.Code = "conversation_deleted"
	// CodeWorkspaceRequired: the assembly needs a work folder, which the web cannot choose (D-113).
	CodeWorkspaceRequired wire.Code = "workspace_required"
	// CodeTeamAckRequired: the assembly revision is a team revision an administrator saved and its owner has not
	// confirmed it yet (IMPL-067 slice 8s, K24).
	CodeTeamAckRequired wire.Code = "team_ack_required"
	// CodeWorkConversation: the operation is not allowed in a work conversation (a second representative, a terminal session).
	CodeWorkConversation wire.Code = "work_conversation"
	// CodeWorkReadSnapshotStale: a Work read is pinned to a visibility revision that is no longer current; Core reads again from the
	// current revision (IMPL-083 phase 5 §4).
	CodeWorkReadSnapshotStale wire.Code = "work_read_snapshot_stale"
	// CodeOnlyOwner: only the owner of the work may hand messages to it or read its thread.
	CodeOnlyOwner wire.Code = "only_owner"
	// CodeAttachmentsUnsupported: an older Core's answer for the attachments of a work message, which it does not serve.
	CodeAttachmentsUnsupported wire.Code = "attachments_unsupported"
	// CodeEditLockedDelivered: the message was already offered to the work and is no longer editable or deletable.
	CodeEditLockedDelivered wire.Code = "edit_locked_delivered"
	// CodeSuperseded: a creation attempt closed by a successful registration of another attempt.
	CodeSuperseded wire.Code = "superseded"
	// CodeHostOutdated: the work's computer does not announce CapabilityWorkAuthorV1, so a delegated message
	// (D-114) cannot be handed over with its real author yet; the message is held, not failed, and is offered
	// again when the computer is updated.
	CodeHostOutdated wire.Code = "host_outdated"
)

// Authority is built by Messenger from the verified session and trusted by Core only from the
// Messenger issuer. OwnerID is the owner of the work (the creator of the conversation); ActorID is the
// person on whose action the call is made. For creation, retry and resolve they are equal; for accept and
// replies Core refuses CodeOnlyOwner when they differ, and for command status it returns only the state
// to a non-owner.
type Authority struct {
	OwnerID string `json:"ownerId"`
	ActorID string `json:"actorId"`
	// Delegated is set by Messenger only on work:accept, when ActorID differs from OwnerID and the owner's
	// explicit right to assign work (D-114) was confirmed in the same hand-over. It is part of the signed
	// body like OwnerID, so it is trusted only from the Messenger issuer. Core refuses it with
	// CodeInvalidRequest on any other route and when ActorID equals OwnerID; ActorID differing from OwnerID
	// without Delegated is CodeOnlyOwner.
	Delegated bool `json:"delegated,omitempty"`
}

// CreateBody asks Core to create the work WorkID by the assembly revision. The owner is the authority's
// owner. HostID is HostAuto or the chosen computer. RequestID is the idempotency key of the attempt. Cooperation is the
// switch "Cooperation" of the creation (IMPL-067 10G-S, V3): nil leaves the default, which is on while the cooperation is
// available in Core and off otherwise; false gives the work no cooperator and no ambient; true is on only while Core allows
// it. Core freezes the effective value in the attempt, and a repeat of the request id must carry the same value.
// CooperatorRuntime is the runtime the owner chose for the cooperator of the work (IMPL-069, owner decision of 9 November 2026):
// nil leaves the configured policy; a frontier model needs the cooperation on and is frozen in the policy of the work at its
// first registration. A repeat of the request id may not name another one.
type CreateBody struct {
	WorkID             string   `json:"workId"`
	RequestID          string   `json:"requestId"`
	AssemblyRevisionID string   `json:"assemblyRevisionId"`
	HostID             string   `json:"hostId,omitempty"`
	ConversationKind   string   `json:"conversationKind"`
	Cooperation        *bool    `json:"cooperation,omitempty"`
	CooperatorRuntime  *Runtime `json:"cooperatorRuntime,omitempty"`
	// ContinueFromWorkID is the earlier work whose note, kept in the folder of the new work, the new work continues (IMPL-071 step Z7). It is
	// a field of the creation and not a route of its own: the creation is one idempotent request frozen in its attempt, and a work created
	// without the continuation the owner asked for would be wrong, not merely poorer. An older Core, which strictly refuses a field it does
	// not know, therefore refuses the whole request, and the conversation shows the creation closed (invalid_request) with its retry, instead of
	// a work that silently forgot. The field is absent unless the owner chose a note, so no ordinary creation is ever refused for it. Core
	// freezes it in the attempt and hands it to the computer only when the computer announced work_note_v1; a repeat of the request id must carry
	// the same one. An id that is not a work id of the note form is invalid_request.
	ContinueFromWorkID string `json:"continueFromWorkId,omitempty"`
	// TaskMemory is the memory of a task the owner set for the work at its creation (IMPL-072, D-148, the owner's requirement of 17 November
	// 2026): the budget of the session of a task and the share of it at which the cooperator is told. nil, or both values zero, sets none and
	// the work core uses its defaults. A value needs the cooperation not switched off by the request. Core freezes the pair in the attempt and
	// copies it into the limits of the policy the work freezes at its first registration, so the computer receives it with the other limits;
	// a work registered without the service participants holds no policy and the pair has nothing to apply to. A repeat of the request id must
	// carry the same pair. The field is absent unless the owner set a value, so an ordinary creation is never refused by an older Core.
	TaskMemory *TaskMemory `json:"taskMemory,omitempty"`
	// ProjectFolder is the folder the computer prepares for the work by itself (D-224 item 3); nil leaves it to the owner's choice. Core
	// freezes it in the attempt; a repeat of the request id must carry the same one.
	ProjectFolder *workbridgev1.ProjectFolder `json:"projectFolder,omitempty"`
}

// TaskMemory is the memory of a task a creation sets (IMPL-072, D-148): zero is not set; a set value is within
// [MinTaskBudgetTokens, MaxTaskBudgetTokens] and [MinTaskPressurePercent, MaxTaskPressurePercent].
type TaskMemory struct {
	SessionBudgetTokens    int64 `json:"sessionBudgetTokens,omitempty"`
	SessionPressurePercent int   `json:"sessionPressurePercent,omitempty"`
}

// Bounds of the memory of a task a creation may set (IMPL-072, D-148). They are the bounds of the work core (work.MinSessionBudgetTokens and
// the others), repeated here because Messenger judges them without the work core; a test of Core compares the two.
const (
	MinTaskBudgetTokens    = 16_000
	MaxTaskBudgetTokens    = 1_000_000
	MinTaskPressurePercent = 30
	MaxTaskPressurePercent = 95
)

// Valid reports whether every value is zero or within its bound.
func (m TaskMemory) Valid() bool {
	return (m.SessionBudgetTokens == 0 || m.SessionBudgetTokens >= MinTaskBudgetTokens && m.SessionBudgetTokens <= MaxTaskBudgetTokens) &&
		(m.SessionPressurePercent == 0 || m.SessionPressurePercent >= MinTaskPressurePercent && m.SessionPressurePercent <= MaxTaskPressurePercent)
}

// Set reports whether a value is set.
func (m TaskMemory) Set() bool {
	return m.SessionBudgetTokens != 0 || m.SessionPressurePercent != 0
}

// Runtime is the model and the effort a service participant of a work runs with. An empty Effort is the provider's own default.
type Runtime struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// CreateRequest is the request of CreatePath.
type CreateRequest struct {
	wire.Header
	Authority Authority  `json:"authority"`
	Body      CreateBody `json:"body"`
}

// WorkBody names one work.
type WorkBody struct {
	WorkID string `json:"workId"`
}

// CreationStatusRequest is the request of CreationStatusPath.
type CreationStatusRequest struct {
	wire.Header
	Authority Authority `json:"authority"`
	Body      WorkBody  `json:"body"`
}

// RetryBody asks for the next creation attempt of WorkID; RequestID is the idempotency key, so a repeated
// retry returns the same attempt.
//
// ContinueFromWorkID is the earlier work whose note the owner chose after the first attempt (IMPL-071 step Z7: the note is offered when the owner chooses
// the folder of the work, which comes after the creation was asked and the computer asked for a folder). It is absent for an ordinary retry, which keeps what
// the previous attempt froze; a value replaces it for the new attempt. The same field is absent unless the owner chose a note, so no ordinary retry is
// refused by an older Core for it.
//
// DropContinuation is the owner's refusal of the note after an attempt that could not read it (continuation_note_unavailable, note_branch_missing): the
// new attempt continues no note. It is absent for an ordinary retry; with ContinueFromWorkID it is invalid, so the three choices — keep (both empty), drop
// and replace — are told apart by the body itself.
type RetryBody struct {
	WorkID             string `json:"workId"`
	RequestID          string `json:"requestId"`
	ContinueFromWorkID string `json:"continueFromWorkId,omitempty"`
	DropContinuation   bool   `json:"dropContinuation,omitempty"`
}

// RetryRequest is the request of RetryPath.
type RetryRequest struct {
	wire.Header
	Authority Authority `json:"authority"`
	Body      RetryBody `json:"body"`
}

// CreationResponse answers CreatePath, CreationStatusPath and RetryPath with the creation state of the
// work: the latest attempt (Attempt 0 and CreationRequested when Messenger knows of no attempt). Reason is
// a refusal code or a host failure code for CreationFailed and CreationExpired. ContainerID is the id Core
// gave the work. HostID is the computer the attempt was resolved to. Replayed is true for a repeated request.
type CreationResponse struct {
	wire.Header
	WorkID      string `json:"workId"`
	Attempt     int64  `json:"attempt"`
	State       string `json:"state"`
	Reason      string `json:"reason,omitempty"`
	ContainerID string `json:"containerId,omitempty"`
	HostID      string `json:"hostId,omitempty"`
	Replayed    bool   `json:"replayed,omitempty"`
}

// The states of [WorkEnable].
const (
	// WorkEnableNone: the owner has not pressed "Turn on", or the last press did its work.
	WorkEnableNone = "none"
	// WorkEnableQueued: the computer has not taken the command yet.
	WorkEnableQueued = "queued"
	// WorkEnableRunning: the computer took it, and starts its program again in a safe moment.
	WorkEnableRunning = "running"
	// WorkEnableFailed: Reason says why; the owner may press again.
	WorkEnableFailed = "failed"
)

// The closed reasons of a failed [WorkEnable], beside CodeComputerUnavailable, CodeComputerOutdated and CodeWorkCoreOff.
const (
	// WorkEnableExpired: the computer did not take the command in time.
	WorkEnableExpired = "expired"
	// WorkEnableRestarted: the computer registered again before it took the command.
	WorkEnableRestarted = "computer_restarted"
	// WorkEnableTurnedOff: the program started again and Work is off: it was turned off on the computer meanwhile.
	WorkEnableTurnedOff = "turned_off"
	// WorkEnableNotRestarted: the choice is recorded and the program has not said that it starts again.
	WorkEnableNotRestarted = "not_restarted"
	// WorkEnableWriteFailed: the program could not record the choice.
	WorkEnableWriteFailed = "write_failed"
	// WorkEnableRefused: the command was not taken for this computer.
	WorkEnableRefused = "refused"
)

// WorkEnable is the owner's "Turn on" for Work on a computer: whether it can be pressed now, and how the last press goes. Reason is set
// for WorkEnableFailed alone.
type WorkEnable struct {
	CanEnable bool   `json:"canEnable"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
}

// ResolveBody names the assembly revision to resolve.
type ResolveBody struct {
	AssemblyRevisionID string `json:"assemblyRevisionId"`
}

// ResolveRequest is the request of ResolvePath.
type ResolveRequest struct {
	wire.Header
	Authority Authority   `json:"authority"`
	Body      ResolveBody `json:"body"`
}

// ResolveResponse answers ResolvePath. The answer is not authoritative for a later creation. Accessible is
// false when the owner cannot connect to the representative. WorkspaceRequired is true when an assembly
// role needs a work folder. OnlineHostIDs lists at most MaxHostIDs of the owner's connected computers and
// OnlineHostCount counts all of them. WorkCoreOffHostIDs lists at most MaxHostIDs of those computers whose work
// core does not run, whatever the reason: it is down, Work is off, or the program is too old (IMPL-067 B5c-2, IMPL-119), and
// WorkCoreOffHostCount counts all of them; both are absent from an answer of an older Core, which marks no computer.
type ResolveResponse struct {
	wire.Header
	RepresentativeAgentID string   `json:"representativeAgentId"`
	WorkspaceRequired     bool     `json:"workspaceRequired"`
	OnlineHostCount       int      `json:"onlineHostCount"`
	OnlineHostIDs         []string `json:"onlineHostIds,omitempty"`
	WorkCoreOffHostCount  int      `json:"workCoreOffHostCount,omitempty"`
	WorkCoreOffHostIDs    []string `json:"workCoreOffHostIds,omitempty"`
	Accessible            bool     `json:"accessible"`
}

// AcceptBody hands one message to the work. CommandID is CommandIDPrefixMessage plus the message id and
// makes the call idempotent. ReplyToQuestionID is the question the message answers, resolved by Messenger
// when the message is queued; ReplyToMessage is the id of the message it replies to, kept for the record.
type AcceptBody struct {
	WorkID            string `json:"workId"`
	CommandID         string `json:"commandId"`
	Text              string `json:"text"`
	ReplyToQuestionID string `json:"replyToQuestionId,omitempty"`
	ReplyToMessage    string `json:"replyToMessage,omitempty"`
	// SourceMessageID, OriginalAuthor and Traceparent are the origin of an owner's message (IMPL-083 phase 4 H4).
	// They are empty for every other hand-over, so an absent origin keeps the bytes of the earlier protocol.
	SourceMessageID string `json:"sourceMessageId,omitempty"`
	OriginalAuthor  string `json:"originalAuthor,omitempty"`
	Traceparent     string `json:"traceparent,omitempty"`
}

// AcceptRequest is the request of AcceptPath.
type AcceptRequest struct {
	wire.Header
	Authority Authority  `json:"authority"`
	Body      AcceptBody `json:"body"`
}

// AcceptResponse answers AcceptPath with one of the Outcome values. Reason is a bounded detail of a
// terminal outcome.
type AcceptResponse struct {
	wire.Header
	CommandID string `json:"commandId"`
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason,omitempty"`
	// Publication is set only for a message Core ordered onto a local route (IMPL-083 phase 4 L10); absent, the answer is the earlier one.
	Publication *PublicationGrant `json:"publication,omitempty"`
}

// MaxMessageFiles is the number of files one message may carry (domain/workfile.MaxTextFiles, which a test keeps equal).
const MaxMessageFiles = 10

// Outcomes of FilesResponse besides the OutcomeInvalid, OutcomeConflict and OutcomeNotFound of the accept. FilesRegistered means the
// files are registered under the command (first call or a repeat of it); OutcomeComputerOutdated means the computer of the work does
// not announce the files (work_files_v1): the message with files is refused, not held; OutcomeFilesLimit means a file, the message,
// the work or the owner is over its limit.
const (
	FilesRegistered         = "files_registered"
	OutcomeComputerOutdated = "computer_outdated"
	OutcomeFilesLimit       = "files_limit"
)

// FilesBody names the objects of media a message of the work carries, in the order of the message. The command id is the one of the
// accept of the same message ([CommandIDPrefixMessage] plus the message id); the author is the Authority's actor and must own the
// objects. Core reads the name, the type, the size and the sha256 of each object itself.
type FilesBody struct {
	WorkID    string   `json:"workId"`
	CommandID string   `json:"commandId"`
	MediaIDs  []string `json:"mediaIds"`
}

// FilesRequest is the request of FilesPath.
type FilesRequest struct {
	wire.Header
	Authority Authority `json:"authority"`
	Body      FilesBody `json:"body"`
}

// FileFacts are the facts Core registered for one file of a message.
type FileFacts struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
}

// FilesResponse answers FilesPath. Outcome is FilesRegistered or one of the refusals; Files are the registered files in the order
// of the request, present only for FilesRegistered.
type FilesResponse struct {
	wire.Header
	CommandID string      `json:"commandId"`
	Outcome   string      `json:"outcome"`
	Reason    string      `json:"reason,omitempty"`
	Files     []FileFacts `json:"files,omitempty"`
}

// ReplyRegistered is the outcome of ReplyContextResponse when Core holds the block under the command (the first call or a repeat of
// it) and the accept of the command carries it. The refusals are the outcomes above: OutcomeComputerOutdated (the computer of the work
// does not announce work_reply_v1, or work_files_v1 for the resources), OutcomeFilesLimit, OutcomeInvalid, OutcomeConflict (another
// block or other objects for the same command), OutcomeNotFound.
const ReplyRegistered = "reply_registered"

// ReplyResource is one file of the replied message: the object of media and the binding key Messenger holds it by (the key of the
// message and the object). Core proves the binding before it holds the object for the work.
type ReplyResource struct {
	MediaID    string `json:"mediaId"`
	BindingKey string `json:"bindingKey"`
}

// ReplyContextBody carries the frozen reply block of the message handed over as CommandID, and the resources: the objects of the files
// listed by Block.Entries[0] (at most MaxMessageFiles, in the order of that list, their binding keys the same). The conversation is
// the one Core was told for the work.
type ReplyContextBody struct {
	WorkID         string                  `json:"workId"`
	CommandID      string                  `json:"commandId"`
	ConversationID string                  `json:"conversationId"`
	Block          workbridgev1.ReplyBlock `json:"block"`
	Resources      []ReplyResource         `json:"resources,omitempty"`
}

// ReplyContextRequest is the request of ReplyContextPath.
type ReplyContextRequest struct {
	wire.Header
	Authority Authority        `json:"authority"`
	Body      ReplyContextBody `json:"body"`
}

// ReplyContextResponse answers ReplyContextPath. Files are the registered resources in the order of the request.
type ReplyContextResponse struct {
	wire.Header
	CommandID string      `json:"commandId"`
	Outcome   string      `json:"outcome"`
	Reason    string      `json:"reason,omitempty"`
	Files     []FileFacts `json:"files,omitempty"`
}

// Outcomes of ReplyRevokeResponse. ReplyWithdrawn: the computer never got the command, and the block is not handed out; ReplyStopped: the
// command was handed out at least once and its acknowledgement is not known, it is not handed out again and a late acknowledgement still
// settles it; ReplySettled: the computer acknowledged the command, or it is settled, and nothing is recalled.
const (
	ReplyWithdrawn = "reply_withdrawn"
	ReplyStopped   = "reply_stopped"
	ReplySettled   = "reply_settled"
)

// ReplyRevokeBody names the command whose reply block is withdrawn.
type ReplyRevokeBody struct {
	WorkID    string `json:"workId"`
	CommandID string `json:"commandId"`
}

// ReplyRevokeRequest is the request of ReplyRevokePath.
type ReplyRevokeRequest struct {
	wire.Header
	Authority Authority       `json:"authority"`
	Body      ReplyRevokeBody `json:"body"`
}

// ReplyRevokeResponse answers ReplyRevokePath: Outcome is one of the three above, or OutcomeNotFound for a work Core does not have.
type ReplyRevokeResponse struct {
	wire.Header
	CommandID string `json:"commandId"`
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason,omitempty"`
}

// Outcomes of LinkResponse. Only LinkLinked means the work is bound to the conversation named (and, when the body names a
// reply, that its message id is recorded); the others are terminal and change nothing.
const (
	LinkLinked   = "linked"
	LinkInvalid  = "invalid"
	LinkConflict = "conflict"
	LinkNotFound = "not_found"
)

// LinkBody binds a work to the conversation it is run in. Core keeps the first conversation it is told for a work for good;
// another conversation for the same work, or this conversation for another work, is LinkConflict. ReplyKey and MessageID are
// optional and go together: they name a reply (ReplyKey of its kind and text id) whose message Messenger wrote under an id
// that is not ReplyMessageID of the conversation and the key (a reply an older Messenger wrote, under a random id). Core records
// the first id told for a reply and accepts it only for the conversation the work is bound to.
type LinkBody struct {
	WorkID         string `json:"workId"`
	ConversationID string `json:"conversationId"`
	ReplyKey       string `json:"replyKey,omitempty"`
	MessageID      string `json:"messageId,omitempty"`
}

// LinkRequest is the request of LinkPath.
type LinkRequest struct {
	wire.Header
	Authority Authority `json:"authority"`
	Body      LinkBody  `json:"body"`
}

// LinkResponse answers LinkPath with one of the Link outcomes. Reason is a bounded detail of a terminal outcome.
type LinkResponse struct {
	wire.Header
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// CommandsStatusBody asks for the states of at most MaxCommandIDs commands of the work.
type CommandsStatusBody struct {
	WorkID     string   `json:"workId"`
	CommandIDs []string `json:"commandIds"`
}

// CommandsStatusRequest is the request of CommandsStatusPath.
type CommandsStatusRequest struct {
	wire.Header
	Authority Authority          `json:"authority"`
	Body      CommandsStatusBody `json:"body"`
}

// CommandState is the state of one command. Code and Reason are set only for the owner.
type CommandState struct {
	CommandID string `json:"commandId"`
	State     string `json:"state"`
	Code      string `json:"code,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Acknowledged is set when the computer acknowledged the command as applied (the owner reads it): a command whose reply block was
	// withdrawn and stopped, and whose acknowledgement came late, shows it, so Messenger can say what became of it.
	Acknowledged bool `json:"acknowledged,omitempty"`
}

// CommandsStatusResponse answers CommandsStatusPath; it has one entry per asked id, in the asked order.
type CommandsStatusResponse struct {
	wire.Header
	Items []CommandState `json:"items"`
}

// Reply is one reply of the representative to the human, in the order of Ord, which never resets. TextID
// is the dedup key. Kind is ReplyQuestion, ReplyResult, ReplyProgress or ReplyUnderstanding. QuestionID is set for a question.
type Reply struct {
	Ord                    int64  `json:"ord"`
	TextID                 string `json:"textId"`
	Kind                   string `json:"kind"`
	AuthorParticipantLabel string `json:"authorParticipantLabel"`
	// RepresentativeAgentID preserves a proved personalized author when the representative changes between capture and delivery.
	RepresentativeAgentID string `json:"representativeAgentId,omitempty"`
	QuestionID            string `json:"questionId,omitempty"`
	Text                  string `json:"text"`
}

// States of a file of a reply, as Core keeps them (domain/workfile): ReplyFileStored is the only one a reply message can carry.
const (
	ReplyFileAnnounced = "announced"
	ReplyFileStored    = "stored"
	ReplyFileFailed    = "failed"
)

// Outcomes of ReplyFilePrepareResponse besides OutcomeInvalid and OutcomeNotFound: ReplyFilePrepared means the binding is prepared (or
// the same one again); ReplyFileNotPublishable means the file is not one the representative attached to that reply, or the message
// is not the reply's own, for good; ReplyFileNotStored means the file is not stored (yet), and the call may be repeated.
const (
	ReplyFilePrepared       = "prepared"
	ReplyFileNotPublishable = "not_publishable"
	ReplyFileNotStored      = "not_stored"
)

// ReplyRef names one reply: its kind (ReplyQuestion or ReplyResult) and the Core text id.
type ReplyRef struct {
	Kind   string `json:"kind"`
	TextID string `json:"textId"`
}

// ReplyFilesBody asks for the files of at most MaxRepliesPerPull replies of the work.
type ReplyFilesBody struct {
	WorkID  string     `json:"workId"`
	Replies []ReplyRef `json:"replies"`
}

// ReplyFilesRequest is the request of ReplyFilesPath.
type ReplyFilesRequest struct {
	wire.Header
	Authority Authority      `json:"authority"`
	Body      ReplyFilesBody `json:"body"`
}

// ReplyFile is one file the representative attached to a reply, in the order it was attached. MediaID is set only for a stored file.
type ReplyFile struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
	State       string `json:"state"`
	MediaID     string `json:"mediaId,omitempty"`
}

// ReplyFilesItem is the files of one asked reply. Complete is true when no file of it is still announced: every one is stored or
// failed, so nothing more will come for the reply. A reply that Core does not know as a publishable reply of the work is Complete with
// no files.
type ReplyFilesItem struct {
	Kind     string      `json:"kind"`
	TextID   string      `json:"textId"`
	Files    []ReplyFile `json:"files"`
	Complete bool        `json:"complete"`
}

// ReplyFilesResponse answers ReplyFilesPath with one item per asked reply, in the asked order.
type ReplyFilesResponse struct {
	wire.Header
	Items []ReplyFilesItem `json:"items"`
}

// ReplyFilePrepareBody names one stored file of a reply and the message Messenger wrote (or will write) for the reply: the id
// ReplyMessageID derives from the conversation and the reply, or the one recorded for an older reply.
type ReplyFilePrepareBody struct {
	WorkID         string `json:"workId"`
	Kind           string `json:"kind"`
	TextID         string `json:"textId"`
	FileID         string `json:"fileId"`
	ConversationID string `json:"conversationId"`
	MessageID      string `json:"messageId"`
}

// ReplyFilePrepareRequest is the request of ReplyFilePreparePath.
type ReplyFilePrepareRequest struct {
	wire.Header
	Authority Authority            `json:"authority"`
	Body      ReplyFilePrepareBody `json:"body"`
}

// ReplyFilePrepareResponse answers ReplyFilePreparePath; Binding is set only for ReplyFilePrepared.
type ReplyFilePrepareResponse struct {
	wire.Header
	Outcome string               `json:"outcome"`
	Reason  string               `json:"reason,omitempty"`
	Binding *mediabindv1.Binding `json:"binding,omitempty"`
}

// ShellBindingBody names the work whose terminal binding is read.
type ShellBindingBody struct {
	WorkID string `json:"workId"`
}

// ShellBindingRequest is the request of ShellBindingPath.
type ShellBindingRequest struct {
	wire.Header
	Authority Authority        `json:"authority"`
	Body      ShellBindingBody `json:"body"`
}

// ShellBindingResponse answers ShellBindingPath. Outcome is [ShellFound] or [ShellNotFound]. HostID is the computer the work is bound
// to (empty while it is not bound) and BindingGeneration the worker generation of that binding in Core; WorkspaceMode is the mode of the
// work's folder ("none" when it has none). Online is set while that very computer (the generation of the binding) is connected, and
// Capable while it announces the terminal (work_shell_v1).
type ShellBindingResponse struct {
	wire.Header
	Outcome           string `json:"outcome"`
	HostID            string `json:"hostId,omitempty"`
	BindingGeneration int64  `json:"bindingGeneration,omitempty"`
	WorkspaceMode     string `json:"workspaceMode,omitempty"`
	// ContainerID is the container of the work's registration: the id the computer finds the work's folder by (it is not the work id).
	ContainerID string `json:"containerId,omitempty"`
	Online      bool   `json:"online,omitempty"`
	Capable     bool   `json:"capable,omitempty"`
}

// Outcomes of ShellBindingResponse.
const (
	ShellFound    = "found"
	ShellNotFound = "not_found"
)

// StopBody names the work whose conversation its owner deleted.
type StopBody struct {
	WorkID string `json:"workId"`
}

// StopRequest is the request of StopPath; the authority is the owner (OwnerID equals ActorID).
type StopRequest struct {
	wire.Header
	Authority Authority `json:"authority"`
	Body      StopBody  `json:"body"`
}

// StopResponse answers StopPath with OutcomeQueued or OutcomeAlreadyQueued (the stop is in the queue of the work), OutcomeNotFound (the owner has
// no such work), OutcomeQueueFull (the queue of the work is full; ask again) or OutcomeConflict. Reason is a bounded detail of a refusal.
type StopResponse struct {
	wire.Header
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}
