package work

import (
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// ObligationConditionPrefix starts the condition of a wait for an obligation: "obligation:" and the id of the item the
// participant asked for with a request and its colleague accepted (K108). The wait ends when that item is done.
const ObligationConditionPrefix = "obligation:"

// ObligationOf returns the item a wait condition waits for, and reports whether the condition is a wait for an
// obligation.
func ObligationOf(condition string) (string, bool) {
	id, ok := strings.CutPrefix(condition, ObligationConditionPrefix)
	return id, ok && id != ""
}

// movesTheWork reports whether an event of a turn of the cooperator moves the work on (K123, IMPL-067 F-005): it records
// something new and confirmed, or closes something. That is a result submitted, approved, accepted or sent back for a fix, a
// part accepted with accept_part, an obligation accepted, a question answered, a question of an obstacle put to the person, a
// handover accepted, a part or an item stopped, a wait or a dependency released, an assignment of a ready part to a new
// executor, and a change of the work with its own basis (a message or a condition of a person, a reconfiguration). Nothing
// else moves it, however much it says: a request for an observation, a message to a participant, the status of the work,
// an observation received, a signal raised again, and every event of the coordination item itself or of a serving or
// observation item. prev is the state before the transition, s the state after it, coordID the coordination item.
func (s State) movesTheWork(prev State, ev Event, coordID string) bool {
	if ev.ItemID != "" {
		if ev.ItemID == coordID {
			return false
		}
		if ii := s.itemIndex(ev.ItemID); ii >= 0 && (s.Items[ii].kind() == ItemKindObservation || s.Items[ii].kind() == ItemKindCoopReview || s.Items[ii].serving()) {
			return false
		}
	}
	switch ev.Kind {
	case EventResultSubmitted, EventResultAccepted, EventPartAccepted, EventRequestAccepted, EventQuestionAnswered,
		EventHandoverAccepted, EventReviewApproved, EventFixApproved, EventFixRequested, EventDependencyReleased,
		EventItemStopping, EventItemStopped, EventPartStopped, EventItemDelegated,
		EventWorkReconfigured, EventConditionRecorded, EventMessageAccepted, EventMessageClarified:
		return true
	case EventWaitSatisfied:
		// A wait that ended because its obligation is done moves the work. A stalled wait the cooperator ended with a message
		// does not: the participant only runs again, and when it waits again the cooperator's turns count as turns without
		// progress, so the pause of the cooperator bounds that loop.
		if pi := prev.itemIndex(ev.ItemID); pi >= 0 {
			_, obligation := ObligationOf(prev.Items[pi].Condition)
			return obligation
		}
		return false
	case EventQuestionAsked:
		// An obstacle put to the person moves the work on; a question to a participant is a message among them.
		for _, q := range s.Questions {
			if q.Seq == ev.Seq && q.ItemID == ev.ItemID {
				return !q.internal()
			}
		}
		return false
	case EventItemRetried:
		// A failed task runs again: once by the cooperator, or at the word of the owner.
		ii := s.itemIndex(ev.ItemID)
		return ii >= 0 && s.Items[ii].AssigneeID != s.cooperator()
	case EventItemAssigned:
		// A ready part goes to a new executor. The same executor again, the cooperator itself and the ambient move nothing.
		ii := s.itemIndex(ev.ItemID)
		if ii < 0 {
			return false
		}
		to := s.Items[ii].AssigneeID
		if to == "" || to == s.cooperator() || s.isAmbient(to) {
			return false
		}
		pi := prev.itemIndex(ev.ItemID)
		return pi < 0 || prev.Items[pi].AssigneeID != to
	}
	return false
}

// fromCoordination refuses an action of the attempt at position ai when it runs the coordination item (K123): the
// coordination item never delegates, asks or waits, so it always takes the next signal and never stands still waiting.
// The cooperator delegates from its own part and raises an obstacle as a question to the person on it.
func (s State) fromCoordination(ai int, action string) error {
	if ii := s.itemIndex(s.Attempts[ai].ItemID); ii >= 0 && s.Items[ii].kind() == ItemKindCoordination {
		return coded(ErrForbidden, CodeNotFromCoordination, "a %s from the coordination item %q", action, s.Items[ii].ID)
	}
	return nil
}

// progress returns the progress of the cooperator, creating it when the work has none yet.
func (s *State) progress() *CoopProgress {
	if s.Progress == nil {
		s.Progress = &CoopProgress{}
	}
	return s.Progress
}

// coordinationPaused reports whether the start of the coordination item of the cooperator is paused (K123).
func (s State) coordinationPaused() bool {
	return s.Progress != nil && s.Progress.Paused
}

// countTurn counts the turn of the cooperator on its coordination item that ended in this transition (K123). A turn moves
// the work on when the command has an event that moves it (movesTheWork, IMPL-067 F-005); then the count of idle turns and
// the kinds seen start again, and MovedSeq takes the newest such event. A turn that only provides a new acceptance-packet
// page, in the context or through a verified native read, is finite required reading: it leaves the idle count and MovedSeq
// unchanged. A repeated native page is not new reading. Other turns that do not move the work
// are idle, but for the ones that had nothing to decide (onlyDeliveredPressure, onlyPersonWords), and at Limits.NoProgressTurns idle turns the coordination item pauses and the owner is told with
// SignalNoProgress, once per pause (K101). A turn is an attempt that ended submitted, suspended or continued; failed
// attempts are no turn and leave the count as it is. A turn is counted once, whatever runs the transition again.
func (r *raiser) countTurn(prev State, evs []Event, coverage AcceptancePageCoverage) {
	n := r.next
	coop := n.cooperator()
	if coop == "" {
		return
	}
	ai := -1
	for i, a := range n.Attempts {
		if a.ParticipantID != coop {
			continue
		}
		switch a.Outcome {
		case OutcomeSubmitted, OutcomeSuspended, OutcomeContinued:
		default:
			// Only a turn that ended as a turn (the outcomes that move the cursor, K105) may be idle. A failed, cancelled,
			// unknown_effect or superseded attempt is a failure of the attempt, judged by S1/S2, MaxAttempts and the hold of
			// the work: it neither counts as idle nor resets the count.
			continue
		}
		ii := n.itemIndex(a.ItemID)
		if ii < 0 || n.Items[ii].kind() != ItemKindCoordination {
			continue
		}
		if pi := prev.attemptIndexByID(a.ID); pi < 0 || prev.Attempts[pi].Outcome != OutcomeOpen {
			continue
		}
		ai = i
	}
	if ai < 0 {
		return
	}
	coordID := n.Attempts[ai].ItemID
	var basis, movedSeq int64
	for _, ev := range evs {
		if ev.ItemID == coordID {
			basis = max(basis, ev.Seq)
		}
		if n.movesTheWork(prev, ev, coordID) {
			movedSeq = max(movedSeq, ev.Seq)
		}
	}
	if n.Progress != nil && n.Progress.LastAttempt == n.Attempts[ai].ID {
		// The turn is counted already. When counting it paused the coordination item, its notice is a signal of this
		// transition: it takes its place in the bound again (raise finds it recorded), so a second run chooses the same
		// signals as the first.
		if slices.ContainsFunc(n.Signals, func(g Signal) bool {
			return g.Kind == SignalNoProgress && g.ItemID == coordID && g.BasisSeq == basis
		}) {
			r.raise(SignalNoProgress, coordID, basis, "", "")
			r.triggers = append(r.triggers, reviewTrigger{kind: SignalNoProgress, itemID: coordID, basis: basis})
		}
		return
	}
	p := n.progress()
	p.LastAttempt = n.Attempts[ai].ID
	r.changed = true
	if movedSeq > 0 {
		p.Idle, p.Kinds = 0, nil
		p.MovedSeq = max(p.MovedSeq, movedSeq)
		// The turn moved the work on: the episode of failures ends, and a later one may have its own review (IMPL-067 F-024).
		r.newReviewEpisode()
		return
	}
	// A new page of a finite acceptance packet is required reading, not useful work progress. Exempt that one turn from
	// the no-progress count without resetting it or changing MovedSeq; a repeated page remains idle.
	if n.hasNewAcceptancePage(prev, n.Attempts[ai], coverage) {
		return
	}
	// A turn that was given nothing but the pressure of sessions whose results are delivered had nothing to decide: it is
	// not idle, and like the reading turn it leaves the count and MovedSeq as they are (D-148).
	if n.onlyDeliveredPressure(n.Attempts[ai]) {
		return
	}
	// A turn that was only told what a person wrote to somebody else had nothing to decide either: the addressee answers. A person who asks
	// three times how it is going must not pause the coordination and be told of a failure.
	if n.onlyPersonWords(ai) {
		return
	}
	p.Idle++
	if p.Idle >= n.Work.Limits.noProgress() && !p.Paused {
		p.Paused = true
		r.raise(SignalNoProgress, coordID, basis, "", "")
		// The idle turns are a repeated failure of the cooperator: the review of the episode follows (IMPL-067 F-024).
		r.triggers = append(r.triggers, reviewTrigger{kind: SignalNoProgress, itemID: coordID, basis: basis})
	}
}

// onlyPersonWords reports whether every record the turn of the attempt at position ai was shown is a message a person wrote to somebody else
// (SignalPersonMessage).
func (s State) onlyPersonWords(ai int) bool {
	a := s.Attempts[ai]
	after := s.inboxBefore(a.ParticipantID, ai)
	shown := func(seq int64) bool { return seq > after && seq <= a.Snapshot.InboxUpTo }
	told := false
	for _, g := range s.Signals {
		if g.To != a.ParticipantID || !shown(g.Seq) {
			continue
		}
		if g.Kind != SignalPersonMessage {
			return false
		}
		told = true
	}
	return told &&
		!slices.ContainsFunc(s.PeerMessages, func(m PeerMessage) bool { return m.To == a.ParticipantID && shown(m.Seq) }) &&
		!slices.ContainsFunc(s.Questions, func(q Question) bool {
			// A question taken down before the turn began was not shown to it (pendingRecords), and its record stays between the same bounds.
			return q.internal() && q.AddressedTo == a.ParticipantID && shown(q.Seq) && (q.AnswerMessageID != "" || s.questionWaiting(s.questionIndex(q.ID)))
		})
}

// onlyDeliveredPressure reports whether the records the turn of the attempt was shown are all signals of the pressure of a
// session (Snapshot.PressureFrom, frozen at its start) and the result of every one of these sessions is handed in by now
// (deliveredPressure).
func (s State) onlyDeliveredPressure(a Attempt) bool {
	from := a.Snapshot.PressureFrom
	return from > 0 && !slices.ContainsFunc(s.Signals, func(g Signal) bool {
		return g.To == a.ParticipantID && g.Seq >= from && g.Seq <= a.Snapshot.InboxUpTo && !s.deliveredPressure(g)
	})
}

// delivered notes a signal of the kind delivered to the cooperator: while the coordination item is paused, a kind not
// seen since the last turn with progress lifts the pause; otherwise the kind joins the ones seen (K123). The pause of the
// owner is not lifted by a signal: the kind joins the ones seen.
func (r *raiser) delivered(kind SignalKind) {
	p := r.next.progress()
	if p.Paused && !p.OwnerPaused && !slices.Contains(p.Kinds, kind) {
		p.Paused, p.Idle, p.Kinds, p.Escalated = false, 0, []SignalKind{kind}, false
		return
	}
	if !slices.Contains(p.Kinds, kind) {
		p.Kinds = append(p.Kinds, kind)
		slices.Sort(p.Kinds)
	}
}

// resumeOnPersonMessage lifts the pause of the coordination item when the transition took a message of a person for the
// cooperator, or a message a person wrote to the representative of the work (K123): accepted or clarified, the message gave an item of the cooperator its work (a new item, or the answer
// to its question), so it runs again.
func (r *raiser) resumeOnPersonMessage(evs []Event) {
	n := r.next
	coop := n.cooperator()
	if coop == "" || !n.coordinationPaused() || n.Progress.OwnerPaused {
		// The pause of the owner ends by the word of the owner alone (ResumeCooperator).
		return
	}
	for _, ev := range evs {
		if ev.Kind != EventMessageAccepted && ev.Kind != EventMessageClarified {
			continue
		}
		ii := n.itemIndex(ev.ItemID)
		if ii < 0 {
			continue
		}
		// The representative is the way a person speaks to the work: the notice of the pause went to it, and the answer of
		// the person comes back to its item (IMPL-071, finding N18). So a message a person wrote to the representative lifts
		// the pause as one written to the cooperator does; a message an agent wrote to the representative does not.
		// Only a person lifts the pause this way: a message an agent wrote, to either of them, does not.
		toRep := n.Work.RepresentativeID != "" && n.Items[ii].AssigneeID == n.Work.RepresentativeID
		if ev.Origin == threadcore.OriginHuman && (n.Items[ii].AssigneeID == coop || toRep) {
			// A person gave the cooperator a direction: the pause ends, and so does the wait of an episode that went to the
			// person; the review of the episode stays counted, so a failure that comes again goes to the person once more.
			p := n.progress()
			p.Paused, p.Idle, p.Kinds, p.Escalated = false, 0, nil, false
			r.changed = true
			return
		}
	}
}

// resumeHeldCoordination lets go the coordination item of the cooperator held at the budget of its session (WaitContextLimit) when the transition took
// a message of a person for the cooperator or its representative (D-148 item 3): no policy renew was chosen and nobody but the cooperator could decide for
// its own item, so the word of the person is the decision, and the next turn of the item opens a new session from the Work data and its handoff
// (renew_session of the cooperator would be a decision of the held party). Only the coordination item: a task of a participant stays held until the
// cooperator takes renew_session, and a message of a person does not release it silently.
func (r *raiser) resumeHeldCoordination(evs []Event) {
	n := r.next
	coop := n.cooperator()
	if coop == "" || !n.Work.TaskSession {
		return
	}
	ci := slices.IndexFunc(n.Items, func(it Item) bool {
		return it.Kind == ItemKindCoordination && it.AssigneeID == coop && it.State == ItemWaiting && it.WaitReason == WaitContextLimit
	})
	if ci < 0 {
		return
	}
	for _, ev := range evs {
		if ev.Kind != EventMessageAccepted && ev.Kind != EventMessageClarified {
			continue
		}
		ii := n.itemIndex(ev.ItemID)
		if ii < 0 || ev.Origin != threadcore.OriginHuman {
			continue
		}
		if toRep := n.Work.RepresentativeID != "" && n.Items[ii].AssigneeID == n.Work.RepresentativeID; n.Items[ii].AssigneeID == coop || toRep {
			it := &n.Items[ci]
			it.State, it.WaitReason, it.RenewSession = ItemReady, "", true
			it.Revision++
			r.evs = append(r.evs, newEvent(n, EventSessionRenewRequested, it.ID, r.ref, r.origin))
			r.changed = true
			return
		}
	}
}

// waitDue reports whether the item waits for a condition that is due at nowMs: the obligation it waits for is done, or
// its time of reconsideration came. A time of zero judges only the obligations.
func (s State) waitDue(it Item, nowMs int64) bool {
	if it.State != ItemWaiting || it.WaitReason != WaitCondition {
		return false
	}
	if s.obligationDone(it) {
		return true
	}
	return nowMs > 0 && it.ReconsiderAtMs > 0 && it.ReconsiderAtMs <= nowMs
}

// obligationDone reports whether the item waits for an obligation that is done.
func (s State) obligationDone(it Item) bool {
	id, ok := ObligationOf(it.Condition)
	if !ok {
		return false
	}
	oi := s.itemIndex(id)
	return oi >= 0 && s.Items[oi].State == ItemDone
}

// heldByLimits returns the position of the first running item whose attempt holds the detail of a hold of the whole work,
// or -1. With no hold standing, such an attempt is left from a hold whose end released only part of them.
func (s State) heldByLimits() int {
	for i, it := range s.Items {
		if it.State == ItemRunning && it.WaitDetail == WorkHoldLimits {
			return i
		}
	}
	return -1
}

// Due reports whether Tick at nowMs changes the work: a wait is due (waitDue), the hold of the work ends or left attempts
// to release, or an internal
// question, or a task waiting in the queue of a role (ops_queue.go), of a work with the cooperation protocol became overdue
// without a signal yet, or the work stands on a wait the cooperator was not told about ([State.stallUntold]). It is the one
// judgment of time of
// the work: a caller that ticks only when something is due asks it, so the domain and the caller never disagree (K122).
func (s State) Due(nowMs int64) bool {
	if !s.registered() || nowMs <= 0 {
		return false
	}
	if s.Stopped() {
		// A stopped work (StopWork) is due only while open items its stop did not reach are left: the tick stops them.
		return s.stopLeft()
	}
	if action, _ := s.projectDue(nowMs); action != "" {
		return true
	}
	for _, it := range s.Items {
		if s.waitDue(it, nowMs) {
			return true
		}
	}
	if s.Hold != nil && s.Hold.UntilMs <= nowMs {
		return true
	}
	if s.Hold == nil && s.heldByLimits() >= 0 {
		return true
	}
	// A stalled wait nobody was told about is due as well (IMPL-071, liveness): a work that stopped moving before this rule
	// existed, or whose last command settled before the stall arose, would otherwise sit until the time of its wait.
	return s.Work.Coop && (len(s.overdueQuestions(nowMs)) > 0 || len(s.unclaimedTasks(nowMs)) > 0 ||
		s.stallUntold() || s.servingWakeDue() || slices.ContainsFunc(s.Items, s.boardWakeReady))
}

// boardWakeReady reports when a waiting task can judge the results of its own parts in one turn.
func (s State) boardWakeReady(board Item) bool {
	if board.kind() != ItemKindTask || board.State != ItemWaiting || board.WaitReason != WaitDependency ||
		len(board.DependsOn) == 0 || board.AssigneeID == "" {
		return false
	}
	pending := false
	for _, id := range board.DependsOn {
		i := s.itemIndex(id)
		if i < 0 {
			return false
		}
		part := s.Items[i]
		if part.State == ItemDone {
			continue
		}
		if part.ParentID != board.ID || part.AuthorID != board.AssigneeID || s.partNeedsNotice(i) {
			return false
		}
		if s.partAwaitsAcceptance(i, board.AssigneeID) {
			pending = true
			continue
		}
		if !s.queuedBehindBoard(board, part) {
			return false
		}
	}
	return pending
}

// queuedBehindBoard identifies work that cannot start until this board accepts an earlier part.
func (s State) queuedBehindBoard(board, part Item) bool {
	if !part.queued() || !s.depsDone(part) || s.afterPassed(part) || s.afterBroken(part) != "" {
		return false
	}
	return slices.ContainsFunc(part.After, func(id string) bool { return slices.Contains(board.DependsOn, id) })
}

// partNeedsNotice identifies the submissions that still need their own coordination turn.
func (s State) partNeedsNotice(ii int) bool {
	it := s.Items[ii]
	if r := s.standingResult(ii); r != nil && len(r.Evidence) > 0 && r.Evidence[0] == "blocked" {
		return true
	}
	if !s.Work.Handoff || !slices.ContainsFunc(s.Work.Roles, func(role RoleSpec) bool { return role.BatchCheck }) {
		return false
	}
	batch, _ := s.batchOf(it.ID)
	return batch.Required
}

// MaxObligationWakes bounds the waits the acceptance of one obligation wakes in its own command, so the command stays
// within the bounds of the journal however many items wait for it. The rest stay due, and Tick wakes them (Due).
const MaxObligationWakes = MaxWakesPerTick

// wakeObligationWaits makes ready the items that wait for the obligation obligationID, which just became done, at most
// MaxObligationWakes of them in the order of the items, and returns the events. The wait ends before its time of
// reconsideration (K119).
func wakeObligationWaits(next *State, obligationID, ref string, origin threadcore.Origin) []Event {
	var evs []Event
	for i := range next.Items {
		if len(evs) == MaxObligationWakes {
			break
		}
		x := &next.Items[i]
		if x.State != ItemWaiting || x.WaitReason != WaitCondition {
			continue
		}
		if id, ok := ObligationOf(x.Condition); !ok || id != obligationID {
			continue
		}
		evs = append(evs, endWait(next, i, EventWaitSatisfied, ref, origin))
	}
	return evs
}

// endWait makes the waiting item at position i ready, clears its condition and journals kind.
func endWait(next *State, i int, kind EventKind, ref string, origin threadcore.Origin) Event {
	x := &next.Items[i]
	x.State = ItemReady
	x.WaitReason = ""
	x.Condition = ""
	x.ReconsiderAtMs = 0
	x.Revision++
	return newEvent(next, kind, x.ID, ref, origin)
}
