package localchat

import (
	"errors"
	"time"
)

// ErrTurnUnavailable reports that a turn's state or lease no longer allows the requested operation.
var ErrTurnUnavailable = errors.New("local chat turn is unavailable")

// TurnLease opens an attempt to process one ready turn for five minutes.
const TurnLease = 5 * time.Minute

// TurnResultCommandPrefix reserves a separate message namespace for turn replies.
const TurnResultCommandPrefix = "chat-turn-result:"

// ReadyTurn identifies a task visible only to its exact scoped recipient.
type ReadyTurn struct {
	ID, Kind string
}

// Claim is the replayable result of acquiring a turn's lease.
type Claim struct {
	TurnID, Kind, LeaseID string
	LeaseUntilMS          int64
	Active, Replayed      bool
	Goal                  string
}

// Completion names a live lease and optionally contains the attributed reply.
// An empty reply completes quietly.
type Completion struct {
	TurnID, LeaseID, Text string
}

// CompletedTurn identifies a completed turn and the message sequence of its reply, if any.
type CompletedTurn struct {
	TurnID     string
	MessageSeq int64
	Replayed   bool
}
