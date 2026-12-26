package work

import (
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// ExternalAction is the public kind of an external action, without its tool name or arguments.
type ExternalAction string

// External action kinds describe only what the owner needs to check.
const (
	ExternalGitHubPush ExternalAction = "github_push"
	ExternalGitHubRepo ExternalAction = "github_repo"
	ExternalTelegram   ExternalAction = "telegram"
	ExternalCommand    ExternalAction = "command"
)

// Evidence describes the computer's facts about an interrupted execution.
type Evidence struct {
	// Contained means the run had no folder, had read access, or wrote only to its own Work copy.
	Contained bool
	// CopyPreserved means the isolated copy still holds the previous attempt's changes.
	CopyPreserved bool
	// RunEnded means the computer proved the previous execution and its writers stopped.
	RunEnded bool
	// NoWrite means the computer proved the run had no write access to a folder.
	NoWrite bool
	// NoSend means the computer proved the attempt never started.
	NoSend bool
	// CompletedActions lists all confirmed external actions in execution order.
	CompletedActions []ExternalAction
	// UnfinishedAction is the one external action whose outcome could not be confirmed.
	UnfinishedAction ExternalAction
}

// ReasonCancelledUnasked identifies cancellation without a stop request.
const ReasonCancelledUnasked = "executor cancelled the attempt without a stop request"

// WaitRunEnd holds a reconciled item until the computer proves the previous writer ended.
const WaitRunEnd WaitReason = "run_end"

// WaitDetailRunEnd is the word for a task, or an attempt that has not started yet, that waits until the previous run in its copy ends. A client words it.
const WaitDetailRunEnd = "run_end"

const (
	externalUnconfirmed = "external_unconfirmed"
	externalDone        = "external_done"
	externalNotDone     = "external_not_happened"
)

// externalKind closes the set of action words that may leave the computer.
func externalKind(action ExternalAction) ExternalAction {
	switch action {
	case ExternalGitHubPush, ExternalGitHubRepo, ExternalTelegram:
		return action
	default:
		return ExternalCommand
	}
}

// interruptionOutcome applies the report table to the current attempt using only the facts supplied by the computer.
func (s State) interruptionOutcome(att Attempt, outcome AttemptOutcome, reason string, limit, idle bool, facts *Evidence) (ended AttemptOutcome, recordedReason string) {
	cancelled := outcome == OutcomeUnknownEffect && reason == ReasonCancelledUnasked
	if reason == ReasonInvalidActionOutput || reason == "no_send" || facts != nil && facts.NoSend {
		return outcome, reason
	}
	if facts != nil {
		if facts.UnfinishedAction != "" {
			return OutcomeUnknownEffect, externalUnconfirmed + ":" + string(externalKind(facts.UnfinishedAction))
		}
		if len(facts.CompletedActions) > 0 {
			return OutcomeUnknownEffect, externalDone + ":" + string(externalKind(facts.CompletedActions[0]))
		}
	}
	if limit {
		kind, known := s.kindOf(att.ParticipantID)
		if idle || known && kind.Service() && (facts == nil || facts.RunEnded && (facts.Contained || facts.NoWrite)) {
			return OutcomeLimited, reason
		}
	}
	contained := facts != nil && facts.Contained && facts.RunEnded
	switch {
	case limit || cancelled:
		if contained {
			return OutcomeFailed, reason
		}
		return OutcomeUnknownEffect, reason
	case outcome == OutcomeFailed && facts != nil && !facts.RunEnded:
		return OutcomeUnknownEffect, reason
	default:
		return outcome, reason
	}
}

// countInterruptedFailure spends one attempt and returns the event for a retry or terminal failure.
func countInterruptedFailure(it *Item, maxAttempts int) EventKind {
	it.Attempts++
	it.WaitReason = ""
	if it.Attempts < maxAttempts {
		it.State = ItemReady
		return EventAttemptFailed
	}
	it.State = ItemFailed
	return EventItemFailed
}

// externalReason reads a closed action kind from a stored interruption reason.
func externalReason(reason string) (string, ExternalAction) {
	prefix, word, found := strings.Cut(reason, ":")
	if !found || (prefix != externalUnconfirmed && prefix != externalDone && prefix != externalNotDone) {
		return "", ""
	}
	action := ExternalAction(word)
	if action != ExternalCommand && externalKind(action) != action {
		return "", ""
	}
	return prefix, action
}

// interruptedAttempt identifies a previous attempt worth inspecting for a continuation note.
func interruptedAttempt(it Item, att Attempt) bool {
	if it.earlierSeries(att) || att.ParticipantID != it.AssigneeID || att.Snapshot.Role != it.Role ||
		att.RefusalCode != "" || att.FailureReason == ReasonInvalidActionOutput ||
		att.FailureReason == "no_send" || att.FailureReason == "worker_unavailable" {
		return false
	}
	return att.Outcome == OutcomeFailed || att.Outcome == OutcomeLimited && !att.IdleLimit
}

// InterruptedItems returns the previous attempts of ready items that the computer may inspect for continuation notes.
func (s State) InterruptedItems() []Attempt {
	if s.Stopped() {
		return nil
	}
	var out []Attempt
	for _, it := range s.Items {
		if it.State != ItemReady || it.Generation <= it.RetriedGeneration || it.Attempts >= s.Work.Limits.MaxAttempts {
			continue
		}
		if ai := s.currentAttempt(it.ID, it.Generation); ai >= 0 && interruptedAttempt(it, s.Attempts[ai]) {
			out = append(out, cloneAttempt(s.Attempts[ai]))
		}
	}
	return out
}

// awaitInterruptedRun separates the owner's finding about an action from proof that the old writer ended.
func awaitInterruptedRun(s State, it *Item, attempt *Attempt, facts *Evidence) {
	if facts != nil && (facts.RunEnded || facts.NoWrite || facts.NoSend) {
		return
	}
	if facts == nil && s.Resource == nil {
		return
	}
	attempt.ReconciledOutcome, attempt.Outcome = attempt.Outcome, OutcomeUnknownEffect
	it.State, it.WaitReason, it.WaitDetail = ItemWaiting, WaitRunEnd, WaitDetailRunEnd
}

// resumeInterruptedRuns releases only the wait for the exact prior execution proved to have ended.
func resumeInterruptedRuns(next *State, cmd ScheduleInput) []Event {
	var evs []Event
	for _, id := range cmd.EndedRuns {
		ai := next.attemptIndex(id)
		if ai < 0 {
			continue
		}
		att := &next.Attempts[ai]
		if att.Outcome != OutcomeUnknownEffect || (att.ReconciledOutcome != OutcomeFailed && att.ReconciledOutcome != OutcomeLimited) {
			continue
		}
		ii := next.itemIndex(att.ItemID)
		if ii < 0 {
			continue
		}
		it := &next.Items[ii]
		if it.Generation != att.Generation || (it.State != ItemStopped && (it.State != ItemWaiting || it.WaitReason != WaitRunEnd)) {
			continue
		}
		att.Outcome, att.ReconciledOutcome = att.ReconciledOutcome, ""
		if it.State == ItemStopped {
			evs = append(evs, newEvent(next, EventWaitSatisfied, it.ID, cmd.CommandRef, cmd.Origin))
			continue
		}
		it.State, it.WaitReason, it.WaitDetail = ItemReady, "", ""
		it.Revision++
		if att.Outcome == OutcomeFailed && it.Attempts >= next.Work.Limits.MaxAttempts {
			it.State = ItemFailed
			evs = append(evs, newEvent(next, EventItemFailed, it.ID, cmd.CommandRef, cmd.Origin))
			evs = append(evs, releaseFix(next, ii, cmd.CommandRef, cmd.Origin)...)
			continue
		}
		evs = append(evs, newEvent(next, EventWaitSatisfied, it.ID, cmd.CommandRef, cmd.Origin))
	}
	return evs
}

// recordInterruptedOutcome applies a resolved outcome to an open, current attempt.
func recordInterruptedOutcome(next *State, ai, ii int, outcome AttemptOutcome, reason, ref string, origin threadcore.Origin) []Event {
	att, it := &next.Attempts[ai], &next.Items[ii]
	att.Outcome, att.FailureReason = outcome, boundReason(reason)
	it.FailureReason = att.FailureReason
	var kind EventKind
	switch outcome {
	case OutcomeUnknownEffect:
		it.State, it.WaitReason = ItemWaiting, WaitExecutor
		kind = EventAttemptUnknownEffect
	case OutcomeLimited:
		it.State, it.WaitReason = ItemReady, ""
		kind = EventAttemptLimited
	default:
		kind = countInterruptedFailure(it, next.Work.Limits.MaxAttempts)
	}
	evs := []Event{newEvent(next, kind, it.ID, ref, origin)}
	if kind == EventItemFailed {
		evs = append(evs, releaseFix(next, ii, ref, origin)...)
	}
	return evs
}
