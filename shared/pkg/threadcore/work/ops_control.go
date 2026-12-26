package work

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// Stop stops an item for the owner of the work. A running item becomes stopping and
// gets a cancel request for its attempt; the stop completes later through
// ConfirmStopped. Every other open item becomes stopped at once. Items that depend on
// the stopped item or are its delegated parts (ParentID), directly or through others,
// are stopped as its continuation, and
// independent items stay as they are.
func (s State) Stop(cmd StopInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ItemID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: a stop needs an item and an actor", ErrInvalid)
	}
	if cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: only the owner stops items", ErrForbidden)
	}
	root := s.itemIndex(cmd.ItemID)
	if root < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	if st := s.Items[root].State; st == ItemDone {
		return s, nil, nil, fmt.Errorf("%w: item %q is done", ErrInvalidTransition, cmd.ItemID)
	}
	if st := s.Items[root].State; st == ItemStopping || st == ItemStopped {
		return s, nil, nil, nil
	}
	next := s.clone()
	var evs []Event
	var outs []Outgoing
	for _, i := range next.stopOrder(root) {
		if st := next.Items[i].State; st == ItemDone || st == ItemStopping || st == ItemStopped {
			continue
		}
		ev, out := stopOne(&next, i, cmd.CommandRef, cmd.Origin)
		evs = append(evs, ev)
		if out != nil {
			outs = append(outs, *out)
		}
	}
	evs = append(evs, releaseParents(&next, next.stopOrder(root), cmd.CommandRef, cmd.Origin)...)
	return next, evs, outs, nil
}

// releaseParents tells the parent of every stopped delegated part outside the
// stopped set that the part will not return: the part leaves the parent's
// dependencies and the parent is ready again once its other dependencies are
// done. The lead stays responsible for the parent's result and decides how to
// continue (A14, §4: partial results are kept, independent work stays active).
func releaseParents(next *State, stopped []int, ref string, origin threadcore.Origin) []Event {
	inSet := make(map[int]bool, len(stopped))
	for _, i := range stopped {
		inSet[i] = true
	}
	var evs []Event
	for _, i := range stopped {
		part := next.Items[i]
		if part.ParentID == "" {
			continue
		}
		p := next.itemIndex(part.ParentID)
		if p < 0 || inSet[p] {
			continue
		}
		if part.FixOf != "" {
			// A stopped fix does not release the original item to run again: the original is submitted again.
			evs = append(evs, releaseFix(next, i, ref, origin)...)
			continue
		}
		parent := &next.Items[p]
		if parent.State == ItemDone || parent.State == ItemStopping || parent.State == ItemStopped || !slices.Contains(parent.DependsOn, part.ID) {
			continue
		}
		parent.DependsOn = slices.DeleteFunc(slices.Clone(parent.DependsOn), func(id string) bool { return id == part.ID })
		parent.Revision++
		if parent.State == ItemWaiting && parent.WaitReason == WaitDependency && next.depsDone(*parent) {
			parent.State = ItemReady
			parent.WaitReason = ""
		}
		evs = append(evs, newEvent(next, EventPartStopped, parent.ID, ref, origin))
	}
	return evs
}

// attemptActor resolves the actor of an agent action from the attempt that the execution request identifies: the
// participant of the attempt, which must be current (the request, the generation and the assignee still match). A
// declared actor other than that participant is refused, so an agent never acts as someone else. It also returns the
// item of the attempt.
func (s State) attemptActor(executionRequestID, declared string) (actor, itemID string, err error) {
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 {
		return "", "", fmt.Errorf("%w: attempt %q", ErrNotFound, executionRequestID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return "", "", fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, executionRequestID)
	}
	if err := s.refuseAmbientAction(executionRequestID, "handover or acceptance of a part"); err != nil {
		return "", "", err
	}
	att := s.Attempts[ai]
	if declared != "" && declared != att.ParticipantID {
		return "", "", fmt.Errorf("%w: attempt %q acts for participant %q, not %q", ErrForbidden, executionRequestID, att.ParticipantID, declared)
	}
	return att.ParticipantID, att.ItemID, nil
}

// ProposeHandover proposes that another participant become the lead of the item's
// result. Only the current lead may propose, and the lead stays responsible until the
// proposed recipient accepts.
func (s State) ProposeHandover(cmd ProposeHandoverInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID != "" {
		actor, itemID, err := s.attemptActor(cmd.ExecutionRequestID, cmd.ActorID)
		if err != nil {
			return s, nil, nil, err
		}
		cmd.ActorID = actor
		if cmd.ItemID == "" {
			cmd.ItemID = itemID
		}
	}
	if cmd.ItemID == "" || cmd.ActorID == "" || cmd.RecipientID == "" {
		return s, nil, nil, fmt.Errorf("%w: a handover needs an item, an actor and a recipient", ErrInvalid)
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	it := s.Items[ii]
	if cmd.ActorID != it.LeadID {
		return s, nil, nil, fmt.Errorf("%w: only the lead of item %q proposes a handover", ErrForbidden, it.ID)
	}
	if err := s.refuseAmbient(cmd.RecipientID, "a handover"); err != nil {
		return s, nil, nil, err
	}
	if !s.isParticipant(cmd.RecipientID) {
		return s, nil, nil, fmt.Errorf("%w: participant %q", ErrNotFound, cmd.RecipientID)
	}
	if cmd.RecipientID == it.LeadID {
		return s, nil, nil, fmt.Errorf("%w: the lead cannot hand over to itself", ErrInvalid)
	}
	if it.State == ItemDone || it.State == ItemStopped || it.State == ItemSplitInto {
		return s, nil, nil, fmt.Errorf("%w: item %q is %s", ErrInvalidTransition, it.ID, it.State)
	}
	if it.HandoverTo == cmd.RecipientID {
		return s, nil, nil, nil
	}
	next := s.clone()
	x := &next.Items[ii]
	x.HandoverTo = cmd.RecipientID
	x.Revision++
	return next, []Event{newEvent(&next, EventHandoverProposed, x.ID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// AcceptHandover makes the proposed recipient the lead of the item's result. Only the
// proposed recipient may accept, and without a pending proposal nothing changes hands.
func (s State) AcceptHandover(cmd AcceptHandoverInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID != "" {
		actor, _, err := s.attemptActor(cmd.ExecutionRequestID, cmd.ActorID)
		if err != nil {
			return s, nil, nil, err
		}
		cmd.ActorID = actor
	}
	if cmd.ItemID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: an acceptance needs an item and an actor", ErrInvalid)
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	it := s.Items[ii]
	if it.HandoverTo == "" {
		return s, nil, nil, fmt.Errorf("%w: item %q has no pending handover", ErrInvalidTransition, it.ID)
	}
	if cmd.ActorID != it.HandoverTo {
		return s, nil, nil, fmt.Errorf("%w: only the proposed recipient accepts a handover", ErrForbidden)
	}
	next := s.clone()
	x := &next.Items[ii]
	x.LeadID = cmd.ActorID
	x.HandoverTo = ""
	x.Revision++
	return next, []Event{newEvent(&next, EventHandoverAccepted, x.ID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// AcceptResult accepts a submitted result for the owner of the work and makes the
// item done. Items waiting for it become ready in the same transition, once. Repeating
// the acceptance of a done item changes nothing. An item that waits for the owner with
// WaitReview can be accepted too, and so can an original whose fix is still open: the owner's right is above the
// review loop. The acceptance does not wait for a review: it stops (and cancels, when running) the open fix and
// review items of the item's chain, and accepting a fix item closes the original.
func (s State) AcceptResult(cmd AcceptResultInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ItemID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: an acceptance needs an item and an actor", ErrInvalid)
	}
	if cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: only the owner accepts results", ErrForbidden)
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	state := s.Items[ii].State
	if state == ItemDone {
		return s, nil, nil, nil
	}
	if state != ItemSubmitted && (state != ItemWaiting || s.Items[ii].WaitReason != WaitReview) && !s.waitsForFix(ii) {
		return s, nil, nil, fmt.Errorf("%w: item %q is %s, not submitted", ErrInvalidTransition, cmd.ItemID, state)
	}
	next := s.clone()
	evs, outs := closeAccepted(&next, ii, EventResultAccepted, cmd.CommandRef, cmd.Origin)
	evs = append(evs, next.keepReturnCondition(ii, cmd.ProjectMemory, cmd.CommandRef, cmd.Origin)...)
	return next, evs, outs, nil
}

// closeAccepted makes the submitted item at position ii done and journals it as kind. The owner's acceptance wins over a
// review in progress: the open fix and review items of the chain are stopped, and the original item of an accepted
// fix is closed by its result. The items that wait for the item are released once. It serves the acceptance of the
// owner and the acceptance of a part by its author.
func closeAccepted(next *State, ii int, kind EventKind, ref string, origin threadcore.Origin) ([]Event, []Outgoing) {
	x := &next.Items[ii]
	x.State = ItemDone
	x.WaitReason = ""
	x.WaitDetail = ""
	x.Revision++
	id := x.ID
	evs := []Event{newEvent(next, kind, id, ref, origin)}
	reviewEvs, outs := settleReview(next, ii, ref, origin)
	evs = append(evs, reviewEvs...)
	if next.Items[ii].FixOf == "" {
		evs = append(evs, releaseDependents(next, id, ref, origin)...)
		// A participant that waits for this item as an obligation goes on now, not at its time of reconsideration (K119).
		evs = append(evs, wakeObligationWaits(next, id, ref, origin)...)
	}
	return evs, outs
}

// AcceptPart closes an internal part for the participant that handed it out or asked for it (D-118 p. 1): a part
// created by a delegation or by the acceptance of a request, whose Item.AuthorID is the actor. The actor is named in
// ActorID, or taken from the attempt when ExecutionRequestID is given.
//
// Only that author closes the part, not the lead of the parent item, and the approval of a reviewer does not close it
// (it only makes the result ready for the author). The part must be submitted, and the review rule of its role must
// not stand in the way: the role has no reviewer, or the latest review of the part is an approval with no open fix or
// review left. A part whose review rounds are used up, the item of a person (a top item) and a fix or review item are
// closed by the owner with AcceptResult only. A participant never accepts a result it submitted itself (K124). The
// participants that wait for the part as an obligation go on at once (K119). Repeating the acceptance of a done part
// changes nothing. An acceptance from an attempt is refused with CodeResultNotShown while the data layers the participant
// was shown (this turn and the earlier turns it answered) do not hold the whole result of the part, every part of a
// result longer than its cap included (IMPL-067 B1); an acceptance named by ActorID alone has no layer to check.
func (s State) AcceptPart(cmd AcceptPartInput) (State, []Event, []Outgoing, error) {
	return s.acceptPart(cmd, AcceptancePageCoverage{})
}

// AcceptPartWithReadCoverage is AcceptPart with the verified refs of native packet reads. Only a host that has checked its
// per-attempt receipts may call it; the refs carry no authority by themselves and must be scoped to this participant's
// current attempt and eligible completed attempts. The core still checks the exact pending packet version and page bounds.
func (s State) AcceptPartWithReadCoverage(cmd AcceptPartInput, coverage AcceptancePageCoverage) (State, []Event, []Outgoing, error) {
	return s.acceptPart(cmd, coverage)
}

func (s State) acceptPart(cmd AcceptPartInput, coverage AcceptancePageCoverage) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID != "" {
		actor, _, err := s.attemptActor(cmd.ExecutionRequestID, cmd.ActorID)
		if err != nil {
			return s, nil, nil, err
		}
		cmd.ActorID = actor
	}
	if cmd.ItemID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: an acceptance of a part needs an item and an actor", ErrInvalid)
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	it := s.Items[ii]
	if !it.internalPart() {
		return s, nil, nil, fmt.Errorf("%w: item %q is not an internal part, only the owner accepts it", ErrForbidden, it.ID)
	}
	if cmd.ActorID != it.AuthorID {
		return s, nil, nil, fmt.Errorf("%w: only the author of part %q accepts it", ErrForbidden, it.ID)
	}
	if it.State == ItemDone {
		return s, nil, nil, nil
	}
	if it.State != ItemSubmitted {
		return s, nil, nil, fmt.Errorf("%w: part %q is %s, not submitted", ErrInvalidTransition, it.ID, it.State)
	}
	if !s.reviewClear(ii) {
		return s, nil, nil, fmt.Errorf("%w: the review of part %q is not approved yet", ErrInvalidTransition, it.ID)
	}
	coverage = coverage.forPart(it.ID)
	if _, integrated := s.ProjectBox(it.ID); integrated && (!coverage.TreeFixed || coverage.TreeDigest == "") {
		return s, nil, nil, projectError("the integrated Work box must still match its independently verified version")
	}
	if err := s.batchGate(ii, coverage); err != nil {
		return s, nil, nil, err
	}
	if r := s.standingResult(ii); r != nil && r.SubmittedBy == cmd.ActorID {
		// Nobody accepts a result of its own (K124): the result accepted is the one that stands, the approved fix when a
		// review chain fixed the part.
		return s, nil, nil, fmt.Errorf("%w: %q submitted the result of part %q and does not accept it", ErrForbidden, cmd.ActorID, it.ID)
	}
	if cmd.ExecutionRequestID != "" {
		// An agent accepts only what it was shown whole: the layer of this turn and of its earlier turns it answered
		// (IMPL-067 B1). attemptActor found the attempt above.
		if err := s.refuseUnseenResult(ii, s.attemptIndex(cmd.ExecutionRequestID), coverage); err != nil {
			return s, nil, nil, err
		}
	}
	next := s.clone()
	evs, outs := closeAccepted(&next, ii, EventPartAccepted, cmd.CommandRef, cmd.Origin)
	evs = append(evs, next.keepReturnCondition(ii, cmd.ProjectMemory, cmd.CommandRef, cmd.Origin)...)
	if cmd.ActorID == s.Work.RepresentativeID && cmd.ExecutionRequestID != "" {
		if version := next.leadAcceptedVersion(ii); version != "" {
			r := raiser{next: &next, ref: cmd.CommandRef, origin: cmd.Origin}
			r.raise(signalLeadAccepted, it.ID, evs[0].Seq, "", version)
			evs = append(evs, r.evs...)
		}
	}
	// A part the representative accepts after it answered the person is reported to the person (IMPL-077 O2).
	evs = append(evs, reportAfterAnswer(&next, ii, cmd.CommandRef, cmd.Origin)...)
	return next, evs, outs, nil
}

// internalPart reports whether the item is a part the work hands out inside itself: a task below another item that is
// neither a fix nor a review item.
func (it Item) internalPart() bool {
	return it.ParentID != "" && it.kind() == ItemKindTask && it.FixOf == "" && it.ReviewOf == ""
}

// reviewClear reports whether the review rule of the role of the item at position ii allows its acceptance by the
// author: the role has no reviewer, or the chain of the item has no open fix or review item and its latest review is
// an approval.
func (s State) reviewClear(ii int) bool {
	it := s.Items[ii]
	if s.reviewBy(it.Role) == "" {
		return true
	}
	chain := map[string]bool{it.ID: true}
	for _, f := range s.Items {
		if f.FixOf != "" && f.ParentID == it.ID {
			if openItem(f) || f.State == ItemStopping {
				return false
			}
			chain[f.ID] = true
		}
	}
	latest := -1
	for i, r := range s.Items {
		if r.ReviewOf == "" || !chain[r.ReviewOf] {
			continue
		}
		if r.State != ItemDone {
			if r.State == ItemStopped || r.State == ItemFailed {
				continue
			}
			return false
		}
		if latest < 0 || r.AcceptedSeq > s.Items[latest].AcceptedSeq {
			latest = i
		}
	}
	if latest < 0 {
		return false
	}
	res := s.lastResult(s.Items[latest].ID)
	return res != nil && isApprovedVerdict(res.Text)
}

// isApprovedVerdict reports whether the result text of a review item is an approval as ReviewVerdict writes it: the
// verdict alone, or the verdict, a colon, a space and the remarks.
func isApprovedVerdict(text string) bool {
	return text == VerdictApproved || strings.HasPrefix(text, VerdictApproved+": ")
}

// waitsForFix reports whether the item at position ii is an original whose submitted result is under revision: it
// waits for an open fix and holds a result of its own. The owner may still accept that result (B4 N2).
func (s State) waitsForFix(ii int) bool {
	it := s.Items[ii]
	if it.State != ItemWaiting || it.WaitReason != WaitDependency || s.lastResult(it.ID) == nil {
		return false
	}
	for i := range s.Items {
		f := s.Items[i]
		if f.FixOf != "" && f.ParentID == it.ID && f.State != ItemDone && f.State != ItemStopped && f.State != ItemFailed && f.State != ItemStopping {
			return true
		}
	}
	return false
}

// releaseDependents moves every item that waits for the dependency completedID to
// ready once all its dependencies are done. An item leaves the waiting state only
// here, so it becomes ready exactly once.
func releaseDependents(next *State, completedID, ref string, origin threadcore.Origin) []Event {
	var evs []Event
	for i := range next.Items {
		y := &next.Items[i]
		if y.State != ItemWaiting || y.WaitReason != WaitDependency || !slices.Contains(y.DependsOn, completedID) {
			continue
		}
		if !next.depsDone(*y) {
			continue
		}
		y.State = ItemReady
		y.WaitReason = ""
		y.Revision++
		evs = append(evs, newEvent(next, EventDependencyReleased, y.ID, ref, origin))
	}
	return evs
}
