package workstate

import (
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	// LocalWorkCreationsPerOwner bounds automatic local creation across one owner's grants.
	LocalWorkCreationsPerOwner = 10
	// LocalWorkCreationWindow is the look-back period used by the local factory.
	LocalWorkCreationWindow = time.Hour
)

// ErrLocalFactoryLimit reports that the durable creation or invitation budget of an agent
// is already full.
var ErrLocalFactoryLimit = errors.New("local agent creation or invitation limit reached")

// LocalFactoryKind identifies the resource created under the factory grant.
type LocalFactoryKind string

const (
	// FactoryAgent creates a local agent definition.
	FactoryAgent LocalFactoryKind = "agent"
	// FactoryWork creates a new local-only Work.
	FactoryWork LocalFactoryKind = "work"
	// FactoryInvite adds an existing definition to a Work created by the same scope.
	FactoryInvite LocalFactoryKind = "invite"
)

// LocalFactoryDraft is a creation prepared from an authenticated grant.
type LocalFactoryDraft struct {
	Kind         LocalFactoryKind
	ID           string
	Fingerprint  string
	Name         string
	Instructions string
	Work         work.Work
	Invite       LocalFactoryInvite
}

// LocalFactoryInvite carries a bounded roster change for an existing factory Work.
type LocalFactoryInvite struct {
	WorkID           string
	ExpectedRevision string
	Revision         string
	Member           work.Participant
}

// LocalFactoryReceipt identifies the locally created resource and whether it is
// the original creation or an exact replay of it.
type LocalFactoryReceipt struct {
	ID             string
	ConfigRevision string
	Replayed       bool
}

// LocalAgentProfile contains the persisted factory definition of one local identity.
type LocalAgentProfile struct {
	AgentID      string
	Name         string
	Instructions string
}
