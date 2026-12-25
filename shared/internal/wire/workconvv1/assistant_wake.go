package workconvv1

import (
	"encoding/json"
	"encoding/json/jsontext"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// AssistantWakePath is the authenticated Messenger-to-Core wake intake route.
const AssistantWakePath = wire.MachinePathPrefix + "work-assistant:wake"

// WakeKey retains the exact consumed slot and accepted Work item.
type WakeKey struct {
	WakeID       string `json:"wakeId"`
	AssignmentID string `json:"assignmentId"`
	PlanID       string `json:"planId"`
	SlotID       string `json:"slotId"`
	ItemID       string `json:"itemId"`
	PlanRevision int64  `json:"planRevision"`
	PauseEpoch   int64  `json:"pauseEpoch"`
	RunSeq       int64  `json:"runSeq"`
}

func (k WakeKey) valid() bool {
	return workleasev1.ValidIDs(k.WakeID, k.AssignmentID, k.PlanID, k.SlotID, k.ItemID) &&
		k.PlanRevision > 0 && k.PauseEpoch >= 0 && k.RunSeq > 0
}

// WakeRequest offers one committed in-flight wake with no synthetic actor.
type WakeRequest struct {
	wire.Header
	Scope         workleasev1.WorkScope `json:"scope"`
	Wake          WakeKey               `json:"wake"`
	Digest        string                `json:"digest"`
	DigestVersion int                   `json:"digestVersion,omitempty"`
}

// WorkIdentityDigestVersion selects digest-bound wake and assignment offers.
const WorkIdentityDigestVersion = 2

// RequestDigest hashes the exact wake and its scope.
func (r WakeRequest) RequestDigest() (string, error) {
	r.Digest = ""
	return workleasev1.DigestOf(r)
}

// Validate checks an exact durable wake identity.
func (r WakeRequest) Validate() error {
	if !r.Scope.Valid() || !r.Wake.valid() || !workleasev1.ValidDigest(r.Digest) {
		return workleasev1.ErrInvalid
	}
	if r.DigestVersion != 0 {
		digest, err := r.RequestDigest()
		if r.DigestVersion != WorkIdentityDigestVersion || err != nil || digest != r.Digest {
			return workleasev1.ErrInvalid
		}
	}
	return nil
}

// ValidateForDigestVersion checks a wake against its persisted intake mode.
func (r WakeRequest) ValidateForDigestVersion(pinned int) error {
	if wire.CheckVersion(r.V) != nil || r.DigestVersion != pinned {
		return workleasev1.ErrInvalid
	}
	return r.Validate()
}

// WakeAck acknowledges durable Work intake for the offered WakeID.
type WakeAck struct {
	WakeRequest
	TaskID  string `json:"taskId"`
	InputID string `json:"inputId"`
	WorkSeq int64  `json:"workSeq"`
}

// Validate checks the accepted task and Core input cursor.
func (a WakeAck) Validate() error {
	if a.WorkSeq < 1 || !workleasev1.ValidIDs(a.TaskID, a.InputID) {
		return workleasev1.ErrInvalid
	}
	return a.WakeRequest.Validate()
}

// Matches checks that the ACK binds the exact consumed slot and request.
func (a WakeAck) Matches(r WakeRequest) bool {
	return wire.CheckVersion(a.V) == nil && a.WakeRequest == r && a.Validate() == nil
}

// MatchesForDigestVersion authorizes the acknowledgement for the pinned mode.
func (a WakeAck) MatchesForDigestVersion(r WakeRequest, pinned int) bool {
	return r.ValidateForDigestVersion(pinned) == nil && a.Matches(r)
}

// PauseFence withdraws one prior pause generation without opening the next slot.
type PauseFence struct {
	wire.Header
	Scope         workleasev1.WorkScope `json:"scope"`
	WakeID        string                `json:"wakeId"`
	OperationID   string                `json:"operationId"`
	PauseEpoch    int64                 `json:"pauseEpoch"`
	Digest        string                `json:"digest"`
	ExpectedClose *workleasev1.Close    `json:"expectedClose,omitempty"`
}

// PauseFenceAck joins the committed wake fence and the exact writer close.
type PauseFenceAck struct {
	PauseFence
	Barrier workleasev1.ClosedAck `json:"barrier"`
}

// Validate requires the slot's own committed physical writer barrier.
func (a PauseFenceAck) Validate() error {
	b := a.Barrier
	if wire.CheckVersion(a.V) != nil || a.PauseFence.Validate() != nil || wire.CheckVersion(b.V) != nil || b.Validate() != nil ||
		b.Scope != a.Scope || b.OperationID != a.OperationID || b.Policy != workleasev1.PausePolicy ||
		b.PolicySubjectID != a.WakeID || b.NewGeneration != a.PauseEpoch ||
		b.ExecutionRequestID != "" || b.CloseMode == workleasev1.TurnStopped ||
		(a.ExpectedClose != nil && !b.Matches(*a.ExpectedClose)) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches reports whether this closes the requested wake and pause epoch.
func (a PauseFenceAck) Matches(r PauseFence) bool {
	if r.ExpectedClose == nil || a.ExpectedClose == nil || *r.ExpectedClose != *a.ExpectedClose || !a.Barrier.Matches(*r.ExpectedClose) {
		return false
	}
	got, want := a.PauseFence, r
	got.ExpectedClose, want.ExpectedClose = nil, nil
	return got == want && a.Validate() == nil
}

// Validate verifies a pause operation's exact wake and generation.
func (f PauseFence) Validate() error {
	if !f.Scope.Valid() || !workleasev1.ValidIDs(f.WakeID, f.OperationID) || f.PauseEpoch < 1 ||
		!workleasev1.ValidDigest(f.Digest) {
		return workleasev1.ErrInvalid
	}
	if c := f.ExpectedClose; c != nil && (wire.CheckVersion(c.V) != nil || c.Validate() != nil ||
		c.Scope != f.Scope || c.OperationID != f.OperationID || c.Policy != workleasev1.PausePolicy ||
		c.PolicySubjectID != f.WakeID || c.NewGeneration != f.PauseEpoch ||
		c.ExecutionRequestID != "" || c.CloseMode == workleasev1.TurnStopped) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// WakeAttemptReceipt carries physical attempt closure independently of the
// later Work outcome. Unknown attempts keep the existing wake in flight.
type WakeAttemptReceipt struct {
	wire.Header
	Scope           workleasev1.WorkScope `json:"scope"`
	Wake            WakeKey               `json:"wake"`
	AttemptID       string                `json:"attemptId"`
	AttemptRevision int64                 `json:"attemptRevision"`
	Stage           string                `json:"stage"`
	Proof           string                `json:"proof"`
	Digest          string                `json:"digest"`
}

// Validate requires typed evidence for the original physical outcome.
func (r WakeAttemptReceipt) Validate() error {
	if !r.Scope.Valid() || !r.Wake.valid() || !workleasev1.ValidIDs(r.AttemptID) || r.AttemptRevision < 1 ||
		!workleasev1.ValidDigest(r.Proof) || !workleasev1.ValidDigest(r.Digest) {
		return workleasev1.ErrInvalid
	}
	switch r.Stage {
	case "withdrawn_no_send", "running", "outcome_unknown", "terminal":
		return nil
	}
	return workleasev1.ErrInvalid
}

// WakeAttemptAck acknowledges the exact physical attempt report.
type WakeAttemptAck struct {
	WakeAttemptReceipt
}

// Matches reports whether the receipt answers the exact physical attempt.
func (a WakeAttemptAck) Matches(r WakeAttemptReceipt) bool {
	return wire.CheckVersion(a.V) == nil && a.WakeAttemptReceipt == r && a.Validate() == nil
}

// SealKind identifies a Workcore semantic transition of a wake cycle.
type SealKind string

const (
	// SealSilent records a normal checkpoint without a visible message.
	SealSilent SealKind = "silent"
	// SealNotice records a staged finding awaiting its own receipt.
	SealNotice SealKind = "notice"
	// SealNeedsOwnerInput records one question awaiting publication and answer.
	SealNeedsOwnerInput SealKind = "needs_owner_input"
	// SealRetryPending preserves the same wake for the existing retry.
	SealRetryPending SealKind = "retry_pending"
	// SealFailed records exhaustion of retries.
	SealFailed SealKind = "failed_exhausted"
	// SealCancelled records a terminal cancellation.
	SealCancelled SealKind = "cancelled"
	// SealRevoked records revocation of the bound attempt.
	SealRevoked SealKind = "revoked"
	// SealPublicationFailed records a technical publication failure.
	SealPublicationFailed SealKind = "publication_failed"
	// SealSuppressed records policy suppression before publication.
	SealSuppressed SealKind = "suppressed"
)

// CycleSeal is a discriminated semantic result of one Work journal transition.
type CycleSeal struct {
	Kind             SealKind        `json:"kind"`
	CheckpointDigest string          `json:"checkpointDigest,omitempty"`
	Checkpoint       json.RawMessage `json:"checkpoint,omitempty"`
	NoticeID         string          `json:"noticeId,omitempty"`
	EventKey         string          `json:"eventKey,omitempty"`
	CandidateDigest  string          `json:"candidateDigest,omitempty"`
	QuestionID       string          `json:"questionId,omitempty"`
	TextID           string          `json:"textId,omitempty"`
}

// Valid checks that a cycle seal carries precisely the facts of its kind.
func (s CycleSeal) Valid() bool {
	switch s.Kind {
	case SealSilent:
		if len(s.Checkpoint) == 0 || len(s.Checkpoint) > workleasev1.MaxTextBytes || s.NoticeID != "" ||
			s.EventKey != "" || s.CandidateDigest != "" || s.QuestionID != "" || s.TextID != "" {
			return false
		}
		checkpoint := jsontext.Value(s.Checkpoint).Clone()
		return checkpoint.Canonicalize() == nil && s.CheckpointDigest == workleasev1.Digest(checkpoint)
	case SealNotice:
		return s.CheckpointDigest == "" && len(s.Checkpoint) == 0 && workleasev1.ValidIDs(s.NoticeID, s.EventKey) &&
			workleasev1.ValidDigest(s.CandidateDigest) && s.QuestionID == "" && s.TextID == ""
	case SealNeedsOwnerInput:
		return s.CheckpointDigest == "" && len(s.Checkpoint) == 0 && s.NoticeID == "" && s.EventKey == "" &&
			s.CandidateDigest == "" && workleasev1.ValidIDs(s.QuestionID, s.TextID)
	case SealRetryPending, SealFailed, SealCancelled, SealRevoked, SealPublicationFailed, SealSuppressed:
		return s.CheckpointDigest == "" && len(s.Checkpoint) == 0 && s.NoticeID == "" && s.EventKey == "" &&
			s.CandidateDigest == "" && s.QuestionID == "" && s.TextID == ""
	}
	return false
}

// WakeOutcome is Workcore's durable semantic receipt, independent of physical terminal.
type WakeOutcome struct {
	wire.Header
	Scope           workleasev1.WorkScope `json:"scope"`
	WakeID          string                `json:"wakeId"`
	ItemID          string                `json:"itemId"`
	AttemptID       string                `json:"attemptId"`
	OutcomeRevision int64                 `json:"outcomeRevision"`
	ItemRevision    int64                 `json:"itemRevision"`
	Phase           string                `json:"phase"`
	Seal            *CycleSeal            `json:"cycleSeal,omitempty"`
	QuestionID      string                `json:"questionId,omitempty"`
	ProofDigest     string                `json:"proofDigest"`
}

// Validate checks known semantic transitions separately from unresolved outcomes.
func (r WakeOutcome) Validate() error {
	if !r.Scope.Valid() || !workleasev1.ValidIDs(r.WakeID, r.ItemID, r.AttemptID) ||
		r.OutcomeRevision < 1 || r.ItemRevision < 1 || !workleasev1.ValidDigest(r.ProofDigest) {
		return workleasev1.ErrInvalid
	}
	switch r.Phase {
	case "unknown", "closing", "awaiting_semantic_result":
		if r.Seal == nil && r.QuestionID == "" {
			return nil
		}
	case "sealed":
		if r.Seal != nil && r.Seal.Valid() && r.QuestionID == r.Seal.QuestionID {
			return nil
		}
	}
	return workleasev1.ErrInvalid
}

// WakeOutcomeAck acknowledges only the exact semantic outcome revision.
type WakeOutcomeAck struct {
	wire.Header
	Scope           workleasev1.WorkScope `json:"scope"`
	WakeID          string                `json:"wakeId"`
	ItemID          string                `json:"itemId"`
	AttemptID       string                `json:"attemptId"`
	OutcomeRevision int64                 `json:"outcomeRevision"`
	Digest          string                `json:"digest"`
}

// Validate checks the identities that a semantic ACK must echo.
func (a WakeOutcomeAck) Validate() error {
	if !a.Scope.Valid() || !workleasev1.ValidIDs(a.WakeID, a.ItemID, a.AttemptID) || a.OutcomeRevision < 1 ||
		!workleasev1.ValidDigest(a.Digest) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches reports whether the ACK covers this precise semantic outcome.
func (a WakeOutcomeAck) Matches(r WakeOutcome) bool {
	digest, err := r.OutcomeDigest()
	return err == nil && a.Validate() == nil && r.Validate() == nil && wire.CheckVersion(a.V) == nil && wire.CheckVersion(r.V) == nil &&
		a.Scope == r.Scope && a.WakeID == r.WakeID && a.ItemID == r.ItemID && a.AttemptID == r.AttemptID &&
		a.OutcomeRevision == r.OutcomeRevision && a.Digest == digest
}

// OutcomeDigest hashes the semantic outcome with its checkpoint normalized.
func (r WakeOutcome) OutcomeDigest() (string, error) {
	if r.Seal != nil && len(r.Seal.Checkpoint) != 0 {
		seal := *r.Seal
		value := jsontext.Value(seal.Checkpoint).Clone()
		if err := value.Canonicalize(); err != nil {
			return "", workleasev1.ErrInvalid
		}
		seal.Checkpoint = json.RawMessage(value)
		r.Seal = &seal
	}
	return workleasev1.DigestOf(r)
}

// AssignmentIntent is the stable allocation key for a root of a human input.
type AssignmentIntent struct {
	OwnerID       string `json:"ownerId"`
	WorkID        string `json:"workId"`
	SourceInputID string `json:"sourceInputId"`
	Ordinal       int    `json:"ordinal"`
}

// BindAssignment names the immutable root an assignment is to bind.
type BindAssignment struct {
	wire.Header
	Intent        AssignmentIntent `json:"intent"`
	ItemID        string           `json:"itemId"`
	Understanding string           `json:"understanding"`
	Digest        string           `json:"digest"`
	DigestVersion int              `json:"digestVersion,omitempty"`
}

// RequestDigest hashes the exact assignment intent and root binding offer.
func (r BindAssignment) RequestDigest() (string, error) {
	r.Digest = ""
	return workleasev1.DigestOf(r)
}

// Validate checks a bounded, digest-bound root binding offer.
func (r BindAssignment) Validate() error {
	if !workleasev1.ValidIDs(r.Intent.OwnerID, r.Intent.WorkID, r.Intent.SourceInputID, r.ItemID) ||
		r.Intent.Ordinal < 1 || r.Intent.Ordinal > workleasev1.MaxBatch ||
		!renderText(r.Understanding) || !workleasev1.ValidDigest(r.Digest) {
		return workleasev1.ErrInvalid
	}
	if r.DigestVersion != 0 {
		digest, err := r.RequestDigest()
		if r.DigestVersion != WorkIdentityDigestVersion || err != nil || digest != r.Digest {
			return workleasev1.ErrInvalid
		}
	}
	return nil
}

// ValidateForDigestVersion checks an assignment binding against its persisted mode.
func (r BindAssignment) ValidateForDigestVersion(pinned int) error {
	if wire.CheckVersion(r.V) != nil || r.DigestVersion != pinned {
		return workleasev1.ErrInvalid
	}
	return r.Validate()
}

// BindAck reports the committed resolution of one proposed root.
type BindAck struct {
	BindAssignment
	AssignmentID    string `json:"assignmentId,omitempty"`
	BindingRevision int64  `json:"bindingRevision"`
	Outcome         string `json:"outcome"`
}

// Validate distinguishes binding proof from terminal denial.
func (a BindAck) Validate() error {
	if a.BindingRevision < 1 || a.BindAssignment.Validate() != nil {
		return workleasev1.ErrInvalid
	}
	switch a.Outcome {
	case "bound", "binding_pending":
		if workleasev1.ValidIDs(a.AssignmentID) {
			return nil
		}
	case "binding_rejected", "cancelled":
		if a.AssignmentID == "" || workleasev1.ValidIDs(a.AssignmentID) {
			return nil
		}
	}
	return workleasev1.ErrInvalid
}

// Matches reports whether this revision binds the exact proposed root.
func (a BindAck) Matches(r BindAssignment) bool {
	return wire.CheckVersion(a.V) == nil && a.BindAssignment == r && a.Validate() == nil
}

// MatchesForDigestVersion authorizes the acknowledgement for the pinned mode.
func (a BindAck) MatchesForDigestVersion(r BindAssignment, pinned int) bool {
	return r.ValidateForDigestVersion(pinned) == nil && a.Matches(r)
}

// WorkCardProjection is the state slice of a work item card: its id, its state and its wait, as the card reads them.
type WorkCardProjection struct {
	ID           string     `json:"id"`
	State        string     `json:"state"`
	WaitReason   *string    `json:"waitReason"`
	ReconsiderAt *time.Time `json:"reconsiderAt"`
}
