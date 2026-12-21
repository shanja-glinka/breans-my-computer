package workleasev1

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// InputKind identifies committed provenance, including nonhuman input.
type InputKind string

const (
	// OwnerMessage is one ordinary message authored by the Work owner.
	OwnerMessage InputKind = "message"
	// LinkedReply is a human reply bound to a visible Work question.
	LinkedReply InputKind = "linked_reply"
	// ManualContinue is an accepted continuation of the same item.
	ManualContinue InputKind = "manual_continue"
	// AssignmentWake is a scheduled wake with no synthetic human actor.
	AssignmentWake InputKind = "assignment_wake"
	// ReactionDelta is an informational change in an active turn.
	ReactionDelta InputKind = "reaction_delta"
	// ReactionWake is a consumed watch for a visible message.
	ReactionWake InputKind = "reaction_wake"
)

// InputOrigin identifies the exact committed data from which one input derived.
type InputOrigin struct {
	InputID         string    `json:"inputId"`
	SourceKind      InputKind `json:"sourceKind"`
	SourceMessageID string    `json:"sourceMessageId,omitempty"`
	OriginalAuthor  string    `json:"originalAuthor,omitempty"`
	OwnerID         string    `json:"ownerId"`
	WorkSeq         int64     `json:"workSeq"`
	RightGeneration int64     `json:"rightGeneration"`
	Traceparent     string    `json:"traceparent,omitempty"`
}

// Valid reports whether an origin has the required facts for its kind.
func (o InputOrigin) Valid() bool {
	if !ValidIDs(o.InputID, o.OwnerID) || o.WorkSeq < 1 || o.RightGeneration < 1 ||
		(o.Traceparent != "" && !ValidIDs(o.Traceparent)) {
		return false
	}
	switch o.SourceKind {
	case OwnerMessage, LinkedReply, ReactionDelta, ReactionWake:
		return ValidIDs(o.SourceMessageID, o.OriginalAuthor)
	case AssignmentWake:
		return o.SourceMessageID == "" && o.OriginalAuthor == ""
	case ManualContinue:
		return ValidIDs(o.OriginalAuthor) && (o.SourceMessageID == "" || ValidIDs(o.SourceMessageID))
	default:
		return false
	}
}

// ContextClass determines whether an existing native thread may be reused.
type ContextClass string

const (
	// OwnerDialogue admits owner conversation context.
	OwnerDialogue ContextClass = "owner_dialogue"
	// ReactionOnly admits only the context and tools of a reaction.
	ReactionOnly ContextClass = "reaction_only"
	// ScheduledAssignment carries assignment data without private mood context.
	ScheduledAssignment ContextClass = "scheduled_assignment"
	// Service names the coordinator's service context.
	Service ContextClass = "service"
)

// ContextKey pins all facts used to decide native thread reuse.
type ContextKey struct {
	WorkID         string       `json:"workId"`
	ItemID         string       `json:"itemId"`
	ParticipantID  string       `json:"participantId"`
	PrincipalID    string       `json:"principalId"`
	WorkspaceID    string       `json:"workspaceId"`
	ManifestDigest string       `json:"manifestDigest"`
	Class          ContextClass `json:"contextClass"`
	MoodEpoch      int64        `json:"moodEpoch"`
	MoodSetDigest  string       `json:"moodSetDigest,omitempty"`
	MoodValidUntil *time.Time   `json:"moodValidUntil,omitempty"`
}

// Valid checks the reuse identity and whether it may carry a mood bundle.
func (c ContextKey) Valid() bool {
	if !ValidIDs(c.WorkID, c.ItemID, c.ParticipantID, c.PrincipalID, c.WorkspaceID) ||
		c.MoodEpoch < 0 || !ValidDigest(c.ManifestDigest) {
		return false
	}
	switch c.Class {
	case OwnerDialogue:
		if c.MoodValidUntil != nil {
			return c.MoodEpoch > 0 && ValidDigest(c.MoodSetDigest) && ValidTime(*c.MoodValidUntil)
		}
		return c.MoodSetDigest == ""
	case ReactionOnly, ScheduledAssignment, Service:
		return c.MoodSetDigest == "" && c.MoodValidUntil == nil
	}
	return false
}

// ActionKey identifies one call by its Work and native execution facts.
type ActionKey struct {
	WorkID             string `json:"workId"`
	ExecutionRequestID string `json:"executionRequestId"`
	NativeTurnID       string `json:"nativeTurnId"`
	CallID             string `json:"callId"`
}

// Valid checks that every component of the action identity is present.
func (k ActionKey) Valid() bool {
	return ValidIDs(k.WorkID, k.ExecutionRequestID, k.NativeTurnID, k.CallID)
}

// InputSetReceipt freezes a confirmed, ordered input set for one action.
type InputSetReceipt struct {
	ActionKey        ActionKey     `json:"actionKey"`
	InputSetRevision int64         `json:"inputSetRevision"`
	Inputs           []InputOrigin `json:"inputs"`
	Digest           string        `json:"digest"`
}

// SetDigest returns the digest of the ordered set independent of the call ID.
func (r InputSetReceipt) SetDigest() (string, error) {
	return DigestOf(struct {
		ExecutionRequestID string        `json:"executionRequestId"`
		NativeTurnID       string        `json:"nativeTurnId"`
		InputSetRevision   int64         `json:"inputSetRevision"`
		Inputs             []InputOrigin `json:"inputs"`
	}{r.ActionKey.ExecutionRequestID, r.ActionKey.NativeTurnID, r.InputSetRevision, r.Inputs})
}

// Valid requires exact digest, ordered distinct inputs and one owner.
func (r InputSetReceipt) Valid() bool {
	if !r.ActionKey.Valid() || r.InputSetRevision < 1 || len(r.Inputs) == 0 || len(r.Inputs) > MaxBatch {
		return false
	}
	var previous int64
	seen := make(map[string]bool, len(r.Inputs))
	for _, input := range r.Inputs {
		if !input.Valid() || input.WorkSeq <= previous || input.OwnerID != r.Inputs[0].OwnerID || seen[input.InputID] {
			return false
		}
		previous = input.WorkSeq
		seen[input.InputID] = true
	}
	digest, err := r.SetDigest()
	return err == nil && r.Digest == digest
}

// SteerIntent is written before the first byte to an existing native turn.
type SteerIntent struct {
	wire.Header
	Attempt
	Input            InputOrigin   `json:"input"`
	NativeTurnID     string        `json:"nativeTurnId"`
	InputSetRevision int64         `json:"inputSetRevision"`
	WriteGeneration  int64         `json:"writeGeneration"`
	Context          ContextKey    `json:"context"`
	LocalVersion     int           `json:"localVersion,omitempty"`
	Payload          *LocalInput   `json:"payload,omitempty"`
	Writer           *NativeWriter `json:"writer,omitempty"`
}

// NativeWriter identifies the provider stream and reserved request before I/O.
type NativeWriter struct {
	Provider          string `json:"provider"`
	ProcessGeneration int64  `json:"processGeneration"`
	SessionID         string `json:"sessionId"`
	RequestID         string `json:"requestId"`
}

func (w NativeWriter) valid() bool {
	return (w.Provider == "codex" || w.Provider == "claude") && w.ProcessGeneration > 0 && ValidIDs(w.SessionID, w.RequestID)
}

// Validate checks the provenance and the native writer it is reserved for.
func (s SteerIntent) Validate() error {
	if !s.valid() || !s.Input.Valid() || s.Input.OwnerID != s.Scope.OwnerID ||
		!ValidIDs(s.NativeTurnID) || s.InputSetRevision < 1 || s.WriteGeneration < 1 ||
		!s.Context.Valid() || s.Context.WorkID != s.Scope.WorkID {
		return ErrInvalid
	}
	if s.LocalVersion == 0 && s.Payload == nil && s.Writer == nil {
		return nil
	}
	if s.LocalVersion != LocalInputVersion || s.Payload == nil || s.Writer == nil || !s.Writer.valid() {
		return ErrInvalid
	}
	return s.Payload.Validate()
}

// ValidateForLocalVersion authorizes steer only in the stored attempt mode.
func (s SteerIntent) ValidateForLocalVersion(pinned int) error {
	if wire.CheckVersion(s.V) != nil || s.LocalVersion != pinned {
		return ErrInvalid
	}
	return s.Validate()
}

// SteerOutcome distinguishes verified native input from a completed pipe write.
type SteerOutcome string

const (
	// WrittenWaitingInput describes a complete write with no native acceptance yet.
	WrittenWaitingInput SteerOutcome = "written_waiting_input"
	// SteeredInTurn describes input used before the first raw terminal boundary.
	SteeredInTurn SteerOutcome = "steered_in_turn"
	// ContinuedAfterBoundary describes consumption after the first raw terminal.
	ContinuedAfterBoundary SteerOutcome = "continued_after_boundary"
	// SteerUnknown retains the ticket after a possibly delivered input.
	SteerUnknown SteerOutcome = "unknown"
	// NotWritten proves no input could reach the provider.
	NotWritten SteerOutcome = "not_written"
)

// RawOrder records ordinal order before adapter event normalization.
type RawOrder struct {
	Provider          string `json:"provider"`
	ProcessGeneration int64  `json:"processGeneration"`
	SessionID         string `json:"sessionId"`
	RequestID         string `json:"requestId"`
	InputID           string `json:"inputId"`
	NativeTurnID      string `json:"nativeTurnId"`
	AcceptedOrdinal   int64  `json:"acceptedOrdinal"`
	AcceptedFrame     string `json:"acceptedFrame"`
	UsedOrdinal       int64  `json:"usedOrdinal"`
	UsedFrame         string `json:"usedFrame"`
	BoundaryOrdinal   int64  `json:"boundaryOrdinal,omitempty"`
	BoundaryFrame     string `json:"boundaryFrame,omitempty"`
	UsedInputDigest   string `json:"usedInputDigest,omitempty"`
}

// Outcome classifies the use of an input relative to the raw terminal boundary.
func (p RawOrder) Outcome() SteerOutcome {
	if !p.validFrameKinds() || p.ProcessGeneration < 1 ||
		!ValidIDs(p.SessionID, p.RequestID, p.InputID, p.NativeTurnID) ||
		p.AcceptedOrdinal < 1 || p.UsedOrdinal <= p.AcceptedOrdinal || p.BoundaryOrdinal < 0 ||
		p.BoundaryOrdinal == p.AcceptedOrdinal || p.BoundaryOrdinal == p.UsedOrdinal {
		return SteerUnknown
	}
	if p.BoundaryOrdinal > 0 && p.UsedOrdinal > p.BoundaryOrdinal {
		return ContinuedAfterBoundary
	}
	return SteeredInTurn
}

func (p RawOrder) validFrameKinds() bool {
	if (p.UsedFrame != "assistant" && p.UsedFrame != "tool") || (p.BoundaryOrdinal == 0) != (p.BoundaryFrame == "") {
		return false
	}
	switch p.Provider {
	case "codex":
		return p.AcceptedFrame == "turn/steer" && (p.BoundaryFrame == "" || p.BoundaryFrame == "turn/completed")
	case "claude":
		return p.AcceptedFrame == "command_lifecycle:started" && (p.BoundaryFrame == "" || p.BoundaryFrame == "result")
	}
	return false
}

// SteerReceipt acknowledges a particular write intent and observed provider order.
type SteerReceipt struct {
	wire.Header
	ExecutionRequestID string       `json:"executionRequestId"`
	InputID            string       `json:"inputId"`
	NativeTurnID       string       `json:"nativeTurnId"`
	IntentDigest       string       `json:"intentDigest"`
	Revision           int64        `json:"revision"`
	Outcome            SteerOutcome `json:"outcome"`
	RawOrder           *RawOrder    `json:"rawOrder,omitempty"`
	NoSendProof        *NoSendProof `json:"noSendProof,omitempty"`
	LocalVersion       int          `json:"localVersion,omitempty"`
	InputDigest        string       `json:"inputDigest,omitempty"`
}

// Validate checks that the receipt's evidence establishes its claimed outcome.
func (r SteerReceipt) Validate() error {
	if !ValidIDs(r.ExecutionRequestID, r.InputID, r.NativeTurnID) || r.Revision < 1 || !ValidDigest(r.IntentDigest) {
		return ErrInvalid
	}
	switch r.LocalVersion {
	case 0:
		if r.InputDigest != "" {
			return ErrInvalid
		}
	case LocalInputVersion:
		if !ValidDigest(r.InputDigest) {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	switch r.Outcome {
	case SteeredInTurn, ContinuedAfterBoundary:
		if r.RawOrder != nil && r.NoSendProof == nil && r.RawOrder.InputID == r.InputID &&
			r.RawOrder.NativeTurnID == r.NativeTurnID && r.Outcome == r.RawOrder.Outcome() &&
			(r.LocalVersion == 0 || r.RawOrder.UsedInputDigest == r.InputDigest) {
			return nil
		}
	case NotWritten:
		if r.NoSendProof != nil && r.NoSendProof.Kind == "not_written" && r.NoSendProof.valid() && r.RawOrder == nil {
			return nil
		}
	case WrittenWaitingInput, SteerUnknown:
		if r.RawOrder == nil && r.NoSendProof == nil {
			return nil
		}
	}
	return ErrInvalid
}

// Matches reports whether a receipt belongs to the exact reserved steer.
func (r SteerReceipt) Matches(i SteerIntent) bool {
	if i.Validate() != nil || wire.CheckVersion(i.V) != nil || r.LocalVersion != i.LocalVersion {
		return false
	}
	if i.Payload != nil && i.Payload.Digest != r.InputDigest {
		return false
	}
	if p := r.RawOrder; i.Writer != nil && p != nil {
		actual := NativeWriter{Provider: p.Provider, ProcessGeneration: p.ProcessGeneration, SessionID: p.SessionID, RequestID: p.RequestID}
		if actual != *i.Writer {
			return false
		}
	}
	if p := r.NoSendProof; i.Writer != nil && p != nil {
		if p.Scope == nil || *p.Scope != i.Scope || p.ExecutionRequestID != i.ExecutionRequestID ||
			p.OperationID != i.Writer.RequestID || p.WriterGeneration != i.WriteGeneration {
			return false
		}
	}

	digest, err := DigestOf(i)
	return err == nil && r.Validate() == nil && wire.CheckVersion(r.V) == nil &&
		r.ExecutionRequestID == i.ExecutionRequestID && r.InputID == i.Input.InputID &&
		r.NativeTurnID == i.NativeTurnID && r.IntentDigest == digest
}
