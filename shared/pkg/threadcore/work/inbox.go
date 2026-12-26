package work

import (
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// InboxGoal is the goal of the inbox item the work opens for a participant that received a request or a question.
const InboxGoal = "Handle the messages, requests and questions addressed to you."

// openItem reports whether an item can still take part in the work: it is not done, stopped or failed, and not
// stopping, because its attempt may run only to be cancelled.
func openItem(it Item) bool {
	switch it.State {
	case ItemDone, ItemStopped, ItemFailed, ItemStopping, ItemSplitInto:
		return false
	default:
		return true
	}
}

// CoordinationGoal is the goal of the coordination item of the cooperator, which holds every event of the work for it.
const CoordinationGoal = "Coordinate the work: handle the signals, messages, requests and questions addressed to you."

// servingKind returns the kind of the one item that takes the records addressed to the participant: the coordination
// item for the cooperator, which has no inbox beside it (K122), and the inbox for everyone else.
func (s State) servingKind(participantID string) ItemKind {
	if participantID != "" && participantID == s.cooperator() {
		return ItemKindCoordination
	}
	return ItemKindInbox
}

// openInbox returns the position of the open item that takes the records addressed to the participant, or -1: its
// inbox item, or the coordination item for the cooperator.
func (s State) openInbox(participantID string) int {
	kind := s.servingKind(participantID)
	for i, it := range s.Items {
		if it.kind() == kind && it.AssigneeID == participantID && openItem(it) {
			return i
		}
	}
	return -1
}

// NeedsInbox reports whether a request or an internal question to the participant opens a new inbox item, so the
// caller names the identifier of that item (OutMessage.InboxItemID, AskInput.InboxItemID). A participant that has an
// open inbox item takes the record into it and needs no new one (AFD 08:35).
func (s State) NeedsInbox(participantID string) bool {
	return s.openInbox(participantID) < 0
}

// internal reports whether the question is for a participant and not for the person (K80, K85). The kind is fixed when
// the question is asked (ToPerson), never read from the current representative, so a new revision with another
// representative does not turn a question into the other kind. A question without an addressee is for the person.
func (q Question) internal() bool {
	return q.AddressedTo != "" && !q.ToPerson
}

// unprovided returns how many records addressed to the participant are not provided yet and need a turn of it, and the
// sequence of the newest of them; with none, the sequence is the cursor of the participant. A record is a peer message, an
// open internal question or a signal with a sequence after the cursor (pendingRecords). The pressure of a session whose
// result is handed in (deliveredPressure) asks for nothing, so it is not counted: alone it neither keeps the serving item
// open nor starts a turn. It stays in the inbox, and a turn that runs for another record shows it.
func (s State) unprovided(participantID string) (upTo int64, n int) {
	p, _ := s.participant(participantID)
	upTo = p.InboxCursor
	for _, r := range s.pendingRecords(participantID) {
		if r.signal >= 0 && s.deliveredPressure(s.Signals[r.signal]) {
			continue
		}
		upTo = max(upTo, r.seq)
		n++
	}
	return upTo, n
}

// advanceCursor moves the inbox cursor of the participant of the attempt at position ai up to what its snapshot held.
// The caller does it only for an attempt that ended as submitted, suspended or continued (K105): a failed, cancelled,
// unknown_effect or superseded attempt gives its records back as unread. The cursor never moves back.
func advanceCursor(next *State, ai int) {
	att := next.Attempts[ai]
	for i := range next.Work.Participants {
		p := &next.Work.Participants[i]
		if p.ID == att.ParticipantID && att.Snapshot.InboxUpTo > p.InboxCursor {
			p.InboxCursor = att.Snapshot.InboxUpTo
		}
	}
}

// inboxPlan checks the identifier of the inbox item that a record to the participant needs, when the participant has
// no open inbox item and no earlier record of the same command planned one. It reports whether a new item is needed
// and records the item id in planned, which maps a participant to the inbox item the command opens for it. An id is
// reserved for the whole command: two participants cannot get the same inbox item id (ErrConflict).
func (s State) inboxPlan(participantID, itemID string, planned map[string]string) (bool, error) {
	if s.openInbox(participantID) >= 0 || planned[participantID] != "" {
		return false, nil
	}
	if itemID == "" {
		return false, fmt.Errorf("%w: a record to %q opens an inbox item and needs its id", ErrInvalid, participantID)
	}
	if s.itemIndex(itemID) >= 0 {
		return false, fmt.Errorf("%w: item %q exists", ErrConflict, itemID)
	}
	for other, id := range planned {
		if id == itemID {
			return false, fmt.Errorf("%w: inbox item %q is already planned for %q", ErrConflict, itemID, other)
		}
	}
	planned[participantID] = itemID
	return true, nil
}

// openInboxFor appends the inbox item itemID for the participant and assigns it at once, so it is ready in the same
// transition; for the cooperator the item is its coordination item (K122). The caller checked the identifier with
// inboxPlan, or derived it (derivedItemID).
func openInboxFor(next *State, participantID, authorID, itemID, ref string, origin threadcore.Origin) []Event {
	role, _ := next.roleFor(participantID, "", "")
	kind, goal := next.servingKind(participantID), InboxGoal
	if kind == ItemKindCoordination {
		goal = CoordinationGoal
	}
	opened := newEvent(next, EventInboxOpened, itemID, ref, origin)
	next.Items = append(next.Items, Item{
		ID:          itemID,
		WorkID:      next.Work.ID,
		AuthorID:    authorID,
		LeadID:      participantID,
		AddressedTo: participantID,
		Goal:        goal,
		Kind:        kind,
		State:       ItemAccepted,
		Revision:    1,
		AcceptedSeq: opened.Seq,
	})
	return []Event{opened, assignTo(next, len(next.Items)-1, participantID, role, ref, origin)}
}

// closeEmptyInboxes closes the ready inbox and coordination items of the participant that have nothing left to provide,
// without an attempt and so without a call of the model (W02). It returns the journal events.
func closeEmptyInboxes(next *State, participantID, ref string, origin threadcore.Origin) []Event {
	var evs []Event
	if _, n := next.unprovided(participantID); n > 0 {
		return nil
	}
	for i := range next.Items {
		it := &next.Items[i]
		if !it.serving() || it.AssigneeID != participantID || it.State != ItemReady {
			continue
		}
		if next.answerUnread(it.ID) {
			// The item asked a question and the answer came: the participant has not read it yet, so the item runs once more
			// (IMPL-071, finding N25: the answer of the owner to the representative closed the item without a turn and reached nobody).
			continue
		}
		it.State = ItemDone
		it.Revision++
		evs = append(evs, newEvent(next, EventItemSelfClosed, it.ID, ref, origin))
	}
	return evs
}

// inboxTurns returns how many attempts of inbox items the participant started in the window that ends at nowMs. A turn that was shown a
// follow-up of the owner is not counted: the words of the owner never use up the turns the colleagues have.
func (s State) inboxTurns(participantID string, nowMs int64) int {
	n := 0
	for i, att := range s.Attempts {
		if att.ParticipantID != participantID || att.StartedAtMs <= 0 || att.StartedAtMs <= nowMs-InboxWindowMs {
			continue
		}
		if ii := s.itemIndex(att.ItemID); ii >= 0 && s.Items[ii].kind() == ItemKindInbox &&
			!s.followupShown(participantID, s.inboxBefore(participantID, i), att.Snapshot.InboxUpTo) {
			n++
		}
	}
	return n
}

// inboxBefore returns the position of the inbox of the participant before the attempt at position ai: the newest record an earlier turn of it
// was shown (advanceCursor).
func (s State) inboxBefore(participantID string, ai int) int64 {
	var at int64
	for _, a := range s.Attempts[:max(ai, 0)] {
		if a.ParticipantID == participantID && (a.Outcome == OutcomeSubmitted || a.Outcome == OutcomeSuspended || a.Outcome == OutcomeContinued) {
			at = max(at, a.Snapshot.InboxUpTo)
		}
	}
	return at
}

// settleSubmitted closes the item at position xi, which a result just made submitted, when its kind closes itself
// (D-118 p. 3), or when it is a report item (ReportOf, IMPL-077 O2): the item becomes done without the acceptance of a person.
// A report is a message to the person about a part that is accepted already, so the person has nothing left to accept; its
// result stays the reply it is, because the reply is the result of a root task of the person in any state (K101). An inbox or a coordination item stays ready
// instead when records for its participant arrived after the snapshot of the attempt, so nothing is lost
// (K105); the caller moved the cursor to the snapshot before. It returns the journal event, if any.
func settleSubmitted(next *State, xi int, ref string, origin threadcore.Origin) []Event {
	x := &next.Items[xi]
	if !x.kind().SelfClosing() && x.ReportOf == "" {
		return nil
	}
	if k := x.kind(); k == ItemKindInbox || k == ItemKindCoordination {
		if _, n := next.unprovided(x.AssigneeID); n > 0 {
			x.State = ItemReady
			x.WaitReason = ""
			x.Revision++
			return []Event{newEvent(next, EventItemRequeued, x.ID, ref, origin)}
		}
	}
	x.State = ItemDone
	x.WaitReason = ""
	x.Revision++
	return []Event{newEvent(next, EventItemSelfClosed, x.ID, ref, origin)}
}

// appendDependency adds the child to the dependencies of the parent. A task never depends on an item that closes
// itself: such an item can end without the acceptance of a person, and the task would wait for a result nobody judged
// (D-118 p. 3, K108).
func appendDependency(parent *Item, child Item) error {
	if child.kind().SelfClosing() {
		return fmt.Errorf("%w: item %q is a %s item, which no item depends on", ErrInvalid, child.ID, child.kind())
	}
	parent.DependsOn = append(parent.DependsOn, child.ID)
	return nil
}

// inCooperatorSubtree reports whether the item at position ii is below an item assigned to the cooperator, following
// ParentID upward. LeadID is not used: it is inherited from the top item (K102).
func (s State) inCooperatorSubtree(ii int) bool {
	coop := s.cooperator()
	if coop == "" {
		return false
	}
	seen := 0
	for cur := s.Items[ii]; cur.ParentID != "" && seen <= len(s.Items); seen++ {
		pi := s.itemIndex(cur.ParentID)
		if pi < 0 {
			return false
		}
		cur = s.Items[pi]
		if cur.AssigneeID == coop {
			return true
		}
	}
	return false
}

// coopRootObstacle reports whether the cooperator may take up the task at position ii although it is below no item of its
// own: the task belongs to an accepted human-root subtree and its current executor cannot carry it, because the executor
// is unavailable (executorUnavailable) or the core told the cooperator that it fails this task again and again
// (failingExecutor). A healthy assignment stays out of reach: without an obstacle on this task, the cooperator has no right
// over it. Roots from the owner and from every person the owner allowed to assign work are in reach alike, one cooperator
// serves one work (owner decision of 5 Nov, D-117 p. 3).
func (s State) coopRootObstacle(ii int) bool {
	it := s.Items[ii]
	coop := s.cooperator()
	root := s.Items[s.assignmentRoot(ii)]
	if coop == "" || it.kind() != ItemKindTask || !isAnswerRoot(root) || it.AssigneeID == coop || !openItem(it) {
		return false
	}
	return s.executorUnavailable(it) || s.failingExecutor(ii, coop)
}

// executorUnavailable reports whether the current executor of the item cannot run it as it stands, which are the causes
// of S5 seen from the executor: the item has none or its executor is no longer a participant, the executor does not hold
// the role of the item any more, or nobody but the executor holds the role that reviews its results.
func (s State) executorUnavailable(it Item) bool {
	p, ok := s.participant(it.AssigneeID)
	if it.AssigneeID == "" || !ok {
		return true
	}
	if it.Role != "" && !slices.Contains(p.Roles, it.Role) {
		return true
	}
	by := s.reviewBy(it.Role)
	return by != "" && s.reviewerFor(it.AssigneeID, by) == ""
}

// failingExecutor reports whether the core delivered to the cooperator coop a repeated failure (S1) of the current series of the item at
// position ii (a signal of a series before the last retry proves nothing about this one) and the last two ended attempts of the item both failed on its current executor, so the obstacle is about
// the executor the item has now and not about one it was already taken from. An attempt the work moved past (cancelled
// or superseded) and an open attempt are left out, as for S1.
func (s State) failingExecutor(ii int, coop string) bool {
	it := s.Items[ii]
	if !slices.ContainsFunc(s.Signals, func(g Signal) bool {
		return g.Kind == SignalRepeatedFailure && g.ItemID == it.ID && g.To == coop && g.BasisSeq > it.RetriedSeq
	}) {
		return false
	}
	failed := 0
	for _, a := range slices.Backward(s.Attempts) {
		if a.ItemID != it.ID || it.earlierSeries(a) {
			continue
		}
		switch a.Outcome {
		case OutcomeOpen, OutcomeCancelled, OutcomeSuperseded:
			continue
		}
		if a.Outcome != OutcomeFailed || a.ParticipantID != it.AssigneeID {
			return false
		}
		failed++
		if failed == 2 {
			return true
		}
	}
	return false
}

// markStaleConditions marks the attempt at position pi, whose result stands for the item at position xi, when a condition
// of the root of xi was recorded that the judge attempt did not see and did not record itself: the data layer of the judge
// showed the conditions of the root only up to ConditionsUpTo (W06). The judge is the attempt that made the result for a
// submit, the attempt of the review that approves it for a verdict, and the reconciled attempt for a happened finding: the
// attempt whose slice the result becomes ready for acceptance on. The result is kept and judged as any other; the mark and
// the event keep the fact that it was made without the newest condition. An attempt already marked is not marked twice.
func markStaleConditions(next *State, pi int, judge Attempt, xi int, ref string, origin threadcore.Origin) []Event {
	if next.Attempts[pi].StaleConditions {
		return nil
	}
	if next.latestCondition(next.Items[next.assignmentRoot(xi)].ID, judge.ExecutionRequestID) <= judge.Snapshot.ConditionsUpTo {
		return nil
	}
	next.Attempts[pi].StaleConditions = true
	return []Event{newEvent(next, EventResultStaleConditions, next.Items[xi].ID, ref, origin)}
}

// resultAttempt returns the position of the newest attempt of the item that delivered a result, or -1.
func (s State) resultAttempt(itemID string) int {
	for i, a := range slices.Backward(s.Attempts) {
		if a.ItemID == itemID && a.Result != nil {
			return i
		}
	}
	return -1
}

// answerUnread reports whether the item asked a question that is answered and the participant has not finished reading the
// answer: the newest turn of the item (an attempt that ended submitted, suspended or continued; a failed, cancelled or
// superseded attempt provided nothing, K105, and is skipped) was suspended on the question, or was continued to read the next
// page of a long answer. A submitted turn read what there was. The answer is then something the participant still has to read.
func (s State) answerUnread(itemID string) bool {
	answered := false
	for _, q := range s.Questions {
		if q.ItemID == itemID && q.AnswerMessageID != "" {
			answered = true
		}
	}
	if !answered {
		return false
	}
	for _, a := range slices.Backward(s.Attempts) {
		if a.ItemID != itemID {
			continue
		}
		switch a.Outcome {
		case OutcomeSuspended, OutcomeContinued:
			return true
		case OutcomeSubmitted:
			return false
		}
	}
	return false
}
