package workv1

const (
	// OpAgentPlan reads or changes plans owned by the credentialed local agent.
	OpAgentPlan = "agent_plan"
	// OpLocalPlanEvent records a named event on the owner's local socket.
	OpLocalPlanEvent = "local_plan_event"
)

// LocalPlanPayload contains a credential and one self-scheduling request.
type LocalPlanPayload struct {
	Secret          string `json:"secret"`
	Action          string `json:"action"`
	PlanID          string `json:"plan_id,omitempty"`
	Kind            string `json:"kind,omitempty"`
	Text            string `json:"text,omitempty"`
	RunAt           string `json:"run_at,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	EventKey        string `json:"event_key,omitempty"`
	ExpectedVersion int64  `json:"expected_version,omitempty"`
}

// LocalPlanEventPayload is a trusted event named by the local Work owner.
type LocalPlanEventPayload struct {
	Key     string `json:"key"`
	EventID string `json:"event_id"`
}

// LocalPlanView describes one local plan and its last materialized task.
type LocalPlanView struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	Text            string `json:"text"`
	Status          string `json:"status"`
	Version         int64  `json:"version"`
	RunCount        int64  `json:"run_count"`
	FirstAt         string `json:"first_at,omitempty"`
	NextAt          string `json:"next_at,omitempty"`
	IntervalMinutes int    `json:"interval_minutes,omitempty"`
	EventKey        string `json:"event_key,omitempty"`
	LastItemID      string `json:"last_item_id,omitempty"`
}

// LocalPlanResult reports a read or a committed, replayable change.
type LocalPlanResult struct {
	Plans     []LocalPlanView `json:"plans"`
	CommandID string          `json:"command_id,omitempty"`
	Replayed  bool            `json:"replayed,omitempty"`
}
