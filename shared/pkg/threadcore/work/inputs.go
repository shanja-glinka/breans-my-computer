package work

import (
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// RegisterWorkInput is the command that registers the configuration of a work.
type RegisterWorkInput struct {
	CommandRef string
	Origin     threadcore.Origin
	Work       Work
}

// ReconfigureInput is the command that replaces the configuration of a registered work with a new revision
// of its assembly; Work carries the whole new configuration.
type ReconfigureInput struct {
	CommandRef string
	Origin     threadcore.Origin
	Work       Work
}

// HoldAttemptInput is the command that records why the executor holds the open attempt without starting it.
// Detail is the reason as a word of the platform; an empty Detail releases the hold.
type HoldAttemptInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Detail             string
}

// AcceptMessageInput is the command that accepts one human message. ItemID names
// the new item and is used only when no reply link is given. ReplyToQuestionID
// continues the item of that question instead of creating an item. Role selects the role
// of the new item among the roles of its participant; without it the item takes the default
// role of the participant.
type AcceptMessageInput struct {
	CommandRef        string
	Origin            threadcore.Origin
	ItemID            string
	MessageID         string
	AuthorID          string
	Text              string
	AddressedTo       string
	ReplyToQuestionID string
	Role              string `json:",omitempty"`
	// CoordinateOwnerFollowup is derived from the signed conversation ingress.
	// It is outside the stored command fingerprint and cannot be set by local clients.
	CoordinateOwnerFollowup bool `json:"-"`
	// Files are the files the message carries (IMPL-071 P7); they are kept pending until the computer settles them. A message of
	// files alone has an empty Text.
	Files []MessageFileFacts `json:",omitempty"`
	// Reply is the context of the message the person replied to (IMPL-071 P8, D-145), kept with the message as it was given. ReplyFiles
	// are the files of the replied message the computer is to fetch (the reply resources); they are numbered apart from Files and
	// kept pending like them, and belong to the message in the sense that the data layer lists them beside it.
	Reply      *ReplyContext      `json:",omitempty"`
	ReplyFiles []MessageFileFacts `json:",omitempty"`
	// ReplyResultTextID identifies the exact published result linked to the reply, when verified by the host.
	ReplyResultTextID string `json:"-"`
}

// AssignInput is the command that names the one current executor of an item,
// applied only when ExpectedRevision still matches the item. Role selects the role of the
// item among the roles of the assignee; without it the item keeps its role when the assignee
// holds it and takes the assignee's default role otherwise. ActorID is who assigns: the owner of
// the work, or the cooperator for an item below one of its own (K99, K102); anyone else is refused.
type AssignInput struct {
	CommandRef       string
	Origin           threadcore.Origin
	ItemID           string
	AssigneeID       string
	ExpectedRevision int64
	Role             string `json:",omitempty"`
	ActorID          string `json:",omitempty"`
}

// RetaskInput is the command that rewrites the goal of a task that has not started (Retask).
type RetaskInput struct {
	CommandRef       string
	Origin           threadcore.Origin
	ItemID           string
	Goal             string
	ExpectedRevision int64
	ActorID          string
	// ExecutionRequestID is set when the cooperator retasks during a turn.
	// An owner retask changes the goal without completing an exchange.
	ExecutionRequestID string `json:",omitempty"`
}

// AttemptSlot is an identity the caller reserves for one attempt before Schedule
// runs. The caller generates both values, so Schedule itself generates nothing.
type AttemptSlot struct {
	AttemptID          string
	ExecutionRequestID string
}

// ScheduleInput is the command that starts attempts for ready items. An empty
// ParticipantID schedules every participant in the order of the work, and each
// started attempt consumes the next slot of Attempts. NowMs is the time of the command in
// milliseconds; it stamps the attempts and drives the inbox limit, and zero means the command
// carries no time, so no limit by time is checked (K114).
type ScheduleInput struct {
	CommandRef    string
	Origin        threadcore.Origin
	ParticipantID string
	Attempts      []AttemptSlot
	NowMs         int64 `json:",omitempty"`
	// Events are the events of the journal the host read for the observations that may start (ObservationReads), at most a
	// page of each, in any order (IMPL-067 F-024). They are what an observation of the changes in a range shows the ambient;
	// an event outside the range of an observation is not shown to it, and a range whose events are missing is shown as not
	// received, so nothing of it counts as studied. They are not part of the command it repeats.
	Events []ObservedEvent `json:"-"`
	// RepoDocs are the instruction files of the repository in the work folder as the host read them for this schedule
	// (IMPL-070, D-127), at most MaxRepoDocs. The attempts this command starts are shown them as data. Like Events they
	// are not part of the command it repeats: a repeated command is answered from its receipt.
	RepoDocs []RepoDoc `json:"-"`
	// RoleTools are the notes about the tools written for the roles of the work as the host knows them at this schedule
	// (IMPL-070, D-129): one note for a role, with the tools of that role and whether the owner allowed each on this
	// computer. An attempt this command starts is shown the note of its own role as data. Like RepoDocs they are not part
	// of the command it repeats.
	RoleTools []RoleToolsNote `json:"-"`
	// Interrupted is the computer's notes about specific previous attempts.
	Interrupted []InterruptedNote `json:"-"`
	// EndedRuns lists the execution requests whose previous writer the computer proved ended.
	EndedRuns []string `json:"-"`
	// Team is what the host knows of the team and its project beside the ids. Like RepoDocs it is not part of the command it repeats.
	Team TeamFacts `json:"-"`
	// ProjectConditions are the current conditions from the owner's personal Works in this repository.
	ProjectConditions []ProjectCondition `json:"-"`
	// Held are the ready items the local assistant lane claimed for its own start (IMPL-083 phase 4 L4W): the general schedule passes
	// them over, so only the route of the lane starts them, and a claim the lane releases makes them ordinary ready items again.
	// The host reads them in the transaction of the schedule. They are not part of the command it repeats.
	Held []string `json:"-"`
	// ProjectPeerPaths are the occupied paths of other isolated Works in the same local Git repository.
	// The host reads them in the schedule transaction. They never enter a prompt, event or receipt.
	ProjectPeerPaths []string `json:"-"`
	// DeliveryReviewItem and DeliveryReview are the host's read of the pinned monitor before scheduling a delivery notice.
	DeliveryReviewItem      string                `json:"-"`
	DeliveryReview          *ProjectDeliveryCheck `json:"-"`
	DeliveryReviewWatermark string                `json:"-"`
}

// TeamFacts are the words the team uses for itself and its project (D-224): the names of the participants by id, as the assembly of the work brought
// them, and the name of the folder of the owner, never its path. A participant without a name keeps its id.
type TeamFacts struct {
	Names  map[string]string
	Folder string
	// Stack describes the project folder for this scheduled turn.
	Stack *ProjectStack
	// Runs lists facts from the computer; nil means its journal was unavailable.
	Runs []RunFact
	// ProjectConditions are the current conditions the scheduling transaction allowed this turn to read.
	ProjectConditions []ProjectCondition
}

// RoleToolsNote is what the host tells the attempts of one role about the tools of that role: a text the host wrote from
// its own store (names, purposes, arguments, the state of the owner's allowance). The core frames it; it grants nothing:
// a tool runs only through the host, which checks the allowance at every call.
type RoleToolsNote struct {
	Role string
	Text string
}

// InterruptedNote is a bounded, local description of a specific previous execution, delivered as data.
type InterruptedNote struct {
	ExecutionRequestID string
	Text               string
}

// MaxRepoDocs bounds the instruction files of the repository one schedule carries; the files after it are not shown.
const MaxRepoDocs = 4

// RepoDoc is one instruction file of the repository in the work folder (IMPL-070, D-127): its path inside the folder, the
// text the host read and the size of the whole file, which is larger than the text when the host read only its start. The
// host reads it; the core frames every byte of it, so a heading or an instruction inside the file stays quoted data.
type RepoDoc struct {
	Path string
	Text string
	Size int64
}

// ObservedEvent is one event of the journal of the work as the ambient is shown it: its sequence, kind, item, origin and
// the time the host stored it. The host reads it from its journal; the core frames every value of it.
type ObservedEvent struct {
	Seq    int64
	Kind   EventKind
	ItemID string
	Origin threadcore.Origin
	At     string
}

// RecordResultInput is the command that reports the result of the attempt that
// the execution request identifies. ReviewItemID names the review item that the result
// creates when the role of its item has a reviewer; it is required then and unused
// otherwise.
type RecordResultInput struct {
	// MergeCheck is the computer's observation of the pinned merge and its remaining conflicts.
	MergeCheck         *ProjectMergeCheck `json:"-"`
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Text               string
	Evidence           []string
	ReviewItemID       string `json:",omitempty"`
	// PlainText marks the report as the unstructured text of the run. A run that was sent with the action
	// schema (Snapshot.Schema) never submits plain text: its invalid output fails the attempt instead (B4 N1).
	PlainText bool `json:",omitempty"`
	// ServiceAction is the word of the action of the representative whose service line Text is (Result.ServiceAction); empty for
	// a text in the words of a participant. The result keeps it as it is; a replay of the same text with another word changes
	// nothing.
	ServiceAction string `json:",omitempty"`
	// ToPerson asks to publish the representative's inbox result in the conversation.
	ToPerson bool `json:",omitempty"`
	// Delivery is supplied only by the host after checking the exact integrated version.
	Delivery                *ProjectDeliveryProof `json:"-"`
	ProjectVersion          *ProjectVersionCheck  `json:"-"`
	DeliveryReviewBasis     *ProjectDeliveryBasis `json:"-"`
	DeliveryReviewWatermark string                `json:"-"`
}

// FailAttemptInput is the command that reports an attempt which ended without a
// result. Outcome is OutcomeFailed for a known failure, which an executor also reports
// when it cancels an attempt without a stop, or OutcomeUnknownEffect when an external
// effect may have happened. Reason is the failure reason the item keeps; a current
// failure requires it, and a stale report is kept as history without it. Raw is the raw
// output of a run that failed as an invalid action; the attempt keeps it, cut to
// MaxRawOutputBytes, as history. RefusalCode is the code of the refusal of the domain
// that made the action of the run invalid (RefusalCode of the error); it goes only with
// the reason ReasonInvalidActionOutput and a failed outcome, it is one of the codes of
// this package, and the current attempt keeps it, so the next turn shows the model why
// its action was refused (Attempt.RefusalCode).
type FailAttemptInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Outcome            AttemptOutcome
	Reason             string
	Raw                string    `json:",omitempty"`
	RefusalCode        string    `json:",omitempty"`
	Evidence           *Evidence `json:"-"`
}

// AskInput is the command by which the executor of the current attempt asks a question. AddressedTo is the
// participant of this work the question is for; empty or the representative is a question for the person. A question
// to another participant is internal: it needs InboxItemID, the id of the inbox item it opens for the addressee when the
// addressee has none (NeedsInbox says when), and it is unused otherwise.
type AskInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	QuestionID         string
	Text               string
	AddressedTo        string `json:",omitempty"`
	InboxItemID        string `json:",omitempty"`
	// ViaCoordinator asks the representative to deliver this question to the owner.
	ViaCoordinator bool `json:",omitempty"`
	// NowMs is the time of the command, zero when it carries none; an internal question keeps it as AskedAtMs, from which
	// it is overdue after Limits.AnswerWindowMs (S4).
	NowMs int64 `json:",omitempty"`
	// Options are the answers offered to the person (Question.Options): at most MaxQuestionOptions, each with a label
	// of at most MaxOptionLabelRunes runes and a value of at most MaxOptionValueBytes bytes, labels distinct. Only a
	// question for the person offers them.
	Options []QuestionOption `json:",omitempty"`
	// Sheet is the window offered to the person (Question.Sheet): one JSON object of at most MaxSheetBytes, the checked specification
	// the runtime of the asker wrote. Only a question for the person opens one, and not together with Options.
	Sheet string `json:",omitempty"`
}

// AnswerInput is the command that links an answer message to an open question. The
// answer is a human message as well: AuthorID and Text keep it as its author wrote it.
type AnswerInput struct {
	CommandRef      string
	Origin          threadcore.Origin
	QuestionID      string
	AnswerMessageID string
	AuthorID        string
	Text            string
	// SourceSheetID is a Core-verified owner form answer. Empty means there is no recorded form provenance.
	SourceSheetID string `json:",omitempty"`
}

// ClarifyInput is the command by which the owner settles a kept message that needs a
// clarification. Exactly one of ReplyToQuestionID and AddressedTo is named: the first
// continues the item of that question, the second starts a new item under ItemID for
// that participant with the role Role, or the default role of the participant when it is empty.
type ClarifyInput struct {
	CommandRef        string
	Origin            threadcore.Origin
	ActorID           string
	MessageID         string
	ReplyToQuestionID string
	AddressedTo       string
	ItemID            string
	Role              string `json:",omitempty"`
}

// DelegateInput is the command by which the executor of the current attempt hands
// a part of its item to another participant as the child item ChildItemID. Role selects the
// role of the child among the roles of its target.
type DelegateInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	ChildItemID        string
	TargetID           string
	Goal               string
	Role               string `json:",omitempty"`
}

// DelegatePart is one child item of a delegation: its identifier, its target, its goal and the role it
// takes among the roles of the target.
type DelegatePart struct {
	ChildItemID string
	TargetID    string
	Goal        string
	Role        string
	// After names the parts this part follows (IMPL-070, D-126): child item ids of parts listed before it in the same
	// command, or existing task children of the same item (IMPL-071, F8). Only a part posted to a role may follow others. The
	// core hands it out when every part it follows has passed: its result is submitted and no review of it is open, or it is
	// done. At most MaxAfter of them.
	After []string `json:",omitempty"`
}

// MaxAfter bounds the parts one part follows, counted over the parts of the command and the existing tasks together. It is 16
// (IMPL-071, D-130).
const MaxAfter = 16

// DelegatePartsInput is the command by which the executor of the current attempt hands several parts
// of its item to other participants at once, at most MaxDelegatedParts of them (16, IMPL-071, D-130).
type DelegatePartsInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Parts              []DelegatePart
	// Understanding records how the representative understood the assignment at its first delegation.
	Understanding *Understanding `json:",omitempty"`
	// Decision records the engineering choices before the first delegation to a writing role.
	Decision *CooperatorDecision `json:",omitempty"`
	// ProjectMemory is the live, owner-scoped project journal read by the host in this transition.
	ProjectMemory ProjectMemoryInput `json:"-"`
}

// ReviewVerdictInput is the command by which the executor of the current attempt of a review item delivers
// its verdict: VerdictApproved, or VerdictChangesRequested with Remarks. FixItemID names the fix item that a
// request for changes creates.
type ReviewVerdictInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Verdict            string
	Remarks            string
	FixItemID          string
	// ProjectMemory is the live, owner-scoped project journal read by the host in this transition.
	ProjectMemory ProjectMemoryInput `json:"-"`
	// Runs are trusted computer journal entries, outside the repeated command's fingerprint.
	Runs []RunFact `json:"-"`
}

// ProposeHandoverInput is the command by which the current lead proposes a new lead. When ExecutionRequestID
// names an attempt, the command is an agent action: the attempt must be current, the actor is its participant (ActorID
// stays empty or names that participant), and an empty ItemID means the item of the attempt (B4 B5). The attempt
// itself is not ended by the proposal.
type ProposeHandoverInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ItemID             string
	ActorID            string
	RecipientID        string
	ExecutionRequestID string `json:",omitempty"`
}

// AcceptHandoverInput is the command by which the proposed recipient accepts a lead change. ExecutionRequestID
// makes it an agent action in the same way as for ProposeHandoverInput; ItemID then names the item whose lead changes.
type AcceptHandoverInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ItemID             string
	ActorID            string
	ExecutionRequestID string `json:",omitempty"`
}

// AcceptResultInput is the command by which the owner accepts a submitted result.
type AcceptResultInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ItemID     string
	ActorID    string
	// ProjectMemory is the live, owner-scoped project journal read by the host in this transition.
	ProjectMemory ProjectMemoryInput `json:"-"`
}

// MoreReviewInput is the command by which the owner gives a task whose review rounds are used up one more round of fixes
// (IMPL-070): FixItemID is the id of the fix item the round creates.
type MoreReviewInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ItemID     string
	FixItemID  string
	ActorID    string
}

// StopInput is the command by which an actor stops an item; only the owner of the work may stop.
type StopInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ItemID     string
	ActorID    string
}

// StopAttemptOfStoppedWorkInput is the command by which the delivery of the outbox stops, in a stopped work, the running item of the attempt of
// ExecutionRequestID instead of starting its turn ([State.StopAttemptOfStoppedWork]).
type StopAttemptOfStoppedWorkInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
}

// ReconcileInput is the command by which the owner records the finding about an
// attempt whose external effect is unknown. Text and Evidence are used only by
// FindingHappened. A happened finding without a result confirms the external action.
// Reason is required by FindingFailed, and FindingNotHappened keeps the recorded reason when Reason is empty.
type ReconcileInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ItemID             string
	ExecutionRequestID string
	ActorID            string
	Finding            ReconcileFinding
	Text               string
	Evidence           []string
	Reason             string
	// ReviewItemID names the review item that a happened finding creates when the role of the item has a reviewer
	// (see State.NeedsReview); it is unused otherwise.
	ReviewItemID string `json:",omitempty"`
	// RunEvidence is the computer's independent proof about the old execution.
	RunEvidence *Evidence `json:"-"`
}

// ConfirmStoppedInput is the command by which the executor confirms that the attempt
// of a stopping item was cancelled.
type ConfirmStoppedInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
}

// OutMessage is one message of a turn to a participant. ID is the identifier the caller derives from the command
// reference, so a repeated report names the same message. ReplyTo is the peer message it replies to. QuestionID names
// the internal question an answer answers; an answer needs it and a note and a request take none. InboxItemID is the id
// of the inbox item a request opens for its recipient when the recipient has none, unused otherwise.
type OutMessage struct {
	ID          string
	To          string
	Kind        PeerMessageKind
	Text        string
	ReplyTo     string `json:",omitempty"`
	QuestionID  string `json:",omitempty"`
	InboxItemID string `json:",omitempty"`
}

// SendMessagesInput is the command by which the executor of the current attempt sends one to MaxMessagesPerTurn
// messages to participants of the work. The attempt does not end, so the caller applies it in the same
// transaction as the action of the turn, before that action: the messages and the action are one receipt (K82).
type SendMessagesInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Messages           []OutMessage
}

// AnswerQuestionInput is the command by which the executor of the current attempt answers an internal question
// addressed to it. AnswerMessageID is the id of the answer message, derived from the command reference. The attempt
// does not end. Repeating the same answer changes nothing.
type AnswerQuestionInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	QuestionID         string
	AnswerMessageID    string
	Text               string
}

// AcceptRequestInput is the command by which the executor of the current attempt accepts a request addressed to it.
// ItemID is the id of the obligation, the task it creates for the participant; it is derived from the command
// reference. The attempt does not end. Repeating the same acceptance changes nothing.
type AcceptRequestInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	RequestMessageID   string
	ItemID             string
}

// ContinueInput is the command by which the executor of the current attempt ends it with the continue action: the item
// stays ready for the next attempt and nothing is submitted.
type ContinueInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
}

// WaitForInput is the command by which the executor of the current attempt ends it with the wait action: the item waits
// for Condition and the work looks at it again at ReconsiderAtMs. NowMs is the time of the command and is required (zero or
// negative is ErrInvalid): the reconsideration is held within the limits of the work from NowMs, and a missing one is
// the furthest, so a wait always has a time to be looked at again (K114, INV-11).
type WaitForInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Condition          string
	ReconsiderAtMs     int64
	NowMs              int64 `json:",omitempty"`
}

// TickInput is the command that reconsiders the waits whose time came: an item that waits with WaitCondition and has
// ReconsiderAtMs not after NowMs becomes ready. NowMs is required.
type TickInput struct {
	CommandRef string
	Origin     threadcore.Origin
	NowMs      int64
	Delivery   *ProjectDeliveryCheck `json:",omitempty"`
}

// AcceptPartInput is the command by which the author of an internal part closes it (D-118). ActorID is the author;
// when ExecutionRequestID names an attempt, the command is an agent action and the actor is its participant.
type AcceptPartInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ItemID             string
	ActorID            string
	ExecutionRequestID string `json:",omitempty"`
	// ProjectMemory is the live, owner-scoped project journal read by the host in this transition.
	ProjectMemory ProjectMemoryInput `json:"-"`
}

// RecordConditionInput is the command that records a standing condition (W06). RootItemID is the root assignment it is
// bound to and MessageID the accepted message of a person it cites; Interpretation is the reading of the recorder, shown
// apart from the original and possibly empty. ConditionID is derived from the command reference by the caller, so a
// repeated command names the same condition. The recorder is the owner (ActorID) or the representative: when
// ExecutionRequestID names an attempt, the command is an agent action, the attempt must be current and the recorder is
// its participant (ActorID stays empty or names that participant).
type RecordConditionInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ConditionID        string
	RootItemID         string
	MessageID          string
	Interpretation     string
	ActorID            string `json:",omitempty"`
	ExecutionRequestID string `json:",omitempty"`
}

// HoldWorkInput is the command that holds back the whole work (K125): the queue answered an execute request with
// limits_exhausted:<t>, so no attempt starts before UntilMs, the time t. ExecutionRequestID names the attempt the answer
// was for, which stays open and is held with the detail WorkHoldLimits; it may be empty. NowMs is the time of the command
// and is required. An UntilMs that is not after NowMs gives the deferral of the limits (Limits.ProviderDeferralMs).
type HoldWorkInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string `json:",omitempty"`
	UntilMs            int64
	NowMs              int64
}

// SettleInput is the envelope of Settle, the step that follows every transition of a work: the reference and the origin
// of the command the transition belongs to, its time (zero when it carries none, so no deadline is judged), and
// server-verified acceptance-page coverage. The latter is normally empty. When present, Current is limited to pages read
// by the attempt that just ended successfully and Prior to pages read in eligible completed attempts of the same
// participant; failed, cancelled, unknown-effect and other-participant receipts must be omitted.
type SettleInput struct {
	// DirectRepresentativeItemID suppresses the automatic cooperator signal for this new owner root.
	DirectRepresentativeItemID string `json:",omitempty"`
	CommandRef                 string
	Origin                     threadcore.Origin
	NowMs                      int64                  `json:",omitempty"`
	AcceptanceCoverage         AcceptancePageCoverage `json:",omitzero"`
}

// StopWorkInput is the command of the owner that stops the whole work (the owner deleted the conversation of the work). ActorID must be the
// owner.
type StopWorkInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ActorID    string
}
