package work

import (
	"fmt"
	"slices"
	"strings"
)

// The review of the repeated failures of the cooperator (IMPL-067 F-024, W07, K05; AFD 08:97, 10:32). The cooperator never
// reviews itself. When its coordination stops moving the work (the pause of SignalNoProgress) or an item it runs fails again
// and again (S1, S2), the core opens, once per episode, a review for a member of the team that holds a reviewing role of the
// pool (a role some role of the work names in ReviewBy): first the ambient prepares the facts of the episode (an observation
// of the coordination item over its events), then the reviewer is given, in a layer of its own, the goal of the work as the
// cooperator holds it, the standing conditions, what the cooperator did and what came of it, and that observation. Its one
// text goes to the cooperator as a record (SignalCoopReviewed), which ends the pause: the cooperator corrects its course
// within the actions it is allowed, without a word of the owner. While the review runs the coordination item waits; every
// other item of the work goes on. The episode ends when a turn of the cooperator moves the work on. A failure that comes
// again in the same episode, a review that fails, and a pool without a reviewer go to the person instead: the representative
// is told the obstacle and the options (SignalCoopReviewNeeded), and the coordination item waits for a message of a person.
// There is no review of a review and no second review in one episode, so the chain is bounded.

// Prefixes of the items the core opens for the review; the sequence of the opening event follows.
const (
	reviewIDPrefix     = "review:"
	reviewPrepIDPrefix = "review-prep:"
)

// Bounds of the layer of the review (K100).
const (
	// contextReviewCap bounds the section of the facts of the review.
	contextReviewCap = 16 << 10
	// reviewLines bounds the lines of each list of the facts.
	reviewLines = 12
	// reviewAttempts bounds the turns of the cooperator the review lists.
	reviewAttempts = 6
	// reviewEntryCap bounds the record of the escalation, which names the options.
	reviewEntryCap = 640
)

// Titles of the sections of the review.
const (
	titleReview = "Review of the cooperator (facts the core collected; the cooperator does not review itself)"
)

// reviewTrigger is a repeated failure of the cooperator that one transition showed: the signal that reports it, the item it
// concerns and the event it is based on.
type reviewTrigger struct {
	kind   SignalKind
	itemID string
	basis  int64
}

// coordinationHeld reports whether the coordination item of the cooperator waits: it is paused (K123; an episode that went
// to the person pauses it as well), or the review of its failures is open (IMPL-067 F-024).
func (s State) coordinationHeld() bool {
	p := s.Progress
	if p == nil {
		return false
	}
	return p.Paused || s.itemOpen(p.ReviewPrep) || s.itemOpen(p.ReviewItem)
}

// itemOpen reports whether the item with the id exists and is not closed.
func (s State) itemOpen(id string) bool {
	if id == "" {
		return false
	}
	ii := s.itemIndex(id)
	return ii >= 0 && openItem(s.Items[ii])
}

// reviewItemOf reports whether the item at position ii is an item of the review of the cooperator: the review itself, or the
// observation the ambient prepares for it, which the core opened and the cooperator did not ask for.
func (s State) reviewItemOf(ii int) bool {
	it := s.Items[ii]
	switch it.kind() {
	case ItemKindCoopReview:
		return true
	case ItemKindObservation:
		return it.AuthorID != s.cooperator()
	}
	return false
}

// coopReviewer returns the member that reviews the cooperator and the reviewing role it does it in: a member of the team (no
// service participant) that holds a role some role of the work names in ReviewBy. A member that is not the representative is
// taken first, then the lower id; the role is the first reviewing role it holds in the order of the roles of the work. It
// returns empty strings when no member holds one. Whether the reviewer runs on another model than the cooperator depends on
// the agent of the member and is not checked: another model is preferred, not required.
func (s State) coopReviewer() (id, role string) {
	var reviewing []string
	for _, spec := range s.Work.Roles {
		if spec.ReviewBy != "" && !slices.Contains(reviewing, spec.ReviewBy) {
			reviewing = append(reviewing, spec.ReviewBy)
		}
	}
	type candidate struct{ id, role string }
	var found []candidate
	for _, p := range s.Work.Participants {
		if p.kind() != ParticipantMember {
			continue
		}
		for _, r := range reviewing {
			if slices.Contains(p.Roles, r) {
				found = append(found, candidate{p.ID, r})
				break
			}
		}
	}
	if len(found) == 0 {
		return "", ""
	}
	slices.SortStableFunc(found, func(a, b candidate) int {
		ar, br := a.id == s.Work.RepresentativeID, b.id == s.Work.RepresentativeID
		if ar != br {
			if ar {
				return 1
			}
			return -1
		}
		return strings.Compare(a.id, b.id)
	})
	return found[0].id, found[0].role
}

// noteCoopFailure records a repeated failure of an item the cooperator runs, reported by the signal of the kind on the
// event basis, when the failure is the cooperator's own: its action output was invalid (ReasonInvalidActionOutput). A
// failure of the platform (a missing capability, the limit of the provider, a lost executor) is no error of its judgment,
// which a review could correct; the signals and the hold of the work report it as before. The review of the episode
// follows (coopReview).
func (r *raiser) noteCoopFailure(kind SignalKind, itemID string, basis int64, reason string) {
	n := r.next
	coop := n.cooperator()
	ii := n.itemIndex(itemID)
	if coop == "" || ii < 0 || n.Items[ii].AssigneeID != coop || reason != ReasonInvalidActionOutput {
		return
	}
	r.triggers = append(r.triggers, reviewTrigger{kind: kind, itemID: itemID, basis: basis})
}

// coopReview derives the review of the cooperator from the events of the transition: the end of the observation that
// prepares the review starts the review, the submitted review goes to the cooperator and ends the pause of its coordination,
// a review that failed or was stopped goes to the person, and every repeated failure of the transition (noteCoopFailure)
// opens the review of the episode, or goes to the person when the episode had its review already. It runs again on its own
// result without a change: the progress names the items it opened, and a signal is raised once per kind, item and basis.
func (r *raiser) coopReview(evs []Event) {
	n := r.next
	if n.cooperator() == "" || n.Progress == nil && len(r.triggers) == 0 {
		return
	}
	for _, ev := range evs {
		p := n.Progress
		if p == nil {
			break
		}
		switch {
		case ev.ItemID == "":
		case ev.ItemID == p.ReviewPrep && (ev.Kind == EventItemSelfClosed || ev.Kind == EventItemFailed || ev.Kind == EventItemStopped):
			r.releaseReview()
		case ev.ItemID == p.ReviewItem && ev.Kind == EventResultSubmitted:
			r.raise(SignalCoopReviewed, p.ReviewItem, ev.Seq, n.cooperator(), "")
			// The review is the new direction of the cooperator: its coordination runs again without a word of the owner.
			// The pause of the owner stays: the review does not lift what the owner commanded (ResumeCooperator does).
			n.progress().Paused, n.progress().Idle = n.progress().OwnerPaused, 0
			r.changed = true
		case ev.ItemID == p.ReviewItem && (ev.Kind == EventItemFailed || ev.Kind == EventItemStopped):
			r.escalate(SignalDetailReviewFailed, p.ReviewItem, ev.Seq)
		}
	}
	for _, t := range r.triggers {
		r.reviewOnce(t)
	}
}

// reviewOnce answers one repeated failure of the cooperator: it opens the review of the episode, leaves an open review to
// run, or sends the episode to the person when it had its review or no member can review.
func (r *raiser) reviewOnce(t reviewTrigger) {
	n := r.next
	p := n.progress()
	switch {
	case n.itemOpen(p.ReviewPrep) || n.itemOpen(p.ReviewItem):
		return
	case p.ReviewItem != "":
		r.escalate(SignalDetailReviewNotHelped, t.itemID, t.basis)
		return
	}
	reviewer, role := n.coopReviewer()
	if reviewer == "" {
		r.escalate(SignalDetailNoReviewParticipant, t.itemID, t.basis)
		return
	}
	r.openReview(t, reviewer, role)
}

// escalate sends the episode to the person: the coordination item is paused as after idle turns (K123), so a message of a
// person or a signal of a kind it has not seen since lifts the pause, and the representative is told the obstacle (detail,
// from a closed set) and the options (SignalCoopReviewNeeded). A representative that reads nothing (no member with a layer)
// leaves the notice to the owner alone. Every failure that comes again in the episode is told once more, on its own event,
// and it is bounded by the turns of the cooperator, which the pause and the limits of the work hold.
func (r *raiser) escalate(detail, itemID string, basis int64) {
	n := r.next
	p := n.progress()
	if !p.Escalated || !p.Paused {
		p.Escalated, p.Paused = true, true
		r.changed = true
	}
	to := ""
	if rep, ok := n.participant(n.Work.RepresentativeID); ok && rep.kind() == ParticipantMember && rep.reads() {
		to = rep.ID
	}
	r.raise(SignalCoopReviewNeeded, itemID, basis, to, detail)
}

// openReview opens the review of the episode for the reviewer in the reviewing role: the review item, waiting for the
// observation the ambient prepares when the work has an ambient, and ready at once otherwise.
func (r *raiser) openReview(t reviewTrigger, reviewer, role string) {
	n := r.next
	coop := n.cooperator()
	amb := n.ambient()
	p := n.progress()
	r.changed = true
	var prepID string
	if amb != "" {
		// The ambient prepares the facts: what the cooperator did and what came of it, over the events of the episode, the
		// events after the last one by which the cooperator moved the work on, the newest page of them when there are more.
		prepID = n.derivedItemID(reviewPrepIDPrefix)
		upTo := n.NextSeq - 1
		since := min(max(p.MovedSeq, upTo-ObservePageEvents), max(upTo-1, 0))
		requested := newEvent(n, EventObservationRequested, prepID, r.ref, r.origin)
		n.Items = append(n.Items, Item{
			ID:              prepID,
			WorkID:          n.Work.ID,
			AuthorID:        reviewer,
			LeadID:          amb,
			AddressedTo:     amb,
			Goal:            reviewPrepGoal,
			Kind:            ItemKindObservation,
			State:           ItemAccepted,
			Revision:        1,
			AcceptedSeq:     requested.Seq,
			ObservesItemID:  n.coordinationOf(coop, t.itemID),
			ObserveSinceSeq: since,
			ObserveUpToSeq:  upTo,
		})
		assigned := assignTo(n, len(n.Items)-1, amb, "", r.ref, r.origin)
		r.evs = append(r.evs, requested, assigned)
		p.ReviewPrep = prepID
	}
	reviewID := n.derivedItemID(reviewIDPrefix)
	accepted := newEvent(n, EventItemAccepted, reviewID, r.ref, r.origin)
	n.Items = append(n.Items, Item{
		ID:     reviewID,
		WorkID: n.Work.ID,
		// Every task has an author. The core opens the review and writes it as the coordination's own record.
		AuthorID:    coop,
		LeadID:      reviewer,
		AddressedTo: reviewer,
		Goal:        reviewGoal(t),
		Kind:        ItemKindCoopReview,
		State:       ItemAccepted,
		Revision:    1,
		AcceptedSeq: accepted.Seq,
	})
	ri := len(n.Items) - 1
	assigned := assignTo(n, ri, reviewer, role, r.ref, r.origin)
	if prepID != "" {
		// The review waits for the facts of the ambient; the end of the observation, whatever it is, releases it.
		x := &n.Items[ri]
		x.State, x.WaitReason = ItemWaiting, WaitDependency
	}
	r.evs = append(r.evs, accepted, assigned)
	p.ReviewItem = reviewID
}

// releaseReview makes the review ready once the observation that prepares it ended: submitted, failed or stopped. A failed
// observation leaves the review without the facts of the ambient, and its layer says so.
func (r *raiser) releaseReview() {
	n := r.next
	ri := n.itemIndex(n.Progress.ReviewItem)
	if ri < 0 || n.Items[ri].State != ItemWaiting || n.Items[ri].WaitReason != WaitDependency {
		return
	}
	x := &n.Items[ri]
	x.State, x.WaitReason = ItemReady, ""
	x.Revision++
	r.evs = append(r.evs, newEvent(n, EventDependencyReleased, x.ID, r.ref, r.origin))
	r.changed = true
}

// coordinationOf returns the item the facts of the review are about: the coordination item of the cooperator when it has
// one, the newest first, and the item of the failure otherwise.
func (s State) coordinationOf(coop, itemID string) string {
	for _, it := range slices.Backward(s.Items) {
		if it.kind() == ItemKindCoordination && it.AssigneeID == coop {
			return it.ID
		}
	}
	return itemID
}

// reviewPrepGoal is what the ambient is asked when it prepares the review: the facts, not advice.
const reviewPrepGoal = "Prepare the facts for the review of the cooperator: what it did in these events (assignments, parts, " +
	"observations, statuses, obstacles) and what came of each. Facts only, no advice; name what you are not sure of."

// reviewGoal is the goal of the review item: what failed, and what the review is for.
func reviewGoal(t reviewTrigger) string {
	return fmt.Sprintf("Review the coordination of the cooperator: it failed again and again (%s on item [%s], event %d). "+
		"Judge from the facts below what went wrong and what it should do differently within the actions it is allowed. "+
		"Submit one text for the cooperator; you change nothing yourself.", frameToken(string(t.kind)), frameToken(t.itemID), t.basis)
}

// reviewLayer builds the data layer of the review item at position ii: a context of its own, apart from the records of the
// reviewer (no messages to it, no assignments, no parts; its position in them does not move). It holds the goal of the
// review, the participants and the facts of the review (reviewSection).
func (s State) reviewLayer(ii int) contextLayer {
	it := s.Items[ii]
	var c contextBuilder
	c.section("Goal", []string{it.Goal}, contextGoalCap)
	c.section("Participants (for reference; the review addresses nobody)", []string{s.participantsEntry(it.AssigneeID, nil)}, contextParticipantsCap+contextReserve)
	c.decisionsSection(s, it.AssigneeID)
	c.reviewSection(s)
	return contextLayer{Text: c.finish()}
}

// reviewSection writes the facts of the review: the goals the cooperator organizes and their standing conditions, the items
// it handed out with their state, its latest turns with their outcome, and the facts the ambient prepared, marked as an
// observation and no confirmed fact (INV-12). Every value of the store goes through frameToken and a text of the store is on
// one line, except the observation, which is framed (K100); the section is cut at its cap.
func (c *contextBuilder) reviewSection(s State) {
	coop := s.cooperator()
	var lines []string
	add := func(title string, entries []string) {
		if len(entries) == 0 {
			lines = append(lines, title+": none")
			return
		}
		lines = append(lines, title+":")
		lines = append(lines, entries...)
	}
	var goals, handed []string
	var roots []int
	for i, it := range s.Items {
		switch {
		case it.AssigneeID == coop && it.kind() == ItemKindTask && len(goals) < reviewLines:
			goals = append(goals, s.itemLine(it))
			roots = append(roots, s.assignmentRoot(i))
		case it.AuthorID == coop && it.AssigneeID != coop && !s.reviewItemOf(i):
			handed = append(handed, s.itemLine(it))
		}
	}
	if len(handed) > reviewLines {
		handed = handed[len(handed)-reviewLines:]
	}
	add("Goals the cooperator organizes", goals)
	var conds []string
	for _, cond := range s.Conditions {
		if slices.Contains(roots, s.itemIndex(cond.RootItemID)) && len(conds) < reviewLines {
			conds = append(conds, fmt.Sprintf("- condition %s on item [%s]: %s", frameToken(cond.ID), frameToken(cond.RootItemID), oneLine(cond.Interpretation, contextAssignLine)))
		}
	}
	add("Standing conditions of those goals", conds)
	add("Items the cooperator handed out (newest last)", handed)
	var turns []string
	for _, a := range slices.Backward(s.Attempts) {
		if a.ParticipantID != coop || a.Outcome == OutcomeOpen {
			continue
		}
		line := fmt.Sprintf("- turn on item [%s]: %s", frameToken(a.ItemID), frameToken(string(a.Outcome)))
		if a.FailureReason != "" {
			line += ", reason " + oneLine(a.FailureReason, contextAssignLine)
		}
		if a.RefusalCode != "" {
			line += ", refused " + frameToken(a.RefusalCode)
		}
		if a.Result != nil {
			line += ", result: " + oneLine(a.Result.Text, contextAssignLine)
		}
		turns = append(turns, line)
		if len(turns) == reviewAttempts {
			break
		}
	}
	add("Its latest turns, newest first", turns)
	header := "## " + titleReview + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, titleReview)
		return
	}
	c.out.WriteString(header)
	budget := min(contextReviewCap, c.room()-len(header))
	used := 0
	for i, line := range lines {
		if used+len(line)+1 > budget {
			fmt.Fprintf(&c.out, "[not shown: %d more]\n", len(lines)-i)
			break
		}
		c.out.WriteString(line)
		c.out.WriteString("\n")
		used += len(line) + 1
	}
	if prep := s.prepObservation(); prep != "" && used+len(prep)+1 <= budget {
		c.out.WriteString(prep)
		c.out.WriteString("\n")
	} else {
		c.out.WriteString("Facts the ambient prepared: not available (no ambient, the observation failed or it does not fit); judge from the facts above.\n")
	}
	c.out.WriteString("\n")
}

// prepObservation renders the observation the ambient submitted for the review of the episode, in the frame of an
// observation, or an empty string when there is none.
func (s State) prepObservation() string {
	if s.Progress == nil || s.Progress.ReviewPrep == "" {
		return ""
	}
	ii := s.itemIndex(s.Progress.ReviewPrep)
	if ii < 0 {
		return ""
	}
	ri := s.resultAttempt(s.Items[ii].ID)
	if ri < 0 || s.Attempts[ri].Result == nil {
		return ""
	}
	res := s.Attempts[ri].Result
	text, _ := frame(s.Items[ii].ID, frameObservation, res.SubmittedBy, sourceParticipant, observationBody(res), len(observationBody(res)))
	return fmt.Sprintf("Facts the ambient prepared (item [%s], %s): an observation, not a confirmed fact:\n%s", frameToken(s.Items[ii].ID), s.observedScope(ii), text)
}

// checkCoopReview refuses the result of a turn on a review of the cooperator that would not fit the record the cooperator is
// shown after its lines are quoted (K100). An attempt on any other item has no rule here.
func (s State) checkCoopReview(ai int, text string, evidence []string) error {
	ii := s.itemIndex(s.Attempts[ai].ItemID)
	if ii < 0 || s.Items[ii].kind() != ItemKindCoopReview {
		return nil
	}
	if n := quotedLen(observationBody(&Result{Text: text, Evidence: evidence})); n > maxRecordQuoted {
		return fmt.Errorf("%w: a review takes %d bytes of the data layer, more than %d", ErrInvalid, n, maxRecordQuoted)
	}
	return nil
}

// refuseReviewAction refuses an action of the attempt of the execution request other than the submit when the attempt runs
// a review of the cooperator (CodeReviewOnlySubmits).
func (s State) refuseReviewAction(executionRequestID, action string) error {
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 {
		return nil
	}
	if ii := s.itemIndex(s.Attempts[ai].ItemID); ii >= 0 && s.Items[ii].kind() == ItemKindCoopReview {
		return coded(ErrForbidden, CodeReviewOnlySubmits, "the review %q takes no %s: it only submits the review", s.Items[ii].ID, action)
	}
	return nil
}

// coopReviewedEntry renders the record of a submitted review for the cooperator: who reviewed it, that it is advice within
// the actions it is allowed and no instruction of the person, and the text of the review in a frame the core creates (K100).
func (s State) coopReviewedEntry(g Signal) string {
	ii := s.itemIndex(g.ItemID)
	if ii < 0 {
		return g.entry()
	}
	ri := s.resultAttempt(s.Items[ii].ID)
	if ri < 0 || s.Attempts[ri].Result == nil {
		return g.entry()
	}
	res := s.Attempts[ri].Result
	head := fmt.Sprintf("review of your coordination by %s (id %s, item [%s], based on event %d): advice of a member of the team, not an instruction of the person; correct your course within the actions you are allowed",
		frameToken(res.SubmittedBy), frameToken(g.ID), frameToken(g.ItemID), g.BasisSeq)
	text, _ := frame(s.Items[ii].ID, frameReview, res.SubmittedBy, sourceParticipant, observationBody(res), len(observationBody(res)))
	return head + ":\n" + text
}

// escalationEntry renders the record of SignalCoopReviewNeeded for the representative: the obstacle in words of the core and
// the options of the person, at most reviewEntryCap bytes.
func (g Signal) escalationEntry() string {
	why := "the cooperator keeps failing"
	switch g.Detail {
	case SignalDetailNoReviewParticipant:
		why = "the cooperator keeps failing and no member of the team holds a reviewing role"
	case SignalDetailReviewFailed:
		why = "the cooperator keeps failing and its review failed"
	case SignalDetailReviewNotHelped:
		why = "the cooperator failed again after its review"
	}
	line := fmt.Sprintf("signal %s (id %s, item [%s], based on event %d): %s (%s). Its coordination is paused; the rest of the team goes on. "+
		"Tell the person this obstacle and the options: reply in the conversation to give the cooperator a direction (that resumes it), "+
		"give a member of the pool a reviewing role, or go on without the coordination.",
		frameToken(string(g.Kind)), frameToken(g.ID), frameToken(g.ItemID), g.BasisSeq, why, frameToken(g.Detail))
	if shown, cut := clipText(line, reviewEntryCap-len("…")); cut {
		return shown + "…"
	}
	return line
}

// newReviewEpisode ends the episode of failures of the cooperator: a turn of it moved the work on, or the work was given a
// new configuration (a reviewer may have come with it). A later failure may then have a review of its own. An open review or
// observation for it keeps the episode, so its result still finds where it belongs.
func (r *raiser) newReviewEpisode() {
	p := r.next.Progress
	if p == nil || p.ReviewItem == "" && p.ReviewPrep == "" && !p.Escalated {
		return
	}
	if r.next.itemOpen(p.ReviewItem) || r.next.itemOpen(p.ReviewPrep) {
		return
	}
	p.ReviewItem, p.ReviewPrep, p.Escalated = "", "", false
	r.changed = true
}

// lastFailure returns the failure reason of the newest failed attempt of the item at position ii, or "" when none failed.
func (s State) lastFailure(ii int) string {
	for _, a := range slices.Backward(s.Attempts) {
		if a.ItemID == s.Items[ii].ID && a.Outcome == OutcomeFailed {
			return a.FailureReason
		}
	}
	return ""
}
