package providerconnection

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
)

// Task-origin funding names. A project exists for funding only through its
// owner's explicit administrative CLI grant; no task plan is created implicitly.
const (
	OriginTask   = "task"
	ScopeProject = "project"
	// TaskAgentID fills the agent slot of a task route request: an instrumental
	// task has no product agent, and the slot never selects funding entries.
	TaskAgentID = "instrumental:task"
	// TaskVisibilityEpoch is constant because a project has no message ACL epochs.
	TaskVisibilityEpoch = 1
)

// validateTask requires the explicit, positive envelope of PC-A03/PC-A10 for
// every task plan: one exact runtime, a positive per-job credit bound and a
// positive root family envelope that contains it. Units are never converted.
func (p FundingPlan) validateTask() error {
	if p.WorkClass != WorkTask && p.WorkClass != WorkChild {
		return ErrInvalid
	}
	if len(p.Entries) != 0 || p.RootBounds == nil || p.Bounds.Microcredits <= 0 || p.Bounds.Validate() != nil || !FitsFamilyBounds(p.Bounds, *p.RootBounds) {
		return ErrInvalid
	}
	return nil
}

// TaskWorkClass is the funding category of a task: a child never spends the
// root category and a root never spends the child category.
func TaskWorkClass(t task.Task) string {
	if t.ParentID != "" {
		return WorkChild
	}
	return WorkTask
}

// TaskInputBytes is the size of the immutable accepted definition without its
// mutable workspace checkpoint; it is the bounded input of the task job.
func TaskInputBytes(t task.Task) int64 {
	t.Workspace = task.Snapshot{}
	raw, _ := json.Marshal(t) // The closed task DTO contains no unsupported JSON values.
	return int64(len(raw))
}

// TaskRouteRequest derives the immutable route authority of one accepted task
// from the owner's project plan. Requester, subject and payer are the task
// owner (PC-Q02 default); no caller-supplied field can name another payer.
// AllowedRoutes stays empty until the grant-first route filter fills it.
func TaskRouteRequest(t task.Task, plan FundingPlan) (RouteRequest, error) {
	if t.Validate() != nil || plan.Validate() != nil {
		return RouteRequest{}, ErrInvalid
	}
	owner := t.Scope.OwnerID
	if plan.Disabled || plan.Origin != OriginTask || plan.ScopeKind != ScopeProject || plan.OwnerID != owner || plan.ContainerID != t.Scope.ProjectID || plan.WorkClass != TaskWorkClass(t) || !slices.Contains(plan.ConnectionIDs, t.ConnectionID) {
		return RouteRequest{}, ErrDenied
	}
	selection, err := plan.Select(TaskAgentID, plan.Executor, plan.Model)
	if err != nil {
		return RouteRequest{}, err
	}
	if t.Bounds.TimeoutMS > selection.Bounds.DurationMS || TaskInputBytes(t) > selection.Bounds.MaxInputBytes {
		return RouteRequest{}, ErrDenied
	}
	model, _ := models.RuntimeForRun(selection.Model, "")
	r := RouteRequest{
		SubjectID: owner, RequesterID: owner, BudgetOwnerID: owner, Origin: OriginTask, ContainerID: t.Scope.ProjectID,
		WorkClass: plan.WorkClass, IntentID: t.ID, AgentID: TaskAgentID, BehaviorVersion: t.Version,
		FundingPlanID: plan.ID, FundingRevision: plan.Revision, RootOperationID: t.RootID,
		ContextRevisionID: t.ID, ContextManifestDigest: "sha256:" + t.DefinitionDigest(), VisibilityEpoch: TaskVisibilityEpoch,
		Executor: selection.Executor, Model: model, Bounds: selection.Bounds,
	}
	if r.Validate() != nil {
		return RouteRequest{}, ErrInvalid
	}
	return r, nil
}

// TaskRoot freezes the root task's family envelope from its explicit root
// plan. Children reuse this snapshot; a later plan edit never widens it.
func TaskRoot(t task.Task, plan FundingPlan, now time.Time) (RootOperation, error) {
	if t.ParentID != "" || t.RootID != t.ID || plan.RootBounds == nil || plan.WorkClass != WorkTask {
		return RootOperation{}, ErrDenied
	}
	owner := t.Scope.OwnerID
	return RootOperation{ID: t.RootID, PayerID: owner, RequesterID: owner, Origin: OriginTask, ContainerID: t.Scope.ProjectID, TriggerID: t.RootID, TriggerRevision: t.Version, TriggerDigest: t.DefinitionDigest(), VisibilityEpoch: TaskVisibilityEpoch, FundingPlanID: plan.ID, FundingRevision: plan.Revision, Bounds: *plan.RootBounds, CreatedAt: now}, nil
}

// TaskRootMember reports whether an accepted task may spend the frozen root
// envelope: same payer, requester, project and family, and positive bounds.
func TaskRootMember(root RootOperation, t task.Task) bool {
	owner := t.Scope.OwnerID
	return root.Origin == OriginTask && root.ID == t.RootID && root.PayerID == owner && root.RequesterID == owner &&
		root.ContainerID == t.Scope.ProjectID && root.TriggerID == t.RootID && root.VisibilityEpoch == TaskVisibilityEpoch &&
		root.Bounds.Validate() == nil && root.Bounds.Microcredits > 0
}
