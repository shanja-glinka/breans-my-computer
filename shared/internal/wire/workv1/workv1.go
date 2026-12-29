// Package workv1 holds the shared values of the local Work protocol, version 1 (IMPL-067 B2): the
// request and response documents, the operation and command names, the error codes, the bounds and the
// version. The work core server, its socket client and the MCP adapter use them, so the protocol has one
// copy. The package has no behaviour and imports only the standard library.
package workv1

import (
	"encoding/json"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
)

// Version is the protocol version. A request with another version is refused with CodeUnsupportedContract.
const Version = 1

// ProjectWorkspaceTimeout bounds an attempt workspace request that can initialize or compose a Git worktree.
const ProjectWorkspaceTimeout = 2 * time.Minute

// MaxIDBytes is the longest id that a request may carry in any field: the work, command, actor, item, message,
// question, participant, agent, execution request and configuration revision ids. An id is at most MaxIDBytes
// bytes of valid UTF-8 without control characters. A request with a longer or other id is refused with
// CodeInvalidRequest before any use case runs.
const MaxIDBytes = 128

// MaxReasonBytes is the longest reason that a command may carry. The reason of a failure is kept as the
// failure reason of its item; the rules of MaxIDBytes apply to it with this bound.
const MaxReasonBytes = 256

// DefaultPageLimit is the number of items or messages that a page holds when its request names no limit.
const DefaultPageLimit = 200

// MaxPageLimit is the largest limit a page request may name. A larger limit is refused with CodeInvalidRequest.
const MaxPageLimit = 500

// MaxListedPerItem is the number of attempts, questions and dependency ids that a state page lists for each item:
// the newest ones, in store order. The full counts are given beside them (attempts_total, questions_total and
// depends_on_total), so no record is hidden without a number. The size bound of an answer that follows from this
// constant is computed in the doc comment of package workapi, file pages.go. The history operation reads every entry
// of an item, page by page, so no entry is lost.
const MaxListedPerItem = 3

// Operations of the protocol. Any other op names a command of package work.
const (
	// OpRegisterWork registers the configuration of a work under the command id.
	OpRegisterWork = "register_work"
	// OpLoad returns one page of the state of the work named by work_id. Its payload may name the after cursor and the limit.
	OpLoad = "load"
	// OpWorks lists the ids of the registered works.
	OpWorks = "works"
	// OpMessages returns one page of the kept messages of the work, in the order of their seq. Its payload may name the
	// after cursor and the limit.
	OpMessages = "messages"
	// OpMessage returns the text of one kept message; its payload names the message_id.
	OpMessage = "message"
	// OpItem returns the goal text of one item; its payload names the item_id.
	OpItem = "item"
	// OpQuestion returns the text of one question; its payload names the question_id.
	OpQuestion = "question"
	// OpResult returns the text and the evidence of one result; its payload names the execution_request_id.
	OpResult = "result"
	// OpHistory returns one page of the full history of one item: its attempts, its questions or its dependency ids,
	// as its payload's kind names them. Its payload names the item_id and the kind, and may name the after cursor and
	// the limit.
	OpHistory = "history"
	// OpRebind moves the work named by work_id to this computer as the owner's explicit action (IMPL-067 B3b R3). It
	// takes no payload; the command id names the move, so a repeated call with the same command id returns its receipt.
	// A work core with no link to Core refuses it with CodeInvalidRequest.
	OpRebind = "rebind"
	// OpTimerSchedule records one absolute, future duty event with an explicit event id.
	OpTimerSchedule = "timer_schedule"
	// OpTimerList lists the active one-shot duty timers of one work.
	OpTimerList = "timer_list"
	// OpTimerInspect reads one timer by its event id, including its terminal status.
	OpTimerInspect = "timer_inspect"
	// OpTimerCancel cancels one pending timer before its duty event is dispatched.
	OpTimerCancel = "timer_cancel"
	// OpWorkspace answers the host worker of this computer which work folder belongs to a work (IMPL-067 B4 N6): its
	// payload names the container_id Core gave the work; the answer is a WorkspaceAnswer. Only the host worker of the
	// same OS user asks it, through this socket, at the start of a turn.
	OpWorkspace = "workspace"
)

// Timer statuses of the local one-shot duty scheduler.
const (
	// TimerPending has not reached its due time and has not been claimed for dispatch.
	TimerPending = "pending"
	// TimerDispatching is durably claimed for delivery; a recovery pass reuses its event id.
	TimerDispatching = "dispatching"
	// TimerDelivered has been accepted by the duty slot.
	TimerDelivered = "delivered"
	// TimerCancelled was cancelled before dispatch.
	TimerCancelled = "cancelled"
	// TimerFailed reached a permanent refusal or the bounded retry limit.
	TimerFailed = "failed"
)

// TimerFailure codes are stable explanations of terminal timer failures.
const (
	// TimerFailureAttemptsExhausted reports that the timer used its bounded delivery attempts.
	TimerFailureAttemptsExhausted = "attempts_exhausted"
	// TimerFailureNoDutySlot reports that the work no longer has a duty role.
	TimerFailureNoDutySlot = "no_duty_slot"
	// TimerFailureEventConflict reports a different duty payload already used the event id.
	TimerFailureEventConflict = "event_conflict"
	// TimerFailureWorkUnavailable reports a permanent refusal of the work or duty event.
	TimerFailureWorkUnavailable = "work_unavailable"
)

// Timer is a one-shot event scheduled for a work's existing duty role. Text is shown only on the local owner socket.
type Timer struct {
	WorkID      string `json:"work_id"`
	EventID     string `json:"event_id"`
	At          string `json:"at"`
	Text        string `json:"text"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts"`
	FailureCode string `json:"failure_code,omitempty"`
}

// TimerSchedulePayload is the payload of OpTimerSchedule. At is an absolute RFC3339 timestamp with an explicit UTC offset.
type TimerSchedulePayload struct {
	EventID string `json:"event_id"`
	At      string `json:"at"`
	Text    string `json:"text"`
}

// TimerIDPayload names one timer for OpTimerInspect and OpTimerCancel.
type TimerIDPayload struct {
	EventID string `json:"event_id"`
}

// WorkspaceAnswer is the answer of OpWorkspace: the resolved real path of the work folder and its mode
// (none, read or write). Mode none has an empty path. The path stays on this computer.
type WorkspaceAnswer struct {
	RealPath string `json:"real_path"`
	Mode     string `json:"mode"`
	// Generation is the generation of the folder binding of the work (IMPL-071 Z5), zero from an older core.
	Generation int64 `json:"generation,omitempty"`
	// Unprepared is the cause the dependencies of the project are not installed for, of the closed list of package projectdeps (D-223);
	// empty when they are, and from an older core.
	Unprepared string `json:"unprepared,omitempty"`
}

// Projection states of a work as the state answer shows them (IMPL-067 B3b). Active is the normal state.
// Baseline is set until the next push writes a fresh baseline of the work. BoundElsewhere means Core holds the work
// bound to another computer, so the local core stops pushing and polling for it until the owner rebinds it.
// Unknown is shown for a stored state this version does not name.
const (
	ProjectionActive         = "active"
	ProjectionBaseline       = "baseline"
	ProjectionBoundElsewhere = "bound_elsewhere"
	ProjectionUnknown        = "unknown"
)

// Kinds of the history operation. Each one names the list of an item that a history page holds.
const (
	// HistoryAttempts names the attempts of an item, in generation order.
	HistoryAttempts = "attempts"
	// HistoryQuestions names the questions of an item, in the order they were asked.
	HistoryQuestions = "questions"
	// HistoryDependencies names the ids of the items that an item depends on, in the order they were added.
	HistoryDependencies = "dependencies"
)

// Command names of the protocol. Each one is an op that applies a command of package work.
const (
	// OpAcceptMessage accepts one human message as a new item or as a reply.
	OpAcceptMessage = "accept_message"
	// OpAssign names the one current executor of an item.
	OpAssign = "assign"
	// OpAsk records a question of the executor of the current attempt.
	OpAsk = "ask"
	// OpAnswer links an answer message to an open question.
	OpAnswer = "answer"
	// OpDelegate hands a part of an item to another participant.
	OpDelegate = "delegate"
	// OpProposeHandover proposes a new lead of an item.
	OpProposeHandover = "propose_handover"
	// OpAcceptHandover accepts a proposed lead of an item.
	OpAcceptHandover = "accept_handover"
	// OpAcceptResult accepts a submitted result of an item.
	OpAcceptResult = "accept_result"
	// OpStop stops an item.
	OpStop = "stop"
	// OpConfirmStopped confirms that the attempt of a stopping item was cancelled.
	OpConfirmStopped = "confirm_stopped"
	// OpClarify links a kept message whose link was ambiguous to a question or to a new item.
	OpClarify = "clarify"
	// OpReconcile records the owner's finding about an attempt whose external effect is unknown.
	OpReconcile = "reconcile"
	// OpCondition records a standing condition: item_id is the root assignment, message_id the message of a person it
	// cites and text the interpretation of the sender, who is the owner or the representative.
	OpCondition = "condition"
)

// Error codes of the protocol that are not domain refusals. A domain refusal keeps the code of the
// store's refusal table, such as stale_revision or conflict.
const (
	// CodeUnsupportedContract reports a request whose protocol version the server does not speak.
	CodeUnsupportedContract = "unsupported_contract"
	// CodeInvalidRequest reports a request that is not a JSON object of the protocol, a payload that does not fit its
	// operation, an id or reason that is too long or not plain text, or a page cursor or limit that is refused.
	CodeInvalidRequest = "invalid_request"
	// CodeRequestTooLarge reports a request body above the server's limit.
	CodeRequestTooLarge = "request_too_large"
	// CodeUnknownOp reports an op that is neither an operation nor a command.
	CodeUnknownOp = "unknown_op"
	// CodeUnauthorized reports a connection whose peer is not the owner of the work core.
	CodeUnauthorized = "unauthorized"
	// CodeUnknownWork reports a work that is not registered.
	CodeUnknownWork = "unknown_work"
	// CodeNotFound reports a message, item, question or result that the work does not hold under the id the payload names.
	CodeNotFound = "not_found"
	// CodeFingerprintMismatch reports a command id that was used with another payload.
	CodeFingerprintMismatch = "fingerprint_mismatch"
	// CodeTimeout reports a request that did not finish within the timeout.
	CodeTimeout = "timeout"
	// CodeTimerLimit reports that the owner's 16 active timer slots are full.
	CodeTimerLimit = "timer_limit"
	// CodeTimerNotCancelable reports that a timer has already started dispatch or is terminal.
	CodeTimerNotCancelable = "timer_not_cancelable"
	// CodeTimerNotFuture reports that a new timer's due time is not in the future.
	CodeTimerNotFuture = "timer_not_future"
	// CodeTimerDutyUnavailable reports that the named work has no existing duty role.
	CodeTimerDutyUnavailable = "timer_duty_unavailable"
	// CodeInternal reports an infrastructure failure whose detail never leaves the server.
	CodeInternal = "internal"
)

// PendingFile is one file of a message of a work that the computer has not confirmed yet: what it needs to fetch and check the bytes
// (IMPL-071 P7, stage 4). The bytes are not here; the computer fetches them from Core by the id.
type PendingFile struct {
	WorkID    string `json:"work_id"`
	FileID    string `json:"file_id"`
	MessageID string `json:"message_id"`
	Bytes     int64  `json:"bytes"`
	SHA256    string `json:"sha256"`
}

// PendingOutFile is one file an agent attached to a text of its own whose transfer to Core is not settled: what the computer needs to
// upload the bytes it holds in its store (IMPL-071 P7, stage 5).
type PendingOutFile struct {
	WorkID string `json:"work_id"`
	FileID string `json:"file_id"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	// SourceID is the root file this one was attached from by its id; it carries no bytes of its own and is never uploaded. SourceState
	// is where the transfer of that source stands: "announced" (wait), "stored" or "failed". Both are empty for a file with its own bytes.
	SourceID    string `json:"source_id,omitempty"`
	SourceState string `json:"source_state,omitempty"`
}

// States of the source of a file attached by id, as the work core reports them in a pending out file.
const (
	// SourceAnnounced: the source is not settled; the file waits for it.
	SourceAnnounced = "announced"
	// SourceStored: Core holds the bytes of the source, so the file is stored with them.
	SourceStored = "stored"
	// SourceFailed: the source did not arrive, so the file fails with it.
	SourceFailed = "failed"
)

// KnownFile is a file the work core has a record of, and whether its transfer is settled: Core knows its end state (a file of a message that
// is delivered or failed, a file of a text that is stored or failed), so the bytes in the store of the computer may be given up when room is
// needed (IMPL-071 P7, "Computer storage").
type KnownFile struct {
	WorkID  string `json:"work_id"`
	FileID  string `json:"file_id"`
	Settled bool   `json:"settled,omitempty"`
}

// MaxKnownFiles bounds the files one known_files answer lists.
const MaxKnownFiles = 20000

// MaxPendingFiles bounds the files one pending_files answer lists.
const MaxPendingFiles = 64

// Request is one call of the protocol. Op is an operation or a command name, WorkID and CommandID name
// the work and the command, Actor is the person or agent that sends the command, and Payload is the
// JSON object of the operation. A server refuses any field of the request that is not named here.
type Request struct {
	V         int             `json:"v"`
	Op        string          `json:"op"`
	WorkID    string          `json:"work_id,omitempty"`
	ChatID    string          `json:"chat_id,omitempty"`
	CommandID string          `json:"command_id,omitempty"`
	Actor     string          `json:"actor,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// Response is the answer to one Request. Receipt is set when a command reached the store, and Touched lists the
// views of the items that the command named (a command answer carries no other item). State is set by the load
// operation and holds one page. Works, Messages, Message, Item, Question, Result, History and Timer carry read or timer
// answers, and Error is set when the call failed. A refused command carries its receipt and the touched items too.
type Response struct {
	Transcript        *FileTranscript           `json:"transcript,omitempty"`
	V                 int                       `json:"v"`
	Receipt           *Receipt                  `json:"receipt,omitempty"`
	State             *State                    `json:"state,omitempty"`
	Touched           []Item                    `json:"touched,omitempty"`
	Works             []string                  `json:"works,omitempty"`
	Messages          *MessagePage              `json:"messages,omitempty"`
	Message           *MessageBody              `json:"message,omitempty"`
	Item              *ItemBody                 `json:"item,omitempty"`
	Question          *QuestionBody             `json:"question,omitempty"`
	Result            *ResultBody               `json:"result,omitempty"`
	History           *HistoryPage              `json:"history,omitempty"`
	Files             []PendingFile             `json:"files,omitempty"`
	OutFiles          []PendingOutFile          `json:"out_files,omitempty"`
	Known             []KnownFile               `json:"known_files,omitempty"`
	Timer             *Timer                    `json:"timer,omitempty"`
	Timers            *[]Timer                  `json:"timers,omitempty"`
	AgentInbox        *AgentInboxPage           `json:"agent_inbox,omitempty"`
	AgentCoordination *AgentCoordinationPage    `json:"agent_coordination,omitempty"`
	AgentCreation     *AgentCreation            `json:"agent_creation,omitempty"`
	AgentOwnProfile   *AgentOwnProfile          `json:"agent_own_profile,omitempty"`
	AgentReady        *AgentReadyPage           `json:"agent_ready,omitempty"`
	AgentClaim        *AgentClaim               `json:"agent_claim,omitempty"`
	LocalPlans        *LocalPlanResult          `json:"local_plans,omitempty"`
	LocalChat         *localchatv1.Answer       `json:"local_chat,omitempty"`
	LocalDiscussion   *localdiscussionv1.Answer `json:"local_discussion,omitempty"`
	Error             *Error                    `json:"error,omitempty"`
}

// FileTranscript is the local Work core's answer for one file. Only a new holder gets a lease.
type FileTranscript struct {
	State       string `json:"state"`
	Lease       string `json:"lease,omitempty"`
	Text        string `json:"text,omitempty"`
	Language    string `json:"language,omitempty"`
	Model       string `json:"model,omitempty"`
	ProcessedMs int    `json:"processed_ms,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// Receipt is the stored answer to one command: whether it applied, its refusal code, the journal range it
// wrote, and whether this answer replays an earlier delivery.
type Receipt struct {
	CommandID string `json:"command_id"`
	Applied   bool   `json:"applied"`
	Refusal   string `json:"refusal,omitempty"`
	FirstSeq  int64  `json:"first_seq,omitempty"`
	LastSeq   int64  `json:"last_seq,omitempty"`
	At        string `json:"at"`
	Replayed  bool   `json:"replayed"`
}

// Error is a failed call. Code is stable and Message is a fixed sentence that never names a path, a key
// or stored content.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// MessageBody is the text of one kept message, as the message operation returns it.
type MessageBody struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// MessagePage is one page of the kept messages of a work, as the messages operation returns it. NextAfter is
// the cursor of the next page and is empty on the last page.
type MessagePage struct {
	Messages  []Message `json:"messages"`
	NextAfter string    `json:"next_after,omitempty"`
}

// ItemBody is the goal text of one item, as the item operation returns it.
type ItemBody struct {
	ID   string `json:"id"`
	Goal string `json:"goal"`
}

// QuestionBody is the text of one question, as the question operation returns it.
type QuestionBody struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// ResultBody is the text and the evidence of one result, as the result operation returns it.
type ResultBody struct {
	ExecutionRequestID string   `json:"execution_request_id"`
	Text               string   `json:"text"`
	Evidence           []string `json:"evidence,omitempty"`
}

// WorkConfig is the configuration of one work as the register operation and the register file carry it.
// ID names the work; the register operation takes it from work_id, so a payload id must be empty or equal
// to that work_id. Every id field of the configuration is bounded by MaxIDBytes.
type WorkConfig struct {
	ID                string        `json:"id"`
	OwnerID           string        `json:"owner_id"`
	Participants      []Participant `json:"participants"`
	RepresentativeID  string        `json:"representative_id,omitempty"`
	ConfigRevision    string        `json:"config_revision,omitempty"`
	LocalOnly         bool          `json:"local_only,omitempty"`
	LocalCooperatorID string        `json:"local_cooperator_id,omitempty"`
	LocalRoles        []LocalRole   `json:"local_roles,omitempty"`
	Limits            Limits        `json:"limits"`
}

// Participant is one member of a work and the agent definition it runs.
type Participant struct {
	ID          string   `json:"id"`
	AgentID     string   `json:"agent_id,omitempty"`
	Roles       []string `json:"roles,omitempty"`
	DefaultRole string   `json:"default_role,omitempty"`
}

// LocalRole declares a role and an optional independent reviewing role for a local Work.
type LocalRole struct {
	Key      string `json:"key"`
	ReviewBy string `json:"review_by,omitempty"`
}

// Limits holds the bounds of a work: the attempts one participant runs at once and the attempts one item
// may use.
type Limits struct {
	MaxParallelPerParticipant int `json:"max_parallel_per_participant"`
	MaxAttempts               int `json:"max_attempts"`
	MaxReviewRounds           int `json:"max_review_rounds,omitempty"`
}

// Counts holds the number of items, attempts, questions and kept messages of a work, whatever the page holds.
type Counts struct {
	Items     int `json:"items"`
	Attempts  int `json:"attempts"`
	Questions int `json:"questions"`
	Messages  int `json:"messages"`
}

// State is one page of the view of a work that the load operation returns: its configuration, its counts, the
// items of the page with the attempts and questions of those items, the cursor of the next page, the sequence
// number of its next journal event and the projection of the work on this computer. The projection is text-free:
// it holds no message text, no item goal, no question text and no result text or evidence. Each of them is replaced
// by its length in bytes, or read by its own operation (message, item, question, result). The size of a page is
// bounded as the doc comment of package workapi, file pages.go, computes it.
type State struct {
	Work       WorkConfig `json:"work"`
	Counts     Counts     `json:"counts"`
	Items      []Item     `json:"items"`
	Attempts   []Attempt  `json:"attempts"`
	Questions  []Question `json:"questions"`
	NextAfter  string     `json:"next_after,omitempty"`
	NextSeq    int64      `json:"next_seq"`
	Projection Projection `json:"projection"`
}

// Projection is the push position of a work on this computer and its projection state (IMPL-067 B3b). PushedSeq is
// the last sequence Core confirmed for the work, and State is one of the Projection states of this package. Hint is a
// short sentence for the owner's next step, set only for a work bound to another computer.
type Projection struct {
	State     string `json:"state"`
	PushedSeq int64  `json:"pushed_seq"`
	Hint      string `json:"hint,omitempty"`
}

// Message is one accepted human message of a work as the protocol shows it, without its text. TextBytes is
// the length of the text in bytes. ItemID is empty and NeedsClarification is true while the message waits
// for a clarification; the text is read by the message operation.
type Message struct {
	ID                 string `json:"id"`
	AuthorID           string `json:"author_id"`
	AddressedTo        string `json:"addressed_to,omitempty"`
	ReplyToQuestionID  string `json:"reply_to_question_id,omitempty"`
	ItemID             string `json:"item_id,omitempty"`
	Seq                int64  `json:"seq"`
	NeedsClarification bool   `json:"needs_clarification"`
	TextBytes          int    `json:"text_bytes"`
}

// Item is one assignment of a work as the protocol shows it. GoalBytes is the length of the goal in bytes, and
// the goal is read by the item operation. DependsOn lists the newest MaxListedPerItem dependency ids, and
// DependsOnTotal is their full number. Attempts counts the failed attempts of the item, as the domain does;
// AttemptsTotal and QuestionsTotal count all its attempts and questions.
type Item struct {
	ID              string   `json:"id"`
	AuthorID        string   `json:"author_id,omitempty"`
	LeadID          string   `json:"lead_id,omitempty"`
	AssigneeID      string   `json:"assignee_id,omitempty"`
	AddressedTo     string   `json:"addressed_to,omitempty"`
	ParentID        string   `json:"parent_id,omitempty"`
	DependsOn       []string `json:"depends_on,omitempty"`
	DependsOnTotal  int      `json:"depends_on_total"`
	GoalBytes       int      `json:"goal_bytes"`
	SourceMessageID string   `json:"source_message_id,omitempty"`
	HandoverTo      string   `json:"handover_to,omitempty"`
	State           string   `json:"state"`
	WaitReason      string   `json:"wait_reason,omitempty"`
	FailureReason   string   `json:"failure_reason,omitempty"`
	Revision        int64    `json:"revision"`
	AcceptedSeq     int64    `json:"accepted_seq,omitempty"`
	Generation      int64    `json:"generation"`
	Attempts        int      `json:"attempts"`
	AttemptsTotal   int      `json:"attempts_total"`
	QuestionsTotal  int      `json:"questions_total"`
	// Role is the work role the item runs in, ReviewOf names the item a review item reviews, FixOf the item a fix item
	// revises, and WaitDetail details WaitReason, for example capability_missing:<id> (IMPL-067 B4). All are empty for
	// an item of a work without roles.
	Role       string `json:"role,omitempty"`
	ReviewOf   string `json:"review_of,omitempty"`
	FixOf      string `json:"fix_of,omitempty"`
	WaitDetail string `json:"wait_detail,omitempty"`
}

// Attempt is one start of an item as the protocol shows it. The attempts of a state page are the newest
// MaxListedPerItem attempts of each item on the page.
type Attempt struct {
	ID                 string  `json:"id"`
	ItemID             string  `json:"item_id"`
	Generation         int64   `json:"generation"`
	ExecutionRequestID string  `json:"execution_request_id"`
	ParticipantID      string  `json:"participant_id,omitempty"`
	Outcome            string  `json:"outcome,omitempty"`
	Result             *Result `json:"result,omitempty"`
	// TaskSession identifies the same logical session across attempts. It is not a provider session ID.
	TaskSession  string `json:"task_session,omitempty"`
	Continuation string `json:"continuation,omitempty"`
	StartedAtMs  int64  `json:"started_at_ms,omitempty"`
	// ContextTokens is the most recent measured input context, not total billed input.
	ContextTokens int64 `json:"context_tokens,omitempty"`
	OutputTokens  int64 `json:"output_tokens,omitempty"`
}

// Result is the result an attempt delivered, without its text and evidence. TextBytes and EvidenceBytes are
// the lengths in bytes of the text and of all the evidence strings; the result operation reads them.
type Result struct {
	SubmittedBy   string `json:"submitted_by"`
	TextBytes     int    `json:"text_bytes"`
	EvidenceBytes int    `json:"evidence_bytes"`
}

// Question is a question an item asked during an attempt as the protocol shows it. TextBytes is the length
// of the question text in bytes; the text is read by the question operation.
type Question struct {
	ID              string `json:"id"`
	ItemID          string `json:"item_id"`
	AskedBy         string `json:"asked_by,omitempty"`
	TextBytes       int    `json:"text_bytes"`
	AnswerMessageID string `json:"answer_message_id,omitempty"`
}

// HistoryPage is one page of the full history of an item, as the history operation returns it. Kind names the list
// that the page holds, and only that list is set; a list with no entry is absent from the answer. Its entries are in
// stored order and carry no texts. NextAfter is the cursor of the next page and is empty on the last page.
type HistoryPage struct {
	Kind         string     `json:"kind"`
	ItemID       string     `json:"item_id"`
	Attempts     []Attempt  `json:"attempts,omitempty"`
	Questions    []Question `json:"questions,omitempty"`
	Dependencies []string   `json:"dependencies,omitempty"`
	NextAfter    string     `json:"next_after,omitempty"`
}
