package discussion

import "fmt"

// State of a discussion cycle. StateRound0 while the initial pass runs,
// StateMutual during mutual rounds, StateDone when R is exhausted or nothing
// new was added, StateSuperseded when a newer human message replaced it
// (D-42) and StateStopped when the cycle was stopped.
type State string

const (
	// StateRound0 is the state of a cycle while its initial pass runs.
	StateRound0 State = "round0"

	// StateMutual is the state of a cycle during its mutual rounds.
	StateMutual State = "mutual"

	// StateDone is the state of a cycle once R is exhausted or nothing new was added.
	StateDone State = "done"

	// StateSuperseded is the state of a cycle that a newer human message replaced (D-42).
	StateSuperseded State = "superseded"

	// StateStopped is the state of a cycle that was stopped.
	StateStopped State = "stopped"
)

// ParseState converts a stored string into a State and rejects unknown
// values.
func ParseState(raw string) (State, error) {
	switch s := State(raw); s {
	case StateRound0, StateMutual, StateDone, StateSuperseded, StateStopped:
		return s, nil
	default:
		return "", fmt.Errorf("cycle state: unknown value %q", raw)
	}
}

// IsOpen reports whether a cycle in state s still accepts results.
func IsOpen(s State) bool {
	return s == StateRound0 || s == StateMutual
}
