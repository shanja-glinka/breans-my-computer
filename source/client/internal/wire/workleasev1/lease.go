package workleasev1

import (
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

const (
	// HostSyncPathFormat names the signed host sync route.
	HostSyncPathFormat = wire.MachinePathPrefix + "hosts/%s/work-lease:sync"
	// HostSettlePathFormat names the signed host settlement route.
	HostSettlePathFormat = wire.MachinePathPrefix + "hosts/%s/work-lease:settle"
	// SyncPath names the Orchestrator-to-Core issuance route.
	SyncPath = wire.MachinePathPrefix + "work-lease:sync"
	// SettlePath names the Orchestrator-to-Core settlement route.
	SettlePath = wire.MachinePathPrefix + "work-lease:settle"
)

// ParticipantGrant is one frozen participant/runtime/manifest authorization.
type ParticipantGrant struct {
	ParticipantID         string `json:"participantId"`
	AgentID               string `json:"agentId"`
	AgentPolicyGeneration int64  `json:"agentPolicyGeneration"`
	RoleRevision          string `json:"roleRevision"`
	Executor              string `json:"executor"`
	Model                 string `json:"model"`
	Effort                string `json:"effort"`
	ManifestDigest        string `json:"manifestDigest"`
}

func (p ParticipantGrant) valid() bool {
	return ValidIDs(p.ParticipantID, p.AgentID, p.RoleRevision, p.Executor, p.Model, p.Effort) &&
		p.AgentPolicyGeneration > 0 && ValidDigest(p.ManifestDigest)
}

// Budget holds the full lease reservation and its per-start allowance.
type Budget struct {
	Turns         int   `json:"turns"`
	Parallel      int   `json:"parallel"`
	Tokens        int64 `json:"tokens"`
	TokensPerTurn int64 `json:"tokensPerTurn"`
}

func (b Budget) valid() bool {
	return b.Turns > 0 && b.Turns <= MaxTurns && b.Parallel > 0 && b.Parallel <= MaxParallel &&
		b.Parallel <= b.Turns && b.TokensPerTurn > 0 && b.Tokens >= b.TokensPerTurn
}

// Lease is the signed reservation issued by Core to a registered local slot.
type Lease struct {
	LeaseID        string             `json:"leaseId"`
	ProducerSlotID string             `json:"producerSlotId"`
	Host           HostScope          `json:"host"`
	Grant          RouteGrant         `json:"grant"`
	Participants   []ParticipantGrant `json:"participants"`
	ResourceIDs    []string           `json:"resourceIds"`
	Budget         Budget             `json:"budget"`
	IssuedAt       time.Time          `json:"issuedAt"`
	ExpiresAt      time.Time          `json:"expiresAt"`
	// Proof is Core's signature over the entire frozen lease.
	Proof    string `json:"proof"`
	Provider string `json:"provider,omitempty"`
	// Manifests are the frozen manifests of Participants, in the same order, under the same signature: the work core takes the
	// role, character and tools of a local start from here (IMPL-083 phase 4 §4.1). A lease issued without them admits no start.
	Manifests []ManifestV1 `json:"manifests,omitempty"`
}

// ManifestOf returns the frozen manifest of a participant of the lease.
func (l Lease) ManifestOf(p ParticipantGrant) (ManifestV1, bool) {
	for _, m := range l.Manifests {
		if m.Participant == p {
			return m, true
		}
	}
	return ManifestV1{}, false
}

func (l Lease) validManifests() bool {
	if len(l.Manifests) == 0 {
		return true
	}
	if len(l.Manifests) != len(l.Participants) {
		return false
	}
	for i, m := range l.Manifests {
		if wire.CheckVersion(m.V) != nil || m.Participant != l.Participants[i] || m.Scope != l.Grant.Scope || m.Validate() != nil {
			return false
		}
	}
	return true
}

func (l Lease) valid() bool {
	if !ValidIDs(l.LeaseID, l.ProducerSlotID) || !l.Host.Valid() || !l.Grant.Valid() || l.Grant.Route != RouteLocal ||
		!l.Budget.valid() || l.Proof == "" || len(l.Proof) > MaxProofBytes || !ValidTime(l.IssuedAt) || !ValidTime(l.ExpiresAt) || !l.ExpiresAt.After(l.IssuedAt) ||
		l.ExpiresAt.Sub(l.IssuedAt) > MaxLeaseAge || len(l.Participants) == 0 || len(l.Participants) > MaxBatch ||
		len(l.ResourceIDs) > MaxBatch || !ValidIDs(l.ResourceIDs...) {
		return false
	}
	seen := make(map[string]bool, len(l.Participants))
	provider := l.Participants[0].Executor
	if l.Provider != "" && l.Provider != provider {
		return false
	}
	for _, p := range l.Participants {
		if !p.valid() || p.Executor != provider || seen[p.ParticipantID] {
			return false
		}
		seen[p.ParticipantID] = true
	}
	return l.validManifests()
}

// SyncTarget identifies a registered producer slot and its previous issued
// lease, if this is a refresh. Refresh never extends the original budget.
type SyncTarget struct {
	Scope          WorkScope   `json:"scope"`
	ProducerSlotID string      `json:"producerSlotId"`
	LeaseID        string      `json:"leaseId,omitempty"`
	RouteVersion   int         `json:"routeVersion,omitempty"`
	RouteGrant     *RouteGrant `json:"routeGrant,omitempty"`
	Provider       string      `json:"provider,omitempty"`
	// LeaseDigest pins the entire previous immutable lease when refreshing.
	LeaseDigest string `json:"leaseDigest,omitempty"`
}

func (t SyncTarget) valid() bool {
	if !t.Scope.Valid() || !ValidIDs(t.ProducerSlotID) || (t.LeaseID != "" && !ValidIDs(t.LeaseID)) {
		return false
	}
	if t.LeaseDigest != "" && (t.LeaseID == "" || !ValidDigest(t.LeaseDigest)) {
		return false
	}
	if t.RouteVersion == 0 {
		return t.RouteGrant == nil && t.Provider == ""
	}
	return t.RouteVersion == RouteGrantVersion && t.RouteGrant != nil && t.RouteGrant.Valid() &&
		ValidIDs(t.Provider) && t.RouteGrant.Scope == t.Scope &&
		(t.LeaseID == "" || (t.RouteGrant.Route == RouteLocal && ValidDigest(t.LeaseDigest)))
}

func (t SyncTarget) matches(other SyncTarget) bool {
	if t.Scope != other.Scope || t.ProducerSlotID != other.ProducerSlotID || t.LeaseID != other.LeaseID ||
		t.RouteVersion != other.RouteVersion || t.Provider != other.Provider || t.LeaseDigest != other.LeaseDigest {
		return false
	}
	if t.RouteGrant == nil || other.RouteGrant == nil {
		return t.RouteGrant == other.RouteGrant
	}
	return *t.RouteGrant == *other.RouteGrant
}

// MatchesLease checks the pinned reservation before a producer refreshes it.
// The stored lease, rather than a value taken from the refresh response, is the pin.
func (t SyncTarget) MatchesLease(l Lease) bool {
	if !t.valid() || !l.valid() || t.LeaseID != l.LeaseID || t.Scope != l.Grant.Scope || t.ProducerSlotID != l.ProducerSlotID {
		return false
	}
	digest, err := DigestOf(l)
	return err == nil && t.LeaseDigest == digest
}

// SyncRequest carries durable closed acknowledgements alongside slot requests.
type SyncRequest struct {
	wire.Header
	OperationID string       `json:"operationId"`
	Host        HostScope    `json:"host"`
	Targets     []SyncTarget `json:"targets"`
	Closed      []ClosedAck  `json:"closed"`
}

// Validate checks host generations, bounds and the identity of ACK senders.
func (r SyncRequest) Validate() error {
	if !ValidIDs(r.OperationID) || !r.Host.Valid() || len(r.Targets) > MaxBatch || len(r.Closed) > MaxBatch ||
		(len(r.Targets) == 0 && len(r.Closed) == 0) {
		return ErrInvalid
	}
	for _, t := range r.Targets {
		if !t.valid() {
			return ErrInvalid
		}
	}
	for _, a := range r.Closed {
		if a.Host != r.Host || wire.CheckVersion(a.V) != nil || a.Validate() != nil {
			return ErrInvalid
		}
	}
	return nil
}

// SyncOutcome is the distinct result of an issue or refresh attempt.
type SyncOutcome string

const (
	// SyncIssued returns a previously committed lease or a newly issued one.
	SyncIssued SyncOutcome = "issued"
	// SyncRefreshed returns a new freshness check for the same lease.
	SyncRefreshed SyncOutcome = "refreshed"
	// SyncStaleHost denies the host's old generation.
	SyncStaleHost SyncOutcome = "stale_host"
	// SyncStaleCredential denies the old credential version.
	SyncStaleCredential SyncOutcome = "stale_credential" //nolint:gosec // This is a stable outcome code, not a credential.
	// SyncStaleAgent denies the old agent policy.
	SyncStaleAgent SyncOutcome = "stale_agent"
	// SyncClosing denies new authority for a scope being closed.
	SyncClosing SyncOutcome = "closing"
	// SyncBridgeGranted confirms a Bridge allocation without opening a local lease.
	SyncBridgeGranted SyncOutcome = "bridge_granted"
)

// SyncResult carries freshness only for a valid issued slot.
type SyncResult struct {
	Target      SyncTarget  `json:"target"`
	Outcome     SyncOutcome `json:"outcome"`
	Lease       *Lease      `json:"lease,omitempty"`
	FreshnessMS int64       `json:"freshnessMs,omitempty"`
	// FreshnessProof binds the fenced time window to host, slot and sync operation.
	FreshnessProof string `json:"freshnessProof,omitempty"`
	// FreshFrom and FreshUntil are the exact signed window of FreshnessProof, so the host verifies the proof it is
	// given instead of reconstructing Core's clock from FreshnessMS (IMPL-083 phase 4 host runtime).
	FreshFrom  *time.Time `json:"freshFrom,omitempty"`
	FreshUntil *time.Time `json:"freshUntil,omitempty"`
}

// Freshness returns the signed claim of an issued or refreshed result for the sync operation and host it answered.
func (r SyncResult) Freshness(operationID string, host HostScope) (FreshnessClaim, bool) {
	if r.Lease == nil || r.FreshFrom == nil || r.FreshUntil == nil {
		return FreshnessClaim{}, false
	}
	return FreshnessClaim{
		OperationID: operationID, Host: host, Target: r.Target, LeaseID: r.Lease.LeaseID,
		IssuedAt: *r.FreshFrom, NotAfter: *r.FreshUntil,
	}, true
}

// SyncResponse contains exact per-slot results and requested writer fences.
type SyncResponse struct {
	wire.Header
	OperationID string          `json:"operationId"`
	Host        HostScope       `json:"host"`
	Results     []SyncResult    `json:"results"`
	Fences      []Close         `json:"fences"`
	Closed      []ClosedReceipt `json:"closed"`
}

// Validate verifies that denied scopes carry no freshness or lease.
func (r SyncResponse) Validate() error {
	if !ValidIDs(r.OperationID) || !r.Host.Valid() || len(r.Results) > MaxBatch || len(r.Fences) > MaxBatch || len(r.Closed) > MaxBatch {
		return ErrInvalid
	}
	for _, item := range r.Results {
		target := item.Target
		if !target.valid() {
			return ErrInvalid
		}
		switch item.Outcome {
		case SyncIssued, SyncRefreshed:
			if item.Lease == nil || !item.Lease.valid() || item.Lease.Host != r.Host ||
				item.Lease.Grant.Scope != target.Scope || item.Lease.ProducerSlotID != target.ProducerSlotID ||
				item.FreshnessMS < 1 || item.FreshnessMS > MaxFreshness.Milliseconds() || item.FreshnessProof == "" || len(item.FreshnessProof) > MaxProofBytes {
				return ErrInvalid
			}
			if (item.FreshFrom == nil) != (item.FreshUntil == nil) ||
				item.FreshFrom != nil && item.FreshUntil.Sub(*item.FreshFrom).Milliseconds() != item.FreshnessMS {
				return ErrInvalid
			}
			if target.RouteGrant != nil && (*target.RouteGrant != item.Lease.Grant || target.Provider != item.Lease.Provider) {
				return ErrInvalid
			}
			if (item.Outcome == SyncIssued && target.LeaseID != "") ||
				(item.Outcome == SyncRefreshed && target.LeaseID != item.Lease.LeaseID) {
				return ErrInvalid
			}
			if item.Outcome == SyncRefreshed && target.LeaseDigest != "" && !target.MatchesLease(*item.Lease) {
				return ErrInvalid
			}
		case SyncBridgeGranted:
			if target.RouteGrant == nil || target.RouteGrant.Route != RouteBridge || item.Lease != nil ||
				item.FreshnessMS != 0 || item.FreshnessProof != "" || item.FreshFrom != nil || item.FreshUntil != nil {
				return ErrInvalid
			}
		case SyncStaleHost, SyncStaleCredential, SyncStaleAgent, SyncClosing:
			if item.Lease != nil || item.FreshnessMS != 0 || item.FreshnessProof != "" || item.FreshFrom != nil || item.FreshUntil != nil {
				return ErrInvalid
			}
		default:
			return ErrInvalid
		}
	}
	for _, f := range r.Fences {
		if wire.CheckVersion(f.V) != nil || f.Validate() != nil || f.Host != r.Host {
			return ErrInvalid
		}
	}
	for _, ack := range r.Closed {
		if ack.Host != r.Host || !ValidIDs(ack.OperationID) || !ValidDigest(ack.Digest) {
			return ErrInvalid
		}
	}
	return nil
}

// ClosedReceipt records exact acceptance of a host writer close report by Core.
type ClosedReceipt struct {
	OperationID string    `json:"operationId"`
	Host        HostScope `json:"host"`
	Digest      string    `json:"digest"`
}

// Matches checks the entire committed report including its writer inventories.
func (a ClosedReceipt) Matches(sent ClosedAck) bool {
	digest, err := DigestOf(sent)
	return err == nil && sent.Validate() == nil && wire.CheckVersion(sent.V) == nil &&
		a.OperationID == sent.OperationID && a.Host == sent.Host && a.Digest == digest
}

// Matches reports whether responses and close receipts belong to the exact sync.
func (r SyncResponse) Matches(req SyncRequest) bool {
	if wire.CheckVersion(r.V) != nil || wire.CheckVersion(req.V) != nil || r.Validate() != nil || req.Validate() != nil ||
		r.OperationID != req.OperationID || r.Host != req.Host || len(r.Results) != len(req.Targets) {
		return false
	}
	for i, result := range r.Results {
		if !result.Target.matches(req.Targets[i]) {
			return false
		}
		if result.Outcome == SyncRefreshed && !req.Targets[i].MatchesLease(*result.Lease) {
			return false
		}
	}
	for _, receipt := range r.Closed {
		if !slices.ContainsFunc(req.Closed, receipt.Matches) {
			return false
		}
	}
	return true
}
