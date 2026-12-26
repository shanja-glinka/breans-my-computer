package agent

import (
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
)

// Sentinel errors describe business outcomes of the catalogue. Adapters
// translate technical failures into these values at their boundary; callers
// compare with [errors.Is].
var (
	// ErrNotFound reports that no agent with the given id exists.
	ErrNotFound = errors.New("agent not found")

	// ErrPoolNotFound reports that no pool with the given id exists.
	ErrPoolNotFound = errors.New("pool not found")

	// ErrPoolQuota reports that the owner already has the largest number of
	// pools the platform allows (D-115 item 1).
	ErrPoolQuota = errors.New("pool limit reached")

	// ErrPoolMembersNotPublic reports that a public pool would hold an agent
	// that is not public (D-115 item 2): a pool becomes public only when all
	// its agents are public, and a public pool takes no other agent.
	ErrPoolMembersNotPublic = errors.New("a public pool may hold only public agents")

	// ErrVersionConflict reports an edit based on a superseded profile.
	ErrVersionConflict = errors.New("agent changed; reload before editing")
	// ErrNameTaken reports that another agent or pool already uses the name.
	ErrNameTaken = errors.New("name is already taken")
	// ErrOwnedAgentLimit reports that the operation reached its owned-assistant limit.
	ErrOwnedAgentLimit = errors.New("owned assistant limit reached")

	// ErrBehaviorNotFound reports that the agent has no behaviour of the
	// requested version.
	ErrBehaviorNotFound = errors.New("behavior version not found")

	// ErrReleaseAlreadyApplied reports that the agent already has a version
	// stored under the same internal release reason (IMPL-058): a repeated
	// release run skips the agent instead of storing a second version.
	ErrReleaseAlreadyApplied = errors.New("release already applied to this agent")

	// ErrNotOwner reports that the actor may see the agent (it is public)
	// but may not change it: neither its owner nor an administrator
	// (block E of IMPL-037).
	ErrNotOwner = errors.New("only the agent owner or an administrator may do this")

	// ErrDisabled reports that a disabled agent was asked to do something
	// only an enabled agent may: receive a new execution or join a thread
	// (block E of IMPL-037, AP-I01).
	ErrDisabled = errors.New("agent is disabled")

	// ErrArchived reports that an archived agent was asked for a new instance: a new thread participation, a pool or
	// work team member, a new conversation (D-149). Instances it already has are not affected.
	ErrArchived = errors.New("agent is archived")

	// ErrLifecycleState reports a lifecycle action that does not apply to the agent's current state (D-149): archive
	// an agent that is not active, return or delete one that is not in the archive.
	ErrLifecycleState = errors.New("the agent is not in a state this action applies to")

	// ErrPersonaPrivateMaterial reports that the agent's current behaviour
	// carries an imitation package with verbatim quotes or a dialogue
	// fragment (AP-I06, IMPL-037 block F stage review issue 9): it may not
	// be made public until the owner accepts a profile without such
	// material, or the linked one is superseded.
	ErrPersonaPrivateMaterial = errors.New("agent carries private imitation material and may not be public")

	// ErrSessionNotFound reports that no logical agent session with the
	// given id exists (AP-I12 of IMPL-040): a run naming one is refused,
	// never assumed to belong to an enabled agent.
	ErrSessionNotFound = errors.New("agent session not found")
)

// newValidationError builds the shared domain [user.ValidationError] so that
// the transport maps catalogue validation to the same 400 response as user
// validation. The type is owned by package user; this package only reuses it.
func newValidationError(field, reason string) error {
	return &user.ValidationError{Field: field, Reason: reason}
}
