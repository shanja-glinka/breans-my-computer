package discussion

import "fmt"

// AttemptState is the observable state of one attempt (BACKEND.md §10). The
// terminal states keep abstention, invalid output, technical failure,
// timeout and cancellation apart (INV-11).
type AttemptState string

const (
	// AttemptQueued is the state of an attempt that waits to start.
	AttemptQueued AttemptState = "queued"

	// AttemptRunning is the state of an attempt that is in progress.
	AttemptRunning AttemptState = "running"

	// AttemptAccepted is the terminal state of an attempt whose reply was accepted as a public reply.
	AttemptAccepted AttemptState = "accepted"

	// AttemptAbstained is the terminal state of an attempt whose agent chose to abstain.
	AttemptAbstained AttemptState = "abstained"

	// AttemptInvalid is the terminal state of an attempt whose output did not form a valid pair (D-40).
	AttemptInvalid AttemptState = "invalid"

	// AttemptFailed is the terminal state of an attempt that failed technically.
	AttemptFailed AttemptState = "failed"

	// AttemptTimeout is the terminal state of an attempt that ran out of time.
	AttemptTimeout AttemptState = "timeout"

	// AttemptCancelled is the terminal state of an attempt cancelled before it finished, such as one superseded by a newer message (D-42).
	AttemptCancelled AttemptState = "cancelled"
)

// ParseAttemptState converts a stored string into an AttemptState and rejects
// unknown values.
func ParseAttemptState(raw string) (AttemptState, error) {
	switch s := AttemptState(raw); s {
	case AttemptQueued, AttemptRunning, AttemptAccepted, AttemptAbstained, AttemptInvalid, AttemptFailed, AttemptTimeout, AttemptCancelled:
		return s, nil
	default:
		return "", fmt.Errorf("execution state: unknown value %q", raw)
	}
}

// IsTerminal reports whether the state never changes again.
func (s AttemptState) IsTerminal() bool {
	return s != AttemptQueued && s != AttemptRunning
}

// MaxAttempts is how many attempts one participant gets per round (D-40): the
// first and one corrected retry after a contract violation.
const MaxAttempts = 2

// MayRetry reports whether attempt number attempt, when it ended in a contract
// violation, allows a corrected attempt.
func MayRetry(attempt int) bool {
	return attempt < MaxAttempts
}

// Attempt is the minimal view of one attempt that the round rules read: the
// participant it belongs to, the round it was launched in and its state.
type Attempt struct {
	ParticipantID string
	Round         int
	State         AttemptState
}
