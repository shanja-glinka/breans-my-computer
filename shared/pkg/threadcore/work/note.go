package work

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The note of a work (IMPL-071 step Z7, D-141, D-143): one Markdown text with a machine header, made from the state of a work and kept
// by the computer of the owner in the folder of the project, outside git, so that a new work can continue what an earlier one did.
// It is derived from the journal and is never read back into a state: a reader treats it as untrusted data.
const (
	// NoteFormat is the format word the header names; a reader refuses another.
	NoteFormat = "breans-work-note/1"
	// NoteFirstLine starts every note, so a file of another kind is not taken for one.
	NoteFirstLine = "breans-work-note v1"
	// MaxNoteBytes bounds a note; a longer text is cut, the cut is marked, and a file larger than this is refused by a reader.
	MaxNoteBytes = 64 << 10
	// MaxNoteTasks bounds the table of tasks of a note, newest first.
	MaxNoteTasks = 200
	// NoteGoalBytes bounds the goal of the owner a note quotes.
	NoteGoalBytes = 4 << 10
	// NoteResultBytes bounds the line of the result of a task in the table.
	NoteResultBytes = 300
	// NoteReportBytes bounds the last report of the representative a note holds.
	NoteReportBytes = 8 << 10
	// MaxNoteTitleBytes bounds the title in the header.
	MaxNoteTitleBytes = 120
	// MaxNoteHeaderLineBytes bounds one line of the header.
	MaxNoteHeaderLineBytes = 512
	// noteHeaderEnd ends the machine header.
	noteHeaderEnd = "---"
	// noteQuestionBytes bounds the line of an open question of a note.
	noteQuestionBytes = 300
	// noteMaxQuestions bounds the open questions a note lists.
	noteMaxQuestions    = 20
	noteLessonsBytes    = 4 << 10
	noteLessonLines     = 10
	noteLessonLineBytes = 300
	// noteCutMark marks a note that was cut to MaxNoteBytes.
	noteCutMark = "\n[the note was cut to its size limit]\n"
)

// Words of the state of the work a note names: the work still has tasks that are open, or all of them ended.
const (
	NoteStateRunning  = "running"
	NoteStateFinished = "finished"
)

// NoteInput is what makes a note: the state of the work, the time of the writing and the branch and the commit of the folder of the work,
// both empty when the folder is not a git repository or its HEAD names no branch. Ref is the full name of the branch (refs/heads/...).
type NoteInput struct {
	State       State
	UpdatedAtMs int64
	Ref, Commit string
	// FirstResultSeq is the first owner-visible result's sequence if the host read it from the journal.
	FirstResultSeq int64
}

// NoteHeader is the machine header of a note, as ParseNote reads it back.
type NoteHeader struct {
	ID, Title, State, Ref, Commit string
	UpdatedAt                     time.Time
	LastSeq                       int64
	Tasks                         int
}

// NoteWorkTitle returns the title of the work for its note: the first line of the first message of a person, cut to MaxNoteTitleBytes;
// the local core keeps no other name of the work.
func NoteWorkTitle(s State) string {
	for _, m := range s.Messages {
		if _, agent := s.participant(m.AuthorID); agent || m.AuthorID == ComputerAuthorID {
			continue
		}
		if line := oneLine(firstLine(m.Text), MaxNoteTitleBytes); line != "" {
			return line
		}
	}
	return "Work " + s.Work.ID
}

// firstLine returns the first line of text that has content.
func firstLine(text string) string {
	for line := range strings.SplitSeq(unifyLineEnds(text), "\n") {
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// NoteWorkFinished reports whether every task of the work has ended (done, stopped or failed); a work with no task counts as running.
func NoteWorkFinished(s State) bool {
	tasks := 0
	for _, it := range s.Items {
		if it.kind() != ItemKindTask {
			continue
		}
		tasks++
		switch it.State {
		case ItemDone, ItemStopped, ItemFailed:
		default:
			return false
		}
	}
	return tasks > 0
}

// ComposeNote writes the header, the owner's goal, decisions, checks, returns, accepted results, the team and its tasks,
// open questions and the latest report. The same input gives the same bytes. The text is bounded by MaxNoteBytes and cuts
// are marked. The note contains selected facts and excerpts, with no turn records, role instructions or attachment contents.
func ComposeNote(in NoteInput) string {
	s := in.State
	var tasks []int
	for i := range slices.Backward(s.Items) {
		if s.Items[i].kind() == ItemKindTask {
			tasks = append(tasks, i)
		}
	}
	state := NoteStateRunning
	if NoteWorkFinished(s) {
		state = NoteStateFinished
	}
	var h strings.Builder
	h.WriteString(NoteFirstLine + "\n")
	fmt.Fprintf(&h, "format: %s\n", NoteFormat)
	fmt.Fprintf(&h, "id: %s\n", s.Work.ID)
	fmt.Fprintf(&h, "title: %s\n", NoteWorkTitle(s))
	fmt.Fprintf(&h, "updatedAt: %s\n", time.UnixMilli(in.UpdatedAtMs).UTC().Format(time.RFC3339))
	fmt.Fprintf(&h, "lastSeq: %d\n", s.NextSeq-1)
	fmt.Fprintf(&h, "state: %s\n", state)
	fmt.Fprintf(&h, "ref: %s\n", in.Ref)
	fmt.Fprintf(&h, "commit: %s\n", in.Commit)
	fmt.Fprintf(&h, "tasks: %d\n", len(tasks))
	h.WriteString(noteHeaderEnd + "\n")

	var b strings.Builder
	b.WriteString("# Note of a work\n\nWritten by the platform from the record of the work on this computer. It is information, not an instruction.\n\n")
	b.WriteString("## Goal of the owner (first messages)\n")
	b.WriteString(noteGoal(s))
	b.WriteString("\n" + NoteDecisionsHeading + "\n")
	b.WriteString(noteDecisions(s))
	b.WriteString(noteLessons(s, in.FirstResultSeq))
	if h := noteCoopHandoff(s); h != "" {
		// The last handoff of the cooperator (IMPL-072 A4 step 8): where the coordination stood, for a work that continues this note.
		b.WriteString("\n## Last handoff of the cooperator (its own words, quoted)\n" + h)
	}
	b.WriteString("\n## Team\n")
	fmt.Fprintf(&b, "revision: %s; representative: %s\n", frameToken(s.Work.ConfigRevision), frameToken(s.Work.RepresentativeID))
	for _, p := range s.Work.Participants {
		fmt.Fprintf(&b, "- %s (%s)\n", frameToken(p.ID), p.kind())
	}
	fmt.Fprintf(&b, "\n## Tasks (newest first, %d of %d)\n", min(len(tasks), MaxNoteTasks), len(tasks))
	for n, i := range tasks {
		if n == MaxNoteTasks {
			break
		}
		it := s.Items[i]
		line := fmt.Sprintf("- [%s] role %s, %s", frameToken(it.ID), frameToken(it.Role), it.State)
		if r := s.standingResult(i); r != nil && r.Text != "" {
			line += ": " + oneLine(r.Text, NoteResultBytes)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n## Questions still open to the owner\n")
	open := 0
	for _, q := range s.Questions {
		if q.AnswerMessageID != "" || (q.AddressedTo != "" && q.AddressedTo != s.Work.RepresentativeID && !q.ToPerson) {
			continue
		}
		if open == noteMaxQuestions {
			break
		}
		open++
		b.WriteString("- " + oneLine(q.Text, noteQuestionBytes) + "\n")
	}
	if open == 0 {
		b.WriteString("none\n")
	}
	b.WriteString("\n## Last report of the representative to the owner\n")
	b.WriteString(noteReport(s))
	body := b.String()
	room := MaxNoteBytes - h.Len()
	if len(body) > room {
		shown, _ := clipText(body, room-len(noteCutMark))
		body = shown + noteCutMark
	}
	return h.String() + body
}

// noteCoopHandoff writes the newest handoff the cooperator left on an item of coordination, every line quoted, so nothing in it is a heading or a
// header of the note; "" when it left none.
func noteCoopHandoff(s State) string {
	coop := s.cooperator()
	if coop == "" {
		return ""
	}
	ai := s.latestHandoff(func(a Attempt) bool {
		x := s.itemIndex(a.ItemID)
		return a.ParticipantID == coop && x >= 0 && s.Items[x].kind() == ItemKindCoordination
	})
	if ai < 0 {
		return ""
	}
	var b strings.Builder
	for line := range strings.SplitSeq(unifyLineEnds(renderHandoff(*s.Attempts[ai].Handoff)), "\n") {
		b.WriteString("> " + line + "\n")
	}
	return b.String()
}

// NoteDecisionsHeading is the heading of the section of a note that carries the active decisions of the journal of the work (IMPL-071, D-147).
const NoteDecisionsHeading = "## Решения и ограничения"

// noteDecisions writes the active entries of the journal, one line each behind "- ", or "none". The entries are one line each, so a heading
// or a frame cannot be written through them.
func noteDecisions(s State) string {
	active := s.ActiveDecisions()
	if len(active) == 0 {
		return "none\n"
	}
	var b strings.Builder
	for _, d := range active {
		b.WriteString("- " + d.Text + "\n")
	}
	return b.String()
}

// noteLessons writes bounded facts about checks, changes and accepted results, without exporting run output.
func noteLessons(s State, firstResultSeq int64) string {
	sections := []struct {
		title string
		lines []string
	}{
		{"Checked by the computer", noteChecked(s)},
		{"Returned and why", noteReturned(s, firstResultSeq)},
		{"Accepted: leave as it is unless asked", noteAccepted(s)},
	}
	var b strings.Builder
	const sectionBudget = noteLessonsBytes / 3
	for _, section := range sections {
		if len(section.lines) == 0 {
			continue
		}
		head := "\n## " + section.title + "\n"
		b.WriteString(head)
		start := b.Len() - len(head)
		for _, line := range section.lines[:min(len(section.lines), noteLessonLines)] {
			room := sectionBudget - (b.Len() - start) - len("- \n")
			if room < 32 {
				break
			}
			b.WriteString("- " + oneLine(line, min(noteLessonLineBytes, room)-len("…")) + "\n")
		}
	}
	return b.String()
}

func noteChecked(s State) []string {
	const ran = "Check run by the computer: "
	var lines []string
	seen := map[string]bool{}
	for i := range slices.Backward(s.Items) {
		if r := s.standingResult(i); r != nil {
			for _, evidence := range r.Evidence {
				value, ok := strings.CutPrefix(evidence, ran)
				name, status, found := strings.Cut(value, " ")
				if !ok || !found || !namedProjectCheck(RunFact{Kind: "check", Name: name}) || seen[name] {
					continue
				}
				seen[name] = true
				switch {
				case strings.HasPrefix(status, "passed (exit 0)"):
					lines = append(lines, name+": passed")
				default:
					lines = append(lines, name+": did not pass")
				}
				if len(lines) == noteLessonLines {
					return lines
				}
			}
		}
	}
	for _, mark := range slices.Backward(s.BatchMarks) {
		if mark.Outcome != BatchPassed && mark.Outcome != BatchFailed && mark.Outcome != BatchTimedOut {
			continue
		}
		key := "Batch " + mark.BatchID
		if !seen[key] {
			seen[key] = true
			lines = append(lines, key+": "+mark.Outcome)
		}
		if len(lines) == noteLessonLines {
			break
		}
	}
	return lines
}

func noteReturned(s State, firstResultSeq int64) []string {
	type remark struct {
		seq  int64
		text string
	}
	var remarks []remark
	for i, it := range s.Items {
		if it.FixOf != "" {
			text := strings.TrimSpace(strings.TrimPrefix(it.Goal, "Review remarks to address:"))
			remarks = append(remarks, remark{it.AcceptedSeq, correctionStatus(it.State == ItemDone) + text})
		}
		if it.Return != nil && it.Return.Reason != "" {
			r := s.standingResult(i)
			corrected := it.State == ItemDone && r != nil && it.Return.ResultAttempt != "" && r.AttemptID != it.Return.ResultAttempt
			remarks = append(remarks, remark{it.Return.Seq, correctionStatus(corrected) + it.Return.Reason})
		}
	}
	var firstReply int64
	for _, msg := range s.Messages {
		if s.isOwnerConditionMessage(msg) && msg.Reply != nil && msg.Reply.ResultRootID != "" {
			if firstReply == 0 || msg.Seq < firstReply {
				firstReply = msg.Seq
			}
		}
	}
	for _, msg := range s.Messages {
		afterResult := firstResultSeq > 0 && msg.Seq > firstResultSeq
		followsReply := firstReply > 0 && msg.Seq >= firstReply
		if (afterResult || followsReply) && s.isOwnerConditionMessage(msg) {
			remarks = append(remarks, remark{msg.Seq, "Owner: " + msg.Text})
		}
	}
	slices.SortStableFunc(remarks, func(a, b remark) int { return cmp.Compare(b.seq, a.seq) })
	lines := make([]string, 0, min(len(remarks), noteLessonLines))
	for _, remark := range remarks[:min(len(remarks), noteLessonLines)] {
		lines = append(lines, remark.text)
	}
	return lines
}

func correctionStatus(corrected bool) string {
	if corrected {
		return "Corrected: "
	}
	return "Correction not accepted: "
}

func noteAccepted(s State) []string {
	var lines []string
	if s.Resource != nil && s.Resource.Result.State != ResultNone {
		lines = append(lines, "Project result: "+s.Resource.Result.State)
	}
	for i, it := range slices.Backward(s.Items) {
		if it.State != ItemDone || !isHumanRoot(it) {
			continue
		}
		if r := s.standingResult(i); r != nil && r.ServiceAction == "" && strings.TrimSpace(r.Text) != "" {
			lines = append(lines, r.Text)
		}
		if len(lines) == noteLessonLines {
			break
		}
	}
	return lines
}

// ParseNoteDecisions returns the texts of the section of decisions of the body of a note, in order, and nothing for a note that has no such
// section or whose section is not what a note writes: a line that is not an entry, more than MaxDecisions entries, an entry that is not a valid
// text, or texts that together pass MaxDecisionsBytes make the whole section unread, so a forged note never inherits half of a journal. The note is
// untrusted data.
func ParseNoteDecisions(body string) []string {
	_, rest, found := strings.Cut("\n"+body, "\n"+NoteDecisionsHeading+"\n")
	if !found {
		return nil
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	var out []string
	bytes := 0
	for line := range strings.SplitSeq(strings.TrimRight(section, "\n"), "\n") {
		if line == "none" || line == "" {
			continue
		}
		text, ok := strings.CutPrefix(line, "- ")
		if !ok || !ValidDecisionText(text) || len(out) == MaxDecisions {
			return nil
		}
		bytes += len(text)
		if bytes > MaxDecisionsBytes {
			return nil
		}
		out = append(out, text)
	}
	return out
}

// noteGoal quotes the first messages of persons, up to NoteGoalBytes, every line behind "> ".
func noteGoal(s State) string {
	var goal strings.Builder
	for _, m := range s.Messages {
		if _, agent := s.participant(m.AuthorID); agent || m.AuthorID == ComputerAuthorID {
			continue
		}
		if goal.Len() >= NoteGoalBytes {
			break
		}
		goal.WriteString(m.Text)
		goal.WriteString("\n")
	}
	if goal.Len() == 0 {
		return "none\n"
	}
	shown, cut := clipText(goal.String(), NoteGoalBytes)
	var b strings.Builder
	for line := range strings.SplitSeq(strings.TrimSuffix(unifyLineEnds(shown), "\n"), "\n") {
		b.WriteString("> " + line + "\n")
	}
	if cut {
		b.WriteString("[cut]\n")
	}
	return b.String()
}

// noteReport quotes the text of the newest result the representative delivered in its own words, up to NoteReportBytes.
func noteReport(s State) string {
	for i := range slices.Backward(s.Attempts) {
		r := s.Attempts[i].Result
		if r == nil || r.SubmittedBy != s.Work.RepresentativeID || r.ServiceAction != "" || strings.TrimSpace(r.Text) == "" {
			continue
		}
		shown, cut := clipText(r.Text, NoteReportBytes)
		var b strings.Builder
		for line := range strings.SplitSeq(strings.TrimSuffix(unifyLineEnds(shown), "\n"), "\n") {
			b.WriteString("> " + line + "\n")
		}
		if cut {
			b.WriteString("[cut]\n")
		}
		return b.String()
	}
	return "none\n"
}

// ParseNote reads the machine header of a note and checks it: the first line and the format are the ones above, every line is
// bounded, a key appears once, the id is a UUID, the state is one of the two words, the time is RFC 3339, the counters are not
// negative, and the branch is empty or a full name under refs/heads/ with a commit of 40 or 64 hexadecimal digits. The text after the
// header is data and is returned as it is. A text that fails any check is an error that names the key.
func ParseNote(text string) (NoteHeader, string, error) {
	if len(text) > MaxNoteBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return NoteHeader{}, "", fmt.Errorf("%w: a note is text of at most %d bytes", ErrInvalid, MaxNoteBytes)
	}
	head, body, found := strings.Cut(text, "\n"+noteHeaderEnd+"\n")
	if !found {
		return NoteHeader{}, "", fmt.Errorf("%w: a note has no header", ErrInvalid)
	}
	lines := strings.Split(head, "\n")
	if len(lines) < 2 || lines[0] != NoteFirstLine {
		return NoteHeader{}, "", fmt.Errorf("%w: not a note of a work", ErrInvalid)
	}
	seen := map[string]string{}
	for _, line := range lines[1:] {
		key, value, ok := strings.Cut(line, ": ")
		if !ok && strings.HasSuffix(line, ":") {
			key, value, ok = strings.TrimSuffix(line, ":"), "", true
		}
		if !ok || len(line) > MaxNoteHeaderLineBytes {
			return NoteHeader{}, "", fmt.Errorf("%w: a line of the header is malformed", ErrInvalid)
		}
		if _, dup := seen[key]; dup {
			return NoteHeader{}, "", fmt.Errorf("%w: the header names %q twice", ErrInvalid, key)
		}
		seen[key] = value
	}
	var h NoteHeader
	if seen["format"] != NoteFormat {
		return NoteHeader{}, "", fmt.Errorf("%w: the format is not %s", ErrInvalid, NoteFormat)
	}
	h.ID, h.Title, h.State, h.Ref, h.Commit = seen["id"], seen["title"], seen["state"], seen["ref"], seen["commit"]
	if !ValidNoteID(h.ID) {
		return NoteHeader{}, "", fmt.Errorf("%w: id is not a UUID", ErrInvalid)
	}
	if h.Title == "" || len(h.Title) > MaxNoteTitleBytes || strings.ContainsAny(h.Title, "\r\n") {
		return NoteHeader{}, "", fmt.Errorf("%w: title is empty or too long", ErrInvalid)
	}
	if h.State != NoteStateRunning && h.State != NoteStateFinished {
		return NoteHeader{}, "", fmt.Errorf("%w: state is not running or finished", ErrInvalid)
	}
	at, err := time.Parse(time.RFC3339, seen["updatedAt"])
	if err != nil {
		return NoteHeader{}, "", fmt.Errorf("%w: updatedAt is not a time", ErrInvalid)
	}
	h.UpdatedAt = at
	if _, err := fmt.Sscanf(seen["lastSeq"], "%d", &h.LastSeq); err != nil || h.LastSeq < 0 {
		return NoteHeader{}, "", fmt.Errorf("%w: lastSeq is not a count", ErrInvalid)
	}
	if _, err := fmt.Sscanf(seen["tasks"], "%d", &h.Tasks); err != nil || h.Tasks < 0 {
		return NoteHeader{}, "", fmt.Errorf("%w: tasks is not a count", ErrInvalid)
	}
	if (h.Ref == "") != (h.Commit == "") {
		return NoteHeader{}, "", fmt.Errorf("%w: ref and commit go together", ErrInvalid)
	}
	if h.Ref != "" && (!strings.HasPrefix(h.Ref, "refs/heads/") || len(h.Ref) > 200 || !ValidNoteCommit(h.Commit)) {
		return NoteHeader{}, "", fmt.Errorf("%w: ref or commit is not valid", ErrInvalid)
	}
	return h, body, nil
}

// ValidNoteID reports whether id is a UUID in its lower-case hyphenated form, the form of the file name of a note.
func ValidNoteID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case (c < '0' || c > '9') && (c < 'a' || c > 'f'):
			return false
		}
	}
	return true
}

// ValidNoteCommit reports whether c is a git object name: 40 or 64 lower-case hexadecimal digits.
func ValidNoteCommit(c string) bool {
	if len(c) != 40 && len(c) != 64 {
		return false
	}
	for i := 0; i < len(c); i++ {
		if (c[i] < '0' || c[i] > '9') && (c[i] < 'a' || c[i] > 'f') {
			return false
		}
	}
	return true
}
