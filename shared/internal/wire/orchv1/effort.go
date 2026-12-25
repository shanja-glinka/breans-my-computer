package orchv1

import (
	"slices"
	"strings"
)

// MaxEffort is the highest reasoning effort any service may submit to or
// dispatch through the Orchestrator (D-74). Core refuses a higher level on
// every write, the Orchestrator refuses a job naming one, and the host
// worker never passes one to a provider CLI.
const MaxEffort = "high"

// effortRank orders the reasoning levels the pinned provider CLIs know,
// from the cheapest to the most expensive.
func effortRank() []string { return []string{"low", "medium", "high", "xhigh", "max", "ultra"} }

// EffortAbove reports whether effort ranks above limit. An empty effort (the
// executor default) and a level outside the known ranking are never above:
// the runtime catalogue, not this policy, rejects unknown levels.
func EffortAbove(effort, limit string) bool {
	rank := effortRank()
	return slices.Index(rank, strings.TrimSpace(effort)) > slices.Index(rank, limit)
}

// EffortAboveMax reports whether effort ranks above [MaxEffort].
func EffortAboveMax(effort string) bool { return EffortAbove(effort, MaxEffort) }

// ClampEffort returns effort, or [MaxEffort] when effort ranks above it: the
// dispatch-side guard for work stored before D-74.
func ClampEffort(effort string) string {
	if EffortAboveMax(effort) {
		return MaxEffort
	}
	return effort
}
