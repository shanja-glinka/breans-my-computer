package work

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// MaxObserveGoalBytes bounds what the cooperator asks the ambient to look at; it equals workbridgev1.MaxObserveGoalBytes.
const MaxObserveGoalBytes = 4 << 10

// ambient returns the id of the ambient of the work, or an empty string when it has none.
func (s State) ambient() string {
	for _, p := range s.Work.Participants {
		if p.kind() == ParticipantAmbient {
			return p.ID
		}
	}
	return ""
}

// refuseAmbientAction refuses an action of the attempt of the execution request when its participant is the ambient (K91,
// INV-10): the ambient only submits the observation of its item, so every other action is ErrForbidden with
// CodeAmbientOnlyObserves, whatever else would be wrong with it. An attempt that is unknown is left to the operation, which
// reports it as not found.
func (s State) refuseAmbientAction(executionRequestID, action string) error {
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 {
		return nil
	}
	if id := s.Attempts[ai].ParticipantID; id == AmbientID || s.isAmbient(id) {
		return coded(ErrForbidden, CodeAmbientOnlyObserves, "the ambient %q takes no %s: it only submits an observation", id, action)
	}
	// A turn on the review of the cooperator only submits the review either (IMPL-067 F-024).
	return s.refuseReviewAction(executionRequestID, action)
}

// isAmbient reports whether the participant is the ambient of the work.
func (s State) isAmbient(id string) bool {
	k, ok := s.kindOf(id)
	return ok && k == ParticipantAmbient
}

// ObserveInput is the command by which the cooperator asks the ambient to observe: the participant of the attempt
// ExecutionRequestID is the cooperator. ObservationItemID names the observation item the command creates, ItemID the item the
// observation is about and Goal what to look at. The observation covers the changes in the events after SinceSeq up to the
// last event of the work at the command; a SinceSeq at that last event asks what stands now instead (IMPL-067 F-024).
type ObserveInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	ObservationItemID  string
	ItemID             string
	Goal               string
	SinceSeq           int64
}

// Observe creates the observation item for the ambient on the request of the cooperator (W11, K91): an item of the kind
// observation, assigned to the ambient at once, that records the item it is about and the range of events it covers, after
// SinceSeq up to the last event now (INV-12). Only the cooperator asks, and only about an item it runs itself or one below
// its own parts, so it never observes what it was not given; the item is not an observation. The goal is non-empty text of at
// most MaxObserveGoalBytes. A range that holds events asks what changed in them, and the ambient is given those events, a
// page at a time (observationSection); a range that holds none (SinceSeq at the last event) asks what stands now, and the
// ambient is given the state of the work at its start (IMPL-067 F-024). While the turns of the cooperator stand idle, an item
// it asked about since the last thing that moved the work is not asked about again (repeatedObservation, CodeObserveRepeat),
// unless the last observation of it left events of its range unread and the request reads on from there. The
// ambient has at most Limits.AmbientTurnsPerHour open
// observations, which is the cap of its turns by the hour as well (CodeCoopLimit when it is reached). The ambient answers the
// cooperator alone, with the submit of its observation (Settle). The attempt does not end. Repeating the same request changes
// nothing; another content under the same item id is a conflict. A refused command changes nothing.
func (s State) Observe(cmd ObserveInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !s.Work.Coop {
		return s, nil, nil, coded(ErrForbidden, CodeCoopUnavailable, "work %q did not announce the cooperation protocol, so it records no observation", s.Work.ID)
	}
	if cmd.ExecutionRequestID == "" || cmd.ObservationItemID == "" || cmd.ItemID == "" {
		return s, nil, nil, fmt.Errorf("%w: an observation needs an attempt, an id and the item it is about", ErrInvalid)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "observe"); err != nil {
		return s, nil, nil, err
	}
	coop, amb := s.cooperator(), s.ambient()
	if actor := s.Attempts[ai].ParticipantID; coop == "" || actor != coop {
		return s, nil, nil, fmt.Errorf("%w: %q asks for no observation, only the cooperator does", ErrForbidden, actor)
	}
	if amb == "" {
		return s, nil, nil, fmt.Errorf("%w: work %q has no ambient to observe", ErrInvalid, s.Work.ID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	if strings.TrimSpace(cmd.Goal) == "" || len(cmd.Goal) > MaxObserveGoalBytes || !utf8.ValidString(cmd.Goal) || strings.ContainsRune(cmd.Goal, 0) {
		return s, nil, nil, fmt.Errorf("%w: what to observe is empty, longer than %d bytes or not text", ErrInvalid, MaxObserveGoalBytes)
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	subject := s.Items[ii]
	if subject.kind() == ItemKindObservation || subject.AssigneeID == amb {
		return s, nil, nil, fmt.Errorf("%w: item %q is an observation, which is not observed", ErrInvalid, subject.ID)
	}
	if subject.AssigneeID != coop && !s.inCooperatorSubtree(ii) && !s.coopRootObstacle(ii) {
		// A direct root of the owner is observed only while it has an obstacle, as it is reassigned (Assign).
		return s, nil, nil, fmt.Errorf("%w: the cooperator observes only what it runs, what is below its own parts or an obstructed root of the owner, not item %q", ErrForbidden, subject.ID)
	}
	upTo := s.NextSeq - 1
	if cmd.SinceSeq < 0 || cmd.SinceSeq > upTo {
		return s, nil, nil, fmt.Errorf("%w: the events after %d up to %d hold nothing to observe", ErrInvalid, cmd.SinceSeq, upTo)
	}
	if oi := s.itemIndex(cmd.ObservationItemID); oi >= 0 {
		kept := s.Items[oi]
		if kept.kind() == ItemKindObservation && kept.AuthorID == coop && kept.ObservesItemID == cmd.ItemID && kept.Goal == cmd.Goal && kept.ObserveSinceSeq == cmd.SinceSeq {
			return s, nil, nil, nil
		}
		return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, cmd.ObservationItemID)
	}
	if s.repeatedObservation(coop, cmd.ItemID, cmd.SinceSeq) {
		return s, nil, nil, coded(ErrForbidden, CodeObserveRepeat, "the cooperator asked to observe item %q already, and nothing moved the work since", cmd.ItemID)
	}
	open := 0
	for _, it := range s.Items {
		if it.kind() == ItemKindObservation && openItem(it) {
			open++
		}
	}
	if limit := s.Work.Limits.serviceTurns(ParticipantAmbient); open >= limit {
		return s, nil, nil, coded(ErrInvalidTransition, CodeCoopLimit, "the ambient has %d open observations, at most %d", open, limit)
	}
	next := s.clone()
	role, _ := next.roleFor(amb, "", "")
	requested := newEvent(&next, EventObservationRequested, cmd.ObservationItemID, cmd.CommandRef, cmd.Origin)
	next.Items = append(next.Items, Item{
		ID:              cmd.ObservationItemID,
		WorkID:          next.Work.ID,
		AuthorID:        coop,
		LeadID:          amb,
		AddressedTo:     amb,
		Goal:            cmd.Goal,
		Kind:            ItemKindObservation,
		State:           ItemAccepted,
		Revision:        1,
		AcceptedSeq:     requested.Seq,
		ObservesItemID:  cmd.ItemID,
		ObserveSinceSeq: cmd.SinceSeq,
		ObserveUpToSeq:  upTo,
	})
	assigned := assignTo(&next, len(next.Items)-1, amb, role, cmd.CommandRef, cmd.Origin)
	return next, []Event{requested, assigned}, nil, nil
}

// repeatedObservation reports whether the cooperator asks to observe the item again without anything that moved the work
// since it last asked about it (K123, IMPL-067 F-005): its last turn was idle, and an observation of the item it asked for
// is newer than the newest news. The news is the newest event a turn of the cooperator moved the work by
// (CoopProgress.MovedSeq), a signal delivered to it that is not an observation, a message or a condition of a person, and an
// answer to its question. Everything but MovedSeq is read from the records the work keeps, so a store that does not keep
// MovedSeq refuses more, never less. An observation that studied a part of its range and ended with the rest not studied
// does not stand in the way of a request that reads on from the last event it studied, or from later (IMPL-067 F-024): the
// rest of a long range
// is read a part at a time, and each part still costs an idle turn of the cooperator, so the reading stays bounded.
func (s State) repeatedObservation(coop, itemID string, sinceSeq int64) bool {
	p := s.Progress
	if p == nil || p.Idle == 0 {
		return false
	}
	news := p.MovedSeq
	for _, g := range s.Signals {
		if g.To == coop && g.Kind != SignalObservation {
			news = max(news, g.Seq)
		}
	}
	for _, m := range s.Messages {
		news = max(news, m.Seq)
	}
	for _, c := range s.Conditions {
		news = max(news, c.Seq)
	}
	for _, m := range s.PeerMessages {
		if m.To == coop && m.QuestionID != "" {
			news = max(news, m.Seq)
		}
	}
	for i, it := range s.Items {
		if it.kind() != ItemKindObservation || it.AuthorID != coop || it.ObservesItemID != itemID || it.AcceptedSeq <= news {
			continue
		}
		if since, upTo, _, _ := it.observedRange(); !openItem(it) && !it.observesNow() {
			// Reading on: the observation studied a part of its range and the request starts where it stopped, or later.
			// One that studied nothing of it is no progress of the reading, and it is not asked again while nothing moves.
			if read := s.eventsRead(i); read > since && read < upTo && sinceSeq >= read {
				continue
			}
		}
		return true
	}
	return false
}

// observationBody is what an observation says as one text: the text of the result, and its evidence, one value to a line.
func observationBody(r *Result) string {
	if len(r.Evidence) == 0 {
		return r.Text
	}
	return r.Text + "\nEvidence:\n- " + strings.Join(r.Evidence, "\n- ")
}

// checkObservation refuses the result an attempt of the ambient hands in when it is not the observation of an observation
// item, or when it would not fit the record the cooperator is shown after its lines are quoted (K100): a record is shown
// whole, so the bound is kept where it is written. An attempt of anyone else has no rule here.
func (s State) checkObservation(ai int, text string, evidence []string) error {
	att := s.Attempts[ai]
	if !s.isAmbient(att.ParticipantID) {
		return nil
	}
	if ii := s.itemIndex(att.ItemID); ii < 0 || s.Items[ii].kind() != ItemKindObservation {
		return coded(ErrForbidden, CodeAmbientOnlyObserves, "the ambient submits nothing but the observation of its item")
	}
	if n := quotedLen(observationBody(&Result{Text: text, Evidence: evidence})); n > maxRecordQuoted {
		return fmt.Errorf("%w: an observation takes %d bytes of the data layer, more than %d", ErrInvalid, n, maxRecordQuoted)
	}
	return nil
}

// observedRange returns the range of events the cooperator asked the observation item about, after since up to upTo, and
// the event at whose state the ambient was shown the work, seen, with ok when it is known (IMPL-067 F-008). The request
// records upTo as the event before its own (AcceptedSeq-1); the start of the ambient moves ObserveUpToSeq to the event of the
// state it shows, which is always after the request and its assignment. An item not started yet, and one started before the
// version, keeps the bound of the request, and its state is not known.
func (it Item) observedRange() (since, upTo, seen int64, ok bool) {
	if it.ObserveUpToSeq > it.AcceptedSeq {
		return it.ObserveSinceSeq, it.AcceptedSeq - 1, it.ObserveUpToSeq, true
	}
	return it.ObserveSinceSeq, it.ObserveUpToSeq, 0, false
}

// observesNow reports whether the observation item asks what stands now rather than what changed: its range holds no event
// (IMPL-067 F-024). The ambient is then shown the state of the work at its start alone.
func (it Item) observesNow() bool {
	since, upTo, _, _ := it.observedRange()
	return it.kind() == ItemKindObservation && since >= upTo
}

// Bounds of a page of the events of a range that the ambient is shown (IMPL-067 F-024).
const (
	// ObservePageEvents is the most events of a range the host reads for one start of an observation, and the most the
	// layer lists.
	ObservePageEvents = 64
	// contextEventsCap bounds the lines of the events in the section of an observation item.
	contextEventsCap = 8 << 10
	// contextEventLine bounds one line of an event.
	contextEventLine = 320
)

// eventsRead returns the sequence up to which the events of the range of the observation item at position ii are studied:
// the newest EventsUpTo of an attempt of the item that ended without a failure (submitted, suspended or continued), and the
// start of the range when none did (IMPL-067 F-024). An event the layer of such an attempt did not list is not studied, and
// neither is anything of a range whose events were not received: the read position moves only over what was shown.
func (s State) eventsRead(ii int) int64 {
	it := s.Items[ii]
	since, upTo, _, _ := it.observedRange()
	read := since
	for _, a := range s.Attempts {
		if a.ItemID != it.ID {
			continue
		}
		switch a.Outcome {
		case OutcomeSubmitted, OutcomeSuspended, OutcomeContinued:
			read = max(read, a.Snapshot.EventsUpTo)
		}
	}
	return min(read, max(upTo, since))
}

// EventRead is a part of the journal the host reads before a schedule for an observation that may start: the events from
// From up to To, at most Limit of them, for the observation item ItemID (IMPL-067 F-024).
type EventRead struct {
	ItemID   string
	From, To int64
	Limit    int
}

// ObservationReads returns the parts of the journal the ready observations of the changes in a range need: for each, the
// events after the last one studied up to the end of its range, at most ObservePageEvents. An observation of what stands now
// and one whose range is studied need none. The host passes what it read as ScheduleInput.Events.
func (s State) ObservationReads() []EventRead {
	var out []EventRead
	for i, it := range s.Items {
		if it.kind() != ItemKindObservation || it.State != ItemReady || it.observesNow() {
			continue
		}
		_, upTo, _, _ := it.observedRange()
		if from := s.eventsRead(i) + 1; from <= upTo {
			out = append(out, EventRead{ItemID: it.ID, From: from, To: upTo, Limit: ObservePageEvents})
		}
	}
	return out
}

// observationSubmitted raises the record of a submitted observation for the cooperator, the only reader of it (W11, K91): the
// signal of the kind SignalObservation about the observation item, based on the event of its result. An observation the core
// opened for the review of the cooperator is read by that review, not by the cooperator (IMPL-067 F-024).
func (r *raiser) observationSubmitted(ii int, basis int64) {
	n := r.next
	it := n.Items[ii]
	coop := n.cooperator()
	if it.kind() != ItemKindObservation || coop == "" || it.AuthorID != coop || n.resultAttempt(it.ID) < 0 {
		return
	}
	r.raise(SignalObservation, it.ID, basis, coop, "")
}

// observedScope says what the observation item at position ii covers, as the record of its result names it: the range the
// cooperator asked about, what of it the ambient studied, and the event of the state it saw (IMPL-067 F-008, F-024). An
// event that was not received is named as not studied, with where to read on.
func (s State) observedScope(ii int) string {
	it := s.Items[ii]
	since, upTo, seen, ok := it.observedRange()
	switch {
	case !ok:
		return fmt.Sprintf("covers the events after %d up to %d", since, upTo)
	case it.observesNow():
		return fmt.Sprintf("asked what stands now; it saw the state of the work at event %d", seen)
	}
	read := s.eventsRead(ii)
	switch {
	case read >= upTo:
		return fmt.Sprintf("asked about the events after %d up to %d; it studied all of them and saw the state of the work at event %d", since, upTo, seen)
	case read <= since:
		return fmt.Sprintf("asked about the events after %d up to %d; it received none of them, so none is studied (observe with sinceSeq %d to read them); it saw the state of the work at event %d", since, upTo, since, seen)
	}
	return fmt.Sprintf("asked about the events after %d up to %d; it studied them up to event %d only, the events after %d were not received and are not studied (observe with sinceSeq %d to read on); it saw the state of the work at event %d",
		since, upTo, read, read, read, seen)
}

// observationEntry renders the record of a submitted observation for the cooperator: whose observation it is, the item and
// what it covers (observedScope), the mark that it is an observation and no confirmed fact (INV-12), and the text and the
// evidence of the result in a frame the core creates (K100).
func (s State) observationEntry(g Signal) string {
	ii := s.itemIndex(g.ItemID)
	if ii < 0 {
		return g.entry()
	}
	it := s.Items[ii]
	ri := s.resultAttempt(it.ID)
	if ri < 0 || s.Attempts[ri].Result == nil {
		return g.entry()
	}
	res := s.Attempts[ri].Result
	head := fmt.Sprintf("observation of the ambient (id %s, item [%s], about item [%s], %s; based on event %d): an observation, not a confirmed fact",
		frameToken(g.ID), frameToken(it.ID), frameToken(it.ObservesItemID), s.observedScope(ii), g.BasisSeq)
	text, _ := frame(it.ID, frameObservation, res.SubmittedBy, sourceParticipant, observationBody(res), len(observationBody(res)))
	return head + ":\n" + text
}

// observationSection writes the section of an observation item: the item the ambient is asked to look at, what the
// cooperator asked (the changes in a range of events, or what stands now), for the changes the events of the range not
// studied yet, a page of them (eventLines), and a short line for each item of the work in the state at the start, so the
// ambient has something to observe (W11, IMPL-067 F-024). Every value of the store goes through frameToken and a goal is on
// one line; the section is cut at its cap. It returns the sequence of the last event of the range it listed with every event
// before it, zero when it listed none.
func (c *contextBuilder) observationSection(s State, ii int, events []ObservedEvent) int64 {
	it := s.Items[ii]
	if it.kind() != ItemKindObservation {
		return 0
	}
	since, upTo, seen, ok := it.observedRange()
	first := fmt.Sprintf("Observe the events of the work after %d up to %d, about item [%s]. What you write is an observation for the cooperator, not a confirmed fact; name the range it covers and what you are not sure of.",
		since, upTo, frameToken(it.ObservesItemID))
	switch {
	case ok && it.observesNow():
		first = fmt.Sprintf("Observe item [%s]: the cooperator asked what stands now. The lines below are the state of the work at event %d, a snapshot taken at your start. What you write is an observation for the cooperator, not a confirmed fact; name the state it rests on (event %d) and what you are not sure of.",
			frameToken(it.ObservesItemID), seen, seen)
	case ok:
		first = fmt.Sprintf("Observe item [%s]: the cooperator asked what changed in the events of the work after %d up to %d. The events of that range you receive are listed first, then the state of the work at event %d, a snapshot taken at your start. What you write is an observation for the cooperator, not a confirmed fact: name the events you studied, the state it rests on (event %d) and what you are not sure of. An event that is not listed was not received: never say you studied it.",
			frameToken(it.ObservesItemID), since, upTo, seen, seen)
	}
	header := "## " + titleObserved + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, titleObserved)
		return 0
	}
	c.out.WriteString(header)
	c.out.WriteString(first)
	c.out.WriteString("\n")
	var shown int64
	if ok && !it.observesNow() {
		shown = c.eventLines(s, s.eventsRead(ii)+1, upTo, events)
	}
	var lines []string
	for _, x := range s.Items {
		if x.kind() == ItemKindObservation || x.serving() {
			continue
		}
		lines = append(lines, s.itemLine(x))
	}
	budget := min(contextObservedCap, c.room())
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
	c.out.WriteString("\n")
	return shown
}

// itemLine renders an item of the work on one line: its id, kind, state, executor and goal.
func (s State) itemLine(x Item) string {
	line := fmt.Sprintf("- item [%s] (%s, %s", frameToken(x.ID), frameToken(string(x.kind())), frameToken(string(x.State)))
	if x.State == ItemWaiting && x.WaitReason != "" {
		line += ": " + frameToken(string(x.WaitReason))
	}
	return line + fmt.Sprintf(", for %s) %s", frameToken(x.AssigneeID), oneLine(x.Goal, contextAssignLine))
}

// eventLines lists the events from from up to upTo that events holds, in order and without a gap, at most ObservePageEvents
// of them within contextEventsCap, and then says what of the range is listed and what is not received (IMPL-067 F-024). It
// returns the sequence of the last event it listed, zero when it listed none. An event is one line the core writes: its
// sequence, kind, origin, time and item, with the item as it stands now; every value of the store goes through frameToken.
func (c *contextBuilder) eventLines(s State, from, upTo int64, events []ObservedEvent) int64 {
	bySeq := make(map[int64]ObservedEvent, len(events))
	for _, e := range events {
		if e.Seq >= from && e.Seq <= upTo {
			bySeq[e.Seq] = e
		}
	}
	const closing = 320 // the room the closing line takes
	budget := min(contextEventsCap, c.room()-closing)
	shown, used := from-1, 0
	for seq := from; seq <= upTo && seq-from < ObservePageEvents; seq++ {
		e, found := bySeq[seq]
		if !found {
			break
		}
		line := "- " + s.eventLine(e)
		if used+len(line)+1 > budget {
			break
		}
		c.out.WriteString(line)
		c.out.WriteString("\n")
		used += len(line) + 1
		shown = seq
	}
	switch {
	case shown >= upTo:
		fmt.Fprintf(&c.out, "[these are all the events of the range after %d up to %d]\n", from-1, upTo)
	case shown < from:
		fmt.Fprintf(&c.out, "[the events after %d up to %d were not received in this turn: nothing of them is studied, so say so; the cooperator may ask for them again]\n", from-1, upTo)
	default:
		fmt.Fprintf(&c.out, "[listed: the events after %d up to %d; the events after %d up to %d were not received in this turn and are not studied, so say so; the cooperator may ask for them with sinceSeq %d]\n",
			from-1, shown, shown, upTo, shown)
	}
	if shown < from {
		return 0
	}
	return shown
}

// eventLine renders one event of the journal on one line, at most contextEventLine bytes.
func (s State) eventLine(e ObservedEvent) string {
	line := fmt.Sprintf("event %d: %s (by %s at %s)", e.Seq, frameToken(string(e.Kind)), frameToken(string(e.Origin)), frameToken(e.At))
	switch xi := s.itemIndex(e.ItemID); {
	case e.ItemID == "":
		line += ", the work"
	case xi < 0:
		line += ", item [" + frameToken(e.ItemID) + "]"
	default:
		x := s.Items[xi]
		line += fmt.Sprintf(", item [%s] (%s, now %s, for %s)", frameToken(x.ID), frameToken(string(x.kind())), frameToken(string(x.State)), frameToken(x.AssigneeID))
	}
	if shown, cut := clipText(line, contextEventLine-len("…")); cut {
		return shown + "…"
	}
	return line
}
