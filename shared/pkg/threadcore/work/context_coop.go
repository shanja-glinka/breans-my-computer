package work

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// The sections of the data layer that carry the cooperation of the work: the standing conditions, the messages of
// colleagues, and the assignments of the participant. They are written before the other sections and so are the last to
// be cut (W06); none of them selects by topic. Every text of a person or a colleague in them stands in a frame that only
// this file creates (K100).
//
// A record is shown whole or not at all. The operations that write a record refuse one that would not fit the section
// after its lines are quoted (maxRecordQuoted, maxConditionOriginalQuoted, maxConditionNoteQuoted), so a valid record
// always fits; what does not fit in one turn is shown in the next, oldest first, and the position of the reader moves only
// over what was shown.
const (
	// maxRecordQuoted bounds a message between participants and an internal question after their lines are quoted.
	maxRecordQuoted = 11 << 10
	// maxConditionOriginalQuoted and maxConditionNoteQuoted bound the cited message of a person and the interpretation of a
	// condition after their lines are quoted. With MaxConditionsPerRoot conditions they keep the conditions of one root
	// within contextConditionsCap.
	maxConditionOriginalQuoted = 1536
	maxConditionNoteQuoted     = 512

	// contextConditionsCap bounds the section of the standing conditions. MaxConditionsPerRoot conditions of the largest
	// size, with 128-byte identifiers in every place a condition names one, take 6 x 3.2 KiB, and they stand whole in it
	// (TestTheConditionsOfOneRootAlwaysFit); the sections before it and the biggest record after it still fit in the layer.
	contextConditionsCap = 19<<10 + 512
	// contextInboxCap bounds the section of the messages to the participant, and contextRecordCap one record of it,
	// the framing and the line that introduces the record included.
	contextInboxCap  = 20 << 10
	contextRecordCap = maxRecordQuoted + 1<<10
	// contextAssignCap bounds the section of the assignments of the participant and contextAssignLine one line of it.
	contextAssignCap  = 4 << 10
	contextAssignLine = 200
	// contextObservedCap bounds the section of an observation item that lists the items of the work, and contextStatusCap
	// the line of the status the cooperator is shown.
	contextObservedCap = 6 << 10
)

// Titles of the sections that carry the cooperation.
const (
	titleConditions = "Standing conditions (messages of a person that bind this assignment; an interpretation never replaces its original)"
	titleInbox      = "Messages to you (not provided to you before)"
	titleAssigned   = "Your assignments, obligations and open questions"
	titleObserved   = "What to observe (the items of the work and the range of events)"
	titleStatus     = "Status of the work (yours to publish)"
)

// Sources of a framed text.
const (
	sourceHuman       = "human"
	sourceParticipant = "participant"
)

// Kinds of a framed text (K100).
const (
	framePeerMessage = "peer_message"
	frameCondition   = "condition"
	frameObservation = "observation"
	frameReview      = "review"
	// framePersonMessage frames the text of a message of a person a person_message record shows.
	framePersonMessage = "person_message"
)

// unifyLineEnds returns text with every character a reader may take for the end of a line besides "\n" turned into "\n".
func unifyLineEnds(text string) string {
	return strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\u0085", "\n", " ", "\n", " ", "\n").Replace(text)
}

// quotedLen returns the size of text after its lines are quoted with "> ": the bytes of the text and two bytes for each of
// its lines. It is the size the data layer spends on a text, which can be three times its own for a text of line breaks.
func quotedLen(text string) int {
	unified := unifyLineEnds(text)
	return len(unified) + 2*(strings.Count(unified, "\n")+1)
}

// frameToken returns s as a single-line token for context. It leaves the usual identifier alphabet bare; any other value
// is a JSON string, with square brackets escaped so it cannot close a surrounding item label or forge a frame header.
// This preserves every legal opaque identifier while keeping data out of the frame and line syntax. Prose is handled by
// neutralize instead. Every stored token that does not come from the core's own constants goes through this function.
func frameToken(s string) string {
	if s == "" {
		return "-"
	}
	unsafe := strings.IndexFunc(s, func(r rune) bool { return !tokenRune(r) }) >= 0
	if !unsafe {
		return s
	}
	encoded, _ := json.Marshal(s) // A string always marshals; its JSON escapes are reversible.
	return strings.NewReplacer("[", `\u005b`, "]", `\u005d`).Replace(string(encoded))
}

// frame writes text of a person or of a colleague into the data layer (K100). The header line is created here and holds
// the id of the text, its kind, its author and whether a person or a participant wrote it; every line of the text follows
// with the prefix "> ", so a line that looks like a heading of a section or like a header of a frame stays quoted text. A
// text longer than limit bytes is cut at a rune boundary and the cut is marked after the quoted lines, where only the core
// writes; the operations that write a record keep it within its bound, so a cut here is the defence for a store that holds
// more. The second result tells whether the text was cut.
func frame(id, kind, author, source, text string, limit int) (string, bool) {
	shown, cut := clipText(text, limit)
	var b strings.Builder
	fmt.Fprintf(&b, "[text id=%s kind=%s author=%s source=%s]\n", frameToken(id), kind, frameToken(author), source)
	for line := range strings.SplitSeq(unifyLineEnds(shown), "\n") {
		b.WriteString("> ")
		b.WriteString(line)
		b.WriteString("\n")
	}
	if cut {
		fmt.Fprintf(&b, "[truncated: %d of %d bytes shown]\n", len(shown), len(text))
	}
	return strings.TrimSuffix(b.String(), "\n"), cut
}

// unseen reports whether r takes no place on a line for a reader: white space, control characters, the invisible and
// format characters of Unicode (zero-width, joiners, the byte order mark and the like) and the combining characters
// (marks: the grapheme joiner U+034F, the variation selectors U+FE00-FE0F and U+E0100-E01EF, accents), which draw nothing
// of their own at the start of a line.
func unseen(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zs, unicode.Zl, unicode.Zp, unicode.Mn, unicode.Me, unicode.Mc)
}

// underline reports whether the line is the underline of a Setext heading: only "=" or only "-" under any invisible
// characters.
func underline(line string) bool {
	body := strings.TrimFunc(line, unseen)
	return body != "" && (strings.Trim(body, "=") == "" || strings.Trim(body, "-") == "")
}

// neutralize returns text with every line that could pass for a heading of a section or for the header of a frame quoted
// with "> ". A line is one when, after all white space and invisible characters at its start, it begins with "#" (an ATX
// heading) or with "[text id=" (a frame header), or when it is the underline of a Setext heading under a line that has
// content, the first line of a text included because the line before it is the core's own. It is applied to the texts of
// the sections that keep their format, so a heading written inside a goal, an answer or a result is not a heading of the
// layer (K100). A text without such a line is returned byte for byte.
func neutralize(text string) string {
	lines := strings.Split(unifyLineEnds(text), "\n")
	changed := false
	for i, line := range lines {
		start := strings.TrimLeftFunc(line, unseen)
		quote := strings.HasPrefix(start, "#") || (len(start) >= len("[text id=") && strings.EqualFold(start[:len("[text id=")], "[text id=")) ||
			(underline(line) && (i == 0 || strings.TrimFunc(lines[i-1], unseen) != ""))
		if quote {
			lines[i] = "> " + line
			changed = true
		}
	}
	if !changed {
		return text
	}
	return strings.Join(lines, "\n")
}

// oneLine returns text on one line of at most limit bytes: every run of white space is one space, and a cut is marked.
func oneLine(text string, limit int) string {
	flat := strings.Join(strings.Fields(unifyLineEnds(text)), " ")
	shown, cut := clipText(flat, limit)
	if cut {
		return shown + "…"
	}
	return shown
}

// coopLayer reports whether the work has the records of the cooperation in its layer: the work announced the protocol
// or has a service participant. A work without both lists its participants and sections as it did before cooperation.
func (s State) coopLayer() bool {
	if s.Work.Coop {
		return true
	}
	for _, p := range s.Work.Participants {
		if p.kind().Service() {
			return true
		}
	}
	return false
}

// reads reports whether the participant has a data layer in which a record addressed to it can be provided: a service
// participant, or a member that holds a role. A member without a role runs with the goal alone (assembleLayer), so a
// record to it would be taken for provided without ever being shown.
func (p Participant) reads() bool {
	return p.kind().Service() || len(p.Roles) > 0
}

// refuseUnreadable refuses a record addressed to a participant that has no data layer.
func (s State) refuseUnreadable(id, what string) error {
	if p, ok := s.participant(id); ok && !p.reads() {
		return fmt.Errorf("%w: %s to %q, which holds no role and has no data layer to read it in", ErrInvalid, what, id)
	}
	return nil
}

// contextLayer is the data layer of an attempt with what it shows: InboxUpTo is the sequence of the newest record
// addressed to the participant that the layer holds, PressureFrom the oldest one when all of them are signals of the
// pressure of a session (Snapshot.PressureFrom), and ConditionsUpTo the newest condition of the root it shows.
type contextLayer struct {
	Text           string
	InboxUpTo      int64
	PressureFrom   int64
	ConditionsUpTo int64
	EventsUpTo     int64
}

// serving reports whether the item serves every open root of the work and not one: the inbox and the coordination item.
func (it Item) serving() bool {
	return it.kind() == ItemKindInbox || it.kind() == ItemKindCoordination
}

// rootConditions returns the conditions the item at position ii is bound by, oldest first: the conditions of its root
// assignment. A serving item gets the conditions of every open root.
func (s State) rootConditions(ii int) []Condition {
	var out []Condition
	serving := s.Items[ii].serving()
	root := s.Items[s.assignmentRoot(ii)].ID
	for _, c := range s.Conditions {
		if serving {
			if ri := s.itemIndex(c.RootItemID); ri < 0 || !openItem(s.Items[ri]) {
				continue
			}
		} else if c.RootItemID != root {
			continue
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b Condition) int { return int(a.Seq - b.Seq) })
	return out
}

// previousConditionsUpTo returns the position the data layer of the participant of the item at position ii reached the
// last time it was provided: the ConditionsUpTo of its newest attempt that ended without a failure on an item of the same
// reach (a serving item, or an item of the same root). It is zero for a participant that was never provided.
func (s State) previousConditionsUpTo(ii int) int64 {
	self, serving, root := s.Items[ii].AssigneeID, s.Items[ii].serving(), s.assignmentRoot(ii)
	for _, a := range slices.Backward(s.Attempts) {
		if a.ParticipantID != self {
			continue
		}
		switch a.Outcome {
		case OutcomeSubmitted, OutcomeSuspended, OutcomeContinued:
		default:
			continue
		}
		ai := s.itemIndex(a.ItemID)
		if ai < 0 || s.Items[ai].serving() != serving || (!serving && s.assignmentRoot(ai) != root) {
			continue
		}
		return a.Snapshot.ConditionsUpTo
	}
	return 0
}

// conditionEntry renders one condition: the original message of the person, then the interpretation of the recorder.
func (s State) conditionEntry(c Condition) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Condition %s on item [%s], recorded by %s.\nOriginal message:\n", frameToken(c.ID), frameToken(c.RootItemID), frameToken(c.AuthorID))
	if mi := s.messageIndex(c.MessageID); mi >= 0 {
		m := s.Messages[mi]
		original, _ := frame(m.ID, frameCondition, m.AuthorID, sourceHuman, m.Text, 2*maxConditionOriginalQuoted)
		b.WriteString(original)
	} else {
		b.WriteString("(the original message is not kept)")
	}
	if c.Interpretation != "" {
		source := sourceParticipant
		if c.AuthorID == s.Work.OwnerID {
			source = sourceHuman
		}
		note, _ := frame(c.ID, frameCondition, c.AuthorID, source, c.Interpretation, 2*maxConditionNoteQuoted)
		b.WriteString("\nInterpretation (it does not replace the original):\n")
		b.WriteString(note)
	}
	return b.String()
}

// conditionsSection writes the section of the standing conditions of the item at position ii, whole conditions only, and
// returns the position of the layer. The conditions the participant has not been provided yet come first, oldest first,
// then the ones it has, as a reminder while there is room.
//
// For an item of one root the position is the coverage of this layer: the newest condition such that it and every older one
// of the root stand in this layer. It says nothing of what an earlier turn showed, so a layer that left the newest condition
// out never counts as up to date (stale_conditions). For a serving item, which no condition binds as its own, the position
// is where the next turn goes on: the newest condition shown with every older one the participant was not shown before it.
// A condition that does not fit is marked and comes first in the next turn.
func (c *contextBuilder) conditionsSection(s State, ii int) int64 {
	conds := s.rootConditions(ii)
	if len(conds) == 0 {
		return 0
	}
	prev := s.previousConditionsUpTo(ii)
	header := "## " + titleConditions + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, "Standing conditions")
		if s.Items[ii].serving() {
			return prev
		}
		return 0
	}
	var fresh, known []Condition
	for _, cond := range conds {
		if cond.Seq > prev {
			fresh = append(fresh, cond)
		} else {
			known = append(known, cond)
		}
	}
	order := slices.Concat(fresh, known)
	c.out.WriteString(header)
	budget := min(contextConditionsCap, c.room()-len(header))
	used, upTo := 0, prev
	shown := map[string]bool{}
	for i, cond := range order {
		entry := s.conditionEntry(cond)
		if used+len(entry)+1 > budget {
			fmt.Fprintf(&c.out, "[not shown: %d conditions did not fit, they will be shown in the next turn]\n", len(order)-i)
			break
		}
		c.out.WriteString(entry)
		c.out.WriteString("\n")
		used += len(entry) + 1
		shown[cond.ID] = true
		if cond.Seq > upTo {
			upTo = cond.Seq
		}
	}
	c.out.WriteString("\n")
	if s.Items[ii].serving() {
		return upTo
	}
	var covered int64
	for _, cond := range conds {
		if !shown[cond.ID] {
			break
		}
		covered = cond.Seq
	}
	return covered
}

// inboxRecord is one record addressed to a participant that is not provided yet: a message of a colleague, an open
// internal question, or a signal of the work (K122).
type inboxRecord struct {
	seq      int64
	peer     int // position in PeerMessages, or -1
	question int // position in Questions, or -1
	signal   int // position in Signals, or -1
}

// pendingRecords returns the records addressed to the participant after its inbox cursor, oldest first. The signals
// delivered to the participant are records as well, under the same cursor (K105, K122).
func (s State) pendingRecords(participantID string) []inboxRecord {
	p, _ := s.participant(participantID)
	var out []inboxRecord
	for i, m := range s.PeerMessages {
		if m.To == participantID && m.Seq > p.InboxCursor {
			out = append(out, inboxRecord{seq: m.Seq, peer: i, question: -1, signal: -1})
		}
	}
	for i, q := range s.Questions {
		if q.internal() && q.AddressedTo == participantID && q.Seq > 0 &&
			(q.Seq > p.InboxCursor || participantID == s.Work.RepresentativeID) && s.questionWaiting(i) {
			out = append(out, inboxRecord{seq: q.Seq, peer: -1, question: i, signal: -1})
		}
	}
	for i, g := range s.Signals {
		if g.To == participantID && g.Seq > p.InboxCursor {
			out = append(out, inboxRecord{seq: g.Seq, peer: -1, question: -1, signal: i})
		}
	}
	// The signals of one command share the sequence of their event; the stable sort keeps them in the order they were raised.
	slices.SortStableFunc(out, func(a, b inboxRecord) int { return cmp.Compare(a.seq, b.seq) })
	return out
}

// taskRecords returns the pending records a turn on an ordinary task is shown: the ones before the first follow-up of the owner that still waits
// for its routing. Only an inbox turn can make it an answer or an assignment, and the cursor is one number: a task turn that was shown it would
// carry it, with everything after it, past the inbox.
func (s State) taskRecords(participantID string) []inboxRecord {
	recs := s.pendingRecords(participantID)
	if participantID == s.Work.RepresentativeID && s.openInbox(participantID) >= 0 {
		// The dedicated inbox handles its questions without closing a request as a service receipt.
		recs = slices.DeleteFunc(recs, func(r inboxRecord) bool { return r.question >= 0 })
	}
	for _, r := range recs {
		if r.signal < 0 || s.Signals[r.signal].Kind != SignalOwnerFollowup {
			continue
		}
		if mi := s.messageIndex(s.Signals[r.signal].Detail); mi >= 0 && s.Messages[mi].NeedsClarification {
			// The records of one command share its number and are shown together or not at all.
			return recs[:slices.IndexFunc(recs, func(first inboxRecord) bool { return first.seq == r.seq })]
		}
	}
	return recs
}

// recordEntry renders one record for the participant: who wrote it and how it relates to the other records, then the
// framed text, whole. Every value that is read from the store goes through frameToken.
func (s State) recordEntry(r inboxRecord) string {
	if r.signal >= 0 {
		switch g := s.Signals[r.signal]; g.Kind {
		case SignalObservation:
			return s.observationEntry(g)
		case SignalCoopReviewed:
			return s.coopReviewedEntry(g)
		case SignalCoopReviewNeeded:
			return g.escalationEntry()
		case SignalWorkExchange:
			return s.exchangeEntry(g)
		case SignalWorkExchangeChanged:
			return s.exchangeChangedEntry(g)
		case SignalPersonMessage:
			return s.personMessageEntry(g)
		case SignalOwnerFollowup:
			return s.ownerFollowupEntry(g)
		}
		return s.Signals[r.signal].entry()
	}
	if r.peer >= 0 {
		m := s.PeerMessages[r.peer]
		head := fmt.Sprintf("%s from %s (id %s", frameToken(string(m.Kind)), frameToken(m.From), frameToken(m.ID))
		if m.ReplyTo != "" {
			head += ", replies to " + frameToken(m.ReplyTo)
		}
		if m.QuestionID != "" {
			head += ", answers question " + frameToken(m.QuestionID)
		}
		text, _ := frame(m.ID, framePeerMessage, m.From, sourceParticipant, m.Text, len(m.Text))
		return head + "):\n" + text
	}
	q := s.Questions[r.question]
	instruction := "reply with the answer action naming this question"
	if q.AddressedTo == s.Work.RepresentativeID {
		instruction = "answer it, forward to the owner with relay_question, or take it down with dismiss_question; use this question ID"
	}
	head := fmt.Sprintf("question from %s (id %s, item [%s]; %s)", frameToken(q.AskedBy), frameToken(q.ID), frameToken(q.ItemID), instruction)
	text, _ := frame(q.ID, framePeerMessage, q.AskedBy, sourceParticipant, q.Text, len(q.Text))
	return head + ":\n" + text
}

// inboxSection writes the section of the records addressed to the participant that were not provided before, oldest
// first, whole records only. It returns the sequence of the newest record it showed: the inbox cursor of the participant
// moves up to it and no further (W06), and, when all it showed are signals of the pressure of a session, that of the oldest. When the room ends, the rest is counted in a mark and shown in the next turn. A
// record is bounded by contextRecordCap and the sections before this one by their caps, so the first record always fits.
// A record over contextInboxCap cannot be written any more. One that a store still holds from before the bounds (a question
// to a participant of up to MaxTextBytes; no message between participants or condition existed before) is shown cut and
// marked, and the cursor goes past it: an accepted residual risk of legacy data, with no mechanism that continues such a
// record. The signals of one command are one unit, shown whole or not at all. With nothing pending it returns the cursor and
// writes nothing.
func (c *contextBuilder) inboxSection(s State, participantID string) (upTo, pressureFrom int64) {
	return c.recordsSection(s, participantID, s.pendingRecords(participantID))
}

// recordsSection is inboxSection over the first of the pending records of the participant.
func (c *contextBuilder) recordsSection(s State, participantID string, recs []inboxRecord) (upTo, pressureFrom int64) {
	p, _ := s.participant(participantID)
	upTo = p.InboxCursor
	if len(recs) == 0 {
		return upTo, 0
	}
	header := "## " + titleInbox + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, fmt.Sprintf("Messages to you (%d records, shown in the next turn)", len(recs)))
		return upTo, 0
	}
	c.out.WriteString(header)
	budget := min(contextInboxCap, c.room()-len(header))
	used, shownRecs := 0, 0
	for i := 0; i < len(recs); {
		// The signals of one command share the sequence of their event, and the cursor is a sequence: they are shown as one
		// unit, all or none, so the cursor never passes a signal that was not shown (K105). A person_message entry reserves
		// room for the other bounded signal lines, keeping the complete unit within contextInboxCap.
		j := i + 1
		for j < len(recs) && recs[j].seq == recs[i].seq {
			j++
		}
		entries := make([]string, 0, j-i)
		size := 0
		for _, r := range recs[i:j] {
			entry := s.recordEntry(r)
			if i == 0 && j == 1 && len(entry) > contextInboxCap {
				shown, _ := clipText(entry, budget-96)
				entry = fmt.Sprintf("%s\n[truncated: %d of %d bytes shown]", shown, len(shown), len(entry))
			}
			entries = append(entries, entry)
			size += len(entry) + 1
		}
		if used+size > budget {
			fmt.Fprintf(&c.out, "[not shown: %d messages, they will be shown in the next turn]\n", len(recs)-i)
			break
		}
		for _, entry := range entries {
			c.out.WriteString(entry)
			c.out.WriteString("\n")
		}
		used += size
		upTo = max(upTo, recs[i].seq)
		i = j
		shownRecs = j
	}
	c.out.WriteString("\n")
	if shownRecs > 0 && !slices.ContainsFunc(recs[:shownRecs], func(r inboxRecord) bool {
		return r.signal < 0 || s.Signals[r.signal].Kind != SignalContextPressure
	}) {
		pressureFrom = recs[0].seq
	}
	return upTo, pressureFrom
}

// assignedSection writes the assignments, the obligations and the open questions of the participant of the item at
// position ii, apart from that item itself: what it owes and what it waits for. Each is one line, so a text of a person in
// it cannot start a heading, and the values of the store go through frameToken.
func (c *contextBuilder) assignedSection(s State, ii int) {
	self := s.Items[ii].AssigneeID
	var lines []string
	for i, it := range s.Items {
		if i == ii || it.AssigneeID != self || !openItem(it) {
			continue
		}
		line := fmt.Sprintf("- item [%s] (%s, %s", frameToken(it.ID), frameToken(string(it.kind())), frameToken(string(it.State)))
		if it.State == ItemWaiting && it.WaitReason != "" {
			line += ": " + frameToken(string(it.WaitReason))
		}
		line += ")"
		if it.RequestMessageID != "" {
			line += " obligation from request " + frameToken(it.RequestMessageID)
		}
		lines = append(lines, line+" "+oneLine(it.Goal, contextAssignLine))
	}
	p, _ := s.participant(self)
	for i, q := range s.Questions {
		if !s.questionWaiting(i) {
			continue
		}
		switch {
		case q.AskedBy == self:
			to := "the person"
			if q.internal() {
				to = frameToken(q.AddressedTo)
			}
			lines = append(lines, fmt.Sprintf("- question [%s] you asked %s, open: %s", frameToken(q.ID), to, oneLine(q.Text, contextAssignLine)))
		case q.internal() && q.AddressedTo == self && q.Seq <= p.InboxCursor:
			lines = append(lines, fmt.Sprintf("- question [%s] from %s waits for your answer: %s", frameToken(q.ID), frameToken(q.AskedBy), oneLine(q.Text, contextAssignLine)))
		}
	}
	if len(lines) == 0 {
		return
	}
	header := "## " + titleAssigned + "\n"
	if c.room() < len(header)+64 {
		c.omitted = append(c.omitted, titleAssigned)
		return
	}
	c.out.WriteString(header)
	budget := min(contextAssignCap, c.room()-len(header))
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
}

// tokenRune reports whether r is a character an id is written with: the letters and digits of ASCII and . _ : - @ / #. The id that has only
// these stands in the data layer as it is (frameToken); the id of a source of a decision has only these (ValidDecisionSource).
func tokenRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == ':', r == '-', r == '@', r == '/', r == '#':
		return true
	default:
		return false
	}
}
