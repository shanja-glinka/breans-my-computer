package work

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// Review verdicts. They equal workbridgev1.VerdictApproved and workbridgev1.VerdictChangesRequested.
const (
	// VerdictApproved marks a reviewed result as ready for the owner.
	VerdictApproved = "approved"
	// VerdictChangesRequested sends the reviewed result back to its executor as a fix item.
	VerdictChangesRequested = "changes_requested"
)

// reviewGoalTaskBytes bounds the part of the reviewed goal that the goal of a review item repeats.
const reviewGoalTaskBytes = 1024

// reviewerOf decides, before a result is recorded, which participant reviews it. It returns an empty string when the
// result is not reviewed: its item has no role with a reviewer, is itself a review item, or no participant other than
// the author holds the reviewing role. A reviewed result needs the identifier of its review item, which must be new.
func (s State) reviewerOf(att Attempt, reviewItemID string) (string, error) {
	reviewer := s.reviewerOfAttempt(att)
	if reviewer == "" {
		return "", nil
	}
	if reviewItemID == "" {
		return "", fmt.Errorf("%w: a result of role %q is reviewed and needs a review item id", ErrInvalid, att.Snapshot.Role)
	}
	if s.itemIndex(reviewItemID) >= 0 {
		return "", fmt.Errorf("%w: item %q exists", ErrConflict, reviewItemID)
	}
	return reviewer, nil
}

// reviewerOfAttempt returns the participant that would review the result of the attempt, or an empty string.
func (s State) reviewerOfAttempt(att Attempt) string {
	ii := s.itemIndex(att.ItemID)
	if ii < 0 || s.Items[ii].ReviewOf != "" || s.Items[ii].kind().SelfClosing() || s.Items[ii].ReportOf != "" {
		// A review item is not reviewed, and an item that closes itself (a report item too, IMPL-077 O2) has no result for a
		// reviewer to judge.
		return ""
	}
	q := s.reviewBy(s.Items[ii].Role)
	if q == "" {
		return ""
	}
	return s.reviewerFor(att.ParticipantID, q)
}

// requestReview appends the review item reviewItemID for the submitted item at position xi, assigned to reviewer in the
// reviewing role, and returns the events. The caller checked the reviewer with reviewerOf.
func requestReview(next *State, xi int, reviewer, reviewItemID, ref string, origin threadcore.Origin) []Event {
	x := next.Items[xi]
	role := next.reviewBy(x.Role)
	task, cut := clipText(x.Goal, reviewGoalTaskBytes)
	if cut {
		task += "…"
	}
	evs := []Event{newEvent(next, EventReviewRequested, x.ID, ref, origin)}
	accepted := newEvent(next, EventItemAccepted, reviewItemID, ref, origin)
	next.Items = append(next.Items, Item{
		ID:              reviewItemID,
		WorkID:          next.Work.ID,
		AuthorID:        x.AssigneeID,
		LeadID:          reviewer,
		AddressedTo:     reviewer,
		Goal:            "Review the submitted result and answer with a verdict: approved, or changes_requested with remarks.\nTask under review: " + task,
		SourceMessageID: x.SourceMessageID,
		ReviewOf:        x.ID,
		State:           ItemAccepted,
		Revision:        1,
		AcceptedSeq:     accepted.Seq,
	})
	evs = append(evs, accepted)
	return append(evs, assignTo(next, len(next.Items)-1, reviewer, role, ref, origin))
}

// ReviewVerdict delivers the verdict of the current attempt of a review item and finishes that item. The attempt
// ends as submitted with the verdict as its result.
//
// approved makes the reviewed result ready for the owner (the owner's acceptance still closes the item). changes_requested
// creates the fix item cmd.FixItemID, a child of the original item for the executor that wrote the reviewed result, with
// the remarks as its goal; the original item then waits for the fix. When the original already has Limits.MaxReviewRounds
// fix items, the original item waits for the owner with WaitReview and WaitDetailReviewExhausted instead, unless the role of
// the rejected result has a take-over role with a free or suitable holder and the task has no take-over yet: then the core
// creates the take-over fix for that holder (IMPL-071, D-138), and the owner's wait comes only after a rejected take-over.
// A verdict on an item the owner already decided, or on a result no longer submitted, changes nothing but the review item
// and is journaled as superseded. A stale attempt is refused.
func (s State) ReviewVerdict(cmd ReviewVerdictInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || (cmd.Verdict != VerdictApproved && cmd.Verdict != VerdictChangesRequested) {
		return s, nil, nil, fmt.Errorf("%w: a verdict needs an attempt and a verdict of approved or changes_requested", ErrInvalid)
	}
	if cmd.Verdict == VerdictChangesRequested && (cmd.Remarks == "" || cmd.FixItemID == "") {
		return s, nil, nil, fmt.Errorf("%w: a request for changes needs remarks and a fix item id", ErrInvalid)
	}
	if len(cmd.Remarks) > MaxTextBytes {
		return s, nil, nil, fmt.Errorf("%w: remarks are longer than %d bytes", ErrInvalid, MaxTextBytes)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "verdict"); err != nil {
		return s, nil, nil, err
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	att := s.Attempts[ai]
	vi := s.itemIndex(att.ItemID)
	if s.Items[vi].ReviewOf == "" {
		return s, nil, nil, fmt.Errorf("%w: item %q is not a review item", ErrInvalidTransition, s.Items[vi].ID)
	}
	xi := s.itemIndex(s.Items[vi].ReviewOf)
	if xi < 0 {
		return s, nil, nil, fmt.Errorf("%w: reviewed item %q", ErrNotFound, s.Items[vi].ReviewOf)
	}
	if _, enabled := s.development(); enabled && s.developmentPart(s.Items[s.rootIndex(xi)]) && strings.TrimSpace(cmd.Remarks) == "" {
		return s, nil, nil, coded(ErrInvalid, CodeDevelopmentPacket, "give the independent checks and their results or the concrete finding in remarks")
	}
	if need := s.reviewRoleOf(s.Items[vi]); need != "" {
		if p, _ := s.participant(att.ParticipantID); !slices.Contains(p.Roles, need) {
			return s, nil, nil, fmt.Errorf("%w: participant %q does not hold the reviewing role %q", ErrForbidden, att.ParticipantID, need)
		}
	}
	if r := s.lastResult(s.Items[xi].ID); r != nil && r.SubmittedBy == att.ParticipantID {
		// The assignment guard keeps an author away from its review item; this is the same rule at the verdict.
		return s, nil, nil, fmt.Errorf("%w: the author of a result does not review it", ErrForbidden)
	}
	fixing := cmd.Verdict == VerdictChangesRequested && s.Items[xi].State == ItemSubmitted &&
		s.fixRounds(s.Items[s.rootIndex(xi)].ID) < s.Work.Limits.MaxReviewRounds
	if fixing {
		if s.itemIndex(cmd.FixItemID) >= 0 {
			return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, cmd.FixItemID)
		}
		ri := s.rootIndex(xi)
		if xi == ri || !slices.Contains(s.Items[ri].DependsOn, s.Items[xi].ID) {
			if len(s.Items[ri].DependsOn) >= MaxDependsOn {
				return s, nil, nil, fmt.Errorf("%w: item %q already depends on %d items", ErrInvalid, s.Items[ri].ID, MaxDependsOn)
			}
		}
	}
	// A rejected result whose review rounds are used up goes to the role that takes its task over, once per task, instead of
	// to the owner's wait (IMPL-071, D-138, F1, F4). The take-over is decided here, before the clone, with the guards of a fix.
	takeRole, takeHolder := "", ""
	if cmd.Verdict == VerdictChangesRequested && !fixing && s.Items[xi].State == ItemSubmitted && !s.hasTakeover(s.Items[s.rootIndex(xi)].ID) {
		excluded := []string{s.Items[xi].AssigneeID, att.ParticipantID}
		if r := s.lastResult(s.Items[xi].ID); r != nil {
			excluded = append(excluded, r.SubmittedBy)
		}
		takeRole, takeHolder = s.takeoverHolder(s.Items[xi].Role, excluded...)
	}
	if takeHolder != "" {
		if s.itemIndex(cmd.FixItemID) >= 0 {
			return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, cmd.FixItemID)
		}
		ri := s.rootIndex(xi)
		if xi == ri || !slices.Contains(s.Items[ri].DependsOn, s.Items[xi].ID) {
			if len(s.Items[ri].DependsOn) >= MaxDependsOn {
				return s, nil, nil, fmt.Errorf("%w: item %q already depends on %d items", ErrInvalid, s.Items[ri].ID, MaxDependsOn)
			}
		}
	}
	text := cmd.Verdict
	if cmd.Remarks != "" {
		text += ": " + cmd.Remarks
	}
	next := s.clone()
	natt := &next.Attempts[ai]
	natt.Outcome = OutcomeSubmitted
	natt.Result = &Result{ItemID: att.ItemID, AttemptID: att.ID, SubmittedBy: att.ParticipantID, Text: text}
	advanceCursor(&next, ai)
	v := &next.Items[vi]
	v.State = ItemDone
	v.WaitReason = ""
	v.WaitDetail = "" // the hold of a running attempt ends with it
	v.Revision++
	evs := []Event{newEvent(&next, EventReviewVerdict, v.ID, cmd.CommandRef, cmd.Origin)}
	x := &next.Items[xi]
	if x.State != ItemSubmitted {
		evs = append(evs, newEvent(&next, EventReviewSuperseded, x.ID, cmd.CommandRef, cmd.Origin))
		return next, evs, nil, nil
	}
	if cmd.Verdict == VerdictApproved {
		x.Revision++
		evs = append(evs, newEvent(&next, EventReviewApproved, x.ID, cmd.CommandRef, cmd.Origin))
		if pi := next.resultAttempt(x.ID); pi >= 0 {
			// The result becomes ready for acceptance on the slice the reviewer saw (W06).
			evs = append(evs, markStaleConditions(&next, pi, att, xi, cmd.CommandRef, cmd.Origin)...)
		}
		evs = append(evs, approveFix(&next, xi, cmd.CommandRef, cmd.Origin)...)
		return next, evs, nil, nil
	}
	ri := next.rootIndex(xi)
	if takeHolder != "" {
		evs = append(evs, requestTakeover(&next, xi, ri, att.ParticipantID, takeHolder, takeRole, cmd)...)
		return next, evs, nil, nil
	}
	if !fixing {
		if slices.ContainsFunc(next.Items, next.Items[xi].awaitedBySiblingFix) {
			evs = append(evs, followRetriedFix(&next, xi, ri, cmd.CommandRef, cmd.Origin)...)
			return next, evs, nil, nil
		}
		root := &next.Items[ri]
		root.State = ItemWaiting
		root.WaitReason = WaitReview
		root.WaitDetail = WaitDetailReviewExhausted
		root.Revision++
		evs = append(evs, newEvent(&next, EventReviewExhausted, root.ID, cmd.CommandRef, cmd.Origin))
		return next, evs, nil, nil
	}
	evs = append(evs, requestFix(&next, xi, ri, att.ParticipantID, cmd)...)
	return next, evs, nil, nil
}

// approveFix settles the original item of a review chain after the review approved its fix at position xi. The
// approved result of the fix stands for the result of the original (effectiveResult reads it): the fix is done as the
// reviewed work, the original leaves its wait for the fix and becomes submitted, ready for the owner, and its lead
// does not change. The owner's acceptance of the original still closes it; the approval of a review is not the
// acceptance of the owner. An approved result that is not a fix, or an original that no longer waits for its fix,
// changes nothing more.
func approveFix(next *State, xi int, ref string, origin threadcore.Origin) []Event {
	fix := &next.Items[xi]
	if fix.FixOf == "" {
		return nil
	}
	ri := next.itemIndex(fix.ParentID)
	if ri < 0 {
		return nil
	}
	root := &next.Items[ri]
	if root.State != ItemWaiting || (root.WaitReason != WaitDependency && root.WaitReason != WaitReview) {
		return nil
	}
	fix.State = ItemDone
	fix.Revision++
	root.DependsOn = slices.DeleteFunc(slices.Clone(root.DependsOn), func(id string) bool { return id == fix.ID })
	root.State = ItemSubmitted
	root.WaitReason = ""
	root.WaitDetail = ""
	if slices.ContainsFunc(next.Items, func(it Item) bool { return it.waitsForSiblingFix(*fix) }) {
		root.State, root.WaitReason = ItemWaiting, WaitDependency // a fix retried after its failure still follows this one
	}
	root.Revision++
	evs := []Event{newEvent(next, EventFixApproved, root.ID, ref, origin)}
	return append(evs, passSiblingFix(next, xi, "", ref, origin)...)
}

// requestFix creates the fix item for the submitted item at position xi in the review chain whose original is at
// position ri. The fix is a child of the original item, led as the original is, assigned to the executor that wrote
// the rejected result in the same role. The original waits for it; a rejected fix is stopped, because the original
// now waits for its successor.
func requestFix(next *State, xi, ri int, reviewerID string, cmd ReviewVerdictInput) []Event {
	x := next.Items[xi]
	evs := waitForFix(next, xi, ri, cmd)
	return append(evs, appendFix(next, xi, ri, reviewerID, x.AssigneeID, x.Role, false, cmd)...)
}

// requestTakeover creates the take-over fix for the rejected submitted item at position xi in the review chain whose original
// is at position ri (IMPL-071, D-138, F1, F4). The fix is a child of the original item, its author is the reviewer of the
// verdict, and it is assigned at once to holder in the take-over role. It waits and is reviewed like any fix; requestFix is not
// used, because it would send the fix back to the author of the rejected result.
func requestTakeover(next *State, xi, ri int, reviewerID, holder, role string, cmd ReviewVerdictInput) []Event {
	evs := waitForFix(next, xi, ri, cmd)
	return append(evs, appendFix(next, xi, ri, reviewerID, holder, role, true, cmd)...)
}

// reasonSupersededByFix is the reason a rejected fix keeps when another fix follows it.
const reasonSupersededByFix = "superseded by a fix after a review"

// waitForFix makes the original item at position ri wait for the fix cmd.FixItemID of the rejected submitted item at position xi,
// and stops the rejected item when it is itself a fix, because the original now waits for its successor. It returns the
// journal events of the request.
func waitForFix(next *State, xi, ri int, cmd ReviewVerdictInput) []Event {
	x := next.Items[xi]
	root := &next.Items[ri]
	root.State = ItemWaiting
	root.WaitReason = WaitDependency
	root.WaitDetail = ""
	root.Revision++
	if i := slices.Index(root.DependsOn, x.ID); i >= 0 {
		root.DependsOn[i] = cmd.FixItemID
	} else {
		root.DependsOn = append(root.DependsOn, cmd.FixItemID)
	}
	evs := []Event{newEvent(next, EventFixRequested, root.ID, cmd.CommandRef, cmd.Origin)}
	if xi != ri {
		evs = append(evs, passSiblingFix(next, xi, cmd.FixItemID, cmd.CommandRef, cmd.Origin)...)
		rejected := &next.Items[xi]
		rejected.State = ItemStopped
		rejected.FailureReason = reasonSupersededByFix
		rejected.Revision++
		evs = append(evs, newEvent(next, EventItemStopped, rejected.ID, cmd.CommandRef, cmd.Origin))
	}
	return evs
}

// appendFix appends the accepted fix item cmd.FixItemID as a child of the original at position ri, led as the original is, with
// reviewerID as its author, addressed to addressed and assigned to it in role. takeover marks a take-over fix. It returns the
// journal events of the fix.
func appendFix(next *State, xi, ri int, reviewerID, addressed, role string, takeover bool, cmd ReviewVerdictInput) []Event {
	x := next.Items[xi]
	accepted := newEvent(next, EventItemAccepted, cmd.FixItemID, cmd.CommandRef, cmd.Origin)
	next.Items = append(next.Items, Item{
		ID:              cmd.FixItemID,
		WorkID:          next.Work.ID,
		AuthorID:        reviewerID,
		LeadID:          next.Items[ri].LeadID,
		AddressedTo:     addressed,
		ParentID:        next.Items[ri].ID,
		Goal:            "Review remarks to address:\n" + cmd.Remarks,
		SourceMessageID: next.Items[ri].SourceMessageID,
		FixOf:           x.ID,
		State:           ItemAccepted,
		Revision:        1,
		AcceptedSeq:     accepted.Seq,
		Takeover:        takeover,
	})
	return append([]Event{accepted}, assignTo(next, len(next.Items)-1, addressed, role, cmd.CommandRef, cmd.Origin))
}

// releaseFix tells the original item of a fix item at position i that the fix will not return, because it was stopped
// or failed: the fix leaves the dependencies of the original, and an original that waited only for it is submitted
// again, so the owner can still accept its earlier result. It returns the journal event, if any.
func releaseFix(next *State, i int, ref string, origin threadcore.Origin) []Event {
	fix := next.Items[i]
	if fix.FixOf == "" {
		return nil
	}
	evs := passSiblingFix(next, i, "", ref, origin)
	ri := next.itemIndex(fix.ParentID)
	if ri < 0 {
		return evs
	}
	root := &next.Items[ri]
	if root.State == ItemDone || root.State == ItemStopping || root.State == ItemStopped || !slices.Contains(root.DependsOn, fix.ID) {
		return evs
	}
	root.DependsOn = slices.DeleteFunc(slices.Clone(root.DependsOn), func(id string) bool { return id == fix.ID })
	root.Revision++
	if root.State == ItemWaiting && root.WaitReason == WaitDependency && next.depsDone(*root) {
		root.State = ItemSubmitted
		root.WaitReason = ""
	}
	return append(evs, newEvent(next, EventPartStopped, root.ID, ref, origin))
}

// stopOne stops the open item at position i the way Stop does: a running item becomes stopping and gets a cancel
// request for its attempt, any other open item becomes stopped. It returns the event, and the cancel request when one is
// needed.
func stopOne(next *State, i int, ref string, origin threadcore.Origin) (Event, *Outgoing) {
	x := &next.Items[i]
	x.Revision++
	x.WaitReason = ""
	x.WaitDetail = ""
	x.QueueRole, x.QueuedAtMs = "", 0 // a stopped task leaves the queue of its role (IMPL-070, D-126)
	if x.State == ItemRunning {
		if ai := next.currentAttempt(x.ID, x.Generation); ai >= 0 {
			x.State = ItemStopping
			out := Outgoing{
				Kind:               OutgoingCancel,
				WorkID:             next.Work.ID,
				ExecutionRequestID: next.Attempts[ai].ExecutionRequestID,
				ItemID:             x.ID,
				Generation:         x.Generation,
				ParticipantID:      x.AssigneeID,
			}
			return newEvent(next, EventItemStopping, x.ID, ref, origin), &out
		}
	}
	x.State = ItemStopped
	return newEvent(next, EventItemStopped, x.ID, ref, origin), nil
}

// settleReview closes the review chain of the item at position accepted after the owner accepted its result. When the
// accepted item is a fix, the original item is closed as done by the approved result, its dependents are released and it
// keeps its lead. Every other open fix and review item of the chain is stopped, because the owner decided the result.
// An item with no review chain changes nothing.
func settleReview(next *State, accepted int, ref string, origin threadcore.Origin) ([]Event, []Outgoing) {
	ri := next.rootIndex(accepted)
	var evs []Event
	var outs []Outgoing
	if ri != accepted {
		root := &next.Items[ri]
		if root.State != ItemDone && root.State != ItemStopped && root.State != ItemStopping && root.State != ItemFailed {
			root.DependsOn = slices.DeleteFunc(slices.Clone(root.DependsOn), func(id string) bool { return id == next.Items[accepted].ID })
			root.State = ItemDone
			root.WaitReason = ""
			root.WaitDetail = ""
			root.Revision++
			evs = append(evs, newEvent(next, EventResultAccepted, root.ID, ref, origin))
			evs = append(evs, releaseDependents(next, root.ID, ref, origin)...)
		}
	}
	chain := map[string]bool{next.Items[ri].ID: true}
	for changed := true; changed; {
		changed = false
		for i := range next.Items {
			it := next.Items[i]
			if chain[it.ID] {
				continue
			}
			if (it.FixOf != "" && it.ParentID == next.Items[ri].ID) || (it.ReviewOf != "" && chain[it.ReviewOf]) {
				chain[it.ID] = true
				changed = true
			}
		}
	}
	for i := range next.Items {
		it := next.Items[i]
		if i == accepted || !chain[it.ID] || it.ID == next.Items[ri].ID {
			continue
		}
		if it.State == ItemDone || it.State == ItemStopped || it.State == ItemStopping || it.State == ItemFailed {
			continue
		}
		ev, out := stopOne(next, i, ref, origin)
		evs = append(evs, ev)
		if out != nil {
			outs = append(outs, *out)
		}
	}
	return evs, outs
}
