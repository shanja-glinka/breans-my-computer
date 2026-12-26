package work

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// The board of tasks of a work (IMPL-070, D-126). The cooperator keeps it: it posts a task to a role, the core hands the
// task to a free member that holds the role without a model turn (handOut), and when nobody took it within
// Limits.ClaimWaitMs the cooperator is told (SignalUnclaimed) and names a participant with Assign, a free one or, when none
// is free, a suitable one. A task posted to a role is a delegated part with an empty TargetID and a Role
// (DelegateParts); it waits as an ItemAccepted item with QueueRole set until it gets an executor. Participants never pick
// tasks themselves.

// maxQueueLines bounds the tasks of the queue the picture of the work lists for the cooperator, so the queue cannot crowd
// out the items under it; the rest is counted. It is 16, as MaxDelegatedParts (IMPL-071, D-130), so a delegation of up
// to sixteen parts is listed whole.
const maxQueueLines = 16

// queued reports whether the item waits in the queue of a role: it is accepted, has no executor and carries the mark of
// the role it was posted to.
func (it Item) queued() bool {
	return it.QueueRole != "" && it.State == ItemAccepted
}

// roleHolders returns the members of the work that hold the role, in the order of the work. A service participant has no
// role and is never listed (K95), so a task of a role is never handed to the cooperator or the ambient.
func (s State) roleHolders(role string) []string {
	var out []string
	for _, p := range s.Work.Participants {
		if p.kind() == ParticipantMember && slices.Contains(p.Roles, role) {
			out = append(out, p.ID)
		}
	}
	return out
}

// checkPost refuses a task posted to a role by anyone but the cooperator of the work, and a role that no member holds.
// actor is the participant of the attempt that delegates.
func (s State) checkPost(actor string, part DelegatePart) error {
	if coop := s.cooperator(); coop == "" || actor != coop {
		return coded(ErrForbidden, CodePostViaCooperator, "%q posts a task to role %q, and only the cooperator keeps the board of tasks", actor, part.Role)
	}
	if len(s.roleHolders(part.Role)) == 0 {
		return fmt.Errorf("%w: no member of the work holds role %q", ErrInvalid, part.Role)
	}
	return nil
}

// queueOrder returns the positions of the queued items in first in, first out order of AcceptedSeq.
func (s State) queueOrder() []int {
	var idx []int
	for i := range s.Items {
		if s.Items[i].queued() {
			idx = append(idx, i)
		}
	}
	slices.SortFunc(idx, func(a, b int) int {
		return cmp.Compare(s.Items[a].AcceptedSeq, s.Items[b].AcceptedSeq)
	})
	return idx
}

// claimable reports whether a queued item may be taken now: its dependencies are done. A queued item whose dependencies are
// open stays queued, and its wait for a holder has not begun.
func (s State) claimable(it Item) bool {
	return it.queued() && s.depsDone(it) && s.afterPassed(it) && !s.replacementHeld(it) && !s.projectPathHeld(it)
}

// replacementHeld keeps a replacement out of the copy until the preceding stop is confirmed.
func (s State) replacementHeld(it Item) bool {
	for remaining := len(s.Items); it.Replaces != ""; remaining-- {
		i := s.itemIndex(it.Replaces)
		if remaining == 0 || i < 0 || s.Items[i].State != ItemStopped {
			return true
		}
		it = s.Items[i]
	}
	return false
}

// awaitsHolder reports whether the queued item waits for somebody to take it, which is what the clock of the queue
// measures: it may be taken now, or a task it follows was stopped or failed and will never pass. The second case can only
// be settled by the cooperator, so it is told the same way, as a task nobody took.
func (s State) awaitsHolder(it Item) bool {
	return s.claimable(it) || (it.queued() && s.depsDone(it) && s.afterBroken(it) != "")
}

// checkAfter refuses a part whose After is not a list of distinct ids, that is longer than MaxAfter, or that belongs to a part
// with a named target: only a task of a queue follows others, because the core starts it, and a named participant gets its
// part at once. An id is a part listed before it in the same command, or an existing task of the item parentID that
// followsExisting accepts (IMPL-071, F8).
func (s State) checkAfter(parentID string, before []DelegatePart, part DelegatePart) error {
	if len(part.After) == 0 {
		return nil
	}
	if part.TargetID != "" {
		return fmt.Errorf("%w: part %q follows other parts and names a participant; a part that follows others is posted to a role", ErrInvalid, part.ChildItemID)
	}
	if len(part.After) > MaxAfter {
		return fmt.Errorf("%w: part %q follows %d parts, more than %d", ErrInvalid, part.ChildItemID, len(part.After), MaxAfter)
	}
	for i, id := range part.After {
		if slices.Contains(part.After[:i], id) {
			return fmt.Errorf("%w: part %q follows %q twice", ErrInvalid, part.ChildItemID, id)
		}
		if slices.ContainsFunc(before, func(p DelegatePart) bool { return p.ChildItemID == id }) {
			continue
		}
		if !s.followsExisting(id, parentID) {
			return fmt.Errorf("%w: part %q follows %q, which is neither a part listed before it nor a task of the same item that has not stopped or failed", ErrInvalid, part.ChildItemID, id)
		}
	}
	return nil
}

// followsExisting reports whether the item with the given id is an existing task child of the item parentID that a new part may
// follow (IMPL-071, F8): a task, not a fix and not a review, and not stopping, stopped or failed. Such a task was posted by an
// earlier command, and the new part waits for its result like for a part of its own command.
func (s State) followsExisting(id, parentID string) bool {
	i := s.itemIndex(id)
	if i < 0 || parentID == "" {
		return false
	}
	it := s.Items[i]
	return it.ParentID == parentID && it.FixOf == "" && it.ReviewOf == "" && it.kind() == ItemKindTask &&
		it.State != ItemStopping && it.State != ItemStopped && it.State != ItemFailed
}

// reviewOpen reports whether a review item about the item itemID is not finished.
func (s State) reviewOpen(itemID string) bool {
	for _, r := range s.Items {
		if r.ReviewOf == itemID && r.State != ItemDone && r.State != ItemStopped && r.State != ItemFailed {
			return true
		}
	}
	return false
}

// passed reports whether the task at position i gave a result the next task may build on: it is done, or its result is
// submitted and no review of it is open. A result sent back by its reviewer leaves the task waiting for the fix, so it has
// not passed until the fix is approved. The acceptance of the owner or the cooperator is not needed: a conveyor moves on
// the results of its stages, and the acceptance judges them all at the end.
func (s State) passed(i int) bool {
	it := s.Items[i]
	return it.State == ItemDone || (it.State == ItemSubmitted && !s.reviewOpen(it.ID))
}

// afterPassed reports whether every task the item follows has passed. A task that no longer exists holds nothing.
func (s State) afterPassed(it Item) bool {
	if len(it.After) == 0 {
		return true
	}
	// Development waits for the cooperator's explicit acceptance (including the
	// current-version batch gate) before reusing a result on the same project.
	if _, enabled := s.development(); enabled && s.developmentPart(it) {
		for _, id := range it.After {
			if i := s.itemIndex(id); i < 0 || s.Items[i].State != ItemDone {
				return false
			}
		}
		return true
	}
	for _, id := range it.After {
		if i := s.itemIndex(id); i >= 0 && !s.passed(i) {
			return false
		}
	}
	return true
}

// afterBroken returns the first task the item follows that will never pass: it is stopped or failed.
func (s State) afterBroken(it Item) string {
	for _, id := range it.After {
		if i := s.itemIndex(id); i >= 0 && (s.Items[i].State == ItemStopped || s.Items[i].State == ItemFailed) {
			return id
		}
	}
	return ""
}

// isFree reports whether the member has capacity for a task of the queue now: room below Limits.MaxParallelPerParticipant
// and no task of its own waiting to start (D-126: "free"). A ready item that is not a task, such as an inbox item held back
// by its hourly limit (K103), does not hold a task back, or the queue would stand still for as long as the limit lasts.
func (s State) isFree(participantID string) bool {
	if s.activeCount(participantID) >= s.Work.Limits.MaxParallelPerParticipant {
		return false
	}
	for _, ii := range s.readyFor(participantID) {
		if s.Items[ii].kind() == ItemKindTask {
			return false
		}
	}
	return true
}

// underReview reports whether a result the member submitted is still with its reviewer: an item of the member is
// submitted and a review item about it is not finished. The reviewer may send that result back, and the fix is the
// member's again.
func (s State) underReview(participantID string) bool {
	for _, it := range s.Items {
		if it.AssigneeID == participantID && it.State == ItemSubmitted && s.reviewOpen(it.ID) {
			return true
		}
	}
	return false
}

// freeHolder returns the member that holds the role and takes its next task, or an empty string when no holder is free.
// A free holder with no result at its reviewer comes first, in the order of the work: a result under review may come back
// as a fix, and a holder that already took the next task would have both. When every free holder waits for a review the
// first of them takes the task, so a review never holds the queue.
func (s State) freeHolder(role string, excluded ...string) string {
	fallback := ""
	for _, id := range s.roleHolders(role) {
		if slices.Contains(excluded, id) || !s.isFree(id) {
			continue
		}
		if !s.underReview(id) {
			return id
		}
		if fallback == "" {
			fallback = id
		}
	}
	return fallback
}

// handOut gives the queued items whose dependencies are done to a free holder of their role, in first in, first out order
// of AcceptedSeq, without a model turn (IMPL-070, D-126). Each hand-out is the ordinary assignment, journaled as
// item_assigned, and it clears the mark of the queue; the item is ready at once and may start in the same Schedule. The
// holder is chosen on the state this call is changing, so several tasks of one role spread over the free holders instead of
// piling on the first. A task nobody can take stays queued and does not hold back the tasks of other roles.
//
// only is ScheduleInput.ParticipantID. A schedule for one participant must not change the work of another, so it hands a
// task out only when the holder an unfiltered schedule would choose is that participant; otherwise the task stays queued
// for the schedule that reaches its holder. A filtered schedule therefore never gives a task to anyone but its participant.
func handOut(next *State, only, ref string, origin threadcore.Origin, now int64) []Event {
	var evs []Event
	for _, ii := range next.queueOrder() {
		it := next.Items[ii]
		if !next.claimable(it) {
			continue
		}
		holder := next.freeHolder(it.QueueRole, next.unavailableHolders(it, now)...)
		if holder == "" || (only != "" && holder != only) {
			continue
		}
		evs = append(evs, assignTo(next, ii, holder, it.QueueRole, ref, origin))
	}
	return evs
}

// stampQueue records, on every claimable queued item that has no time yet, that it began to wait at nowMs, and reports
// whether it changed anything. The clock of the queue is the time of the first command that carries a time and sees the
// item unhanded: the delegation command carries none of its own, but the host settles every command with its time
// (Settle), so in practice the stamp is the time of the delegation itself and no later than the next command. The
// trade-off is that a work whose commands all carry no time never starts the clock, and so never raises the signal of an
// unclaimed task: a missing time judges no deadline, as everywhere in this package. A work without the cooperation protocol
// has no signals, so it keeps no clock either.
func (s *State) stampQueue(nowMs int64) bool {
	if nowMs <= 0 || !s.Work.Coop {
		return false
	}
	changed := false
	for i := range s.Items {
		if it := &s.Items[i]; it.QueuedAtMs == 0 && s.awaitsHolder(*it) {
			it.QueuedAtMs = nowMs
			changed = true
		}
	}
	return changed
}

// unclaimedTasks returns the positions of the queued items that have waited for a holder for Limits.ClaimWaitMs at nowMs
// and have no signal yet. A task without a time never waited; the signal is based on the event that accepted the item, so a
// wait is told once.
func (s State) unclaimedTasks(nowMs int64) []int {
	var out []int
	wait := s.Work.Limits.claimWait()
	for i, it := range s.Items {
		if !s.awaitsHolder(it) || it.QueuedAtMs <= 0 || nowMs-it.QueuedAtMs < wait {
			continue
		}
		if slices.ContainsFunc(s.Signals, func(g Signal) bool {
			return g.Kind == SignalUnclaimed && g.ItemID == it.ID && g.BasisSeq == it.AcceptedSeq
		}) {
			continue
		}
		out = append(out, i)
	}
	return out
}

// raiseUnclaimed raises the signal of an unclaimed task for every queued item that waited for a holder longer than the
// claim wait at nowMs, and starts the clock of the queued items that have none (stampQueue). The tasks are chosen from the
// state before the transition (prev), as overdue questions are, so a second run of the same transition chooses the same ones;
// a task the transition handed out, assigned or stopped is left out. The signal goes to the cooperator, or is a fact for the
// owner in a work that has none (signalTo), and makes its coordination item due as every signal does.
func (r *raiser) raiseUnclaimed(prev State, nowMs int64) {
	n := r.next
	for _, ii := range prev.unclaimedTasks(nowMs) {
		it := prev.Items[ii]
		if ni := n.itemIndex(it.ID); ni < 0 || !n.Items[ni].queued() {
			continue
		}
		r.raise(SignalUnclaimed, it.ID, it.AcceptedSeq, n.signalTo(it.ID), it.QueueRole)
	}
	if n.stampQueue(nowMs) {
		r.changed = true
	}
}

// queueLines returns the lines of the picture of the work that show the cooperator the tasks waiting in a queue: each with
// its role and, for every holder of the role, whether it is free or busy and how many tasks it runs. Nothing is returned when
// no task is queued.
func (s State) queueLines() []string {
	order := s.queueOrder()
	if len(order) == 0 {
		return nil
	}
	lines := []string{"Queue (tasks posted to a role; the core hands each to a free holder, and you name a participant when nobody takes it):"}
	for i, ii := range order {
		if i == maxQueueLines {
			lines = append(lines, fmt.Sprintf("- %d more queued tasks", len(order)-i))
			break
		}
		it := s.Items[ii]
		var b strings.Builder
		fmt.Fprintf(&b, "- [%s] role %s:", frameToken(it.ID), frameToken(it.QueueRole))
		holders := s.roleHolders(it.QueueRole)
		if len(holders) == 0 {
			b.WriteString(" nobody holds it")
		}
		for j, id := range holders {
			if j > 0 {
				b.WriteString(",")
			}
			if s.isFree(id) {
				b.WriteString(" " + frameToken(id) + " free")
			} else {
				fmt.Fprintf(&b, " %s busy (%d active)", frameToken(id), s.activeCount(id))
			}
		}
		if !s.depsDone(it) {
			b.WriteString("; waits for its dependencies")
		}
		if broken := s.afterBroken(it); broken != "" {
			b.WriteString("; follows [" + frameToken(broken) + "], which will not finish: name a participant or stop it")
		} else if !s.afterPassed(it) {
			b.WriteString("; follows tasks that have not passed yet")
		}
		lines = append(lines, oneLine(b.String(), contextPictureLine))
	}
	return lines
}
