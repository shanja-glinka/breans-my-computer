package contextstate

// SyntheticFileContract names the only verified native-files contract: the
// non-production synthetic transcript fixture. [NativeBinding.Validate] accepts
// no other layout.
const SyntheticFileContract = "native-files:synthetic-transcript-v1"

// ContinuationOutcome is the provenance of one turn's provider context (PC-A05).
type ContinuationOutcome string

// Continuation outcomes. Resumed admits a native continuation whose files are
// still to be verified by the host that owns them; restored means those files
// were verified and restored into a fresh isolated directory. Reconstructed
// starts a new provider state from the complete canonical input, and blocked
// refuses a delta input that has no compatible native basis.
const (
	ContinuationResumed       ContinuationOutcome = "resumed"
	ContinuationRestored      ContinuationOutcome = "restored"
	ContinuationReconstructed ContinuationOutcome = "reconstructed"
	ContinuationBlocked       ContinuationOutcome = "blocked"
)

// NativeStateStatus is what the deciding owner knows about the referenced files.
type NativeStateStatus string

// Native state statuses.
const (
	// NativeStateAbsent means no accepted reference exists for the session.
	NativeStateAbsent NativeStateStatus = "absent"
	// NativeStateUnusable means a reference exists but its files are missing,
	// incomplete or fail their sealed digests.
	NativeStateUnusable NativeStateStatus = "unusable"
	// NativeStateAccepted means the current holder recorded the reference; its
	// files have not yet been verified by the host that owns them.
	NativeStateAccepted NativeStateStatus = "accepted"
	// NativeStateRestored means every sealed byte was verified and published
	// into a fresh isolated directory for this turn.
	NativeStateRestored NativeStateStatus = "restored"
)

// Continuation reasons. They are stable machine codes, never provider text.
const (
	ReasonNoVerifiedContract = "no_verified_contract"
	ReasonStateAbsent        = "native_state_absent"
	ReasonStateUnusable      = "native_state_unusable"
	ReasonScopeChanged       = "scope_changed"
	ReasonPrincipalChanged   = "principal_changed"
	ReasonAuthorityChanged   = "authority_changed"
	ReasonRuntimeChanged     = "runtime_changed"
	ReasonHostChanged        = "host_changed"
	ReasonVisibilityChanged  = "visibility_changed"
	ReasonCoverageMismatch   = "coverage_mismatch"
	// ReasonCompleteInput: a complete canonical snapshot never rides on native
	// history, which would duplicate the covered context (PC-T18).
	ReasonCompleteInput = "complete_input"
)

// ContinuationRequest is the evidence of one continuation decision. Prior is the
// passport sealed with the accepted state and Current the admitted passport of
// this turn; an owner fills the same fields of both, so a field it cannot know
// compares equal and stays the responsibility of the owner that knows it.
type ContinuationRequest struct {
	Prior   *NativeBinding
	Current NativeBinding
	State   NativeStateStatus
	// BaseRevisionID is the covered revision a delta input extends. Empty means
	// the input is the complete canonical snapshot of PC-A04.
	BaseRevisionID string
}

// ResultProvenance is the part of a host result receipt that records
// continuation provenance beyond the outcome token: the reason and the
// tentative sealed reference. Only the Orchestrator's current holder of the
// session may accept that reference; it never authorizes a send by itself.
type ResultProvenance struct {
	ContinuationReason string           `json:"continuationReason,omitempty"`
	NativeState        *NativeReference `json:"nativeState,omitempty"`
}

// Continuation is a decision with its provenance reason; Reason is empty only
// for a native continuation.
type Continuation struct {
	Outcome ContinuationOutcome
	Reason  string
}

// Native reports whether the turn continues provider native state.
func (c Continuation) Native() bool {
	return c.Outcome == ContinuationResumed || c.Outcome == ContinuationRestored
}

// DecideContinuation chooses resume, restore, reconstruction or a block (PC-A05
// steps 2–5). Only the explicit synthetic file contract may continue natively;
// official runtimes have no verified export/resume contract and always get
// [ReasonNoVerifiedContract]. A changed scope, principal, authority, runtime,
// host or visibility epoch, missing or tampered files, and a coverage mismatch
// all refuse native continuation. A complete input is then reconstructed; a
// delta input lacks the canonical basis and is blocked rather than imitated.
// Session and host generations, the provider handle and the covered revision
// itself are not compared: coverage is decided by BaseRevisionID.
func DecideContinuation(r ContinuationRequest) Continuation {
	delta := r.BaseRevisionID != ""
	reason := r.refusal()
	if reason == "" {
		switch r.State {
		case NativeStateAccepted:
			return Continuation{Outcome: ContinuationResumed}
		case NativeStateRestored:
			return Continuation{Outcome: ContinuationRestored}
		default:
			reason = ReasonStateUnusable
		}
	}
	if delta {
		return Continuation{Outcome: ContinuationBlocked, Reason: reason}
	}
	return Continuation{Outcome: ContinuationReconstructed, Reason: reason}
}

func (r ContinuationRequest) refusal() string {
	if !verifiedNativeContract(r.Current) {
		return ReasonNoVerifiedContract
	}
	if r.State == NativeStateUnusable && r.Prior == nil {
		// The reference exists but even its sealed passport is unreadable.
		return ReasonStateUnusable
	}
	present := r.Prior != nil && r.State != NativeStateAbsent
	if present {
		if !verifiedNativeContract(*r.Prior) {
			return ReasonNoVerifiedContract
		}
		if reason := incompatibility(*r.Prior, r.Current); reason != "" {
			return reason
		}
		if r.State == NativeStateUnusable {
			return ReasonStateUnusable
		}
	}
	switch {
	case r.BaseRevisionID == "":
		return ReasonCompleteInput
	case !present:
		return ReasonStateAbsent
	case r.BaseRevisionID != r.Prior.CoveredRevisionID:
		return ReasonCoverageMismatch
	}
	return ""
}

// verifiedNativeContract reports whether the runtime has an approved native
// export/restore contract. Only the explicit synthetic fixture qualifies; a
// file contract, when the caller knows it, must be that fixture's contract.
func verifiedNativeContract(b NativeBinding) bool {
	return b.Provider == "fake" && b.AuthKind == "fake" && b.Executor == "fake" &&
		(b.FileContract == "" || b.FileContract == SyntheticFileContract)
}

func incompatibility(prior, current NativeBinding) string {
	switch {
	case prior.Origin != current.Origin || prior.ContainerID != current.ContainerID || prior.RequesterID != current.RequesterID ||
		prior.AgentID != current.AgentID || prior.BehaviorVersion != current.BehaviorVersion ||
		prior.BehaviorDigest != current.BehaviorDigest || prior.SessionID != current.SessionID:
		return ReasonScopeChanged
	case prior.PrincipalID != current.PrincipalID || prior.CredentialOwnerID != current.CredentialOwnerID ||
		prior.CredentialGeneration != current.CredentialGeneration || prior.CredentialVersion != current.CredentialVersion:
		return ReasonPrincipalChanged
	case prior.ConnectionID != current.ConnectionID || prior.ConnectionGeneration != current.ConnectionGeneration ||
		prior.GrantID != current.GrantID || prior.GrantGeneration != current.GrantGeneration ||
		prior.PolicyID != current.PolicyID || prior.PolicyRevision != current.PolicyRevision:
		return ReasonAuthorityChanged
	case prior.Provider != current.Provider || prior.AuthKind != current.AuthKind || prior.Executor != current.Executor ||
		prior.Model != current.Model || prior.Effort != current.Effort || prior.ProfileDigest != current.ProfileDigest ||
		prior.CLIVersion != current.CLIVersion || prior.BinaryDigest != current.BinaryDigest ||
		prior.CapabilityRevision != current.CapabilityRevision || prior.FileContract != current.FileContract:
		return ReasonRuntimeChanged
	case prior.HostID != current.HostID || prior.Workspace != current.Workspace:
		return ReasonHostChanged
	case prior.VisibilityEpoch != current.VisibilityEpoch:
		return ReasonVisibilityChanged
	}
	return ""
}
