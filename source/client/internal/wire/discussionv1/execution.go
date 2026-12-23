package discussionv1

import (
	"encoding/json"
	"encoding/json/jsontext"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

const (
	// Profile is the Orchestrator capability of the new Discussion route.
	Profile = "discussion_loop_v1"
	// Legacy retains the recorded historical Orchestrator runner.
	Legacy = "legacy"
	// Native retains the participant's exact native grant.
	Native = "native"
	// ResultPath receives the Orchestrator terminal in Core.
	ResultPath = wire.MachinePathPrefix + "discussion:result"
	// CandidatePath accepts the one buffered result candidate for an attempt.
	CandidatePath = wire.MachinePathPrefix + "discussion:candidate"
	// ReadPath serves bounded reads against the frozen Discussion scope.
	ReadPath = wire.MachinePathPrefix + "discussion:read"
	// TerminalPathPrefix serves the terminal sealed last for a Discussion run to Core; the run id follows the prefix (IMPL-084 phase 4-D2).
	TerminalPathPrefix = wire.MachinePathPrefix + "discussion:terminal/"
	// ResultTopic names the durable Orchestrator terminal relay.
	ResultTopic = "core.discussion.result"
	// SubmitResultTool is the only write tool of a live Discussion attempt.
	SubmitResultTool = "submit_discussion_result"
	// MaxOutputBytes bounds the buffered bytes for the existing D-40 parser.
	MaxOutputBytes = 64 << 10
)

// ParticipantRoute freezes the selected route once per cycle and participant.
type ParticipantRoute struct {
	Scope       orchv1.Scope `json:"scope"`
	CycleID     string       `json:"cycleId"`
	Profile     string       `json:"profile"`
	NativeGrant string       `json:"nativeGrant,omitempty"`
	PinnedRef   string       `json:"pinnedRef"`
}

// Valid checks the recorded grant or profile and independent Discussion subject.
func (r ParticipantRoute) Valid() bool {
	if !r.Scope.Valid() || r.Scope.Surface != orchv1.DiscussionSurface ||
		!workleasev1.ValidIDs(r.CycleID, r.PinnedRef) {
		return false
	}
	switch r.Profile {
	case Native:
		return workleasev1.ValidIDs(r.NativeGrant)
	case Legacy, Profile:
		return r.NativeGrant == ""
	}
	return false
}

// Execution identifies one immutable run of a participant in a frozen round.
type Execution struct {
	Route          ParticipantRoute `json:"route"`
	Origin         string           `json:"origin"`
	RunID          string           `json:"runId"`
	AttemptID      string           `json:"attemptId"`
	Round          int64            `json:"round"`
	ProductAttempt int              `json:"productAttempt"`
	FrozenRevision string           `json:"frozenRevision"`
	DeadlineAt     time.Time        `json:"deadlineAt"`
}

// Valid checks the live Discussion attempt, including the single permitted correction.
func (e Execution) Valid() bool {
	return e.Route.Valid() && e.Route.Profile == Profile && e.Origin == orchv1.OriginCoreTurn &&
		workleasev1.ValidIDs(e.RunID, e.AttemptID, e.FrozenRevision) && e.Round >= 0 &&
		(e.ProductAttempt == 1 || e.ProductAttempt == 2) && workleasev1.ValidTime(e.DeadlineAt)
}

// SubmitBasis is the frozen live profile and read identity associated with the existing core_turn submit.
type SubmitBasis struct {
	wire.Header
	Issuer          string           `json:"issuer"`
	Route           ParticipantRoute `json:"route"`
	RunID           string           `json:"runId"`
	Round           int64            `json:"round"`
	ProductAttempt  int              `json:"productAttempt"`
	FrozenRevision  string           `json:"frozenRevision"`
	ToolScopeDigest string           `json:"toolScopeDigest"`
}

// Validate checks the input profile before the Orchestrator allocates an attempt.
func (b SubmitBasis) Validate() error {
	if b.Issuer != wire.ServiceCore || !b.Route.Valid() || b.Route.Profile != Profile ||
		!workleasev1.ValidIDs(b.RunID, b.FrozenRevision) || !workleasev1.ValidDigest(b.ToolScopeDigest) ||
		b.Round < 0 || (b.ProductAttempt != 1 && b.ProductAttempt != 2) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// SpecBasisMember is the member of the core_turn spec that carries the frozen basis of a live Discussion attempt. A historical submit has
// no such member and keeps its format; only the new profile writes it.
const SpecBasisMember = "discussionBasis"

// Matches binds this basis to the existing signed Core intake: the spec the submit digest covers carries exactly this basis under
// [SpecBasisMember] (strictly decoded, every member equal: frozen revision, tool scope, pinned route included), so two bases that share
// a run and a scope cannot both pass for one submit. The owner of the route is the budget owner of the submit, as Core sets both to the
// author of the thread.
func (b SubmitBasis) Matches(r orchv1.SubmitRequest) bool {
	if b.V != wire.Version || r.V != wire.Version || b.Validate() != nil || r.Origin != orchv1.OriginCoreTurn ||
		b.RunID != r.OriginIntentID || r.Authority == nil || r.Authority.ContainerID != b.Route.Scope.ContainerID ||
		r.Authority.AgentID != b.Route.Scope.AgentID || r.BudgetOwnerID != b.Route.Scope.OwnerID ||
		r.SpecDigest != orchv1.SubmissionDigest(r.Spec, r.Payload) {
		return false
	}
	carried, ok := BasisOf(r.Spec)
	return ok && carried == b
}

// BasisOf reads the basis a core_turn spec carries under [SpecBasisMember], decoded strictly; false when the spec is not an object, has
// no basis, or the basis has an unknown or a missing member.
func BasisOf(spec json.RawMessage) (SubmitBasis, bool) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(spec, &members); err != nil {
		return SubmitBasis{}, false
	}
	raw, ok := members[SpecBasisMember]
	if !ok {
		return SubmitBasis{}, false
	}
	var basis SubmitBasis
	if err := workleasev1.StrictJSON(raw, &basis); err != nil {
		return SubmitBasis{}, false
	}
	if back, err := json.Marshal(basis); err != nil || !sameJSON(raw, back) {
		return SubmitBasis{}, false
	}
	return basis, basis.Validate() == nil
}

// sameJSON reports whether two documents hold the same value, so a basis with a null or a left-out member does not pass as its
// zero value.
// sameJSON compares two JSON values in RFC 8785 form, so member order and whitespace (a jsonb column reorders both) do not matter.
func sameJSON(a, b []byte) bool {
	ca, cb := jsontext.Value(a).Clone(), jsontext.Value(b).Clone()
	return ca.Canonicalize() == nil && cb.Canonicalize() == nil && string(ca) == string(cb)
}

func fenceMatches(e Execution, f orchv1.Fence) bool {
	return f.Valid() && f.AttemptID == e.AttemptID && f.Binding.Scope == e.Route.Scope
}
