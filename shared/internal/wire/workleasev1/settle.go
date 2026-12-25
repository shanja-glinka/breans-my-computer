package workleasev1

import (
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// AttemptReport binds a compact terminal revision to its lease and debit.
type AttemptReport struct {
	LeaseID  string          `json:"leaseId"`
	Debit    int64           `json:"debit"`
	Terminal LocalTerminalV1 `json:"terminal"`
	Digest   string          `json:"digest"`
}

func (r AttemptReport) valid() bool {
	digest, err := DigestOf(r.Terminal)
	return err == nil && ValidIDs(r.LeaseID) && r.Debit > 0 && r.Debit <= MaxTurns &&
		wire.CheckVersion(r.Terminal.V) == nil && r.Terminal.Validate() == nil && digest == r.Digest
}

// ExpectedNoSend is the broker, attempt and closing operation pinned by the
// receiving ledger. It is not taken from the report being verified.
type ExpectedNoSend struct {
	Scope              WorkScope
	ExecutionRequestID string
	BrokerInstance     string
	OperationID        string
}

// MatchesNoSend verifies a refund against the attempt's recorded operation.
func (r AttemptReport) MatchesNoSend(expected ExpectedNoSend) bool {
	p := r.Terminal.NoSendProof
	return r.valid() && p != nil && p.Scope != nil && *p.Scope == expected.Scope &&
		p.ExecutionRequestID == expected.ExecutionRequestID && p.BrokerInstance == expected.BrokerInstance &&
		p.OperationID == expected.OperationID
}

// ReportAck identifies one committed attempt revision and digest.
type ReportAck struct {
	LeaseID            string `json:"leaseId"`
	ExecutionRequestID string `json:"executionRequestId"`
	ReportRevision     int64  `json:"reportRevision"`
	Digest             string `json:"digest"`
}

func (a ReportAck) valid() bool {
	return ValidIDs(a.LeaseID, a.ExecutionRequestID) && a.ReportRevision > 0 && ValidDigest(a.Digest)
}

// Matches reports whether this acknowledgement names the exact report.
func (a ReportAck) Matches(r AttemptReport) bool {
	return r.valid() && a.valid() && a.LeaseID == r.LeaseID && a.ExecutionRequestID == r.Terminal.ExecutionRequestID &&
		a.ReportRevision == r.Terminal.ReportRevision && a.Digest == r.Digest
}

// LeaseClose records the entire debit ledger once a producer has closed.
type LeaseClose struct {
	LeaseID   string           `json:"leaseId"`
	Scope     WorkScope        `json:"scope"`
	Producer  ProducerCloseAck `json:"producer"`
	MaxDebits int64            `json:"maxDebits"`
	Entries   []AttemptReport  `json:"entries"`
	Digest    string           `json:"digest"`
}

// LedgerDigest returns the digest over the full close before its digest is added.
func (c LeaseClose) LedgerDigest() (string, error) {
	c.Digest = ""
	return DigestOf(c)
}

func (c LeaseClose) valid() bool {
	if !ValidIDs(c.LeaseID) || !c.Scope.Valid() || wire.CheckVersion(c.Producer.V) != nil ||
		c.Producer.Validate() != nil || c.Producer.LeaseID != c.LeaseID || c.Producer.Scope != c.Scope ||
		c.Producer.CloseMode != ProcessClosed || c.Entries == nil || c.MaxDebits != int64(len(c.Entries)) || c.MaxDebits > MaxTurns {
		return false
	}
	seen := make(map[string]bool, len(c.Entries))
	for i, r := range c.Entries {
		id := r.Terminal.ExecutionRequestID
		if !r.valid() || r.LeaseID != c.LeaseID || r.Debit != int64(i)+1 || seen[id] {
			return false
		}
		if key := r.Terminal.FinalActionKey; key != nil && key.WorkID != c.Scope.WorkID {
			return false
		}
		if proof := r.Terminal.NoSendProof; proof != nil && (proof.BrokerInstance != c.Producer.Host.BrokerInstance ||
			(proof.Scope != nil && *proof.Scope != c.Scope)) {
			return false
		}
		seen[id] = true
	}
	digest, err := c.LedgerDigest()
	return err == nil && digest == c.Digest
}

// LeaseCloseAck acknowledges application of a complete close ledger.
type LeaseCloseAck struct {
	LeaseID        string    `json:"leaseId"`
	Scope          WorkScope `json:"scope"`
	OperationID    string    `json:"operationId"`
	BrokerInstance string    `json:"brokerInstance"`
	LedgerDigest   string    `json:"ledgerDigest"`
}

// Matches reports whether the ACK names the full accepted ledger.
func (a LeaseCloseAck) Matches(c LeaseClose) bool {
	return c.valid() && a.LeaseID == c.LeaseID && a.Scope == c.Scope && a.OperationID == c.Producer.OperationID &&
		a.BrokerInstance == c.Producer.Host.BrokerInstance && a.LedgerDigest == c.Digest
}

// SettleRequest carries independent report revisions and completed lease ledgers.
type SettleRequest struct {
	wire.Header
	OperationID string          `json:"operationId"`
	Host        HostScope       `json:"host"`
	Reports     []AttemptReport `json:"reports"`
	Closes      []LeaseClose    `json:"closes"`
	// SlotCloses are allowed only on the Orchestrator-to-Core route.
	SlotCloses []ProducerSlotClose `json:"slotCloses,omitempty"`
}

// Validate verifies the shape and digests before touching the accounting ledger.
func (r SettleRequest) Validate() error {
	if !ValidIDs(r.OperationID) || !r.Host.Valid() || len(r.Reports) > MaxBatch || len(r.Closes) > MaxBatch ||
		len(r.SlotCloses) > MaxBatch || (len(r.Reports) == 0 && len(r.Closes) == 0 && len(r.SlotCloses) == 0) {
		return ErrInvalid
	}
	for _, report := range r.Reports {
		if !report.valid() || (report.Terminal.NoSendProof != nil && report.Terminal.NoSendProof.BrokerInstance != r.Host.BrokerInstance) {
			return ErrInvalid
		}
	}
	for _, closeLedger := range r.Closes {
		if !closeLedger.valid() || closeLedger.Producer.Host != r.Host {
			return ErrInvalid
		}
	}
	seen := make(map[slotTombstoneKey]bool, len(r.SlotCloses))
	for _, proof := range r.SlotCloses {
		key := proof.tombstoneKey()
		if proof.Validate() != nil || proof.Fence.Host != r.Host || seen[key] {
			return ErrInvalid
		}
		seen[key] = true
	}
	return nil
}

// MatchesNoSendOperations checks the pinned ledger before accounting for any
// no-send reports, including entries inside a complete close.
func (r SettleRequest) MatchesNoSendOperations(expected map[string]ExpectedNoSend) bool {
	if wire.CheckVersion(r.V) != nil || r.Validate() != nil {
		return false
	}
	matches := func(report AttemptReport) bool {
		if report.Terminal.NoSendProof == nil {
			return true
		}
		want, ok := expected[report.Terminal.ExecutionRequestID]
		return ok && report.MatchesNoSend(want)
	}
	if !allReportsMatch(r.Reports, matches) {
		return false
	}
	for _, closeLedger := range r.Closes {
		if !allReportsMatch(closeLedger.Entries, matches) {
			return false
		}
	}
	return true
}

func allReportsMatch(reports []AttemptReport, match func(AttemptReport) bool) bool {
	for _, report := range reports {
		if !match(report) {
			return false
		}
	}
	return true
}

// ValidateHost checks settlement on the personal-host route, where only
// actual host reports and ledgers are accepted.
func (r SettleRequest) ValidateHost() error {
	if r.SlotCloses != nil {
		return ErrInvalid
	}
	return r.Validate()
}

// ProducerSlotCloseAck is Core's durable outcome for the exact tombstone.
// ReleasedLeaseID is present only when Core released a lease under a
// never-handed-out proof, and absent when the slot had no lease.
type ProducerSlotCloseAck struct {
	wire.Header
	Proof           ProducerSlotClose `json:"proof"`
	ReleasedLeaseID string            `json:"releasedLeaseId,omitempty"`
	Outcome         SlotCloseOutcome  `json:"outcome,omitempty"`
}

// SlotCloseOutcome identifies the single accounting result of a slot close.
type SlotCloseOutcome string

const (
	// SlotReleased confirms release of one exact historical lease.
	SlotReleased SlotCloseOutcome = "released"
	// SlotNoLease confirms no lease had been issued for the tombstoned slot.
	SlotNoLease SlotCloseOutcome = "no_lease"
	// SlotRevoked confirms revocation without releasing a reserve.
	SlotRevoked SlotCloseOutcome = "revoked"
)

// Validate requires the same tombstone and a compatible accounting outcome.
func (a ProducerSlotCloseAck) Validate() error {
	if wire.CheckVersion(a.V) != nil || a.Proof.Validate() != nil {
		return ErrInvalid
	}
	switch a.Outcome {
	case SlotReleased, "":
		// Older recorded positive ACKs explicitly carried the released ID.
		if a.Proof.Disposition == ProducerSlotNeverHandedOut && ValidIDs(a.ReleasedLeaseID) &&
			(a.Proof.LeaseID == "" || a.Proof.LeaseID == a.ReleasedLeaseID) {
			return nil
		}
	case SlotNoLease:
		if a.Proof.Disposition == ProducerSlotNeverHandedOut && a.Proof.LeaseID == "" && a.ReleasedLeaseID == "" {
			return nil
		}
	case SlotRevoked:
		if a.Proof.Disposition == ProducerSlotRevoked && a.ReleasedLeaseID == "" {
			return nil
		}
	}
	return ErrInvalid
}

// Matches reports whether Core committed this exact slot close proof.
func (a ProducerSlotCloseAck) Matches(r ProducerSlotClose) bool {
	return a.Validate() == nil && a.Proof == r
}

// SettleResponse can acknowledge only the subset actually committed by Core.
type SettleResponse struct {
	wire.Header
	OperationID string                 `json:"operationId"`
	Host        HostScope              `json:"host"`
	Reports     []ReportAck            `json:"reports"`
	Closes      []LeaseCloseAck        `json:"closes"`
	SlotAcks    []ProducerSlotCloseAck `json:"slotAcks,omitempty"`
}

// Validate checks the exact identity required for each accepted entry.
func (r SettleResponse) Validate() error {
	if !ValidIDs(r.OperationID) || !r.Host.Valid() || r.Reports == nil || r.Closes == nil ||
		len(r.Reports) > MaxBatch || len(r.Closes) > MaxBatch || len(r.SlotAcks) > MaxBatch {
		return ErrInvalid
	}
	for _, a := range r.Reports {
		if !a.valid() {
			return ErrInvalid
		}
	}
	for _, a := range r.Closes {
		if !ValidIDs(a.LeaseID, a.OperationID, a.BrokerInstance) || !a.Scope.Valid() || !ValidDigest(a.LedgerDigest) {
			return ErrInvalid
		}
	}
	seen := make(map[slotTombstoneKey]bool, len(r.SlotAcks))
	for _, a := range r.SlotAcks {
		key := a.Proof.tombstoneKey()
		if a.Validate() != nil || a.Proof.Fence.Host != r.Host || seen[key] {
			return ErrInvalid
		}
		seen[key] = true
	}
	return nil
}

type slotTombstoneKey struct {
	SlotID      string
	OperationID string
}

func (r ProducerSlotClose) tombstoneKey() slotTombstoneKey {
	return slotTombstoneKey{r.ProducerSlotID, r.Fence.OperationID}
}

// Matches reports whether the response contains only ACKs for this batch.
// Omitted entries remain queued, including an omitted close ledger.
func (r SettleResponse) Matches(req SettleRequest) bool {
	if wire.CheckVersion(r.V) != nil || wire.CheckVersion(req.V) != nil || r.Validate() != nil || req.Validate() != nil ||
		r.OperationID != req.OperationID || r.Host != req.Host {
		return false
	}
	for _, ack := range r.Reports {
		if !slices.ContainsFunc(req.Reports, ack.Matches) {
			return false
		}
	}
	for _, ack := range r.Closes {
		if !slices.ContainsFunc(req.Closes, ack.Matches) {
			return false
		}
	}
	for _, ack := range r.SlotAcks {
		if !slices.ContainsFunc(req.SlotCloses, ack.Matches) {
			return false
		}
	}
	return true
}
