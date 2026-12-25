package workstate

import "context"

// Local plan kinds and lifecycle states.
const (
	PlanOnce   = "once"
	PlanRepeat = "repeat"
	PlanEvent  = "event"

	PlanActive  = "active"
	PlanPaused  = "paused"
	PlanStopped = "stopped"
	PlanDone    = "done"
	PlanRevoked = "revoked"
)

// LocalPlan is a plan for exactly one participant of a local Work.
type LocalPlan struct {
	ID              string
	Kind            string
	EventKey        string
	Text            string
	FirstAtMs       int64
	NextAtMs        int64
	IntervalMinutes int
	Status          string
	Version         int64
	RunCount        int64
	LastItemID      string
}

// LocalPlanActor identifies the credentialed participant without exposing its secret.
type LocalPlanActor struct {
	WorkID        string
	ParticipantID string
	Digest        [32]byte
}

// LocalPlanChange describes a versioned plan mutation with a stable command id.
type LocalPlanChange struct {
	Action    string
	CommandID string
	Plan      LocalPlan
}

// LocalPlanAnswer is the committed answer to an agent's mutation.
type LocalPlanAnswer struct {
	Plans     []LocalPlan
	CommandID string
	Replayed  bool
}

// LocalPlanExecution binds one due plan to its stable Work transition.
type LocalPlanExecution struct {
	CommandID   string
	ItemID      string
	Fingerprint string
	Apply       Transition
}

// LocalPlanStore stores plans and applies each due transition with its deadline change.
type LocalPlanStore interface {
	ReadLocalPlans(ctx context.Context, actor LocalPlanActor, planID string) ([]LocalPlan, error)
	ChangeLocalPlan(ctx context.Context, actor LocalPlanActor, request LocalPlanChange) (LocalPlanAnswer, error)
	EmitLocalPlanEvent(ctx context.Context, workID, ownerID, key, eventID string) error
	DispatchLocalPlans(ctx context.Context, prepare func(workID, participantID string, plan LocalPlan) (LocalPlanExecution, error)) error
}
