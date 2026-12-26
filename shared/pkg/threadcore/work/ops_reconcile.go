package work

import (
	"fmt"
	"slices"
)

// ReconcileFinding is the owner's finding about the external effect of an attempt
// whose outcome is unknown.
type ReconcileFinding string

// Findings of a reconciliation.
const (
	// FindingNotHappened means the external effect is confirmed absent, so the item may run again.
	FindingNotHappened ReconcileFinding = "not_happened"

	// FindingHappened means the owner confirms the external effect happened.
	FindingHappened ReconcileFinding = "happened"

	// FindingFailed means the external effect is confirmed as a failure, so the item fails with its reason.
	FindingFailed ReconcileFinding = "failed"
)

// Reconcile records the owner's finding about an attempt whose external effect is
// unknown. Only the owner reconciles, and only an item that waits for the executor on
// such an attempt, or a stopping item whose attempt reported an unknown effect; the
// latter always ends stopped, keeping the finding (and a happened result) as history. A confirmed absence and a confirmed failure count the attempt as a
// failed attempt. A confirmed absence returns the item to ready while attempts remain
// and fails it otherwise; the absence of the effect of an attempt the provider limit ended (LimitAttempt) is not
// counted: that attempt ends as limited and its item is ready. A happened effect with its result submits the item in the
// same way as a current result, including review when required. A happened finding without a result spends an attempt
// and continues the task if attempts remain. The next writer needs independent proof that the previous run ended.
// A confirmed failure fails the item with its reason; a failed fix leaves the dependencies of its original, as
// any other terminal failure of a fix does.
func (s State) Reconcile(cmd ReconcileInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ItemID == "" || cmd.ExecutionRequestID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: a reconciliation needs an item, an attempt and an actor", ErrInvalid)
	}
	valid := cmd.Finding == FindingNotHappened || cmd.Finding == FindingHappened || cmd.Finding == FindingFailed
	if !valid {
		return s, nil, nil, fmt.Errorf("%w: unknown finding %q", ErrInvalid, cmd.Finding)
	}
	if cmd.Finding == FindingFailed && cmd.Reason == "" {
		return s, nil, nil, fmt.Errorf("%w: a failed finding needs the reason the item keeps", ErrInvalid)
	}
	if cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: only the owner reconciles an attempt", ErrForbidden)
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	it, att := s.Items[ii], s.Attempts[ai]
	j := s.Project.review(it.ID)
	lostReport := j >= 0 && s.Project.Reviews[j].Unconfirmed
	stopping := it.State == ItemStopping || lostReport
	if (it.State != ItemWaiting && !stopping) || it.WaitReason != WaitExecutor {
		return s, nil, nil, fmt.Errorf("%w: item %q does not wait for the executor", ErrInvalidTransition, it.ID)
	}
	if att.ItemID != it.ID || att.Generation != it.Generation || att.Outcome != OutcomeUnknownEffect {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not the unknown effect of item %q", ErrInvalidTransition, att.ExecutionRequestID, it.ID)
	}

	// A late result of the attempt may already be kept as history; it is the
	// executor's own output and is never replaced (the store keeps results
	// insert-only). A happened finding then confirms it, and a different text is
	// a conflict. Stopping and lost project reports still require a result.
	confirmOnly := cmd.Finding == FindingHappened && cmd.Text == "" && att.Result == nil && !stopping
	if cmd.Finding == FindingHappened {
		if att.Result != nil {
			textDiffers := cmd.Text != "" && cmd.Text != att.Result.Text
			evidenceDiffers := len(cmd.Evidence) > 0 && !slices.Equal(cmd.Evidence, att.Result.Evidence)
			if textDiffers || evidenceDiffers {
				return s, nil, nil, fmt.Errorf("%w: attempt %q already has a different result", ErrConflict, att.ExecutionRequestID)
			}
		} else if cmd.Text == "" && !confirmOnly {
			return s, nil, nil, fmt.Errorf("%w: a happened finding needs the result text", ErrInvalid)
		}
	}

	reviewer := ""
	if cmd.Finding == FindingHappened && !stopping && !confirmOnly {
		// A result that happened is submitted like a current result, so it is reviewed in the same way.
		var err error
		if reviewer, err = s.reviewerOf(att, cmd.ReviewItemID); err != nil {
			return s, nil, nil, err
		}
	}
	next := s.clone()
	na := &next.Attempts[ai]
	x := &next.Items[ii]
	x.Revision++
	x.WaitReason = ""
	evs := []Event{newEvent(&next, EventAttemptReconciled, x.ID, cmd.CommandRef, cmd.Origin)}
	if stopping {
		// The owner's stop wins over the finding; the finding is kept as the fact of
		// the attempt, and a happened effect keeps its result as history.
		switch cmd.Finding {
		case FindingHappened:
			na.Outcome = OutcomeSubmitted
			advanceCursor(&next, ai)
			if na.Result == nil {
				na.Result = &Result{ItemID: it.ID, AttemptID: na.ID, SubmittedBy: na.ParticipantID, Text: cmd.Text, Evidence: slices.Clone(cmd.Evidence)}
				if lostReport {
					na.Result.ServiceAction = "project_stale"
				}
			}
		default:
			na.Outcome = OutcomeFailed
			if cmd.Reason != "" {
				x.FailureReason = boundReason(cmd.Reason)
			}
		}
		x.State = ItemStopped
		evs = append(evs, newEvent(&next, EventItemStopped, x.ID, cmd.CommandRef, cmd.Origin))
		return next, evs, nil, nil
	}
	switch cmd.Finding {
	case FindingHappened:
		if confirmOnly {
			na.Outcome = OutcomeFailed
			_, action := externalReason(att.FailureReason)
			x.FailureReason = externalDone
			if action != "" {
				x.FailureReason += ":" + string(action)
			}
			na.FailureReason = x.FailureReason
			countInterruptedFailure(x, s.Work.Limits.MaxAttempts)
			awaitInterruptedRun(s, x, na, cmd.RunEvidence)
			if x.State == ItemFailed {
				evs = append(evs, newEvent(&next, EventItemFailed, x.ID, cmd.CommandRef, cmd.Origin))
				evs = append(evs, releaseFix(&next, ii, cmd.CommandRef, cmd.Origin)...)
			}
			break
		}
		na.Outcome = OutcomeSubmitted
		advanceCursor(&next, ai)
		if na.Result == nil {
			na.Result = &Result{
				ItemID:      it.ID,
				AttemptID:   na.ID,
				SubmittedBy: na.ParticipantID,
				Text:        cmd.Text,
				Evidence:    slices.Clone(cmd.Evidence),
			}
		}
		if next.Project != nil {
			// A stored late report is insert-only. Do not edit or publish
			// that result, apply an old change of direction, or acknowledge
			// delivery on behalf of the coordinator.
			if j := next.Project.review(it.ID); j >= 0 && (att.Result != nil || next.Project.Reviews[j].Version != next.Project.Version || next.Project.Boxes) {
				if att.Result == nil {
					na.Result.ServiceAction = "project_stale"
				}
				x.State = ItemStopped
				evs = append(evs, newEvent(&next, EventItemStopped, x.ID, cmd.CommandRef, cmd.Origin))
				return next, evs, nil, nil
			}
			submission := RecordResultInput{CommandRef: cmd.CommandRef, Origin: cmd.Origin, ExecutionRequestID: cmd.ExecutionRequestID, Text: na.Result.Text, Evidence: na.Result.Evidence, Delivery: na.Result.Delivery}
			if att.Result == nil && next.Project.group(it.ParentID) >= 0 && len(cmd.Evidence) > 0 && cmd.Evidence[0] == "verified" {
				return s, nil, nil, projectError("a reconciliation cannot invent independent verification")
			}
			if err := next.projectPartCheck(ii, submission); err != nil {
				return s, nil, nil, err
			}
			if err := next.projectSubmit(ii, submission); err != nil {
				return s, nil, nil, err
			}
		}
		x.State = ItemSubmitted
		evs = append(evs, newEvent(&next, EventResultSubmitted, x.ID, cmd.CommandRef, cmd.Origin))
		evs = append(evs, markStaleConditions(&next, ai, att, ii, cmd.CommandRef, cmd.Origin)...)
		if reviewer != "" {
			evs = append(evs, requestReview(&next, ii, reviewer, cmd.ReviewItemID, cmd.CommandRef, cmd.Origin)...)
		}
		evs = append(evs, settleSubmitted(&next, ii, cmd.CommandRef, cmd.Origin)...)
		evs = append(evs, takeLeftFollowups(&next, ai, cmd.CommandRef, cmd.Origin)...)
	case FindingFailed:
		na.Outcome = OutcomeFailed
		x.Attempts++
		x.FailureReason = boundReason(cmd.Reason)
		na.FailureReason = x.FailureReason // the confirmed reason replaces the one of the unknown effect (S1)
		x.State = ItemFailed
		evs = append(evs, newEvent(&next, EventItemFailed, x.ID, cmd.CommandRef, cmd.Origin))
		evs = append(evs, releaseFix(&next, ii, cmd.CommandRef, cmd.Origin)...)
	case FindingNotHappened:
		if ProviderLimitReason(na.FailureReason) {
			// The provider CLI ended the attempt at the limit of the login and nothing happened (OQ-34): the limit is no
			// failure, so the attempt ends as limited, uncounted, and the item is ready for a new turn; the reason of the
			// limit stays with the attempt and the item.
			na.Outcome = OutcomeLimited
			x.State = ItemReady
			awaitInterruptedRun(s, x, na, cmd.RunEvidence)
			break
		}
		na.Outcome = OutcomeFailed
		if cmd.Reason != "" {
			x.FailureReason = boundReason(cmd.Reason)
		}
		if _, action := externalReason(att.FailureReason); action != "" {
			x.FailureReason = externalNotDone + ":" + string(action)
		}
		na.FailureReason = x.FailureReason // the confirmed reason replaces the one of the unknown effect (S1)
		countInterruptedFailure(x, s.Work.Limits.MaxAttempts)
		awaitInterruptedRun(s, x, na, cmd.RunEvidence)
		if x.State == ItemFailed {
			evs = append(evs, newEvent(&next, EventItemFailed, x.ID, cmd.CommandRef, cmd.Origin))
			evs = append(evs, releaseFix(&next, ii, cmd.CommandRef, cmd.Origin)...)
		}
	}
	return next, evs, nil, nil
}
