package work

import (
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// reportIDPrefix starts the id of a report item; the sequence of the event that opens it follows (derivedItemID).
const reportIDPrefix = "report:"

// reportGoal is the goal of a report item. It names the answer it follows; the results it reports are shown to its executor
// under the results of the items it depends on, so the goal carries no text of a participant.
const reportGoal = "Report to the person. After you answered the person (item [%s]), the part listed below under the results of the " +
	"items this one depends on was submitted and you accepted it; the person has not seen its outcome. Write one message for the " +
	"person with that outcome: what was checked, found or added, and whether it changes your answer. Write it yourself and " +
	"submit it as the result of this item; it needs no new work."

// answerOfDelegation returns the root task of the person a part the participant of the attempt at position ai hands out of the
// item at position pi belongs to (Item.AnswerOf, IMPL-077 O2), or "": it is fixed when the part is created, so a later message of
// the person, a later answer or a report never takes the part over. Only a part of the representative handed out of an item that
// ends with it has one: out of a root task of the person, that root; out of the representative's inbox, the root the requests
// the inbox was shown name (inboxAnswer). A report item is never such a root (no report of a report), and a part handed out of
// another part feeds the result of that part and has none.
func (s State) answerOfDelegation(pi, ai int) string {
	rep := s.Work.RepresentativeID
	if pi < 0 || ai < 0 || rep == "" || s.Attempts[ai].ParticipantID != rep || s.Items[pi].AssigneeID != rep {
		return ""
	}
	it := s.Items[pi]
	switch {
	case isHumanRoot(it):
		if it.ReportOf != "" {
			return ""
		}
		return it.ID
	case it.serving():
		return s.inboxAnswer(pi, ai)
	default:
		return ""
	}
}

// requestAnswerOf returns the root task of the person a request sent from the item itemID is about (PeerMessage.ForAnswer): the
// assignment the sender works for, found up the chain of the item (its parent, or the item it reviews). The first item on the way
// that keeps the assignment of a part of the representative (AnswerOf) names it; a root task of the person names itself when the
// representative executes it and it is no report. Anything else (a coordination item of the cooperator, an inbox, a root task of
// another participant) names none, and the representative's inbox falls back on the one assignment there is (inboxAnswer).
func (s State) requestAnswerOf(itemID string) string {
	rep := s.Work.RepresentativeID
	cur := s.itemIndex(itemID)
	for range len(s.Items) {
		if cur < 0 || rep == "" {
			return ""
		}
		it := s.Items[cur]
		if it.AnswerOf != "" {
			return it.AnswerOf
		}
		if isHumanRoot(it) {
			if it.ReportOf == "" && it.AssigneeID == rep {
				return it.ID
			}
			return ""
		}
		up := it.ParentID
		if up == "" {
			up = it.ReviewOf
		}
		if up == "" {
			return ""
		}
		cur = s.itemIndex(up)
	}
	return ""
}

// inboxAnswer returns the root task of the person a check the representative hands out of its inbox item (position pi) in the
// attempt at position ai belongs to, or "". The inbox exists to give the representative the requests of its colleagues, so the
// check is about the requests that item was shown: those to the representative after the position of its inbox before the first
// turn of the item, up to what the current turn shows. When every one of them names the same root (PeerMessage.ForAnswer) that is
// the root. When none names one (a request of the coordination item, or of a build that did not record it) or they name
// different roots, the root is taken only if there is exactly one: the representative executes exactly one root task of the
// person, no report, that is not stopped or failed. Otherwise the check belongs to no answer and is never reported: a report about
// the wrong assignment is worse than none.
func (s State) inboxAnswer(pi, ai int) string {
	rep := s.Work.RepresentativeID
	first := slices.IndexFunc(s.Attempts, func(a Attempt) bool { return a.ItemID == s.Items[pi].ID })
	if first < 0 {
		return ""
	}
	var floor int64
	for _, a := range s.Attempts[:first] {
		if a.ParticipantID == rep && (a.Outcome == OutcomeSubmitted || a.Outcome == OutcomeSuspended || a.Outcome == OutcomeContinued) {
			floor = max(floor, a.Snapshot.InboxUpTo)
		}
	}
	upTo := s.Attempts[ai].Snapshot.InboxUpTo
	named, unnamed := "", false
	for _, m := range s.PeerMessages {
		if m.Kind != PeerRequest || m.To != rep || m.Seq <= floor || m.Seq > upTo {
			continue
		}
		switch {
		case m.ForAnswer == "":
			unnamed = true
		case named == "":
			named = m.ForAnswer
		case named != m.ForAnswer:
			unnamed = true
		}
	}
	if named != "" && !unnamed {
		return named
	}
	return s.onlyAnswer()
}

// onlyAnswer returns the one root task of the person the representative executes, no report, that is not stopped or failed, or
// "" when there is none or more than one.
func (s State) onlyAnswer() string {
	rep, only := s.Work.RepresentativeID, ""
	for _, it := range s.Items {
		if !isHumanRoot(it) || it.ReportOf != "" || it.AssigneeID != rep || it.State == ItemStopped || it.State == ItemFailed || it.State == ItemStopping {
			continue
		}
		if only != "" {
			return ""
		}
		only = it.ID
	}
	return only
}

// reportAfterAnswer opens a report item when the representative accepts a part after it has already answered the person
// (IMPL-077 O2). A reply to the person is only the result the representative submits on a root task of the person (K101), so
// a part that is submitted and accepted after that answer (an independent check, a reconciliation, an addition) used to stay
// inside the work: the representative accepted it from its inbox, whose result is no reply, and the person learned of it only
// by asking. The report item is a root task of the person for the representative: no parent, the source message of the answer
// it follows, ready at once, depending on the accepted part, whose result its executor is shown. Its result is the one message
// the person gets about that part, and it closes the item by itself (settleSubmitted): the person accepts nothing more.
//
// It is opened only when all of these hold: the work is not stopped; the part pi is done, its author is the representative and
// its standing result has a text; the part names the root task of the person it was handed out for (AnswerOf, fixed when it
// was created, answerOfDelegation); that root is no report item, and its answer stands: it is submitted or done with a result
// of the representative that is no service line. A part accepted while that root is still open goes into the answer being
// written and needs no report. The acceptance of a done part changes nothing (acceptPart), so one part opens at most one report
// item, and a repeated command, a tick and a restart open none: the item is part of the state. ReportOf marks the item and
// names the answer it follows.
func reportAfterAnswer(next *State, pi int, ref string, origin threadcore.Origin) []Event {
	rep := next.Work.RepresentativeID
	part := next.Items[pi]
	if rep == "" || next.Stopped() || part.State != ItemDone || part.AuthorID != rep || !part.internalPart() || part.AnswerOf == "" {
		return nil
	}
	if r := next.standingResult(pi); r == nil || r.Text == "" {
		return nil
	}
	ri := next.itemIndex(part.AnswerOf)
	if ri < 0 || !next.answered(ri) {
		return nil
	}
	if slices.ContainsFunc(next.Items, func(it Item) bool { return it.ReportOf != "" && slices.Contains(it.DependsOn, part.ID) }) {
		return nil
	}
	root := next.Items[ri]
	role, err := next.roleFor(rep, "", root.Role)
	if err != nil {
		return nil
	}
	id := next.derivedItemID(reportIDPrefix)
	accepted := newEvent(next, EventItemAccepted, id, ref, origin)
	next.Items = append(next.Items, Item{
		ID:              id,
		WorkID:          next.Work.ID,
		AuthorID:        root.AuthorID,
		LeadID:          rep,
		AddressedTo:     rep,
		DependsOn:       []string{part.ID},
		Goal:            fmt.Sprintf(reportGoal, root.ID),
		SourceMessageID: root.SourceMessageID,
		State:           ItemAccepted,
		Revision:        1,
		AcceptedSeq:     accepted.Seq,
		ReportOf:        root.ID,
	})
	return []Event{accepted, assignTo(next, len(next.Items)-1, rep, role, ref, origin)}
}

// answered reports whether the item at position ri is a root task of the person, no report item, whose answer stands: it is
// submitted or done and its standing result is a result of the representative with a text and no service line, which is exactly
// what the person was given as a reply (K101).
func (s State) answered(ri int) bool {
	root := s.Items[ri]
	if !isHumanRoot(root) || root.ReportOf != "" || (root.State != ItemSubmitted && root.State != ItemDone) {
		return false
	}
	r := s.standingResult(ri)
	return r != nil && r.SubmittedBy == s.Work.RepresentativeID && r.ServiceAction == "" && r.Text != ""
}
