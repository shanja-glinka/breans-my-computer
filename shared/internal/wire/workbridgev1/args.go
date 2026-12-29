package workbridgev1

import (
	"strings"
	"time"
)

// Typed arguments of the site command operations (IMPL-067 B3b, F6/F7; review B3b-machine F1). Core validates them on
// intake and stores their canonical encoding; the local core decodes the same structs from the leased command and
// validates them again. The site never supplies the ids of what an operation creates: they are derived from the
// command id.

// AcceptMessageArgs are the arguments of OpAcceptMessage: a human message that starts an item, or continues the item
// of ReplyToQuestionID.
type AcceptMessageArgs struct {
	Text              string `json:"text"`
	AddressedTo       string `json:"addressedTo,omitempty"`
	ReplyToQuestionID string `json:"replyToQuestionId,omitempty"`
	// AuthorID is the person who wrote a delegated message (D-114). Core fills it from the signed
	// Authority.ActorID only when ActorID differs from OwnerID; it is absent for the owner's own messages, so
	// their command digest does not change. A site request never supplies it. The host records it as the
	// author of the text in the work thread; a host that does not announce CapabilityWorkAuthorV1 is not
	// offered such a command.
	AuthorID string `json:"authorId,omitempty"`
	// Files are the files the message carries (IMPL-071 P7, stage 4): the facts Core registered, in the order of the message. The
	// ids are Core's; the computer fetches the bytes of each by its id. Omitted when empty, so the arguments of a message without
	// files keep their encoding, and Core hands a command that has them only to a computer announcing work_files_v1 (an older
	// computer refuses an unknown field for good). A message of files alone has an empty Text.
	Files []MessageFile `json:"files,omitempty"`
	// Reply is the block of the message the person replied to (IMPL-071 P8, D-145): the chain Messenger froze when it accepted the
	// message, with the files of the replied message Core holds as reply resources. Omitted when the message is no reply or Messenger
	// could not give it, so the arguments of such a message keep their encoding; Core hands a command that has it only to a computer
	// announcing CapabilityWorkReplyV1.
	Reply *ReplyBlock `json:"reply,omitempty"`
}

// MaxMessageFiles bounds the files of one message (workconvv1.MaxMessageFiles and domain/workfile.MaxTextFiles, kept equal by a test).
const MaxMessageFiles = 10

// CapabilityWorkVoiceV1 announces support for the recording facts of MessageFile.
const CapabilityWorkVoiceV1 = "work_voice_v1"

// MessageVoice describes a Breans recording, including whether the work owner spoke.
type MessageVoice struct {
	DurationMs int  `json:"durationMs"`
	Own        bool `json:"own"`
}

// MessageFile is the facts of one inbound file of a message: its id, its sanitized name, its type, its size and the sha256 of its
// bytes in lower-case hex.
type MessageFile struct {
	Voice       *MessageVoice `json:"voice,omitempty"`
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	ContentType string        `json:"contentType"`
	Bytes       int64         `json:"bytes"`
	SHA256      string        `json:"sha256"`
}

// CapabilityWorkAuthorV1 is announced by a computer whose local core records the human author named in
// AcceptMessageArgs.AuthorID. Core hands over delegated commands (D-114) only to a computer announcing it.
const CapabilityWorkAuthorV1 = "work_author_v1"

// AnswerArgs are the arguments of OpAnswer: the answer to an open question.
type AnswerArgs struct {
	QuestionID string `json:"questionId"`
	Text       string `json:"text"`
	// SourceSheetID is the exact question answered through the owner's Core form. Plain answers omit it.
	SourceSheetID string `json:"sourceSheetId,omitempty"`
}

// CapabilityWorkSourceSheetV1 identifies a local core that records owner form submissions.
const CapabilityWorkSourceSheetV1 = "work_source_sheet_v1"

// AssignArgs are the arguments of OpAssign: the executor of an item, applied while the item is still at
// ExpectedRevision.
type AssignArgs struct {
	ItemID           string `json:"itemId"`
	AssigneeID       string `json:"assigneeId"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

// RetryItemArgs are the arguments of OpRetryItem: the failed task, applied while it is still at ExpectedRevision.
type RetryItemArgs struct {
	ItemID           string `json:"itemId"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

// ClarifyArgs are the arguments of OpClarify: the owner settles a kept message by naming exactly one of the question
// it answers and the participant it is addressed to.
type ClarifyArgs struct {
	MessageID         string `json:"messageId"`
	ReplyToQuestionID string `json:"replyToQuestionId,omitempty"`
	AddressedTo       string `json:"addressedTo,omitempty"`
}

// StopArgs are the arguments of OpStop.
type StopArgs struct {
	ItemID string `json:"itemId"`
}

// AcceptResultArgs are the arguments of OpAcceptResult.
type AcceptResultArgs struct {
	ItemID string `json:"itemId"`
}

// MoreReviewArgs are the arguments of OpMoreReview: the task whose review rounds are used up.
type MoreReviewArgs struct {
	ItemID string `json:"itemId"`
}

const (
	// ProjectConditionDrop removes a condition at the owner's request.
	ProjectConditionDrop = "drop"
	// ProjectConditionRestore restores a condition the owner had removed.
	ProjectConditionRestore = "restore"
)

// ProjectConditionArgs are the arguments of OpProjectCondition.
type ProjectConditionArgs struct {
	Key    string `json:"key"`
	Action string `json:"action"`
}

// Valid reports whether the command names a condition key and a supported action.
func (a ProjectConditionArgs) Valid() bool {
	if (a.Action != ProjectConditionDrop && a.Action != ProjectConditionRestore) || len(a.Key) != 16 {
		return false
	}
	return !strings.ContainsFunc(a.Key, func(c rune) bool {
		return (c < '0' || c > '9') && (c < 'a' || c > 'f')
	})
}

// ReleaseBoxArgs are the arguments of OpReleaseBox (IMPL-071, D-143): none, the empty object. The copy is the work's own, and the owner is the actor.
type ReleaseBoxArgs struct{}

// OpenBoxArgs are the arguments of OpOpenBox: none, the empty object.
type OpenBoxArgs struct{}

// RecheckBoxArgs are the arguments of OpRecheckBox: none, the empty object.
type RecheckBoxArgs struct{}

// RebindBoxArgs are the arguments of OpRebindBox: none, the empty object.
type RebindBoxArgs struct{}

// ClearTerminalArgs are the arguments of OpClearTerminal: none, the empty object.
type ClearTerminalArgs struct{}

// BoxAutoReleaseArgs are the arguments of OpBoxAutoRelease: the new value of the setting.
type BoxAutoReleaseArgs struct {
	On bool `json:"on"`
}

// ResultArgs are the arguments of OpApplyResult and OpReturnResult: the version of the result the owner saw. A computer whose result is another one now
// refuses the command (result_changed).
type ResultArgs struct {
	Version string `json:"version"`
}

// Valid reports whether the version has the form a computer gives it.
func (a ResultArgs) Valid() bool {
	if len(a.Version) != 32 {
		return false
	}
	for _, c := range a.Version {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// What OpOpenResult opens on the computer.
const (
	OpenResultFolder = "folder"
	OpenResultPage   = "page"
)

// OpenResultArgs are the arguments of OpOpenResult.
type OpenResultArgs struct {
	Target string `json:"target"`
}

// ResumeWorkArgs are the arguments of OpResumeWork: none, the empty object. The hold is the work's own, and the owner is
// the actor of every site command that does not name a delegated author.
type ResumeWorkArgs struct{}

// PauseCooperatorArgs are the arguments of OpPauseCooperator: none, the empty object. The cooperator is the work's own, and
// the owner is the actor of the command.
type PauseCooperatorArgs struct{}

// ResumeCooperatorArgs are the arguments of OpResumeCooperator: none, the empty object, as for PauseCooperatorArgs.
type ResumeCooperatorArgs struct{}

// ApplyTeamArgs are the arguments of OpApplyTeam (IMPL-070, D-133): the assembly revision the work moves to. Core names it,
// after checking that it is a revision of the team of the same pool and of the same owner; the local core fetches it from
// Core as any registration does.
type ApplyTeamArgs struct {
	AssemblyRevisionID string `json:"assemblyRevisionId"`
}

// Valid reports whether the revision is named within MaxRevisionBytes.
func (a ApplyTeamArgs) Valid() bool {
	return a.AssemblyRevisionID != "" && len(a.AssemblyRevisionID) <= MaxRevisionBytes
}

// ConfigureLimitsArgs are the arguments of OpConfigureLimits (IMPL-069). ExpectedRevision and ExpectedPolicyDigest are
// the configuration revision and the policy digest of the work's current registration as Core held them when it took the
// command: the local core refuses the command with conflict when its own revision moved on since. Every limit is named
// and positive, except the turn timeout, which is optional; the windows are milliseconds. TurnTimeoutMs is the deadline of
// one turn of the work (IMPL-071): positive sets it, and ResetTurnTimeout takes a set one away so Core's configured deadline
// applies again; with neither the value stays as it is. Both are omitted when empty, so arguments without them keep their
// encoding, and they are never named together.
type ConfigureLimitsArgs struct {
	ExpectedRevision       string `json:"expectedRevision"`
	ExpectedPolicyDigest   string `json:"expectedPolicyDigest"`
	CooperatorTurnsPerHour int    `json:"cooperatorTurnsPerHour"`
	AmbientTurnsPerHour    int    `json:"ambientTurnsPerHour"`
	InboxTurnsPerHour      int    `json:"inboxTurnsPerHour"`
	NoProgressTurns        int    `json:"noProgressTurns"`
	ContinuesPerItem       int    `json:"continuesPerItem"`
	AnswerWindowMs         int64  `json:"answerWindowMs"`
	ProviderDeferralMs     int64  `json:"providerDeferralMs"`
	ReconsiderMinMs        int64  `json:"reconsiderMinMs"`
	ReconsiderMaxMs        int64  `json:"reconsiderMaxMs"`
	TurnTimeoutMs          int64  `json:"turnTimeoutMs,omitempty"`
	ResetTurnTimeout       bool   `json:"resetTurnTimeout,omitempty"`
	// SessionBudgetTokens and SessionPressurePercent are the settings of the session of a task (IMPL-072, D-148): positive sets the value, zero
	// leaves it as it is. Both are omitted when zero, so arguments without them keep their encoding.
	SessionBudgetTokens    int64 `json:"sessionBudgetTokens,omitempty"`
	SessionPressurePercent int   `json:"sessionPressurePercent,omitempty"`
	// SessionParticipants are the settings of the session of a task for single participants of the work (IMPL-072, D-148): a list that is not
	// empty replaces the one the previous policy holds, ResetSessionParticipants takes it away, and neither leaves it; they are never named
	// together. Both are omitted when empty, so a request stored before they existed keeps its encoding and its comparison.
	SessionParticipants      []SessionSetting `json:"sessionParticipants,omitempty"`
	ResetSessionParticipants bool             `json:"resetSessionParticipants,omitempty"`
}

// Change returns the policy change the arguments ask for, against the expected revision and digest.
func (a ConfigureLimitsArgs) Change() ServicePolicyChange {
	return ServicePolicyChange{
		PreviousRevision: a.ExpectedRevision, PreviousPolicyDigest: a.ExpectedPolicyDigest, CooperatorTurnsPerHour: a.CooperatorTurnsPerHour,
		AmbientTurnsPerHour: a.AmbientTurnsPerHour, InboxTurnsPerHour: a.InboxTurnsPerHour, NoProgressTurns: a.NoProgressTurns,
		ContinuesPerItem: a.ContinuesPerItem, AnswerWindowMs: a.AnswerWindowMs, ProviderDeferralMs: a.ProviderDeferralMs,
		ReconsiderMinMs: a.ReconsiderMinMs, ReconsiderMaxMs: a.ReconsiderMaxMs, TurnTimeoutMs: a.TurnTimeoutMs, ResetTurnTimeout: a.ResetTurnTimeout,
		SessionBudgetTokens: a.SessionBudgetTokens, SessionPressurePercent: a.SessionPressurePercent,
		SessionParticipants: a.SessionParticipants, ResetSessionParticipants: a.ResetSessionParticipants,
	}
}

// Valid reports whether every limit is positive, the optional turn timeout is not negative and not both set and reset, the wait bounds are in order and the expectation is complete: a
// revision within MaxRevisionBytes and a "sha256:" digest of 64 hex digits.
func (a ConfigureLimitsArgs) Valid() bool {
	positive := a.CooperatorTurnsPerHour > 0 && a.AmbientTurnsPerHour > 0 && a.InboxTurnsPerHour > 0 && a.NoProgressTurns > 0 &&
		a.ContinuesPerItem > 0 && a.AnswerWindowMs > 0 && a.ProviderDeferralMs > 0 && a.ReconsiderMinMs > 0 && a.ReconsiderMaxMs > 0
	// The turn timeout is optional: it is not negative and is set or reset, never both. Its bounds are the domain's and Core's.
	if !positive || a.TurnTimeoutMs < 0 || (a.TurnTimeoutMs > 0 && a.ResetTurnTimeout) || a.ReconsiderMinMs > a.ReconsiderMaxMs || a.ExpectedRevision == "" || len(a.ExpectedRevision) > MaxRevisionBytes {
		return false
	}
	// The settings of the session of a task are optional and never negative; their bounds are the domain's, checked by Core and the local core.
	if a.SessionBudgetTokens < 0 || a.SessionPressurePercent < 0 || !validSessionParticipants(a.SessionParticipants, a.ResetSessionParticipants) {
		return false
	}
	hex, ok := strings.CutPrefix(a.ExpectedPolicyDigest, "sha256:")
	if !ok || len(hex) != 64 {
		return false
	}
	for _, r := range hex {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// ReconcileArgs are the arguments of OpReconcile: the owner's finding about an attempt whose external effect is
// unknown (happened, not_happened or failed; failed needs Reason).
type ReconcileArgs struct {
	ItemID             string   `json:"itemId"`
	ExecutionRequestID string   `json:"executionRequestId"`
	Finding            string   `json:"finding"`
	Text               string   `json:"text,omitempty"`
	Evidence           []string `json:"evidence,omitempty"`
	Reason             string   `json:"reason,omitempty"`
}

// Limits shared by the producer (the local core) and the consumer (Core) of payloads and command arguments, so a value
// one side writes is never refused by the other (review B3b-machine Assignment).
const (
	// MaxPayloadListEntries bounds each entity list of one Payload; a baseline chunk is cut by count as well as bytes.
	MaxPayloadListEntries = 4096
	// MaxDependsOn bounds the dependencies of one item.
	MaxDependsOn = 256
	// MaxEvidenceItems bounds the evidence values of a reconciliation, and MaxEvidenceBytes each value.
	MaxEvidenceItems = 64
	MaxEvidenceBytes = 1024
	// UnknownWorkDeliveries is the delivery of a command for a work the computer does not know at which the computer
	// refuses it (work_not_registered); earlier deliveries are left unacknowledged (design Assignment).
	UnknownWorkDeliveries = 3
)

// DefaultStaleAfter is the one connection threshold both sides use (design F4, R «For briefs»): Core shows a computer
// STALE after this long without contact from its work core, and the work core keeps its push interval at most a third
// of it, so STALE means at least three missed keep-alives.
const DefaultStaleAfter = 10 * time.Second

// StopWorkArgs are the arguments of OpStopWork: the empty object.
type StopWorkArgs struct{}

// DueDutyArgs carries the owner's authorized instruction and the server deadline for a managed Work duty event.
type DueDutyArgs struct {
	DueAt  time.Time      `json:"dueAt"`
	Text   string         `json:"text"`
	Target *DueDutyTarget `json:"target,omitempty"`
}

// DueDutyTarget is recorded by Core from a native grant. The local Work must still hold this participant and revision.
type DueDutyTarget struct {
	ParticipantID string `json:"participantId"`
	AgentID       string `json:"agentId"`
	Revision      string `json:"revision"`
}

// Valid checks the target identity and revision bounds of a native duty.
func (t DueDutyTarget) Valid() bool {
	return t.ParticipantID != "" && len(t.ParticipantID) <= MaxIDBytes &&
		!strings.HasPrefix(t.ParticipantID, "svc:") &&
		t.AgentID != "" && len(t.AgentID) <= MaxIDBytes && t.Revision != "" && len(t.Revision) <= MaxRevisionBytes
}
