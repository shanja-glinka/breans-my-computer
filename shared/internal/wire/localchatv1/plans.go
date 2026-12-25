package localchatv1

const (
	// OpPlan reads or mutates a schedule of the authenticated Chat agent.
	OpPlan = "local_chat_plan"
	// OpPlanEvent signals a named event on behalf of the local Chat owner.
	OpPlanEvent = "local_chat_plan_event"
	// CodePlanLimit means the local schedule allowance is full.
	CodePlanLimit = "local_chat_plan_limit"
	// CodePlanConflict means the expected state or revision is stale.
	CodePlanConflict = "local_chat_plan_conflict"
)

// PlanPayload carries one scoped operation on the agent's own schedule.
type PlanPayload struct {
	Secret          string `json:"secret"`
	Action          string `json:"action"`
	PlanID          string `json:"plan_id,omitempty"`
	ExpectedVersion int64  `json:"expected_version,omitempty"`
	Kind            string `json:"kind,omitempty"`
	Text            string `json:"text,omitempty"`
	EventKey        string `json:"event_key,omitempty"`
	RunAt           string `json:"run_at,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	ReplyToAgent    string `json:"reply_to_agent,omitempty"`
}

// PlanEventPayload is an owner-initiated, idempotent event.
type PlanEventPayload struct {
	EventID  string `json:"event_id"`
	EventKey string `json:"event_key"`
}

// Plans identifies the visible schedules and whether the operation was replayed.
type Plans struct {
	Plans    []Plan `json:"plans"`
	Replayed bool   `json:"replayed"`
}

// Plan is the externally visible Chat schedule state.
type Plan struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	Text            string `json:"text"`
	ReplyToAgent    string `json:"reply_to_agent,omitempty"`
	EventKey        string `json:"event_key,omitempty"`
	FirstAtMS       int64  `json:"first_at_ms,omitempty"`
	NextAtMS        int64  `json:"next_at_ms,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	Status          string `json:"status"`
	Version         int64  `json:"version"`
	RunCount        int64  `json:"run_count"`
	LastTurnID      string `json:"last_turn_id,omitempty"`
}
