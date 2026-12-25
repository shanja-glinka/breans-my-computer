package hostworker

import (
	"context"
	"errors"
	"slices"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// errLocalAuthority reports a start whose authority the verified lease does not prove.
var errLocalAuthority = errors.New("local work start: the lease does not prove its authority")

// localWorkClass is the work class of a local Work turn in the provider authority.
const localWorkClass = "work_local"

// leaseOf returns the verified lease of a start while it still admits it: the same checks as Accept.
func (b *LocalWorkLedger) leaseOf(request workleasev1.StartRequest) (workleasev1.Lease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l, err := b.checkLocalStart(request)
	return l.Lease, err
}

// Authority completes the envelope of a local start with the authority its verified lease proves (IMPL-083 phase 4 §4.1: the
// signed lease stands for the per-attempt MSA-A01 of the Bridge path). Every field comes from the lease, the offer the
// ledger accepted against it, or the host's own login; a start whose lease no longer admits it, or whose login is not the
// lease's, is refused. The route is the owner's own computer through the provider login the lease names.
func (r *LocalWorkRuntime) Authority(_ context.Context, req workleasev1.StartRequest, env ports.Envelope, principal ports.PrincipalInfo) (ports.Envelope, error) {
	lease, err := r.ledger.leaseOf(req)
	if err != nil {
		return env, err
	}
	host := lease.Host
	if env.PrincipalID != host.PrincipalID || principal.ID != host.PrincipalID || principal.Provider == "" || principal.AuthMode == "" || req.Context.PrincipalID != host.PrincipalID || env.HostGeneration != host.WorkerGeneration ||
		req.Participant.Executor != env.Executor || req.Participant.Model != env.Model || req.Participant.Effort != env.Effort ||
		!slices.Contains(lease.Participants, req.Participant) || req.Payload == nil || env.Limits.TimeoutMS <= 0 {
		return env, errLocalAuthority
	}
	owner := req.Scope.OwnerID
	route := orch.ProviderRoute{
		ConnectionID: wire.PersonalConnectionPrefix + host.HostID, ConnectionGeneration: host.WorkerGeneration,
		GrantID: lease.LeaseID, GrantGeneration: host.ProviderScopeGeneration,
		PolicyID: lease.ProducerSlotID, PolicyRevision: host.HostPolicyGeneration,
		CredentialOwnerID: owner, CredentialGeneration: host.CredentialVersion,
		PrincipalID: host.PrincipalID, CredentialVersion: env.CredentialVersion,
		Provider: principal.Provider, AuthKind: principal.AuthMode, Executor: env.Executor, Model: env.Model,
		CapabilityRevision: int64(req.LocalVersion),
	}
	auth := &orch.ProviderAuthority{
		Runtime: &orch.ProviderRuntime{
			PolicyVersion: 1, Executor: env.Executor, Model: env.Model, Effort: env.Effort, PersonalRuntimeAuthorized: true,
		},
		PersonalHostID: host.HostID, PersonalWorkerGeneration: host.WorkerGeneration, WorkspaceMode: "none",
		Origin: orch.OriginCoreWork.Scope(), ContainerID: req.Scope.ContainerID,
		IntentID: req.ExecutionRequestID, SubjectID: req.ItemID, RequesterID: owner, BudgetOwnerID: owner,
		AgentID: req.Participant.AgentID, BehaviorVersion: req.Participant.AgentPolicyGeneration,
		FundingPlanID: lease.LeaseID, FundingRevision: 1, RootOperationID: req.InputID, WorkClass: localWorkClass,
		ContextRevisionID: req.RequestDigest, ContextManifestDigest: req.Participant.ManifestDigest, VisibilityEpoch: req.Scope.BindingEpoch,
		Bounds: orch.ProviderBounds{
			InputTokens: req.TokenCap, OutputTokens: req.TokenCap, MaxInputBytes: env.Payload.ContextInputBytes,
			DurationMS: env.Limits.TimeoutMS,
		},
		AllowedRoutes: []orch.ProviderRoute{route},
	}
	if auth.Validate() != nil {
		return env, errLocalAuthority
	}
	env.Authority, env.SelectedRoute = auth, &route
	env.Payload.ContextRevisionID, env.Payload.ContextManifestDigest, env.Payload.ContextVisibilityEpoch =
		auth.ContextRevisionID, auth.ContextManifestDigest, auth.VisibilityEpoch
	return env, nil
}
