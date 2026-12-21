package conversation

// SchedulePolicy is the owner's policy for automatic runs, shared by all their conversations.
type SchedulePolicy struct {
	Paused          bool
	Version         int64
	PauseGeneration int64
}

// Scheduled reports whether the task was accepted from an automatic deadline.
func (t Task) Scheduled() bool {
	switch t.Trigger {
	case TriggerAssignment, TriggerCommission, TriggerInitiative:
		return true
	default:
		return false
	}
}

// Allows reports whether the task's accepted generation is still eligible for delivery.
func (p SchedulePolicy) Allows(t Task) bool {
	return !p.Paused && p.PauseGeneration == t.SchedulePauseGeneration
}
