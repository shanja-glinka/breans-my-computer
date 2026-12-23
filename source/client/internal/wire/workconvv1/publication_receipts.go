package workconvv1

import (
	"math"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// VisibleReceipt is the authoritative commit of one public Messenger position. It lives in workbridgev1 (IMPL-083 phase 4 P3).
type VisibleReceipt = workbridgev1.VisibleReceipt

// VisibleAck confirms materialization of the exact historical receipt and Ord.
type VisibleAck struct {
	VisibleReceipt
	Ord int64 `json:"ord"`
}

// Validate checks a public Work Ord and its immutable source.
func (a VisibleAck) Validate() error {
	if a.Ord < 1 {
		return workleasev1.ErrInvalid
	}
	return a.VisibleReceipt.Validate()
}

// Matches compares the exact receipt without re-resolving today's binding.
func (a VisibleAck) Matches(r VisibleReceipt) bool {
	return wire.CheckVersion(a.V) == nil && a.VisibleReceipt == r && a.Validate() == nil
}

// Rejection is the shared terminal outcome without visibility.
type Rejection = workbridgev1.Rejection

const (
	// RejectedDelivery reports a permanent rendering or preview failure.
	RejectedDelivery = workbridgev1.RejectedDelivery
	// SuppressedStopped reports that the Work stop fence won.
	SuppressedStopped = workbridgev1.SuppressedStopped
	// SuppressedCancelled reports that the attempt cancel fence won.
	SuppressedCancelled = workbridgev1.SuppressedCancelled
	// SuppressedRevoked reports that an authorization fence won.
	SuppressedRevoked = workbridgev1.SuppressedRevoked
)

// FenceRef identifies the exact committed operation that closed visibility.
type FenceRef = workbridgev1.FenceRef

// RejectedReceipt is the terminal alternative to a VisibleReceipt.
type RejectedReceipt = workbridgev1.RejectedReceipt

// RejectionAckKey binds a consumed rejection to its immutable identity and body.
type RejectionAckKey = workbridgev1.RejectionAckKey

// CoreRejectedAck confirms Core's commit and durable forwarding enqueue.
type CoreRejectedAck = workbridgev1.CoreRejectedAck

// WorkPublicationAck confirms that Workcore applied a rejected publication.
type WorkPublicationAck = workbridgev1.WorkPublicationAck

// WorkVisibleAck confirms that Workcore applied a visible publication.
type WorkVisibleAck = workbridgev1.WorkVisibleAck

// PublicationFenceV1 protects candidates arriving before or after a committed stop or cancel.
type PublicationFenceV1 struct {
	wire.Header
	workbridgev1.ParentFence
	PublicationScope PublicationScope `json:"publicationScope"`
	OperationID      string           `json:"operationId"`
	Digest           string           `json:"digest"`
}

// FenceDigest returns the digest of the affected scope and epochs.
func (f PublicationFenceV1) FenceDigest() (string, error) {
	f.Digest = ""
	return workleasev1.DigestOf(f)
}

// Validate checks exact binding, attempt and fence identity.
func (f PublicationFenceV1) Validate() error {
	digest, err := f.FenceDigest()
	if err != nil || f.Digest != digest || !f.Valid() || !f.PublicationScope.Valid() ||
		f.Scope.WorkID != f.PublicationScope.WorkID || f.Scope.ContainerID != f.PublicationScope.ContainerID ||
		f.Scope.ConversationID != f.PublicationScope.ConversationID || !workleasev1.ValidIDs(f.OperationID) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// FenceOutcome is the winner of the visibility and fence race for one candidate.
type FenceOutcome struct {
	CandidateSeq int64            `json:"candidateSeq"`
	Disposition  string           `json:"disposition"`
	Visible      *VisibleReceipt  `json:"visible,omitempty"`
	Rejected     *RejectedReceipt `json:"rejected,omitempty"`
}

// PublicationFenceAck binds the committed fence to all affected outcomes and helpers.
type PublicationFenceAck struct {
	PublicationFenceV1
	Outcomes []FenceOutcome           `json:"outcomes"`
	Helpers  []workbridgev1.HelperKey `json:"helpers"`
}

// Validate requires complete inventories and exact winning receipts.
func (a PublicationFenceAck) Validate() error {
	if a.PublicationFenceV1.Validate() != nil || a.Outcomes == nil || a.Helpers == nil ||
		len(a.Outcomes) > workleasev1.MaxBatch || len(a.Helpers) > workleasev1.MaxBatch {
		return workleasev1.ErrInvalid
	}
	for _, h := range a.Helpers {
		if !h.Valid() {
			return workleasev1.ErrInvalid
		}
	}
	if !uniqueFenceInventory(a.Outcomes, a.Helpers) {
		return workleasev1.ErrInvalid
	}
	for _, o := range a.Outcomes {
		if !o.validFor(a.PublicationFenceV1) {
			return workleasev1.ErrInvalid
		}
	}
	return nil
}

func (o FenceOutcome) validFor(f PublicationFenceV1) bool {
	switch o.Disposition {
	case "already_published":
		return o.Visible != nil && o.Rejected == nil && o.Visible.Validate() == nil &&
			wire.CheckVersion(o.Visible.V) == nil && o.Visible.PublicationScope == f.PublicationScope &&
			o.Visible.CandidateSeq == o.CandidateSeq &&
			(f.ParentExecutionRequestID == "" || o.Visible.ExecutionRequestID == f.ParentExecutionRequestID)
	case "suppressed":
		disposition := SuppressedStopped
		if f.ParentExecutionRequestID != "" {
			disposition = SuppressedCancelled
		}
		return o.Rejected != nil && o.Visible == nil && o.Rejected.Validate() == nil &&
			wire.CheckVersion(o.Rejected.V) == nil && o.Rejected.PublicationScope == f.PublicationScope &&
			o.Rejected.CandidateSeq == o.CandidateSeq && o.Rejected.Fence != nil &&
			o.Rejected.Disposition == disposition && o.Rejected.Fence.OperationID == f.OperationID && o.Rejected.Fence.Digest == f.Digest &&
			(f.ParentExecutionRequestID == "" || o.Rejected.ExecutionRequestID == f.ParentExecutionRequestID)
	}
	return false
}

// Matches reports whether this ACK proves the receiver's exact publication fence.
func (a PublicationFenceAck) Matches(f PublicationFenceV1) bool {
	return wire.CheckVersion(a.V) == nil && a.PublicationFenceV1 == f && a.Validate() == nil
}

const (
	// PublicationFencePagePath serves the first and subsequent pages of a committed fence.
	PublicationFencePagePath = wire.MachinePathPrefix + "work:publication-fence:page"
	// PublicationFencePageRouteClass scopes the machine assertion to fence pagination.
	PublicationFencePageRouteClass = "work-publication-fence-page"
	// PublicationFencePageVersion selects the paged format under the v1 machine header.
	PublicationFencePageVersion = 2
)

// PublicationFenceCursor identifies the next offset in the same immutable
// inventory. Outcomes precede helpers in the combined zero-based order.
type PublicationFenceCursor struct {
	SnapshotDigest string `json:"snapshotDigest"`
	Offset         int64  `json:"offset"`
}

// PublicationFencePageRequest opens or reads an immutable fence inventory.
// With no cursor, Messenger commits the fence and records the inventory in
// the same transaction, or returns page zero of that exact prior commit.
// With a cursor, Messenger reads the recorded inventory for the same fence.
type PublicationFencePageRequest struct {
	wire.Header
	PageVersion int                     `json:"pageVersion"`
	Fence       PublicationFenceV1      `json:"fence"`
	Cursor      *PublicationFenceCursor `json:"cursor,omitempty"`
}

// Validate checks the version, exact fence and optional continuation.
func (r PublicationFencePageRequest) Validate() error {
	if !validFencePageVersion(r.V, r.PageVersion, r.Fence) ||
		(r.Cursor != nil && (r.Cursor.Offset <= 0 || r.Cursor.Offset%workleasev1.MaxBatch != 0 || !workleasev1.ValidDigest(r.Cursor.SnapshotDigest))) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// PublicationFenceSnapshot identifies the complete committed inventory.
// Its digest covers the exact fence and both ordered inventories.
type PublicationFenceSnapshot struct {
	Digest       string `json:"digest"`
	OutcomeCount int64  `json:"outcomeCount"`
	HelperCount  int64  `json:"helperCount"`
}

func (s PublicationFenceSnapshot) valid() bool {
	return workleasev1.ValidDigest(s.Digest) && s.OutcomeCount >= 0 && s.HelperCount >= 0 &&
		s.OutcomeCount <= math.MaxInt64-s.HelperCount
}

// MakePublicationFenceSnapshot binds the complete inventory to its fence.
// Outcomes must be strictly ordered by CandidateSeq and helpers by HelperID.
// Both lists must be explicit, including when empty.
func MakePublicationFenceSnapshot(f PublicationFenceV1, outcomes []FenceOutcome, helpers []workbridgev1.HelperKey) (PublicationFenceSnapshot, error) {
	if wire.CheckVersion(f.V) != nil || f.Validate() != nil || !validFenceInventory(f, outcomes, helpers) {
		return PublicationFenceSnapshot{}, workleasev1.ErrInvalid
	}
	digest, err := workleasev1.DigestOf(struct {
		PageVersion int                      `json:"pageVersion"`
		Fence       PublicationFenceV1       `json:"fence"`
		Outcomes    []FenceOutcome           `json:"outcomes"`
		Helpers     []workbridgev1.HelperKey `json:"helpers"`
	}{PublicationFencePageVersion, f, outcomes, helpers})
	if err != nil {
		return PublicationFenceSnapshot{}, err
	}
	return PublicationFenceSnapshot{Digest: digest, OutcomeCount: int64(len(outcomes)), HelperCount: int64(len(helpers))}, nil
}

// PublicationFenceAckV2 carries one fixed-size page of a committed inventory.
// It acknowledges the fence, but inventory completion requires verification
// of all pages from offset zero against the snapshot digest.
type PublicationFenceAckV2 struct {
	wire.Header
	PageVersion int                      `json:"pageVersion"`
	Fence       PublicationFenceV1       `json:"fence"`
	Snapshot    PublicationFenceSnapshot `json:"snapshot"`
	Offset      int64                    `json:"offset"`
	Outcomes    []FenceOutcome           `json:"outcomes"`
	Helpers     []workbridgev1.HelperKey `json:"helpers"`
}

// Validate checks the exact window and typed receipts of one page.
func (a PublicationFenceAckV2) Validate() error {
	if !validFencePageVersion(a.V, a.PageVersion, a.Fence) || !a.Snapshot.valid() || a.Offset < 0 || a.Offset%workleasev1.MaxBatch != 0 {
		return workleasev1.ErrInvalid
	}
	total := a.Snapshot.OutcomeCount + a.Snapshot.HelperCount
	if (total == 0 && a.Offset != 0) || (total > 0 && a.Offset >= total) {
		return workleasev1.ErrInvalid
	}
	length := min(int64(workleasev1.MaxBatch), total-a.Offset)
	outcomes := min(length, max(0, a.Snapshot.OutcomeCount-a.Offset))
	if int64(len(a.Outcomes)) != outcomes || int64(len(a.Helpers)) != length-outcomes ||
		!validFenceInventory(a.Fence, a.Outcomes, a.Helpers) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches reports whether the page answers the exact fence and cursor.
func (a PublicationFenceAckV2) Matches(r PublicationFencePageRequest) bool {
	if r.Validate() != nil || a.Validate() != nil || a.Fence != r.Fence {
		return false
	}
	if r.Cursor == nil {
		return a.Offset == 0
	}
	return a.Offset == r.Cursor.Offset && a.Snapshot.Digest == r.Cursor.SnapshotDigest
}

// Next returns the exact continuation of a validated page, or nil at the end.
// A caller must validate the page before using its continuation.
func (a PublicationFenceAckV2) Next() *PublicationFenceCursor {
	offset := a.Offset + int64(len(a.Outcomes)+len(a.Helpers))
	if offset >= a.Snapshot.OutcomeCount+a.Snapshot.HelperCount {
		return nil
	}
	return &PublicationFenceCursor{SnapshotDigest: a.Snapshot.Digest, Offset: offset}
}

// VerifyPublicationFencePages requires a whole, ordered and digest-matched
// inventory. Callers must also obtain the required helper close proofs.
func VerifyPublicationFencePages(f PublicationFenceV1, pages []PublicationFenceAckV2) error {
	if len(pages) == 0 {
		return workleasev1.ErrInvalid
	}
	req := PublicationFencePageRequest{Header: wire.V1(), PageVersion: PublicationFencePageVersion, Fence: f}
	snapshot := pages[0].Snapshot
	outcomes := []FenceOutcome{}
	helpers := []workbridgev1.HelperKey{}
	for i, page := range pages {
		if (i > 0 && req.Cursor == nil) || page.Snapshot != snapshot || !page.Matches(req) {
			return workleasev1.ErrInvalid
		}
		outcomes = append(outcomes, page.Outcomes...)
		helpers = append(helpers, page.Helpers...)
		req.Cursor = page.Next()
	}
	if req.Cursor != nil {
		return workleasev1.ErrInvalid
	}
	actual, err := MakePublicationFenceSnapshot(f, outcomes, helpers)
	if err != nil || actual != snapshot {
		return workleasev1.ErrInvalid
	}
	return nil
}

func validFencePageVersion(version, pageVersion int, f PublicationFenceV1) bool {
	return wire.CheckVersion(version) == nil && pageVersion == PublicationFencePageVersion &&
		wire.CheckVersion(f.V) == nil && f.Validate() == nil
}

func validFenceInventory(f PublicationFenceV1, outcomes []FenceOutcome, helpers []workbridgev1.HelperKey) bool {
	if outcomes == nil || helpers == nil || !uniqueFenceInventory(outcomes, helpers) {
		return false
	}
	var previousSeq int64
	for _, outcome := range outcomes {
		if outcome.CandidateSeq <= previousSeq || !outcome.validFor(f) {
			return false
		}
		previousSeq = outcome.CandidateSeq
	}
	var previousHelper string
	for _, helper := range helpers {
		if helper.HelperID <= previousHelper || !helper.Valid() {
			return false
		}
		previousHelper = helper.HelperID
	}
	return true
}

func uniqueFenceInventory(outcomes []FenceOutcome, helpers []workbridgev1.HelperKey) bool {
	candidates := make(map[int64]bool, len(outcomes))
	for _, outcome := range outcomes {
		if candidates[outcome.CandidateSeq] {
			return false
		}
		candidates[outcome.CandidateSeq] = true
	}
	ids := make(map[string]bool, len(helpers))
	runKeys := make(map[string]bool, len(helpers))
	for _, helper := range helpers {
		if ids[helper.HelperID] || runKeys[helper.ExpectedCoreRunKey] {
			return false
		}
		ids[helper.HelperID] = true
		runKeys[helper.ExpectedCoreRunKey] = true
	}
	return true
}
