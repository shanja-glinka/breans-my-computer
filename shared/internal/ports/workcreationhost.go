package ports

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// ErrCreationClosed reports that Core no longer accepts the creation attempt: it is not pending, has expired, or
// belongs to another host or assembly revision (IMPL-067 B5). The attempt is never retried.
var ErrCreationClosed = errors.New("work creation attempt is closed")

// WorkCreation is one pending creation attempt Core asked of this computer. The attempt is leased and handed out
// again after the lease, so the same attempt may arrive more than once.
type WorkCreation struct {
	WorkID             string
	Attempt            int64
	AssemblyRevisionID string
	ContainerID        string
	// OwnerID is the owner of the work as Core names it; empty when the Core predates the field.
	OwnerID string
	// CapabilitiesKnown and Capabilities are Core's verified reading of what this computer announced to Orchestrator at
	// its last registration. Not known (also from a Core that predates the fields) means the check waits.
	CapabilitiesKnown bool
	Capabilities      []string
	// LoginKnown, RequiredProviders and LoggedInProviders are Core's verified reading of the providers the roles of the
	// assembly need and those among them for which this computer has an activated login. Not known (also from a Core
	// that predates the fields) means the check waits.
	LoginKnown        bool
	RequiredProviders []string
	LoggedInProviders []string
	// NoCooperation is true when Core froze the switch "Cooperation" of the attempt off (IMPL-067 10G-S, V3): the host
	// builds the work with no service participants. False is also what a Core that predates the field gives.
	NoCooperation bool
	// ContinueFromWorkID is the work whose note the new work continues (IMPL-071 Z7); empty when it continues none.
	ContinueFromWorkID string
	// ProjectFolder is the folder this computer prepares for the work (D-224 item 3); the zero value leaves it to the owner's choice.
	ProjectFolder workbridgev1.ProjectFolder
	// WantStack is true when Core reads what the project of the prepared folder is made with (D-232); a Core before it asks nothing.
	WantStack bool
}

// HostCapabilities is what Core says about this computer, taken from the creation: the capabilities it announced and
// the provider logins it has for the providers the assembly needs.
type HostCapabilities struct {
	Known bool
	Names []string
	// LoginKnown, Required and LoggedIn are the provider reading; see WorkCreation.
	LoginKnown bool
	Required   []string
	LoggedIn   []string
}

// WorkCreationFeed lists the creations Core asked of the signing host.
type WorkCreationFeed interface {
	// PollCreations returns at most limit pending creations of this host.
	PollCreations(ctx context.Context, limit int) ([]WorkCreation, error)
}

// WorkCreationReporter tells Core that a creation attempt cannot succeed on this computer.
type WorkCreationReporter interface {
	// FailCreation closes the attempt with code. An attempt Core has closed already returns an error that matches
	// ErrCreationClosed.
	FailCreation(ctx context.Context, workID string, attempt int64, code string) error
}

// Creation states of the local memo.
const (
	// CreationOpen: the attempt is being built or waits for its registration.
	CreationOpen = "open"
	// CreationRegistered: the registration of the attempt reached Core.
	CreationRegistered = "registered"
	// CreationAbandoned: the attempt is closed; the local work is kept and never deleted.
	CreationAbandoned = "abandoned"
)

// CreationMemo is what this computer remembers of the last creation attempt of a work. Direct is set when the
// creation itself registers the work, because the local work existed before the attempt and no register request
// waits in the outbox for it.
type CreationMemo struct {
	Attempt  int64
	Revision string
	State    string
	Direct   bool
}

// CreationMemoReader reads the memo of a work.
type CreationMemoReader interface {
	// CreationMemo returns the memo of the work and whether one exists.
	CreationMemo(ctx context.Context, workID string) (CreationMemo, bool, error)
}

// CreationMemoWriter changes the memo of a work. Every change is keyed by the attempt, so a late call about an older
// attempt changes nothing.
type CreationMemoWriter interface {
	// BeginCreation records the attempt as open, replacing the memo of an older attempt. It changes nothing when the
	// memo holds a newer attempt, and it returns whether the attempt is now the memo.
	BeginCreation(ctx context.Context, workID string, attempt int64, revision string, direct bool) (bool, error)
	// AbandonCreation marks the attempt abandoned when it is the open attempt of the memo.
	AbandonCreation(ctx context.Context, workID string, attempt int64) error
	// RegisteredCreation marks the matching attempt registered after Core confirms the binding, including a rebind.
	RegisteredCreation(ctx context.Context, workID string, attempt int64) error
}

// WorkCreationAttempts names the creation attempt a registration of a work carries.
type WorkCreationAttempts interface {
	// CreationAttempt returns the open attempt of the work and whether there is one.
	CreationAttempt(ctx context.Context, workID string) (int64, bool, error)
}

// CreationCheck decides whether this computer can build a work from an assembly: a capability a role needs, the
// provider login of an agent. It returns a failure code of the workbridgev1.CreationFail* set, or "" when the
// computer can build the work; an error means the answer is not known yet and the creation is asked again.
type CreationCheck interface {
	// CheckCreation checks the assembly revision against what Core says this computer announced.
	CheckCreation(ctx context.Context, asm workbridgev1.AssemblyResponse, host HostCapabilities) (string, error)
}

// ErrCapabilitiesUnknown reports that Core could not read the capabilities this computer announced, or its provider
// logins: the creation then waits for the next lease, and is neither built nor failed.
var ErrCapabilitiesUnknown = errors.New("the capabilities this computer announced are not known yet")
