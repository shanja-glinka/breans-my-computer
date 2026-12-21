// Package providerwire owns pure provider authority, selected-tool value and
// compact historical-evidence DTO projections at service boundaries.
// It performs no I/O and references no service implementations.
package providerwire

import (
	"slices"

	pc "github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerconnection"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/quota"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/permitv1"
)

// Route maps every immutable selected-route field.
func Route(r pc.Route) wire.ProviderRoute {
	return wire.ProviderRoute{ConnectionID: r.ConnectionID, ConnectionGeneration: r.ConnectionGeneration, GrantID: r.GrantID, GrantGeneration: r.GrantGeneration, PolicyID: r.PolicyID, PolicyRevision: r.PolicyRevision, CredentialOwnerID: r.CredentialOwnerID, CredentialGeneration: r.CredentialGeneration, PrincipalID: r.PrincipalID, CredentialVersion: r.CredentialVersion, Provider: r.Provider, AuthKind: r.AuthKind, Executor: r.Executor, Model: r.Model, CapabilityRevision: r.CapabilityRevision}
}

// Authority maps the full funding and context passport.
func Authority(a pc.RouteRequest) *wire.ProviderAuthority {
	out := &wire.ProviderAuthority{Origin: a.Origin, ContainerID: a.ContainerID, IntentID: a.IntentID, SubjectID: a.SubjectID, RequesterID: a.RequesterID, BudgetOwnerID: a.BudgetOwnerID, AgentID: a.AgentID, BehaviorVersion: a.BehaviorVersion, FundingPlanID: a.FundingPlanID, FundingEntryID: a.FundingEntryID, FundingEntryDigest: a.FundingEntryDigest, FundingPlanDigest: a.FundingPlanDigest, PersonalHostID: a.PersonalHostID, PersonalWorkerGeneration: a.PersonalWorkerGeneration, FundingRevision: a.FundingRevision, RootOperationID: a.RootOperationID, WorkClass: a.WorkClass, ContextManifestDigest: a.ContextManifestDigest, ContextRevisionID: a.ContextRevisionID, VisibilityEpoch: a.VisibilityEpoch, Bounds: wire.ProviderBounds{Microcredits: a.Bounds.Microcredits, MoneyMicrounits: a.Bounds.MoneyMicrounits, Currency: a.Bounds.Currency, InputTokens: a.Bounds.InputTokens, OutputTokens: a.Bounds.OutputTokens, DurationMS: a.Bounds.DurationMS, MaxInputBytes: a.Bounds.MaxInputBytes, Exact: a.Bounds.Exact}}
	out.WorkspaceMode, out.GrantedCapabilities = a.WorkspaceMode, slices.Clone(a.GrantedCapabilities)
	if a.Runtime != nil {
		out.Runtime = &wire.ProviderRuntime{PolicyVersion: a.Runtime.PolicyVersion, Executor: a.Runtime.Executor, Model: a.Runtime.Model, Effort: a.Runtime.Effort, ResolutionReason: a.Runtime.ResolutionReason, PersonalRuntimeAuthorized: a.Runtime.PersonalRuntimeAuthorized}
	}
	for _, r := range a.AllowedRoutes {
		out.AllowedRoutes = append(out.AllowedRoutes, Route(r))
	}
	return out
}

// Dispatch preserves the exact issued permit and selected route for rechecks.
func Dispatch(p quota.DispatchRequest) permitv1.CheckDispatchRequest {
	selected := Route(p.Route)
	return permitv1.CheckDispatchRequest{Header: wire.V1(), ReservationKey: p.Key, AttemptID: p.AttemptID, JobID: p.JobID, SpecDigest: p.SpecDigest, Authority: Authority(p.Authority), SelectedRoute: &selected}
}
