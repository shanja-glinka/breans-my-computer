package workleasev1

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire"

// CloseMode identifies the writer barrier proven by a close.
type CloseMode string

const (
	// NewInputClosed leaves replies to tool calls of the existing turn available.
	NewInputClosed CloseMode = "new_input_closed"
	// ProcessClosed proves the old process and its conflicting writers are closed.
	ProcessClosed CloseMode = "process_closed"
	// TurnStopped proves closure of a specific turn and its writers.
	TurnStopped CloseMode = "turn_stopped"
)

// Policy identifies the generation affected by a revoke.
type Policy string

const (
	// AgentPolicy fences new inputs of a disabled or changed agent.
	AgentPolicy Policy = "agent"
	// BindingPolicy fences the old binding.
	BindingPolicy Policy = "binding"
	// HostPolicy fences an old host policy.
	HostPolicy Policy = "host"
	// ProviderScopePolicy fences an old provider scope.
	ProviderScopePolicy Policy = "provider_scope"
	// CredentialPolicy fences a rotated credential.
	CredentialPolicy Policy = "credential"
	// RoutePolicy fences an old route.
	RoutePolicy Policy = "route"
	// StopPolicy fences a stopped Work.
	StopPolicy Policy = "stop"
	// CancelPolicy fences a cancelled attempt.
	CancelPolicy Policy = "cancel"
	// PausePolicy fences an old pause generation.
	PausePolicy Policy = "pause"
	// MoodPolicy fences the old conversation context.
	MoodPolicy Policy = "mood"
)

// SuccessionSubject marks the close of a route whose only fault is a retired model (D-218): the host takes no new input of the route
// at once and lets the turn that already runs finish. A host that does not know the mark stops the turn, as for any other route close.
const SuccessionSubject = "model_succession"

// Close is the committed request to revoke one generation of producer authority.
type Close struct {
	wire.Header
	OperationID        string    `json:"operationId"`
	Scope              WorkScope `json:"scope"`
	Host               HostScope `json:"host"`
	Policy             Policy    `json:"policy"`
	PolicySubjectID    string    `json:"policySubjectId,omitempty"`
	OldGeneration      int64     `json:"oldGeneration"`
	NewGeneration      int64     `json:"newGeneration"`
	ExecutionRequestID string    `json:"executionRequestId,omitempty"`
	CloseMode          CloseMode `json:"closeMode"`
}

// Drains reports whether the running turns of the closed route finish on their own.
func (f Close) Drains() bool {
	return f.Policy == RoutePolicy && f.PolicySubjectID == SuccessionSubject
}

// Validate checks a generation transition and the required fence strength.
func (f Close) Validate() error {
	if !ValidIDs(f.OperationID) || !f.Scope.Valid() || !f.Host.Valid() ||
		f.OldGeneration < 0 || f.NewGeneration <= f.OldGeneration ||
		(f.PolicySubjectID != "" && !ValidIDs(f.PolicySubjectID)) ||
		(f.ExecutionRequestID != "" && !ValidIDs(f.ExecutionRequestID)) {
		return ErrInvalid
	}
	switch f.CloseMode {
	case NewInputClosed, ProcessClosed:
	case TurnStopped:
		if !ValidIDs(f.ExecutionRequestID) {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	switch f.Policy {
	case AgentPolicy, PausePolicy, MoodPolicy:
		if !ValidIDs(f.PolicySubjectID) {
			return ErrInvalid
		}
	case BindingPolicy, HostPolicy, ProviderScopePolicy, CredentialPolicy, StopPolicy, RoutePolicy:
		if f.CloseMode != ProcessClosed || f.ExecutionRequestID != "" {
			return ErrInvalid
		}
	case CancelPolicy:
		if f.CloseMode == NewInputClosed || !ValidIDs(f.ExecutionRequestID) {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

// ClosedAck proves that a specific broker committed the fence and closed the
// requested class of writer. Empty inventories must be explicit arrays.
type ClosedAck struct {
	Close
	Digest        string   `json:"digest"`
	ClosedWriters []string `json:"closedWriters"`
	Attempts      []string `json:"attempts"`
}

// Validate checks the echoed fence, inventories and canonical request digest.
func (a ClosedAck) Validate() error {
	if err := a.Close.Validate(); err != nil {
		return err
	}
	if a.ClosedWriters == nil || a.Attempts == nil || len(a.ClosedWriters) > MaxBatch || len(a.Attempts) > MaxBatch ||
		!ValidIDs(a.ClosedWriters...) || !ValidIDs(a.Attempts...) || !ValidDigest(a.Digest) {
		return ErrInvalid
	}
	digest, err := DigestOf(a.Close)
	if err != nil || digest != a.Digest {
		return ErrInvalid
	}
	return nil
}

// Matches reports whether the ACK proves the exact requested writer barrier.
func (a ClosedAck) Matches(f Close) bool {
	return wire.CheckVersion(f.V) == nil && a.Close == f && a.Validate() == nil
}

// StopFence is the Work-wide broker stop request.
type StopFence struct {
	Close
}

// Validate checks the Work-wide process barrier.
func (f StopFence) Validate() error {
	if f.Policy != StopPolicy {
		return ErrInvalid
	}
	return f.Close.Validate()
}

// ProducerClose asks a broker to drain a specific registered producer slot.
type ProducerClose struct {
	Close
	ProducerSlotID string `json:"producerSlotId"`
	LeaseID        string `json:"leaseId"`
}

// Validate checks the slot and the enclosing policy fence.
func (f ProducerClose) Validate() error {
	if !ValidIDs(f.ProducerSlotID, f.LeaseID) {
		return ErrInvalid
	}
	return f.Close.Validate()
}

// ProducerCloseAck proves a closing barrier for a specific lease and slot.
type ProducerCloseAck struct {
	ClosedAck
	ProducerSlotID string `json:"producerSlotId"`
	LeaseID        string `json:"leaseId"`
	ProducerDigest string `json:"producerDigest"`
}

// Validate checks the underlying barrier and exact producer request digest.
func (a ProducerCloseAck) Validate() error {
	request := ProducerClose{Close: a.Close, ProducerSlotID: a.ProducerSlotID, LeaseID: a.LeaseID}
	digest, err := DigestOf(request)
	if err != nil || a.ProducerDigest != digest || request.Validate() != nil {
		return ErrInvalid
	}
	return a.ClosedAck.Validate()
}

// Matches reports whether this ACK proves the closure of the exact slot.
func (a ProducerCloseAck) Matches(request ProducerClose) bool {
	return a.ProducerSlotID == request.ProducerSlotID && a.LeaseID == request.LeaseID &&
		a.ClosedAck.Matches(request.Close) && a.Validate() == nil
}

// ProducerSlotCloseVersion selects the Orchestrator-to-Core tombstone proof.
const ProducerSlotCloseVersion = 2

// ProducerSlotDisposition identifies the proof Orchestrator committed.
type ProducerSlotDisposition string

const (
	// ProducerSlotRevoked closes new authority without proving old writers closed.
	ProducerSlotRevoked ProducerSlotDisposition = "revoked"
	// ProducerSlotNeverHandedOut proves the slot was tombstoned before it could be handed out.
	ProducerSlotNeverHandedOut ProducerSlotDisposition = "never_handed_out"
)

// ProducerSlotClose is Orchestrator's committed tombstone proof for one
// registered slot and original scope. The machine assertion authenticates
// Orchestrator. Core compares the exact slot and generation to its ledger.
type ProducerSlotClose struct {
	wire.Header
	SlotCloseVersion int                     `json:"slotCloseVersion"`
	Fence            Close                   `json:"fence"`
	ProducerSlotID   string                  `json:"producerSlotId"`
	Provider         string                  `json:"provider"`
	LeaseID          string                  `json:"leaseId,omitempty"`
	Disposition      ProducerSlotDisposition `json:"disposition"`
	ProofDigest      string                  `json:"proofDigest"`
}

// TombstoneDigest computes the canonical digest of the committed proof.
func (c ProducerSlotClose) TombstoneDigest() (string, error) {
	c.ProofDigest = ""
	return DigestOf(c)
}

// Validate checks the exact generation, slot and disposition proof.
func (c ProducerSlotClose) Validate() error {
	f := c.Fence
	if wire.CheckVersion(c.V) != nil || c.SlotCloseVersion != ProducerSlotCloseVersion ||
		wire.CheckVersion(f.V) != nil || f.Validate() != nil || f.ExecutionRequestID != "" ||
		!ValidIDs(c.ProducerSlotID, c.Provider) || (c.LeaseID != "" && !ValidIDs(c.LeaseID)) ||
		!c.validGeneration() {
		return ErrInvalid
	}
	switch c.Disposition {
	case ProducerSlotRevoked, ProducerSlotNeverHandedOut:
	default:
		return ErrInvalid
	}
	digest, err := c.TombstoneDigest()
	if err != nil || c.ProofDigest != digest {
		return ErrInvalid
	}
	return nil
}

func (c ProducerSlotClose) validGeneration() bool {
	f := c.Fence
	switch f.Policy {
	case HostPolicy:
		return f.OldGeneration == f.Host.HostPolicyGeneration
	case ProviderScopePolicy:
		return f.OldGeneration == f.Host.ProviderScopeGeneration
	case CredentialPolicy:
		return f.OldGeneration == f.Host.CredentialVersion
	case BindingPolicy:
		return f.OldGeneration == f.Scope.BindingEpoch
	case RoutePolicy:
		return f.OldGeneration == f.Scope.RouteEpoch
	case AgentPolicy, StopPolicy, PausePolicy, MoodPolicy:
		// The relevant generation is held by the policy owner, not HostScope.
		return true
	}
	return false
}
