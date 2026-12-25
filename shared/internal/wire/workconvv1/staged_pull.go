package workconvv1

import (
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

const (
	// StagedWorkPull names the private candidate and public receipt protocol.
	StagedWorkPull = "staged_work_pull_v1"
	// ProjectionVersion marks staged events and receipts distinct from legacy rows.
	ProjectionVersion = 4
	// StageAckPath acknowledges the persisted candidate range.
	StageAckPath = wire.MachinePathPrefix + "work:reply-candidates:ack"
	// VisibleReceiptPath posts a committed visibility receipt.
	VisibleReceiptPath = wire.MachinePathPrefix + "work:reply-visible"
	// RejectedReceiptPath posts a committed terminal rejection.
	RejectedReceiptPath = wire.MachinePathPrefix + "work:reply-rejected"
	// PublicationFencePath closes visibility even when the candidate has yet to arrive.
	PublicationFencePath = wire.MachinePathPrefix + "work:publication-fence"
)

// PublicationScope is the shared historical scope of Work publication.
type PublicationScope = workbridgev1.PublicationScope

// PullSnapshot is the exact read/CAS basis of the candidate cursor of a binding.
type PullSnapshot struct {
	PublicationScope
	OwnerID           string `json:"ownerId"`
	BindingEpoch      int64  `json:"bindingEpoch"`
	Mode              int    `json:"mode"`
	CandidateCursor   int64  `json:"candidateCursor"`
	WorkStateRevision int64  `json:"workStateRevision"`
	AudienceRevision  int64  `json:"audienceRevision"`
	Capability        string `json:"capability"`
}

func (s PullSnapshot) valid() bool {
	return s.Valid() && workleasev1.ValidIDs(s.OwnerID) && s.BindingEpoch > 0 &&
		s.Mode == ProjectionVersion && s.CandidateCursor >= 0 &&
		s.WorkStateRevision > 0 && s.AudienceRevision > 0 && s.Capability == StagedWorkPull
}

// CandidateRequest asks for a bounded private range from a frozen snapshot.
type CandidateRequest struct {
	wire.Header
	Snapshot PullSnapshot `json:"snapshot"`
	Limit    int          `json:"limit"`
}

// Validate checks the authorized snapshot shape and page bound.
func (r CandidateRequest) Validate() error {
	if !r.Snapshot.valid() || r.Limit < 1 || r.Limit > workleasev1.MaxBatch {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Candidate is staged privately until Messenger commits visibility or rejection.
type Candidate struct {
	PublicationScope
	CandidateSeq       int64                `json:"candidateSeq"`
	ExecutionRequestID string               `json:"executionRequestId"`
	StopEpoch          int64                `json:"stopEpoch"`
	CancelEpoch        int64                `json:"cancelEpoch"`
	RenderDigest       string               `json:"renderDigest"`
	Preview            PreviewReceipt       `json:"previewReceipt"`
	Payload            VisibleWorkMessageV1 `json:"payload"`
	PendingUntil       *time.Time           `json:"pendingUntil,omitempty"`
}

// Valid checks the immutable candidate and its scoped preview.
func (c Candidate) Valid() bool {
	return c.PublicationScope.Valid() && c.CandidateSeq > 0 && workleasev1.ValidIDs(c.ExecutionRequestID) &&
		c.StopEpoch >= 0 && c.CancelEpoch >= 0 && c.Payload.WorkID == c.WorkID && c.Payload.ConversationID == c.ConversationID &&
		c.Payload.InputSet.ActionKey.ExecutionRequestID == c.ExecutionRequestID &&
		c.Preview.RenderDigest == c.RenderDigest && c.Preview.Matches(c.Payload) &&
		(c.PendingUntil == nil || (c.Payload.Kind == WorkNotice && workleasev1.ValidTime(*c.PendingUntil)))
}

// CandidateResponse returns a contiguous private range with no public ordinal.
type CandidateResponse struct {
	wire.Header
	Snapshot   PullSnapshot `json:"snapshot"`
	Candidates []Candidate  `json:"candidates"`
}

// Validate checks the scope and contiguous sequence of the returned range.
func (r CandidateResponse) Validate() error {
	if !r.Snapshot.valid() || r.Candidates == nil || len(r.Candidates) > workleasev1.MaxBatch {
		return workleasev1.ErrInvalid
	}
	cursor := r.Snapshot.CandidateCursor
	for _, c := range r.Candidates {
		if !c.Valid() || c.CandidateSeq != cursor+1 || c.PublicationScope != r.Snapshot.PublicationScope ||
			c.Payload.InputSet.Inputs[0].OwnerID != r.Snapshot.OwnerID {
			return workleasev1.ErrInvalid
		}
		cursor = c.CandidateSeq
	}
	return nil
}

// StageAck records the contiguous range persisted to Messenger's inbox.
type StageAck struct {
	wire.Header
	PublicationScope
	From   int64  `json:"from"`
	To     int64  `json:"to"`
	Digest string `json:"digest"`
}

// Validate checks the private range and digest identity.
func (a StageAck) Validate() error {
	if !a.Valid() || a.From < 1 || a.To < a.From || a.To-a.From >= workleasev1.MaxBatch ||
		!workleasev1.ValidDigest(a.Digest) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches reports whether a stage ACK covers exactly that private batch.
func (a StageAck) Matches(r CandidateResponse) bool {
	if wire.CheckVersion(a.V) != nil || wire.CheckVersion(r.V) != nil || a.Validate() != nil || r.Validate() != nil || len(r.Candidates) == 0 {
		return false
	}
	digest, err := r.RangeDigest()
	return err == nil && a.PublicationScope == r.Snapshot.PublicationScope && a.From == r.Candidates[0].CandidateSeq &&
		a.To == r.Candidates[len(r.Candidates)-1].CandidateSeq && a.Digest == digest
}

// RangeDigest hashes the exact ordered candidate range with form data
// normalized in the same representation as each RenderDigest.
func (r CandidateResponse) RangeDigest() (string, error) {
	return CandidateRangeDigest(r.Candidates)
}

// CandidateRangeDigest is the digest a StageAck names for the ordered candidates of its range, with form data normalized in the
// same representation as each RenderDigest: the phase 4 pull range and the phase 5 Apply batch that stages candidates name it the same way.
func CandidateRangeDigest(candidates []Candidate) (string, error) {
	normalized, err := normalizedCandidates(candidates)
	if err != nil {
		return "", err
	}
	return workleasev1.DigestOf(normalized)
}

// normalizedCandidates is a copy of the candidates with the form data of each form in the representation its RenderDigest uses, so a
// digest over them does not depend on the order of the keys of a form.
func normalizedCandidates(in []Candidate) ([]Candidate, error) {
	candidates := slices.Clone(in)
	for i := range candidates {
		view := &candidates[i].Payload
		if view.Kind != WorkForm {
			continue
		}
		schema, err := canonicalForm(view.FormSchema)
		if err != nil {
			return nil, err
		}
		fields, err := canonicalForm(view.FormFields)
		if err != nil {
			return nil, err
		}
		view.FormSchema, view.FormFields = schema, fields
	}
	return candidates, nil
}
