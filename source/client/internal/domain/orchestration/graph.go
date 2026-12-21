package orchestration

// EdgePolicy says whether a dependency must succeed (required) or only end
// (optional) before its dependant may start (MSA-A04).
type EdgePolicy string

// Edge policies of graph_edges.
const (
	EdgeRequired EdgePolicy = "required"
	EdgeOptional EdgePolicy = "optional"
)

// Dependency is one incoming edge of a node together with the current state
// of the node it depends on.
type Dependency struct {
	Policy EdgePolicy
	State  State
}

// Readiness is the verdict for a node waiting on its dependencies.
type Readiness int

// Readiness verdicts.
const (
	// Waiting means some dependency has not ended; the node holds no slot and
	// no session while waiting (MSA-T07).
	Waiting Readiness = iota
	// Ready means the node may enter the queue.
	Ready
	// Blocked means a required dependency ended without success; failed,
	// cancelled and unknown never satisfy it (MSA-T08).
	Blocked
)

// Resolve decides readiness from the states of all dependencies. A required
// dependency is satisfied only by completed; outcome_unknown and
// reconciliation_required block because terminal is not success. An optional
// dependency is satisfied by any terminal or unknown outcome.
func Resolve(deps []Dependency) Readiness {
	verdict := Ready
	for _, d := range deps {
		ended := d.State.Terminal() || d.State == StateOutcomeUnknown || d.State == StateReconciliationRequired
		switch {
		case d.Policy == EdgeRequired && ended && d.State != StateCompleted:
			return Blocked
		case !ended:
			verdict = Waiting
		}
	}
	return verdict
}

// WaitingChildrenReason is the state_reason of a node that waits in
// waiting_capacity for its dependencies and is not an assignment candidate.
const WaitingChildrenReason = "children"
