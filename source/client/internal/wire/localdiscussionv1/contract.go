// Package localdiscussionv1 defines the standalone Discussion socket contract.
package localdiscussionv1

import "encoding/json"

// Op selects the standalone Discussion handler.
const Op = "local_discussion"

// Input scopes one action to a room and one bearer credential.
type Input struct {
	DiscussionID string `json:"discussionId,omitempty"`
	Secret       string `json:"secret,omitempty"`
	Call
}

// Call contains the arguments of one Discussion action.
type Call struct {
	Action          string          `json:"action"`
	Title           string          `json:"title,omitempty"`
	RLimit          int             `json:"rLimit,omitempty"`
	MemberID        string          `json:"memberId,omitempty"`
	MemberKind      string          `json:"memberKind,omitempty"`
	MemberKey       string          `json:"memberKey,omitempty"`
	PlanMaxRuns     int             `json:"planMaxRuns,omitempty"`
	PlanKind        string          `json:"planKind,omitempty"`
	IntervalMinutes int             `json:"intervalMinutes,omitempty"`
	EventKey        string          `json:"eventKey,omitempty"`
	ArmID           string          `json:"armId,omitempty"`
	PlanUntilMS     int64           `json:"planUntilMs,omitempty"`
	Text            string          `json:"text,omitempty"`
	RecipientID     string          `json:"recipientId,omitempty"`
	PlanID          string          `json:"planId,omitempty"`
	DueMS           int64           `json:"dueMs,omitempty"`
	TaskID          string          `json:"taskId,omitempty"`
	ClaimID         string          `json:"claimId,omitempty"`
	Result          json.RawMessage `json:"result,omitempty"`
	After           int64           `json:"after,omitempty"`
}

// Message is one public contribution with its real author and optional round.
type Message struct {
	Seq         int64           `json:"seq"`
	ID          string          `json:"id"`
	ActorID     string          `json:"actorId"`
	Kind        string          `json:"kind"`
	Text        string          `json:"text"`
	RecipientID string          `json:"recipientId,omitempty"`
	PublicReply json.RawMessage `json:"publicReply,omitempty"`
	CycleID     string          `json:"cycleId,omitempty"`
	Round       int             `json:"round"`
}

// Position is an agent version linked to its task and optional public reply.
type Position struct {
	AgentID   string          `json:"agentId"`
	CycleID   string          `json:"cycleId"`
	TaskID    string          `json:"taskId"`
	MessageID string          `json:"messageId,omitempty"`
	Round     int             `json:"round"`
	Value     json.RawMessage `json:"value"`
}

// Task contains one leased turn and its bounded frozen context or planning instructions.
type Task struct {
	ID           string    `json:"id"`
	ClaimID      string    `json:"claimId"`
	LeaseUntilMS int64     `json:"leaseUntilMs"`
	CycleID      string    `json:"cycleId,omitempty"`
	Round        int       `json:"round"`
	RLeft        int       `json:"rLeft"`
	History      []Message `json:"history,omitempty"`
	Correction   string    `json:"correction,omitempty"`
	Instructions string    `json:"instructions,omitempty"`
}

// Snapshot is a human-only observation of the round, messages and recorded positions.
type Snapshot struct {
	Title           string     `json:"title"`
	CycleID         string     `json:"cycleId,omitempty"`
	State           string     `json:"state,omitempty"`
	Round           int        `json:"round"`
	RLeft           int        `json:"rLeft"`
	WaitingCapacity bool       `json:"waitingCapacity,omitempty"`
	Through         int64      `json:"through"`
	Messages        []Message  `json:"messages"`
	Positions       []Position `json:"positions,omitempty"`
	RecentPositions []Position `json:"recentPositions,omitempty"`
}

// Plan reports the current state of an authorized background plan. ArmID selects one owner signal.
type Plan struct {
	ID            string `json:"id"`
	State         string `json:"state"`
	Kind          string `json:"kind"`
	EventKey      string `json:"eventKey,omitempty"`
	ArmID         string `json:"armId,omitempty"`
	DueMS         int64  `json:"dueMs,omitempty"`
	ExpiresMS     int64  `json:"expiresMs"`
	CompletedRuns int    `json:"completedRuns"`
	MaxRuns       int    `json:"maxRuns"`
}

// Answer returns a receipt, leased task or observation from the local Discussion.
type Answer struct {
	Status   string    `json:"status"`
	Replayed bool      `json:"replayed,omitempty"`
	ID       string    `json:"id,omitempty"`
	Task     *Task     `json:"task,omitempty"`
	Snapshot *Snapshot `json:"snapshot,omitempty"`
	Plan     *Plan     `json:"plan,omitempty"`
}

// Credential grants one local identity in a single Discussion. Clients keep it out of tool arguments.
type Credential struct {
	DiscussionID string `json:"discussionId"`
	ActorID      string `json:"actorId"`
	Secret       string `json:"secret"`
}
