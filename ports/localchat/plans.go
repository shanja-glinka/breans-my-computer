package localchat

import "errors"

// ErrPlanLimit reports that this owner's shared installed schedule allowance is full.
var ErrPlanLimit = errors.New("local agent schedule limit reached")

// ErrPlanRevision reports a stale version, an occupied plan ID or an unavailable plan transition.
var ErrPlanRevision = errors.New("local chat plan revision or state has changed")

// Plan is one durable self-schedule owned by an agent on a fixed Chat grant.
type Plan struct {
	ID, Kind, EventKey, Text, ReplyTo, Status, LastTurnID string
	FirstAtMS, NextAtMS, Version, RunCount                int64
	IntervalMinutes                                       int
}

// PlanChange is a versioned plan mutation before admission in the storage transaction.
type PlanChange struct {
	Action string
	Plan   Plan
}

// PlanAnswer contains one or more requested schedules and the mutation replay flag.
type PlanAnswer struct {
	Plans    []Plan
	Replayed bool
}
