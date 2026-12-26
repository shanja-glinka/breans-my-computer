package workbridgev1

import "encoding/json"

// The payload schema of projection events (IMPL-067 B3b). The local core writes these bytes into its journal in the
// transaction of the change and computes the event digest over them; Core reads the same schema. A transition event
// and a baseline_snapshot chunk carry a Payload; baseline_start carries a BaselineStartPayload and baseline_end a
// BaselineEndPayload. Every list of a Payload is present, so one change always encodes the same way.

// PayloadText is one text: its prefix of at most MaxTextBytes bytes cut at a UTF-8 boundary, whether it was cut, and
// the size in bytes and sha256 of the full text, which stays on the computer.
type PayloadText struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	Size      int    `json:"size"`
	SHA256    string `json:"sha256"`
}

// PayloadParticipant is one participant of a registered work.
type PayloadParticipant struct {
	ID      string `json:"id"`
	AgentID string `json:"agentId"`
	// Kind is the kind of a service participant (cooperator, ambient); empty for a member, so a work without service
	// participants encodes as before (IMPL-067 10B).
	Kind string `json:"kind,omitempty"`
}

// PayloadWork is the configuration of a work.
type PayloadWork struct {
	ID                        string               `json:"id"`
	OwnerID                   string               `json:"ownerId"`
	RepresentativeID          string               `json:"representativeId"`
	ConfigRevision            string               `json:"configRevision"`
	MaxParallelPerParticipant int                  `json:"maxParallelPerParticipant"`
	MaxAttempts               int                  `json:"maxAttempts"`
	Participants              []PayloadParticipant `json:"participants"`
}

// PayloadItem is an item with its mutable columns. Goal is set only where the item is created (or in a snapshot),
// because a goal is written once.
type PayloadItem struct {
	ID              string       `json:"id"`
	Position        int          `json:"position"`
	AuthorID        string       `json:"authorId"`
	LeadID          string       `json:"leadId"`
	AssigneeID      string       `json:"assigneeId"`
	AddressedTo     string       `json:"addressedTo"`
	ParentID        string       `json:"parentId"`
	DependsOn       []string     `json:"dependsOn"`
	SourceMessageID string       `json:"sourceMessageId"`
	HandoverTo      string       `json:"handoverTo"`
	State           string       `json:"state"`
	WaitReason      string       `json:"waitReason"`
	FailureReason   string       `json:"failureReason"`
	Revision        int64        `json:"revision"`
	AcceptedSeq     int64        `json:"acceptedSeq"`
	Generation      int64        `json:"generation"`
	Attempts        int          `json:"attempts"`
	Goal            *PayloadText `json:"goal,omitempty"`
	// FromExchange and FromWorkID name the received request of another work the item was made of and that work (IMPL-072 A8, D-148 item 9): its
	// goal holds the words of that work, and Core keeps and shows them only while both works are personal works of the owner. Both are empty for
	// every other item, so it encodes as before.
	FromExchange string `json:"fromExchange,omitempty"`
	FromWorkID   string `json:"fromWorkId,omitempty"`
	// Role is the work role of the item (IMPL-067 B4); empty before B4.
	Role string `json:"role,omitempty"`
	// WaitDetail details WaitReason (e.g. the missing capability, review_exhausted).
	WaitDetail string `json:"waitDetail,omitempty"`
	// Kind is what the item is for (inbox, coordination, observation); empty is a task, so an item of a work without
	// cooperation encodes as before (IMPL-067 10B). RequestMessageID is the request an obligation was accepted from.
	// Continues counts the continue actions the item took. Condition and ReconsiderAtMs are the reason and the time
	// of reconsideration of an item that waits with the wait reason "condition".
	Kind             string `json:"kind,omitempty"`
	RequestMessageID string `json:"requestMessageId,omitempty"`
	Continues        int    `json:"continues,omitempty"`
	Condition        string `json:"condition,omitempty"`
	ReconsiderAtMs   int64  `json:"reconsiderAtMs,omitempty"`
	// ReviewOf names the item a review item reviews and FixOf the item a fix item revises (its ParentID is that item). Both
	// are empty for every other item. ReviewRound is the number of the round of the review loop the item belongs to, counted
	// from 1: the k-th fix item of an item is in round k, and a review item is in round k+1 when the item it reviews is the
	// original (k = 0) or the k-th fix; MaxReviewRounds is the fix rounds the work allows before the loop waits for the
	// owner, as the work's limit stood when the item was written. The round and the limit are present only on an item of a
	// review loop, and all four are absent from the payload of a computer before them (IMPL-069 item 5), so an item without
	// them encodes as before and Core reads the absence as "not reported", never as zero. MaxReviewRounds is a pointer because
	// a limit of 0 is a value (no fix round is allowed) that the member must still carry: nil is absent, a pointer to 0 is
	// reported as 0. ReviewRound is at least 1 wherever it is reported.
	ReviewOf        string `json:"reviewOf,omitempty"`
	FixOf           string `json:"fixOf,omitempty"`
	ReviewRound     int    `json:"reviewRound,omitempty"`
	MaxReviewRounds *int   `json:"maxReviewRounds,omitempty"`
	// QueueRole is the role a task the cooperator posted to a role waits in the queue of, and QueuedAtMs the time the core began
	// to count its wait for a holder (IMPL-070, D-126, work.Item.QueueRole and QueuedAtMs). Both are absent for every item that
	// is not in a queue, and from the payload of a computer before the queue (release 25), so Core reads the absence as "not in
	// a queue", never as an empty role. QueuedAtMs may be absent while QueueRole is set: the command carried no time.
	QueueRole  string `json:"queueRole,omitempty"`
	QueuedAtMs int64  `json:"queuedAtMs,omitempty"`
	// Retryable is the answer of the local core to "may the owner start this failed task again" (retry_item, IMPL-119, work.State.Retryable) at the
	// event that carries the item. It is present only for a failed task, and an event also carries a failed task whose answer alone changed; the one
	// change it does not repeat task by task is the stop of the whole work (work_stopped), after which no task starts again. It is absent from the
	// payload of a computer before it, and Core reads the absence as "no". A Core that predates it ignores it.
	Retryable *bool `json:"retryable,omitempty"`
}

// PayloadResult is the result of an attempt, written once.
type PayloadResult struct {
	ItemID      string        `json:"itemId"`
	AttemptID   string        `json:"attemptId"`
	SubmittedBy string        `json:"submittedBy"`
	Text        PayloadText   `json:"text"`
	Evidence    []PayloadText `json:"evidence"`
	// ToPerson marks an inbox result the representative sent to the Work conversation.
	ToPerson bool `json:"toPerson,omitempty"`
	// ServiceAction is the word of the action of the representative whose one-line service result Text is (IMPL-071 N31); absent
	// for every result in the words of a participant and from the payload of a computer before it, so the payload of before
	// encodes as it did and Core reads the absence as "not a service result", never as a word. A Core that predates the field
	// ignores it: the payload is decoded without refusing unknown fields.
	ServiceAction string `json:"serviceAction,omitempty"`
	// RoutineProjectUpdate marks an optional project review written with routine evidence.
	// Older Core releases ignore the flag and publish the result as usual.
	RoutineProjectUpdate bool `json:"routineProjectUpdate,omitempty"`
	// Files are the files the result attaches, announced once with the text (IMPL-071 P7, stage 5); absent for a result without files
	// and from the payload of a computer before them. Core reads their state from its own record, never from the payload.
	Files []PayloadFile `json:"files,omitempty"`
}

// PayloadFile is one file attached to a result or a question: the id the computer derived, its place among the files of the text and
// the facts of the bytes the computer holds. SourceID is the root file it was attached from by id, empty for a file with its own bytes.
type PayloadFile struct {
	ID          string `json:"id"`
	Ordinal     int    `json:"ordinal"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
	SourceID    string `json:"sourceId,omitempty"`
}

// PayloadAttempt is an attempt with its outcome; Result is set where the result is delivered.
type PayloadAttempt struct {
	ID                 string         `json:"id"`
	ItemID             string         `json:"itemId"`
	Generation         int64          `json:"generation"`
	ExecutionRequestID string         `json:"executionRequestId"`
	ParticipantID      string         `json:"participantId"`
	Outcome            string         `json:"outcome"`
	Result             *PayloadResult `json:"result,omitempty"`
	// StartedAtMs is the time of the command that started the attempt, zero when it carried none.
	StartedAtMs int64 `json:"startedAtMs,omitempty"`
	// StaleConditions marks an attempt whose result was submitted after a condition of its root that its data layer did
	// not show (IMPL-067 10C); absent for every other attempt, so a payload of before encodes as it did.
	StaleConditions bool `json:"staleConditions,omitempty"`
	// FailureReason is the reason a current failure of the attempt reported, a word of the platform bounded as the reason of an
	// item (IMPL-067 10E, S1); absent for every other attempt.
	FailureReason string `json:"failureReason,omitempty"`
	// RefusalCode is the code of the refusal of the domain that made the action of a failed attempt an invalid output (its
	// FailureReason is invalid_action_output), a word of the platform; absent for every other attempt, so a payload of
	// before encodes as it did.
	RefusalCode string `json:"refusalCode,omitempty"`
	// Handoff is what the participant left for the next turn when it ended the attempt (IMPL-072 A4, D-148); absent for an attempt that
	// left none, so a payload of before encodes as it did. A Core that predates the field ignores it: the payload is decoded without
	// refusing unknown fields.
	Handoff *PayloadHandoff `json:"handoff,omitempty"`
	// Continuation is how the turn of the attempt began on the computer: ContinuationResumed or ContinuationReconstructed (IMPL-072 A1);
	// absent while unknown. Core keeps one of the two words and reads any other as unknown.
	Continuation string `json:"continuation,omitempty"`
}

// The words of PayloadAttempt.Continuation; they equal work.ContinuationResumed and work.ContinuationReconstructed.
const (
	// PayloadContinuationResumed: the turn went on in the native session of the task.
	PayloadContinuationResumed = "resumed"
	// PayloadContinuationReconstructed: the turn started from the whole Work data.
	PayloadContinuationReconstructed = "reconstructed"
)

// The bounds of PayloadHandoff; they equal work.MaxHandoffFieldBytes, work.MaxHandoffBytes, work.MaxHandoffSources and
// work.MaxHandoffSourceBytes.
const (
	// MaxPayloadHandoffFieldBytes bounds one text of a handoff.
	MaxPayloadHandoffFieldBytes = 2 << 10
	// MaxPayloadHandoffBytes bounds the texts and the references of a handoff together.
	MaxPayloadHandoffBytes = 6 << 10
	// MaxPayloadHandoffSources bounds the references of a handoff.
	MaxPayloadHandoffSources = 16
	// MaxPayloadHandoffSourceBytes bounds one reference of a handoff.
	MaxPayloadHandoffSourceBytes = 256
)

// PayloadHandoff is the handoff of an attempt as the computer keeps it (work.Handoff): what is done and how it was checked, what remains,
// the next step, what was tried and left, the external effects not confirmed and the references the claims rest on. AtMs is when the
// local core recorded it. Core shows it to the owner as information and never acts on it.
type PayloadHandoff struct {
	Done      string   `json:"done"`
	Remaining string   `json:"remaining,omitempty"`
	Next      string   `json:"next"`
	Rejected  string   `json:"rejected,omitempty"`
	Effects   string   `json:"effects,omitempty"`
	Sources   []string `json:"sources,omitempty"`
	AtMs      int64    `json:"atMs,omitempty"`
}

// PayloadMessage is a message; Text is set where the message is accepted (or in a snapshot).
type PayloadMessage struct {
	ID                 string       `json:"id"`
	AuthorID           string       `json:"authorId"`
	AddressedTo        string       `json:"addressedTo"`
	ReplyToQuestionID  string       `json:"replyToQuestionId"`
	ItemID             string       `json:"itemId"`
	Seq                int64        `json:"seq"`
	NeedsClarification bool         `json:"needsClarification"`
	Text               *PayloadText `json:"text,omitempty"`
}

// PayloadQuestion is a question; Text is set where the question is asked (or in a snapshot).
type PayloadQuestion struct {
	ID              string       `json:"id"`
	ItemID          string       `json:"itemId"`
	AskedBy         string       `json:"askedBy"`
	AnswerMessageID string       `json:"answerMessageId"`
	Text            *PayloadText `json:"text,omitempty"`
	// AddressedTo is the participant the question is for. The question is for the person when AddressedTo is empty or
	// ToPerson is set: ToPerson records that the addressee was the representative when the question was asked, so the
	// answer does not depend on who represents the work later (IMPL-067 10B, K85). Seq is the journal sequence that
	// recorded it.
	AddressedTo string `json:"addressedTo,omitempty"`
	ToPerson    bool   `json:"toPerson,omitempty"`
	Seq         int64  `json:"seq,omitempty"`
	// AskedAtMs is the time of the command that asked an internal question, from which it is overdue after the answer window
	// of the work (IMPL-067 10E, S4); absent for a question for the person and for one asked without a time.
	AskedAtMs int64 `json:"askedAtMs,omitempty"`
	// Options are the answers the question offers the person as buttons (D-131), sent with Text, once. Absent for a question
	// that offers none. A Core that predates them decodes the payload without this field and shows no buttons.
	Options []PayloadOption `json:"options,omitempty"`
	// Sheet is the window the question opens for the person (D-183, spec 09 `4): the checked specification as the computer stored it, a
	// JSON object of at most work.MaxSheetBytes, sent with Text, once. Absent for a question that opens none. A Core that predates it
	// decodes the payload without this field and shows no window.
	Sheet json.RawMessage `json:"sheet,omitempty"`
	// Files are the files the question attaches, announced once with the text (IMPL-071 P7, stage 5); see PayloadResult.Files.
	Files []PayloadFile `json:"files,omitempty"`
	// ServiceAction and ServiceParams are the service code of the question when it is a line of the representative for the owner (the
	// question about an unknown Telegram write, IMPL-084): the word of the line and its named values, sent with Text, once. Absent for
	// every other question. A Core that predates them decodes the payload without these fields and shows Text.
	ServiceAction string                `json:"serviceAction,omitempty"`
	ServiceParams []PayloadServiceParam `json:"serviceParams,omitempty"`
}

// PayloadServiceParam is one named value of a service line: Key is a short lower-case word, Value the text that fills it in.
type PayloadServiceParam struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// PayloadOption is one answer a question offers: Label is the text of the button, Value the full text of the answer.
type PayloadOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// PayloadPeerMessage is a message between participants; Text is set where the message is sent (or in a snapshot).
type PayloadPeerMessage struct {
	ID         string       `json:"id"`
	From       string       `json:"from"`
	To         string       `json:"to"`
	Kind       string       `json:"kind"`
	ItemID     string       `json:"itemId"`
	ReplyTo    string       `json:"replyTo,omitempty"`
	QuestionID string       `json:"questionId,omitempty"`
	Seq        int64        `json:"seq"`
	Text       *PayloadText `json:"text,omitempty"`
	// ServiceAction and ServiceParams are the service code of a line of the representative for the owner (PayloadQuestion.ServiceAction):
	// the receipt of a Telegram write is one. Absent for every other message.
	ServiceAction string                `json:"serviceAction,omitempty"`
	ServiceParams []PayloadServiceParam `json:"serviceParams,omitempty"`
}

// PayloadCondition is a standing condition of a root assignment: the message of a person it cites (the text of that
// message is a message text of its own) and the interpretation of the one who recorded it. Text, the interpretation, is set
// where the condition is recorded (or in a snapshot); it is empty when the recorder gave none.
type PayloadCondition struct {
	ID         string       `json:"id"`
	RootItemID string       `json:"rootItemId"`
	MessageID  string       `json:"messageId"`
	AuthorID   string       `json:"authorId"`
	Seq        int64        `json:"seq"`
	Text       *PayloadText `json:"text,omitempty"`
}

// PayloadSignal is a signal of the work, a fact the local core derived from a transition (IMPL-067 10E, K88, K122): its kind,
// the item it concerns, the sequence of the event it is based on, the participant it is delivered to (empty for a fact for the
// owner only) and a word of the platform or a bounded failure reason. Seq is the sequence of the event that recorded it. A
// signal is written once.
type PayloadSignal struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	ItemID   string `json:"itemId,omitempty"`
	BasisSeq int64  `json:"basisSeq"`
	To       string `json:"to,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Seq      int64  `json:"seq"`
}

// PayloadHold is the hold of the whole work at the limit of the provider: the reason, a word of the platform, the time in
// milliseconds before which no attempt starts, and the sequence of the event that began the hold (IMPL-067 10E, K125).
type PayloadHold struct {
	Reason  string `json:"reason"`
	UntilMs int64  `json:"untilMs"`
	Seq     int64  `json:"seq"`
}

// The words of PayloadProgress.PauseReason: who paused the cooperator.
const (
	// PauseReasonOwner is the pause the owner commanded.
	PauseReasonOwner = "owner"
	// PauseReasonNoProgress is the pause after turns that moved the work on no step.
	PauseReasonNoProgress = "no_progress"
	// PauseReasonReview is the pause of an episode of failures whose review went to the person.
	PauseReasonReview = "review"
)

// PayloadProgress is the progress of the cooperator on its coordination item (IMPL-067 10E, K123): the turns in a row that
// moved nothing, whether the start of the item is paused, the kinds of signals seen since the last turn that moved the work
// and the attempt counted last. OwnerPaused marks the pause the owner commanded (IMPL-069 item 2) and Escalated the pause of
// a review that went to the person. PauseReason says who paused the cooperator, one of the PauseReason words: the local core
// writes it on every progress that is paused, from its own state at that moment, and leaves it out when the cooperator runs.
// A progress without it is from a computer before it: Core takes the mark Escalated without a reason as the review, and a pause
// with neither mark nor reason keeps an empty reason (the reason was not recorded; Core does not infer it from the signals of
// the work). A reason Core does not know is no reason, and the mark does not stand in for it. All three are absent from the
// payload of a work before them.
type PayloadProgress struct {
	Idle        int      `json:"idle,omitempty"`
	Paused      bool     `json:"paused,omitempty"`
	OwnerPaused bool     `json:"ownerPaused,omitempty"`
	Escalated   bool     `json:"escalated,omitempty"`
	PauseReason string   `json:"pauseReason,omitempty"`
	Kinds       []string `json:"kinds,omitempty"`
	LastAttempt string   `json:"lastAttempt,omitempty"`
}

// PayloadStatus is the status of a work as its cooperator last published it (IMPL-067 10F, K92): the text, the sequence of the
// journal event the status is based on, the participant that published it, the time of the publication in milliseconds and the
// version of the status, which counts its publications.
type PayloadStatus struct {
	Text     string `json:"text,omitempty"`
	BasisSeq int64  `json:"basisSeq,omitempty"`
	AuthorID string `json:"authorId,omitempty"`
	AtMs     int64  `json:"atMs,omitempty"`
	Version  int64  `json:"version,omitempty"`
}

// Resource states, block words and operation outcomes of PayloadResource are the words of the domain (work.ResourceState and work.Block*).

// PayloadResource is the copy of the project of a work (IMPL-071, D-143) as the local core publishes it: the state, the generation,
// the branch and the base commit, the block of the folder with its reason and the last operation. No path and no directory is in it.
type PayloadResource struct {
	Kind        string `json:"kind"`
	Generation  int64  `json:"generation"`
	State       string `json:"state"`
	Branch      string `json:"branch,omitempty"`
	BaseCommit  string `json:"baseCommit,omitempty"`
	Blocked     string `json:"blocked,omitempty"`
	OpID        string `json:"opId,omitempty"`
	OpKind      string `json:"opKind,omitempty"`
	OpOutcome   string `json:"opOutcome,omitempty"`
	OpReason    string `json:"opReason,omitempty"`
	AutoRelease bool   `json:"autoRelease,omitempty"`
	// Result is what the copy holds for the owner (D-224); absent while it holds nothing. A Core that predates it ignores the field.
	Result *PayloadWorkResult `json:"result,omitempty"`
}

// PayloadWorkResult is the result of a work as git on its computer has it (D-224 item 5, work.BoxResult): the state and the reason are words of the
// domain, Version names exactly this result in a command, Folder is the name of the folder of the owner, never its path, and Paths are the files
// Reason speaks of, inside the project.
type PayloadWorkResult struct {
	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"`
	Version   string   `json:"version,omitempty"`
	Folder    string   `json:"folder,omitempty"`
	Paths     []string `json:"paths,omitempty"`
	Files     int      `json:"files,omitempty"`
	Added     int      `json:"added,omitempty"`
	Removed   int      `json:"removed,omitempty"`
	CanApply  bool     `json:"canApply,omitempty"`
	CanReturn bool     `json:"canReturn,omitempty"`
	Page      bool     `json:"page,omitempty"`
	Shot      bool     `json:"shot,omitempty"`
}

// Bounds of PayloadWorkResult.
const (
	MaxWorkResultPaths     = 20
	MaxWorkResultPathBytes = 512
)

// PayloadDecision is an ordinary decision or a project condition in the owner's journal (D-147, D-248).
// Project conditions include a short excerpt of the source and remain visible when the owner removes them.
type PayloadDecision struct {
	ID          string `json:"id"`
	Text        string `json:"text"`
	AtMs        int64  `json:"atMs,omitempty"`
	Inherited   bool   `json:"inherited,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Key         string `json:"key,omitempty"`
	Basis       string `json:"basis,omitempty"`
	Quote       string `json:"quote,omitempty"`
	SourceTitle string `json:"sourceTitle,omitempty"`
	Removed     bool   `json:"removed,omitempty"`
}

// PayloadDecisions is the whole list of the active entries of the journal: a payload that carries it replaces what the projection holds, so a
// list that has become empty is a non-nil value with no entries.
type PayloadDecisions struct {
	Entries []PayloadDecision `json:"entries"`
}

// MaxPayloadDecisions bounds the journal snapshot to 40 ordinary decisions and 12 project conditions.
const MaxPayloadDecisions = 52

// MaxPayloadDecisionBytes bounds the text of one entry of PayloadDecisions; it equals work.MaxDecisionBytes.
const MaxPayloadDecisionBytes = 400

// Payload is the payload of a transition event (every entity the transition changed, and the work when its
// configuration was registered) and of a baseline_snapshot chunk (Work unset).
type Payload struct {
	// ProjectPortfolio is present when the typed D-212 project ledger summary changes or a baseline includes it.
	ProjectPortfolio *PayloadProjectPortfolio `json:"projectPortfolio,omitempty"`
	Work             *PayloadWork             `json:"work,omitempty"`
	Items            []PayloadItem            `json:"items"`
	Attempts         []PayloadAttempt         `json:"attempts"`
	Messages         []PayloadMessage         `json:"messages"`
	Questions        []PayloadQuestion        `json:"questions"`
	// PeerMessages are the messages between participants the transition sent; present only in a work whose Core
	// announced cooperation, so every other payload encodes as before (IMPL-067 10B).
	PeerMessages []PayloadPeerMessage `json:"peerMessages,omitempty"`
	// Conditions are the standing conditions the transition recorded; present only where one was recorded (IMPL-067 10C).
	Conditions []PayloadCondition `json:"conditions,omitempty"`
	// Signals are the signals the transition recorded, in order; at most MaxPayloadListEntries, and present only where one was
	// recorded, so every other payload encodes as before (IMPL-067 10E).
	Signals []PayloadSignal `json:"signals,omitempty"`
	// Hold is the hold of the whole work when the transition began it or moved its time; HoldEnded marks the transition that
	// ended it. Progress is the progress of the cooperator when the transition changed it. All three are absent otherwise
	// (IMPL-067 10E).
	Hold      *PayloadHold     `json:"hold,omitempty"`
	HoldEnded bool             `json:"holdEnded,omitempty"`
	Progress  *PayloadProgress `json:"progress,omitempty"`
	// Status is the last published status of the work, in a baseline_snapshot chunk, and in a transition event only when the
	// transition published or changed it (IMPL-067 10F); absent otherwise.
	Status *PayloadStatus `json:"status,omitempty"`
	// Resource is the copy of the work, in a baseline_snapshot chunk and in a transition event that changed it (IMPL-071, D-143);
	// absent otherwise.
	Resource *PayloadResource `json:"resource,omitempty"`
	// Decisions is the active journal of the decisions of the work, in a baseline_snapshot chunk when the work has entries and in a transition event
	// that changed it (IMPL-071, D-147); absent otherwise.
	Decisions *PayloadDecisions `json:"decisions,omitempty"`
	// Exchanges are the exchanges with other works the transition recorded or moved, in a baseline_snapshot chunk the ones the work holds (IMPL-072
	// A8, D-148); absent otherwise, so every other payload encodes as before and a Core that predates them ignores them.
	Exchanges []PayloadExchange `json:"exchanges,omitempty"`
}

// PayloadExchange is one exchange of a work with another work of its owner (IMPL-072 A8): Out is true in the work that sent it; PeerWorkID is the other
// work, SourceItemID the task of the sending work it comes from, AuthorID the participant of the sending work that sent it, ReplyTo the exchange it
// answers, ItemID the task a received request became; State is its step (sent, delivered, received, shown, accepted, result_sent, result_accepted,
// refused) and Reason the reason of a refusal. Text is set where the exchange is recorded (or in a snapshot): a later payload moves only its state.
// SourceTitle is the first line of the assignment of the source task as the sending work had it; like Text it travels only where the computer
// exports the words of the exchange. The state (and a Reason that is an ExchangeReasonCode) is no words of a cooperator and travels always; Core keeps
// the words — Text, SourceTitle and a Reason that is no code — only when the conversation of the work has no person but the owner now
// (D-148 item 9).
type PayloadExchange struct {
	ID           string       `json:"id"`
	Out          bool         `json:"out"`
	PeerWorkID   string       `json:"peerWorkId"`
	Kind         string       `json:"kind"`
	SourceItemID string       `json:"sourceItemId,omitempty"`
	AuthorID     string       `json:"authorId"`
	ReplyTo      string       `json:"replyTo,omitempty"`
	ItemID       string       `json:"itemId,omitempty"`
	State        string       `json:"state"`
	Reason       string       `json:"reason,omitempty"`
	Seq          int64        `json:"seq"`
	Text         *PayloadText `json:"text,omitempty"`
	SourceTitle  string       `json:"sourceTitle,omitempty"`
}

// MaxExchangeSourceTitleBytes bounds PayloadExchange.SourceTitle.
const MaxExchangeSourceTitleBytes = 512

// ExchangeReasonCode reports whether reason is empty or one of the closed list of the codes of the delivery an exchange is refused with (IMPL-072
// A8): work_not_here, work_not_accepting, work_not_personal, access_unconfirmed and the refusal code exchange_invalid of the receiving work. Any
// other reason is the words of a cooperator.
func ExchangeReasonCode(reason string) bool {
	switch reason {
	case "", "work_not_here", "work_not_accepting", "work_not_personal", "access_unconfirmed", "exchange_invalid":
		return true
	}
	return false
}

// BaselineStartPayload is the payload of baseline_start: the work's configuration and the journal position the
// snapshot reflects.
type BaselineStartPayload struct {
	Work       PayloadWork `json:"work"`
	ThroughSeq int64       `json:"throughSeq"`
}

// BaselineEndPayload is the payload of baseline_end: how many snapshot events the baseline holds.
type BaselineEndPayload struct {
	SnapshotEvents int `json:"snapshotEvents"`
}
