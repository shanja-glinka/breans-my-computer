package work

import (
	"fmt"
	"slices"
	"strings"
)

// MoreReview gives a task whose review rounds are used up one more round of fixes (IMPL-070). Only the owner decides it, and
// only for a task that waits for the owner with WaitReview and WaitDetailReviewExhausted. The round is what a request for
// changes makes while rounds remain: a fix item for the executor of the last result, with the remarks of the last review as
// its goal, and the task waits for that fix. The result of the fix is reviewed as every result of the task is; a review
// that asks for changes again leaves the task waiting for the owner once more, so each further round is the owner's word.
// The limit of the work does not change.
func (s State) MoreReview(cmd MoreReviewInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ItemID == "" || cmd.FixItemID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: one more round needs the task, the id of the fix and an actor", ErrInvalid)
	}
	if cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: only the owner gives a task one more round of review", ErrForbidden)
	}
	ri := s.itemIndex(cmd.ItemID)
	if ri < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	root := s.Items[ri]
	if root.State != ItemWaiting || root.WaitReason != WaitReview || root.WaitDetail != WaitDetailReviewExhausted {
		return s, nil, nil, fmt.Errorf("%w: item %q does not wait for the owner after its review rounds", ErrInvalidTransition, root.ID)
	}
	if s.itemIndex(cmd.FixItemID) >= 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, cmd.FixItemID)
	}
	// The result the last review judged: the last fix of the task that is handed in, or the task itself when it had no fix.
	xi := ri
	for i := range s.Items {
		if s.Items[i].ParentID == root.ID && s.Items[i].FixOf != "" && s.Items[i].State == ItemSubmitted {
			xi = i
		}
	}
	// The remarks of that review are the goal of the new fix, and its reviewer the author of the fix item.
	remarks, reviewer := "", ""
	for i := range s.Items {
		if s.Items[i].ReviewOf != s.Items[xi].ID {
			continue
		}
		if r := s.lastResult(s.Items[i].ID); r != nil {
			remarks, reviewer = strings.TrimPrefix(r.Text, VerdictChangesRequested+": "), r.SubmittedBy
		}
	}
	if remarks == "" || reviewer == "" {
		return s, nil, nil, fmt.Errorf("%w: item %q has no review remarks to fix", ErrInvalidTransition, root.ID)
	}
	if xi == ri || !slices.Contains(root.DependsOn, s.Items[xi].ID) {
		if len(root.DependsOn) >= MaxDependsOn {
			return s, nil, nil, fmt.Errorf("%w: item %q already depends on %d items", ErrInvalid, root.ID, MaxDependsOn)
		}
	}
	next := s.clone()
	x := next.Items[xi]
	plan := fixPlan{root: ri, holder: x.AssigneeID, role: x.Role}
	request := fixRequest{ref: cmd.CommandRef, origin: cmd.Origin, id: cmd.FixItemID, reason: remarks, author: reviewer}
	evs := requestFix(&next, xi, plan, request)
	return next, evs, nil, nil
}
