package workbridgev1

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

const (
	// CloseProtocol names the Bridge route and helper fence protocol.
	CloseProtocol = "bridge_close_v1"
	// BridgeClosePath is the signed Core-to-Orchestrator close route.
	BridgeClosePath = wire.MachinePathPrefix + "work-bridge:close"
	// HelperClosePath closes a Work helper even before a job exists.
	HelperClosePath = wire.MachinePathPrefix + "work-bridge:helper-close"
)

// BridgeRunKey names a frozen run, including old keys with no route proof.
type BridgeRunKey struct {
	OriginCore         string `json:"originCore"`
	CoreRunID          string `json:"coreRunId"`
	ExecutionRequestID string `json:"executionRequestId"`
	SpecDigest         string `json:"specDigest"`
}

func (k BridgeRunKey) valid() bool {
	return workleasev1.ValidIDs(k.OriginCore, k.CoreRunID, k.ExecutionRequestID) && workleasev1.ValidDigest(k.SpecDigest)
}

// BridgeCloseV1 fixes a route fence and the exact set of already accepted runs.
type BridgeCloseV1 struct {
	wire.Header
	OperationID   string         `json:"operationId"`
	OwnerID       string         `json:"ownerId"`
	WorkID        string         `json:"workId"`
	OldRouteEpoch int64          `json:"oldRouteEpoch"`
	ScopeDigest   string         `json:"scopeDigest"`
	Runs          []BridgeRunKey `json:"runs"`
}

// Validate checks the frozen scope and unique run keys.
func (r BridgeCloseV1) Validate() error {
	if !workleasev1.ValidIDs(r.OperationID, r.OwnerID, r.WorkID) || r.OldRouteEpoch < 1 ||
		!workleasev1.ValidDigest(r.ScopeDigest) || r.Runs == nil || len(r.Runs) > workleasev1.MaxBatch {
		return workleasev1.ErrInvalid
	}
	seen := make(map[string]bool, len(r.Runs))
	for _, k := range r.Runs {
		if !k.valid() || seen[k.CoreRunID] {
			return workleasev1.ErrInvalid
		}
		seen[k.CoreRunID] = true
	}
	return nil
}

// BridgeDisposition describes the receiver's committed classification of a run.
type BridgeDisposition string

const (
	// NeverAdmitted proves the exact run key was tombstoned without a job.
	NeverAdmitted BridgeDisposition = "never_admitted"
	// Quarantined records the intake fence while the possible writer remains unresolved.
	Quarantined BridgeDisposition = "quarantined"
	// TerminalNoSend proves a job ended before it could dispatch.
	TerminalNoSend BridgeDisposition = "terminal_no_send"
	// BridgeTerminal records a terminal job with possible usage or effect.
	BridgeTerminal BridgeDisposition = "terminal"
)

// BridgeNoSendProof identifies a proof from the job or attempt writer.
type BridgeNoSendProof struct {
	JobID       string `json:"jobId"`
	AttemptID   string `json:"attemptId,omitempty"`
	ProofDigest string `json:"proofDigest"`
}

func (d BridgeDisposition) valid(p *BridgeNoSendProof) bool {
	switch d {
	case NeverAdmitted, Quarantined, BridgeTerminal:
		return p == nil
	case TerminalNoSend:
		return p != nil && workleasev1.ValidIDs(p.JobID) &&
			(p.AttemptID == "" || workleasev1.ValidIDs(p.AttemptID)) && workleasev1.ValidDigest(p.ProofDigest)
	}
	return false
}

// BridgeRunClosed is the exact result for one run key.
type BridgeRunClosed struct {
	CoreRunID     string             `json:"coreRunId"`
	RequestDigest string             `json:"requestDigest"`
	Disposition   BridgeDisposition  `json:"disposition"`
	CloseRevision int64              `json:"closeRevision"`
	NoSendProof   *BridgeNoSendProof `json:"noSendProof,omitempty"`
}

// BridgeCloseAckV1 acknowledges the committed fence and each run separately.
type BridgeCloseAckV1 struct {
	wire.Header
	OperationID   string            `json:"operationId"`
	WorkID        string            `json:"workId"`
	OldRouteEpoch int64             `json:"oldRouteEpoch"`
	ScopeDigest   string            `json:"scopeDigest"`
	Runs          []BridgeRunClosed `json:"runs"`
}

// Validate checks ACK identities, dispositions and no-send evidence.
func (a BridgeCloseAckV1) Validate() error {
	if !workleasev1.ValidIDs(a.OperationID, a.WorkID) || a.OldRouteEpoch < 1 ||
		!workleasev1.ValidDigest(a.ScopeDigest) || a.Runs == nil || len(a.Runs) > workleasev1.MaxBatch {
		return workleasev1.ErrInvalid
	}
	seen := make(map[string]bool, len(a.Runs))
	for _, k := range a.Runs {
		if !workleasev1.ValidIDs(k.CoreRunID) || !workleasev1.ValidDigest(k.RequestDigest) || k.CloseRevision < 1 ||
			!k.Disposition.valid(k.NoSendProof) || seen[k.CoreRunID] {
			return workleasev1.ErrInvalid
		}
		seen[k.CoreRunID] = true
	}
	return nil
}

// Matches reports whether all the ACK entries cover the exact request in order.
func (a BridgeCloseAckV1) Matches(r BridgeCloseV1) bool {
	if wire.CheckVersion(a.V) != nil || wire.CheckVersion(r.V) != nil || a.Validate() != nil || r.Validate() != nil ||
		a.OperationID != r.OperationID || a.WorkID != r.WorkID || a.OldRouteEpoch != r.OldRouteEpoch ||
		a.ScopeDigest != r.ScopeDigest || len(a.Runs) != len(r.Runs) {
		return false
	}
	for i, closed := range a.Runs {
		digest, err := workleasev1.DigestOf(r.Runs[i])
		if err != nil || closed.CoreRunID != r.Runs[i].CoreRunID || closed.RequestDigest != digest {
			return false
		}
	}
	return true
}

// Complete reports whether the exact ACK resolves every old writer.
func (a BridgeCloseAckV1) Complete(r BridgeCloseV1) bool {
	if !a.Matches(r) {
		return false
	}
	for _, closed := range a.Runs {
		if closed.Disposition == Quarantined {
			return false
		}
	}
	return true
}

// ParentFence identifies a judged Work-wide stop or one cancelled attempt.
type ParentFence struct {
	Scope                    workleasev1.WorkScope `json:"scope"`
	ParentExecutionRequestID string                `json:"parentExecutionRequestId,omitempty"`
	StopEpoch                int64                 `json:"stopEpoch"`
	CancelEpoch              int64                 `json:"cancelEpoch"`
}

// Valid checks the epochs appropriate to a Work-wide or attempt fence.
func (f ParentFence) Valid() bool {
	if !f.Scope.Valid() || f.StopEpoch < 0 || f.CancelEpoch < 0 {
		return false
	}
	if f.ParentExecutionRequestID == "" {
		return f.StopEpoch > 0 && f.CancelEpoch == 0
	}
	return workleasev1.ValidIDs(f.ParentExecutionRequestID) && f.CancelEpoch > 0
}

// HelperKey identifies a committed binding, even before an admission.
type HelperKey struct {
	HelperID           string `json:"helperId"`
	ExpectedCoreRunKey string `json:"expectedCoreRunKey"`
}

// Valid checks the identities of the helper and its expected run.
func (k HelperKey) Valid() bool {
	return workleasev1.ValidIDs(k.HelperID, k.ExpectedCoreRunKey)
}

// HelperCloseV1 installs both parent and helper tombstones before lookup.
type HelperCloseV1 struct {
	wire.Header
	ParentFence
	HelperKey
	OperationID string `json:"operationId"`
}

// Validate checks the identities that must be closed before lookup.
func (r HelperCloseV1) Validate() error {
	if !r.ParentFence.Valid() || !r.HelperKey.Valid() || !workleasev1.ValidIDs(r.OperationID) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// HelperCloseAckV1 proves a committed parent and helper close for one key.
type HelperCloseAckV1 struct {
	HelperCloseV1
	Digest        string             `json:"digest"`
	CloseRevision int64              `json:"closeRevision"`
	Disposition   BridgeDisposition  `json:"disposition"`
	NoSendProof   *BridgeNoSendProof `json:"noSendProof,omitempty"`
}

// Validate checks the digest and disposition of a committed helper close.
func (a HelperCloseAckV1) Validate() error {
	digest, err := workleasev1.DigestOf(a.HelperCloseV1)
	if err != nil || a.HelperCloseV1.Validate() != nil || digest != a.Digest ||
		a.CloseRevision < 1 || !a.Disposition.valid(a.NoSendProof) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches checks the exact parent and expected run key before accepting an ACK.
func (a HelperCloseAckV1) Matches(r HelperCloseV1) bool {
	return wire.CheckVersion(a.V) == nil && a.HelperCloseV1 == r && a.Validate() == nil
}

// Complete reports whether the exact ACK resolves this helper's old writer.
func (a HelperCloseAckV1) Complete(r HelperCloseV1) bool {
	return a.Matches(r) && a.Disposition != Quarantined
}
