package conversation

import (
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/answerpassport"
	pc "github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerconnection"
)

// Kind is the conversation kind.
type Kind string

// Conversation kinds.
const (
	KindPersonal Kind = "personal"
	KindGroup    Kind = "group"
)

// Role of a member; only a human may own a conversation.
type Role string

// Member roles.
const (
	RoleOwner  Role = "owner"
	RoleMember Role = "member"
)

// MemberKind distinguishes people from agents.
type MemberKind string

// Member kinds.
const (
	MemberHuman MemberKind = "human"
	MemberAgent MemberKind = "agent"
)

// MemberState is the lifecycle of one membership.
type MemberState string

// Member states.
const (
	StateActive  MemberState = "active"
	StateLeft    MemberState = "left"
	StateRemoved MemberState = "removed"
)

// MessageKind classifies a message.
type MessageKind string

// Message kinds.
const (
	MessageText        MessageKind = "text"
	MessageAgentResult MessageKind = "agent_result"
	MessageSystem      MessageKind = "system"
)

// MessageState is active or redacted (tombstone).
type MessageState string

// Message states.
const (
	MessageActive   MessageState = "active"
	MessageRedacted MessageState = "redacted"
)

// SystemEventKind names a system message.
type SystemEventKind string

// System event kinds.
const (
	EventCreated       SystemEventKind = "created"
	EventMemberJoined  SystemEventKind = "member_joined"
	EventMemberLeft    SystemEventKind = "member_left"
	EventMemberRemoved SystemEventKind = "member_removed"
	EventAgentAdded    SystemEventKind = "agent_added"
	EventAgentRemoved  SystemEventKind = "agent_removed"
	EventTitleChanged  SystemEventKind = "title_changed"
	// EventComputerHelp is an owner-only system card, never human input or task authority.
	EventComputerHelp SystemEventKind = "computer_help"
	// EventComputerReady is readiness evidence; it starts no turn.
	EventComputerReady SystemEventKind = "computer_ready"
	// EventCommissionRun is the visible mark of a scheduled run of the commission of a personal conversation (D-158 item 3).
	EventCommissionRun SystemEventKind = "commission_run"
	// EventEffectAck asks the owner to check an unknown outcome of an external effect.
	EventEffectAck SystemEventKind = "effect_ack"
	// EventWorkSessionTask is the visible mark of a task a person started a parallel work session with (D-166 item 3, IMPL-077 G7);
	// SubjectID is the session. The state of the card comes from the session itself.
	EventWorkSessionTask SystemEventKind = "work_session_task"
	// EventTelegramSent is the visible mark of a Telegram write the owner's grant confirmed; it shows the owner whom the agent wrote to and what (D-194 item 1).
	EventTelegramSent SystemEventKind = "telegram_sent"
)

// Limits of the first slice.
const (
	MaxTextRunes        = 8000
	MaxTitleRunes       = 120
	MaxMentions         = 16
	MaxAttachments      = 10
	MaxGroupAgents      = 8
	MaxUnread           = 999
	MaxClientRequestLen = 128
	MaxResultRunes      = 4000
)

// Actor is the verified browser actor of one request. It is built from
// service-assertion claims; Core's user type never enters Messenger.
type Actor struct {
	// PrivateUntil is the verified private-chat unlock deadline in Unix seconds; zero is locked.
	PrivateUntil int64
	PersonID     string
	Admission    string
	Role         string
	// DisplayName is the Identity name at request time; Messenger keeps it
	// only as an author snapshot for forwarding.
	DisplayName string
}

// Admin reports the administrator role (moderation of reports).
func (a Actor) Admin() bool { return a.Role == "admin" }

// Require returns an error unless the actor is a signed-in approved person.
func (a Actor) Require() error {
	if a.PersonID == "" {
		return ErrUnauthenticated
	}
	if a.Admission != "approved" {
		return ErrNotApproved
	}
	return nil
}

// Conversation is one personal or group conversation row. Counters are
// advanced only under the row lock of a single writing transaction.
type Conversation struct {
	// Private requires an unexpired private-chat unlock in addition to membership.
	Private               bool
	ID                    string
	Kind                  Kind
	Title                 string
	OwnerID               string
	PersonalKey           string
	CreatorID             string
	CreateClientRequestID string
	Version               int64
	PolicyEpoch           int64
	LastPosition          int64
	LastChangeSeq         int64
	RetainedFromSeq       int64
	LastActivityAt        time.Time
	CreatedAt             time.Time
	UpdatedAt             time.Time
	PhotoMediaID          string
	ClosedAt              *time.Time
	// SessionDrive is the switch «The session leads the conversation» of a personal
	// conversation with an agent (owner decision, 5 Oct 2026); nil is the
	// default, see [Conversation.SessionDrives].
	SessionDrive *bool
	// ExecutionPolicy says how the agent turns of the conversation run (IMPL-083 phase 5); see [ExecutionPolicy].
	ExecutionPolicy ExecutionPolicy
	// Purpose is chat or work; the empty value reads as chat (IMPL-067 B5).
	Purpose Purpose
	// WorkID is the Core work of a work conversation; the conversation
	// knows its work, Core does not know the conversation.
	WorkID string
	// ProjectLabel is the plain label that groups work conversations in the list.
	ProjectLabel string
}

// SessionDrives reports whether a message of actor in this personal
// conversation with an agent goes to the agent's main work session (owner
// decision, 5 Oct 2026): the switch when it was set, otherwise on for an
// administrator. Groups and conversations of two people never do. Only the
// owner's own messages do (D-92 item 8, 13 Oct 2026): a participant's message
// is never typed into the owner's platform main session, so any other sender,
// and an empty owner or sender, is false.
func (c Conversation) SessionDrives(actor Actor) bool {
	if c.ExecutionPolicy != PolicyComputerSession {
		return false
	}
	if c.IsWork() || c.Kind != KindPersonal || c.Class() != ClassAgent {
		return false
	}
	if c.OwnerID == "" || actor.PersonID != c.OwnerID {
		return false
	}
	if c.SessionDrive != nil {
		return *c.SessionDrive
	}
	return actor.Admin()
}

// Class is the tab class of a conversation: personal (two people), agent
// (a person with an agent) or group. A personal work conversation has no
// personal key; it is the conversation of a person with the representative,
// an agent member, so it classes as agent (IMPL-067 B5).
func (c Conversation) Class() string {
	switch {
	case c.Kind == KindGroup:
		return ClassGroup
	case c.IsWork() || strings.Contains(c.PersonalKey, "|a:"):
		return ClassAgent
	default:
		return ClassPersonal
	}
}

// Tab classes of conversations and automatic folder kinds.
const (
	ClassPersonal = "personal"
	ClassGroup    = "group"
	ClassAgent    = "agent"
)

// NextPosition issues the next messagePosition (MSG-A01).
func (c *Conversation) NextPosition() int64 {
	c.LastPosition++
	return c.LastPosition
}

// Record appends one change to the log and returns it with its seq.
func (c *Conversation) Record(kind ChangeKind, entityKind, entityID string, entityVersion int64, audience Audience, at time.Time) Change {
	c.LastChangeSeq++
	return Change{ConversationID: c.ID, Seq: c.LastChangeSeq, Kind: kind, EntityKind: entityKind, EntityID: entityID, EntityVersion: entityVersion, Audience: audience, OccurredAt: at, PolicyEpoch: c.PolicyEpoch}
}

// Touch bumps the version and activity after a conversation-level change.
func (c *Conversation) Touch(at time.Time) {
	c.Version++
	c.UpdatedAt = at
}

// Member is one participation of a person or an agent.
type Member struct {
	ConversationID   string
	Kind             MemberKind
	MemberID         string
	Role             Role
	State            MemberState
	AgentName        string
	AgentDisplayName string
	AddedBy          string
	InvitationID     string
	JoinedAt         time.Time
	LeftAt           *time.Time
	// BehaviorVersion is the published agent version pinned to this agent
	// membership (IMPL-058); zero means not pinned yet.
	BehaviorVersion int64
	// WorkerEpoch counts the applied updates made while the agent's worker was
	// unavailable (IMPL-059 B3, D-92 item 3); see [SessionEpoch].
	WorkerEpoch int64
	// PersonalRoleGeneration is the compare-and-swap version of the owner's
	// explicit role binding in a one-person agent conversation. It survives
	// unbinds so a later bind cannot reuse an old generation.
	PersonalRoleGeneration int64
	// PersonalRoleBinding is metadata for the role revision pinned to this
	// conversation. Instructions and command bodies stay in the immutable Core
	// snapshot frozen into each task, never in the conversation projection.
	PersonalRoleBinding *PersonalRoleBinding
	Version             int64
}

// PersonalRoleBinding is the owner-visible metadata of one immutable role
// revision pinned to a personal agent conversation.
type PersonalRoleBinding struct {
	RoleRevisionID string   `json:"roleRevisionId"`
	RoleDigest     string   `json:"roleDigest"`
	RoleName       string   `json:"roleName"`
	Revision       int64    `json:"revision"`
	SkillNames     []string `json:"skillNames,omitempty"`
	ToolNames      []string `json:"toolNames,omitempty"`
}

// PersonalRoleCard is what the owner sees of the role revision pinned to a personal agent conversation (IMPL-077, G8): read from Core for that exact
// revision, never stored. Icon is a name of the closed set of role icons.
type PersonalRoleCard struct {
	RoleRevisionID string
	Name           string
	Description    string
	Icon           string
	SkillNames     []string
}

// PersonalRoleBindingState is the owner's compare-and-swap view. Role stays
// nil after clear while the monotonically increasing generation is retained.
type PersonalRoleBindingState struct {
	BindingGeneration int64                `json:"bindingGeneration"`
	Role              *PersonalRoleBinding `json:"role"`
}

// SessionEpoch is the session epoch Messenger sends with the member's session
// key: "<pinned behaviour version>.<worker epoch>" (contract B3).
func (m Member) SessionEpoch() string { return pc.SessionEpoch(m.BehaviorVersion, m.WorkerEpoch) }

// Key is the opaque member id used by GraphQL: "h:<id>" or "a:<id>".
func (m Member) Key() string { return MemberKey(m.Kind, m.MemberID) }

// MemberKey builds the opaque key of a membership.
func MemberKey(kind MemberKind, id string) string {
	if kind == MemberAgent {
		return "a:" + id
	}
	return "h:" + id
}

// ParseMemberKey accepts "h:<id>", "a:<id>" or a bare person id.
func ParseMemberKey(key string) (kind MemberKind, id string) {
	if len(key) > 2 && key[1] == ':' {
		switch key[0] {
		case 'a':
			return MemberAgent, key[2:]
		case 'h':
			return MemberHuman, key[2:]
		}
	}
	return MemberHuman, key
}

// Active reports whether the membership currently grants access.
func (m Member) Active() bool { return m.State == StateActive }

// SystemEvent is the structured body of a system message.
type SystemEvent struct {
	// Notice is program-owned help delivery status, never an instruction from an agent.
	Notice    string          `json:"notice,omitempty"`
	Kind      SystemEventKind `json:"kind"`
	ActorID   string          `json:"actorId,omitempty"`
	SubjectID string          `json:"subjectId,omitempty"`
	// Run is the number of a commission run; only on [EventCommissionRun].
	Run int64 `json:"run,omitempty"`
	// Telegram is what the owner is shown of a confirmed Telegram write; only on [EventTelegramSent].
	Telegram *SystemTelegram `json:"telegram,omitempty"`
}

// SystemTelegram describes one Telegram write the agent made for the owner: the chat it went to, the text it showed and its kind.
type SystemTelegram struct {
	// Peer is the chat the write went to: the title of the open assignment with that chat, or the peer reference of the call.
	Peer string `json:"peer"`
	// Text is the text the write showed: the message text, the caption of a file, or the emoji of a reaction, at most 2000 runes.
	Text string `json:"text"`
	// Action is the kind of the write: send, send_media, forward, edit, delete or react.
	Action string `json:"action"`
}

// Mention is a server-resolved @name of an agent member.
type Mention struct {
	AgentID string
	Start   int
	Length  int
}

// BasisStatus distinguishes recorded dependencies from missing historical coverage.
type BasisStatus string

// Basis status values.
const (
	BasisRecordedCurrent BasisStatus = "recorded_current"
	BasisChanged         BasisStatus = "changed"
	BasisUnrecorded      BasisStatus = "unrecorded"
)

// Message is a stable conversation entry; source/body revision and read epoch
// are independent so metadata refreshes never change author edit CAS.
type Message struct {
	// ProjectionVersion orders derived task and quote metadata independently of edit CAS.
	ProjectionVersion int64
	// ChangeSeq is the greatest change seq of this message the viewer may see
	// (IMPL-063, D-101); 0 when the log has no visible row for it.
	ChangeSeq int64
	// BasisStatus is populated only for agent results.
	BasisStatus BasisStatus
	// RuntimeResolutionReason is populated from the persisted Core authority
	// for the exact result message; it never describes human/system messages.
	RuntimeResolutionReason string
	ID                      string
	ConversationID          string
	Position                int64
	Revision                int64
	Kind                    MessageKind
	AuthorKind              MemberKind
	AuthorID                string
	AgentDisplayName        string
	Body                    *string
	BodyDigest              []byte
	SystemEvent             *SystemEvent
	ReplyToID               string
	ClientRequestID         string
	PayloadDigest           []byte
	AdmissionReservationID  string
	TaskID                  string
	State                   MessageState
	CreatedAt               time.Time
	EditedAt                *time.Time
	RedactedAt              *time.Time
	RedactedBy              string
	Mentions                []Mention
	AttachmentCount         int
	AuthorDisplayName       string
	// FirstAttachment is the first attachment (lowest ordinal) for list
	// previews; nil without attachments.
	FirstAttachment *Attachment
	Forwarded       *Forward
	PinnedAt        *time.Time
	PinnedBy        string
	// Sheet is the canonical window the agent sent with this message (D-183), nil when it sent none; it is shown only as the window.
	Sheet []byte

	// Format is the explicit format of Body; legacy rows are plain.
	Format Format
	// Content is the checked tree of a markdown or HTML body; nil for
	// plain text and after redaction.
	Content *Content
	// PlainText is the readable projection of a rich body for lists,
	// search and notifications; nil for plain text and after redaction.
	PlainText *string
	// WorkQuestionID is the Core question a representative's message in a work
	// conversation asks; empty elsewhere. A reply to the message answers it.
	WorkQuestionID string
	// ChoiceOrigin marks human-visible text supplied by an agent's button.
	ChoiceOrigin bool
	// HasChoice avoids fetching owner-only decisions for ordinary history rows. It never grants access.
	HasChoice bool
}

// Readable returns the text shown where markup is not rendered — list
// previews, search, notifications, «copy text»: the plain projection of a
// rich body, the body itself otherwise; nil after redaction.
func (m Message) Readable() *string {
	if m.Format.Rich() && m.PlainText != nil {
		return m.PlainText
	}
	return m.Body
}

// Forward is the snapshot of a forwarded message's origin.
type Forward struct {
	SenderName        string
	SenderKind        MemberKind
	ConversationTitle string
	SentAt            time.Time
}

// Invitation kinds and states.
type (
	// InvitationKind is recipient (addressed) or link (secret).
	InvitationKind string
	// InvitationState is the lifecycle of an invitation.
	InvitationState string
)

// Invitation kinds and states.
const (
	InvitationRecipient InvitationKind  = "recipient"
	InvitationLink      InvitationKind  = "link"
	InvitationPending   InvitationState = "pending"
	InvitationAccepted  InvitationState = "accepted"
	InvitationDeclined  InvitationState = "declined"
	InvitationRevoked   InvitationState = "revoked"
	InvitationExpired   InvitationState = "expired"
)

// Invitation admits a person into a group conversation.
type Invitation struct {
	ID                   string
	ConversationID       string
	IssuerID             string
	Kind                 InvitationKind
	RecipientID          string
	SecretHash           []byte
	State                InvitationState
	ExpiresAt            time.Time
	AcceptedBy           string
	DecidedAt            *time.Time
	IssueClientRequestID string
	Version              int64
	CreatedAt            time.Time
}

// EffectiveState reports expired for a pending invitation past its TTL.
func (i Invitation) EffectiveState(now time.Time) InvitationState {
	if i.State == InvitationPending && !now.Before(i.ExpiresAt) {
		return InvitationExpired
	}
	return i.State
}

// Ban excludes a person from one conversation.
type Ban struct {
	ConversationID string
	PersonID       string
	BannedBy       string
	BannedAt       time.Time
}

// ChangeKind classifies one change-log row.
type ChangeKind string

// Change kinds (SDL ConversationChangeKind).
const (
	ChangeConversation    ChangeKind = "conversation"
	ChangeMember          ChangeKind = "member"
	ChangeMessageCreated  ChangeKind = "message_created"
	ChangeMessageEdited   ChangeKind = "message_edited"
	ChangeMessageRedacted ChangeKind = "message_redacted"
	ChangeAttachment      ChangeKind = "attachment"
	ChangeTask            ChangeKind = "task"
	ChangeReaction        ChangeKind = "reaction"
	ChangePin             ChangeKind = "pin"
	ChangeSettings        ChangeKind = "settings"
	ChangeFolder          ChangeKind = "folder"
	ChangeRead            ChangeKind = "read"
)

// Entity kinds of the change log and realtime frames.
const (
	EntityConversation = "conversation"
	EntityMessage      = "conversationMessage"
	EntityMember       = "conversationMember"
	EntityTask         = "conversationTask"
	EntityFolder       = "conversationFolder"
)

// Audience limits who may read a change.
type Audience string

// Audiences.
const (
	AudienceMembers Audience = "members"
	AudienceOwner   Audience = "owner"
)

// Change is one row of the ordered per-conversation change log (MSA-A05).
type Change struct {
	ConversationID string
	Seq            int64
	Kind           ChangeKind
	EntityKind     string
	EntityID       string
	EntityVersion  int64
	Audience       Audience
	OccurredAt     time.Time
	// PolicyEpoch is the epoch at record time; it is not stored and is
	// used only to mint realtime cursors.
	PolicyEpoch int64
	// FrameID overrides the realtime frame id of changes without a log row
	// (personal settings, folders) so clients never deduplicate them away.
	FrameID string
}

// TaskTrigger is why an agent was addressed (D-72).
type TaskTrigger string

// Task triggers.
const (
	TriggerMention  TaskTrigger = "mention"
	TriggerReply    TaskTrigger = "reply"
	TriggerPersonal TaskTrigger = "personal"
	// TriggerCommission is a scheduled run of the commission of a personal conversation (D-158); its source is the system message of the run.
	TriggerCommission TaskTrigger = "commission"
	// TriggerAgentRequest is a signed member agent note explicitly allowed to wake a single agent.
	TriggerAgentRequest TaskTrigger = "agent_request"
	// TriggerAssignment is a run of an assignment the agent planned itself (D-187 item 4); its source is the owner's message the
	// assignment rests on.
	TriggerAssignment TaskTrigger = "assignment"
	// TriggerInitiative is a task accepted from an assistant initiative deadline.
	TriggerInitiative TaskTrigger = "initiative"
	// TriggerChoice is the loop input of an answer written by a choice button.
	TriggerChoice TaskTrigger = "choice"
	// TriggerLoopComputer is a helper run on the owner's computer that an assistant turn started with computer_task (IMPL-083 phase 1c §3).
	// It is never shown as a task of the conversation: the public projections leave it out.
	TriggerLoopComputer TaskTrigger = "loop_computer"
)

// LoopBasis holds the three generations an assistant input was admitted at (IMPL-083 phase 1c §1): the erase generation of the
// conversation's memory, the role binding generation of the owner's member (taken even when no role is bound), and the generation of
// the agent's pair in the conversation.
type LoopBasis struct {
	// MemoryGeneration identifies the memory at admission.
	MemoryGeneration int64
	// BindingGeneration identifies the member's role binding at admission, including an empty binding.
	BindingGeneration int64
	// PairGeneration identifies the assistant pair at admission.
	PairGeneration int64
}

// TaskRoute is how an agent task reaches the agent: an ordinary chat turn,
// typed into the agent's main work session, or received by an authorized native client.
type TaskRoute string

// Task routes.
const (
	RouteChat    TaskRoute = "chat"
	RouteSession TaskRoute = "session"
	RouteNative  TaskRoute = "native"
	// RouteLoop delivers the task to the owner's live assistant conversation.
	RouteLoop TaskRoute = "loop"
)

// Session statuses of a task typed into a main session.
const (
	SessionQueued      = "queued"
	SessionTyped       = "typed"
	SessionAnswering   = "answering"
	SessionAnswered    = "answered"
	SessionUndelivered = "undelivered"
)

// TaskState is the lifecycle of an agent task.
type TaskState string

// Task states.
const (
	TaskAccepted        TaskState = "accepted"
	TaskQueued          TaskState = "queued"
	TaskRunning         TaskState = "running"
	TaskCompleted       TaskState = "completed"
	TaskFailed          TaskState = "failed"
	TaskBlocked         TaskState = "blocked"
	TaskCancelRequested TaskState = "cancel_requested"
	TaskCancelled       TaskState = "cancelled"
	TaskOutcomeUnknown  TaskState = "outcome_unknown"
)

// Terminal reports whether no further transition is expected.
func (s TaskState) Terminal() bool {
	switch s {
	case TaskCompleted, TaskFailed, TaskBlocked, TaskCancelled:
		return true
	default:
		return false
	}
}

// Task is one agent assignment created atomically with its source message.
type Task struct {
	// AnswerPassport retains compact selected-answer evidence independently of prompts.
	AnswerPassport *answerpassport.Passport
	// BasisInvalidatedAt records a source mutation even after an earlier cancellation.
	BasisInvalidatedAt *time.Time
	// StartedAt is when the agent really took the turn (D-166 item 3): Orchestrator's last check before the send admitted a chat turn,
	// or the session typed the message. It stays after the terminal outcome; nil while the turn only waits.
	StartedAt *time.Time
	// BasisStatus is a read projection of the immutable used sources.
	BasisStatus      BasisStatus
	ID               string
	ConversationID   string
	SourceMessageID  string
	SourceRevision   int64
	Trigger          TaskTrigger
	AgentID          string
	AgentDisplayName string
	RequesterID      string
	PayerID          string
	SpecDigest       []byte
	Spec             []byte
	// Execution contains the immutable Messenger context and submitted bytes.
	Execution           []byte
	QuotaReservationKey string
	OrchestratorJobID   string
	State               TaskState
	Reason              string
	ResultMessageID     string
	CancelRequestedBy   string
	CancelRequestedAt   *time.Time
	Version             int64
	CreatedAt           time.Time
	UpdatedAt           time.Time
	TerminalAt          *time.Time
	// Route identifies the executor fixed when the task was accepted.
	Route TaskRoute
	// SessionStatus follows a session-route task in the main session.
	SessionStatus string
	// SessionNote is a shown mark: session_resumed, session_renewed,
	// session_restarted, or why the message became an ordinary chat turn.
	SessionNote string
	// WorkSessionID is the main session the message was typed into.
	WorkSessionID string
	// SessionVersion is the last Orchestrator change applied to the task.
	SessionVersion int64
	// LoopSeq is the input's order within its assistant pair.
	LoopSeq int64
	// LoopStatus is the last status reported by the assistant session.
	LoopStatus string
	// LoopSessionID is the assistant session assigned by Orchestrator.
	LoopSessionID string
	// LoopThreadID is the provider thread reported for the input by Orchestrator.
	LoopThreadID string
	// LoopTurnID is the provider turn that received the input.
	LoopTurnID string
	// LoopFirstOfTurn is the task that started the turn.
	LoopFirstOfTurn string
	// LoopVersion fences relay retransmissions.
	LoopVersion int64
	// LoopOfferSent records that an intake call may have reached Orchestrator.
	LoopOfferSent bool
	// LoopBasis is the generations the input was admitted at (IMPL-083 phase 1c §1); nil for an input admitted before the basis existed.
	LoopBasis *LoopBasis
	// LoopFallbackReason records that a local fallback is waiting for withdrawal.
	LoopFallbackReason string
	// LoopInput stores the immutable offer for retries.
	LoopInput []byte
	// LoopReaction stores the net owner reactions that woke this task.
	LoopReaction []byte
	// SchedulePauseGeneration is the owner pause generation at scheduled acceptance.
	SchedulePauseGeneration int64
	// RequesterAdmin is the requester's administrator role at send time.
	RequesterAdmin bool
	// SessionKeyed is decided when the task row is created and never changes
	// (IMPL-059 B3b): a keyed task is always submitted with the member's session
	// key and the epoch captured with it, a keyless one never. Rows that existed
	// before session keys are keyless: tasks created before the deploy run
	// unserialised as before until they end (IMPL-059 B3b).
	SessionKeyed bool
	// PersonalRoleBindingGeneration is the owner binding the human message
	// accepted for this task. Zero means the chat had no role binding then.
	PersonalRoleBindingGeneration int64
	// MemoryChanges are the outcomes of the memory operations of the result (D-157 item 2), shown with the answer.
	MemoryChanges []MemoryChange
	// CommissionChange is the outcome of the change of the commission the result carried (D-158 item 2); nil when it carried none.
	CommissionChange *CommissionChange
	// MemoryGeneration is the erase generation of the conversation's memory when the task was accepted, fixed by the store under the
	// lock of the conversation (D-157 item 3): a result of a task whose generation is not the current one writes no memory.
	MemoryGeneration int64
	// Attempt numbers the runs of one source message by one agent: 1 is the first, 2 the run repeated once after a fault of the format of
	// the first answer (D-183 item 9). Zero, as in rows and values before the column, is the first.
	Attempt int
	// Correction is what the repeated run is told: the reasons the first answer was not published as written and that answer itself. It
	// is set only on a task of attempt 2, and it is also the answer the product publishes if that run cannot (IMPL-078 R1k).
	Correction *TaskCorrection
}

// MaxTaskAttempts is how many runs one message of a person may cost the owner for a fault of the format: the first and one repetition.
const MaxTaskAttempts = 2

// TaskCorrection is the retained first answer of a chat turn whose format was at fault, with the reasons named for its author.
type TaskCorrection struct {
	// Schema is the result contract the first answer was frozen with, so a repetition that never reached its own freeze (a refusal of the
	// quota, say) still publishes the answer under the same bounds.
	Schema string `json:"schema"`
	// Format and Previous are the first answer as it came; the text is bounded by the message limit, never a file.
	Format   string `json:"format"`
	Previous string `json:"previous"`
	// Reasons name the places that need correcting, as the rich_check tool does ("reply: field at encoding.y.field (chart 1, line 3)").
	Reasons []string `json:"reasons"`
	// Basis is the messages the first answer was written from (the sources its task froze, without their files): the first answer is
	// carried into the repetition and published as the fallback only while every one of them is still as it was, active and at the
	// same revision and bytes. An edited or removed message takes the first answer away (review IMPL-078 F21).
	Basis []TaskSource `json:"basis,omitempty"`
}

// AttemptNo is the number of the run, 1 for a task without one.
func (t Task) AttemptNo() int { return max(t.Attempt, 1) }

// InSession reports whether the task is (still) on the main-session route.
func (t Task) InSession() bool { return t.Route == RouteSession }

// CanCancel reports whether viewer may stop the task (D-72): its requester
// or the conversation owner, while the task is not terminal. A message in a
// main session is stopped in its terminal («Interrupt»), not here.
func (t Task) CanCancel(viewerID, ownerID string) bool {
	if t.State.Terminal() || t.State == TaskCancelRequested || t.State == TaskOutcomeUnknown || t.InSession() {
		return false
	}
	return viewerID != "" && (viewerID == t.RequesterID || viewerID == ownerID)
}

// Attachment states.
const (
	AttachmentPending   = "pending"
	AttachmentConfirmed = "confirmed"
	AttachmentFailed    = "failed"
)

// Attachment is the metadata of one media file bound to a message.
type Attachment struct {
	MessageID   string
	Ordinal     int
	MediaID     string
	BindingKey  string
	State       string
	FailureCode string
	Kind        string
	MimeType    string
	FileName    string
	Size        int64
	Width       *int
	Height      *int
	Icon        string
	// Placeholder is the base64 ThumbHash of the file when it is an image
	// with one; empty otherwise (copied from the media at binding time).
	Placeholder string
	ConfirmedAt *time.Time
}
