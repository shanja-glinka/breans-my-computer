package orchestration

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
)

// CrossPersonFeature is the executor capability a personal machine announces only when its CLI
// runs the deny profile of a run that needs it (see [ProfileRequired]). The Orchestrator hands
// such a run out only to a host that announces it (D-92 item 8, IMPL-059 B13-1).
const CrossPersonFeature = "cross_person_safe_v1"

// CrossPersonSafeVersion reports whether the deny profile applies to version of executor: any stable version of
// the supported range of the registry (D-172 item 4) and the older versions it lists. A host announces
// [CrossPersonFeature] only for the binary it actually runs, and the Orchestrator accepts the feature
// only together with such a registered version.
func CrossPersonSafeVersion(executor, version string) bool {
	return clisupport.CrossPersonSafe(executor, version)
}

// personalRoutePrefix is the connection identity of the synthetic route of a personal machine;
// it mirrors wire.PersonalConnectionPrefix (a test checks the equality).
const personalRoutePrefix = "personal:"

// personalRouteGrant is the grant and policy of the synthetic route of a personal machine; it
// mirrors providerkey.ResourcePersonalWorker (a test checks the equality).
const personalRouteGrant = "personal_worker"

// CrossPerson reports whether the run is another person's turn on a personal machine: the
// machine runs it, while its requester is not the budget owner. The host derives the same flag
// from the envelope.
func (a ProviderAuthority) CrossPerson() bool {
	return a.PersonalHostID != "" && a.RequesterID != a.BudgetOwnerID
}

// ProfileRequired reports whether a run must use the personal deny profile of its CLI. It is every
// cross-person run, and every run of Codex or Claude on a personal machine whose tools are not the
// product catalogue, the owner's own runs included (digest, naming, compaction). The host applies the
// profile to every such run; it does not refuse the owner's own runs for a missing capability.
// Runs without a personal machine never require it.
func ProfileRequired(a *ProviderAuthority, executor, tools string) bool {
	if a == nil || a.PersonalHostID == "" {
		return false
	}
	return a.CrossPerson() || ((executor == "codex" || executor == "claude") && tools != contextstate.ProductReadTools)
}

// CrossPersonRun reports whether a is another person's run served on the canonical synthetic route of
// its personal machine (see [PersonalWorker.AdmitsRoute]). Only such a run is gated: it is handed out and
// started only by a host that announces [CrossPersonFeature] for its executor at an allow-listed version
// (D-92 item 8). The owner's own runs, and runs on any other route, are never gated for it.
func CrossPersonRun(a *ProviderAuthority, route *ProviderRoute) bool {
	return a != nil && route != nil && a.CrossPerson() && route.ConnectionID == personalRoutePrefix+a.PersonalHostID
}

// AdmitsRoute reports whether the machine may run route r of intent a under executor. An owner's
// own turn keeps the rule of [PersonalScope.Allows]. Another person's turn is admitted only as the
// canonical synthetic route of this machine that the owner pays for: a thread or messenger turn,
// whose budget and credential owner are the scope owner, whose subject is the requester, and that
// carries no funding entry, so an explicit or legacy route never qualifies. Tasks, commands and
// other origins stay owner-only.
func (w PersonalWorker) AdmitsRoute(a *ProviderAuthority, r ProviderRoute, executor string) bool {
	s := w.Scope
	if a == nil || !s.Runs(executor) || !s.Covers(a.ContainerID) {
		return false
	}
	if a.RequesterID == s.OwnerID {
		return s.Allows(a, executor, r.PrincipalID)
	}
	return (a.Origin == "thread" || a.Origin == "messenger") &&
		a.BudgetOwnerID == s.OwnerID && a.SubjectID == a.RequesterID && a.FundingEntryID == "" &&
		r.Executor == executor && s.admitsPrincipal(executor, r.PrincipalID) &&
		canonicalPersonalRoute(s, w.HostID, w.Generation, r)
}

// canonicalPersonalRoute reports whether r has the shape that Core derives for the machine hostID at
// its generation (postgres/platform_route.go, personalRoute), with the scope owner as the paying
// credential owner.
func canonicalPersonalRoute(s PersonalScope, hostID string, generation int64, r ProviderRoute) bool {
	return r.ConnectionID == personalRoutePrefix+hostID && r.ConnectionGeneration == generation &&
		r.GrantID == personalRouteGrant && r.GrantGeneration == 1 &&
		r.PolicyID == personalRouteGrant && r.PolicyRevision == 1 &&
		r.CredentialOwnerID == s.OwnerID && r.CredentialGeneration == generation && r.CapabilityRevision == 1
}
