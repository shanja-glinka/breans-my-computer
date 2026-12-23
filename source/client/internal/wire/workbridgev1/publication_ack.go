package workbridgev1

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// PublicationScope fixes the historical binding of a candidate and its receipt.
type PublicationScope struct {
	WorkID            string `json:"workId"`
	ContainerID       string `json:"containerId"`
	ConversationID    string `json:"conversationId"`
	PublicationEpoch  int64  `json:"publicationEpoch"`
	BindingSnapshotID string `json:"bindingSnapshotId"`
}

// Valid checks the historical binding identity.
func (s PublicationScope) Valid() bool {
	return workleasev1.ValidIDs(s.WorkID, s.ContainerID, s.ConversationID, s.BindingSnapshotID) && s.PublicationEpoch > 0
}

// Rejection identifies a terminal candidate outcome without visibility.
type Rejection string

const (
	// RejectedDelivery reports a permanent rendering or preview failure.
	RejectedDelivery Rejection = "rejected"
	// SuppressedStopped reports that the Work stop fence won.
	SuppressedStopped Rejection = "suppressed_stopped"
	// SuppressedCancelled reports that the attempt cancel fence won.
	SuppressedCancelled Rejection = "suppressed_cancelled"
	// SuppressedRevoked reports that an authorization fence won.
	SuppressedRevoked Rejection = "suppressed_revoked"
)

// FenceRef identifies the exact committed operation that closed visibility.
type FenceRef struct {
	OperationID string `json:"operationId"`
	Digest      string `json:"digest"`
}

// RejectedReceipt is the terminal alternative to a VisibleReceipt.
type RejectedReceipt struct {
	wire.Header
	PublicationScope
	CandidateSeq       int64                 `json:"candidateSeq"`
	TextID             string                `json:"textId"`
	ExecutionRequestID string                `json:"executionRequestId"`
	FinalActionKey     workleasev1.ActionKey `json:"finalActionKey"`
	RenderDigest       string                `json:"renderDigest"`
	OutcomeRevision    int64                 `json:"outcomeRevision"`
	Disposition        Rejection             `json:"disposition"`
	Reason             string                `json:"reason"`
	Fence              *FenceRef             `json:"fence,omitempty"`
}

// Validate enforces a closed decision with either a technical reason or fence.
func (r RejectedReceipt) Validate() error {
	if !r.Valid() || r.CandidateSeq < 1 || r.OutcomeRevision < 1 ||
		!workleasev1.ValidIDs(r.TextID, r.ExecutionRequestID) || !r.FinalActionKey.Valid() ||
		r.FinalActionKey.WorkID != r.WorkID || r.FinalActionKey.ExecutionRequestID != r.ExecutionRequestID ||
		!workleasev1.ValidDigest(r.RenderDigest) {
		return workleasev1.ErrInvalid
	}
	switch r.Disposition {
	case RejectedDelivery:
		if r.Fence == nil && (r.Reason == "render_mismatch" || r.Reason == "preview_invalid" || r.Reason == "scope_mismatch") {
			return nil
		}
	case SuppressedStopped, SuppressedCancelled, SuppressedRevoked:
		if r.Fence != nil && workleasev1.ValidIDs(r.Fence.OperationID, r.Reason) && workleasev1.ValidDigest(r.Fence.Digest) {
			return nil
		}
	}
	return workleasev1.ErrInvalid
}

// RejectionAckKey binds a consumed rejection to its immutable identity and body.
type RejectionAckKey struct {
	wire.Header
	PublicationScope
	CandidateSeq       int64     `json:"candidateSeq"`
	TextID             string    `json:"textId"`
	ExecutionRequestID string    `json:"executionRequestId"`
	OutcomeRevision    int64     `json:"outcomeRevision"`
	Disposition        Rejection `json:"disposition"`
	Digest             string    `json:"digest"`
}

// Validate checks the fields shared by both distinct rejection ACK hops.
func (a RejectionAckKey) Validate() error {
	if !a.Valid() || a.CandidateSeq < 1 || a.OutcomeRevision < 1 ||
		!workleasev1.ValidIDs(a.TextID, a.ExecutionRequestID) || !workleasev1.ValidDigest(a.Digest) {
		return workleasev1.ErrInvalid
	}
	switch a.Disposition {
	case RejectedDelivery, SuppressedStopped, SuppressedCancelled, SuppressedRevoked:
		return nil
	}
	return workleasev1.ErrInvalid
}

func (a RejectionAckKey) matches(r RejectedReceipt) bool {
	digest, err := workleasev1.DigestOf(r)
	return err == nil && wire.CheckVersion(a.V) == nil && wire.CheckVersion(r.V) == nil && a.Validate() == nil && r.Validate() == nil &&
		a.PublicationScope == r.PublicationScope && a.CandidateSeq == r.CandidateSeq && a.TextID == r.TextID &&
		a.ExecutionRequestID == r.ExecutionRequestID && a.OutcomeRevision == r.OutcomeRevision &&
		a.Disposition == r.Disposition && a.Digest == digest
}

// CoreRejectedAck confirms Core's commit and durable forwarding enqueue.
type CoreRejectedAck struct {
	RejectionAckKey
	Stage string `json:"stage"`
}

// Validate requires the Core hop.
func (a CoreRejectedAck) Validate() error {
	if a.Stage != "core_rejected" {
		return workleasev1.ErrInvalid
	}
	return a.RejectionAckKey.Validate()
}

// Matches checks that a staged rejection reached Core.
func (a CoreRejectedAck) Matches(r RejectedReceipt) bool {
	return a.Stage == "core_rejected" && a.matches(r)
}

// WorkPublicationAck confirms that Workcore applied a rejected publication.
type WorkPublicationAck struct {
	RejectionAckKey
	Stage string `json:"stage"`
}

// Validate requires the Workcore hop.
func (a WorkPublicationAck) Validate() error {
	if a.Stage != "work_publication" {
		return workleasev1.ErrInvalid
	}
	return a.RejectionAckKey.Validate()
}

// Matches checks that a staged rejection reached Workcore's journal.
func (a WorkPublicationAck) Matches(r RejectedReceipt) bool {
	return a.Stage == "work_publication" && a.matches(r)
}

// VisibleReceipt is the authoritative commit of one public Messenger position.
type VisibleReceipt struct {
	wire.Header
	PublicationScope
	PublicationSeq      int64        `json:"publicationSeq"`
	CandidateSeq        int64        `json:"candidateSeq"`
	TextID              string       `json:"textId"`
	Kind                WorkTextKind `json:"kind"`
	MessageID           string       `json:"messageId"`
	RenderDigest        string       `json:"renderDigest"`
	PublicationRevision int64        `json:"publicationRevision"`
	ExecutionRequestID  string       `json:"executionRequestId,omitempty"`
}

// Validate checks public commit identity and scope.
func (r VisibleReceipt) Validate() error {
	if !r.Valid() || r.PublicationSeq < 1 || r.CandidateSeq < 1 || r.PublicationRevision < 1 ||
		!workleasev1.ValidIDs(r.TextID, r.MessageID) || !r.Kind.Valid() || !workleasev1.ValidDigest(r.RenderDigest) ||
		(r.ExecutionRequestID != "" && !workleasev1.ValidIDs(r.ExecutionRequestID)) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// WorkVisibleAck confirms that Workcore applied a visible publication to its assistant journal (IMPL-083 phase 4 P3).
type WorkVisibleAck struct {
	wire.Header
	PublicationScope
	CandidateSeq        int64  `json:"candidateSeq"`
	TextID              string `json:"textId"`
	PublicationSeq      int64  `json:"publicationSeq"`
	PublicationRevision int64  `json:"publicationRevision"`
	Digest              string `json:"digest"`
	Stage               string `json:"stage"`
}

// Validate requires the Workcore hop and the identity of a visible receipt.
func (a WorkVisibleAck) Validate() error {
	if a.Stage != "work_visible" || !a.Valid() || a.CandidateSeq < 1 || a.PublicationSeq < 1 || a.PublicationRevision < 1 ||
		!workleasev1.ValidIDs(a.TextID) || !workleasev1.ValidDigest(a.Digest) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches checks that the ACK confirms exactly the visible receipt r: its version, its scope, its identity and its digest.
func (a WorkVisibleAck) Matches(r VisibleReceipt) bool {
	digest, err := workleasev1.DigestOf(r)
	return err == nil && wire.CheckVersion(a.V) == nil && wire.CheckVersion(r.V) == nil && a.Validate() == nil && r.Validate() == nil &&
		a.PublicationScope == r.PublicationScope && a.CandidateSeq == r.CandidateSeq && a.TextID == r.TextID &&
		a.PublicationSeq == r.PublicationSeq && a.PublicationRevision == r.PublicationRevision && a.Digest == digest
}

// NewWorkVisibleAck builds the acknowledgement of a valid visible receipt. Its digest is the digest of the receipt itself.
func NewWorkVisibleAck(r VisibleReceipt) (WorkVisibleAck, error) {
	if wire.CheckVersion(r.V) != nil || r.Validate() != nil {
		return WorkVisibleAck{}, workleasev1.ErrInvalid
	}
	digest, err := workleasev1.DigestOf(r)
	if err != nil {
		return WorkVisibleAck{}, err
	}
	return WorkVisibleAck{
		Header: wire.V1(), PublicationScope: r.PublicationScope, CandidateSeq: r.CandidateSeq, TextID: r.TextID,
		PublicationSeq: r.PublicationSeq, PublicationRevision: r.PublicationRevision, Digest: digest, Stage: "work_visible",
	}, nil
}
