package orchv1

import (
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

const (
	// SystemRoute names the binding retained across personal-mode switches.
	SystemRoute = "system"
	// PersonalRoutePrefix introduces the exact authorized personal host ID.
	PersonalRoutePrefix = "personal:"
	// MessengerSurface names a Messenger pair.
	MessengerSurface = "messenger"
	// DiscussionSurface names a Discussion participant.
	DiscussionSurface = "discussion"
)

// Scope identifies the product subject shared by independent route bindings.
type Scope struct {
	Surface     string `json:"surface"`
	OwnerID     string `json:"ownerId"`
	ContainerID string `json:"containerId"`
	AgentID     string `json:"agentId"`
}

// Valid checks that the surface and subject are present.
func (s Scope) Valid() bool {
	return (s.Surface == MessengerSurface || s.Surface == DiscussionSurface) &&
		workleasev1.ValidIDs(s.OwnerID, s.ContainerID, s.AgentID)
}

// LoopBinding is the immutable route and thread snapshot; an initial candidate confers no authority.
type LoopBinding struct {
	Scope             Scope  `json:"scope"`
	BindingID         string `json:"bindingId"`
	RouteKey          string `json:"routeKey"`
	RouteEpoch        int64  `json:"routeEpoch"`
	BindingEpoch      int64  `json:"bindingEpoch"`
	RuntimeGeneration int64  `json:"runtimeGeneration"`
	ThreadIncarnation string `json:"threadIncarnation"`
}

// Valid checks the route variant and the complete cursor identity.
func (b LoopBinding) Valid() bool {
	host, personal := strings.CutPrefix(b.RouteKey, PersonalRoutePrefix)
	return b.Scope.Valid() && workleasev1.ValidIDs(b.BindingID, b.ThreadIncarnation) &&
		(b.RouteKey == SystemRoute || (personal && workleasev1.ValidIDs(host))) &&
		b.RouteEpoch > 0 && b.BindingEpoch > 0 && b.RuntimeGeneration > 0
}

// Fence is the issued authority for one attempt: the host, its registration generation, the principal, the credential version and the
// dispatch of the attempt.
type Fence struct {
	Binding           LoopBinding `json:"binding"`
	HostID            string      `json:"hostId"`
	HostGeneration    int64       `json:"hostGeneration"`
	PrincipalID       string      `json:"principalId"`
	CredentialVersion string      `json:"credentialVersion"`
	DispatchFence     int64       `json:"dispatchFence"`
	PermitID          string      `json:"permitId"`
	AttemptID         string      `json:"attemptId"`
}

// Valid checks the complete fence including the selected personal host.
func (f Fence) Valid() bool {
	return f.Binding.Valid() && workleasev1.ValidIDs(f.HostID, f.PrincipalID, f.CredentialVersion, f.PermitID, f.AttemptID) &&
		(f.Binding.RouteKey == SystemRoute || f.Binding.RouteKey == PersonalRoutePrefix+f.HostID) &&
		f.HostGeneration > 0 && f.DispatchFence > 0
}

// SameAuthority reports whether two fences are the same authority: both valid and equal in every member, the host registration generation
// included. The caller has independently checked current admission.
func (f Fence) SameAuthority(other Fence) bool {
	return f.Valid() && other.Valid() && f == other
}

// MatchesHost tests an already authenticated issuer against the host of the issued fence.
func (f Fence) MatchesHost(issuer string) bool {
	return f.Valid() && issuer == wire.HostIssuerPrefix+f.HostID
}

// OperationGrant is a one-use Orchestrator claim for one receiver-side action.
// The receiver checks the signed origin, current rights and revocation fence and consumes it atomically. A Work or conversation action
// is received by Messenger; the one write of a Discussion attempt (its result candidate) is received by Orchestrator itself, which
// buffers it and seals it into the terminal it relays to Core (IMPL-083 phase 5 §3).
type OperationGrant struct {
	wire.Header
	Issuer     string    `json:"issuer"`
	Audience   string    `json:"audience"`
	GrantID    string    `json:"grantId"`
	Fence      Fence     `json:"fence"`
	ActionKey  string    `json:"actionKey"`
	ArgsDigest string    `json:"argsDigest"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// Validate checks the exact action and the destination for its surface.
func (g OperationGrant) Validate() error {
	audience := wire.ServiceMessenger
	if g.Fence.Binding.Scope.Surface == DiscussionSurface {
		audience = wire.ServiceOrchestrator
	}
	if g.Issuer != wire.ServiceOrchestrator || g.Audience != audience || !g.Fence.Valid() ||
		!workleasev1.ValidIDs(g.GrantID, g.ActionKey) || !workleasev1.ValidDigest(g.ArgsDigest) ||
		!workleasev1.ValidTime(g.ExpiresAt) {
		return workleasev1.ErrInvalid
	}
	return nil
}
