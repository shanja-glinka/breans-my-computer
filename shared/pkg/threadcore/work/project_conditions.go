package work

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

const (
	// KindDoneWhen identifies a project condition in the journal.
	KindDoneWhen = "done_when"
	// BasisOwner identifies a condition grounded in a message from the owner.
	BasisOwner = "owner"
	// BasisCheck identifies a condition grounded in the computer's run journal.
	BasisCheck = "check"
	// RemovedByOwner records that the owner removed a project condition.
	RemovedByOwner = "owner"
	// RemovedByLimit records that a project condition was displaced by the journal limit.
	RemovedByLimit = "limit"
	// MaxProjectConditions bounds the active project conditions in a Work and in a repository.
	MaxProjectConditions = 12

	maxAppliedProjectConditions  = 5
	maxKeptProjectConditions     = 2
	maxProjectQuoteBytes         = 300
	maxProjectSourceTitleBytes   = 120
	projectConditionPrefix       = "pc-"
	projectConditionSectionBytes = 2 << 10
)

// ProjectCondition is the project entry of the journal as read from the host's repository and owner scope.
type ProjectCondition = Decision

// ProjectMemoryInput carries the trusted facts read with a transition. The host supplies OwnerID only for a personal Work
// with an identified repository. Conditions contains the current active entries; RemovedKeys contains the latest owner removals.
type ProjectMemoryInput struct {
	OwnerID     string
	Title       string
	NowMs       int64
	Conditions  []ProjectCondition
	RemovedKeys []string
}

// ProjectConditionInput identifies the owner's command and the condition as read in the same transaction.
type ProjectConditionInput struct {
	CommandRef    string
	Origin        threadcore.Origin
	ActorID       string
	Key           string
	ProjectMemory ProjectMemoryInput `json:"-"`
}

// ProjectConditionKey returns the shared key of a condition after normalizing the whitespace and case of its text.
func ProjectConditionKey(basis, text string) string {
	normalized := strings.ToLower(strings.Join(strings.Fields(text), " "))
	sum := sha256.Sum256([]byte(basis + "\x00" + normalized))
	return fmt.Sprintf("%x", sum[:8])
}

func (s State) projectMemoryAllowed(m ProjectMemoryInput) bool {
	return m.NowMs > 0 && m.OwnerID != "" && m.OwnerID == s.Work.OwnerID
}

func (s State) activeProjectConditions(list []ProjectCondition) []ProjectCondition {
	out := make([]ProjectCondition, 0, min(len(list), MaxProjectConditions))
	for _, d := range list {
		if len(out) == MaxProjectConditions {
			break
		}
		if d.validForProjectOwner(s.Work.OwnerID) && !d.Removed && !slices.ContainsFunc(out, func(other Decision) bool { return other.Key == d.Key }) {
			out = append(out, d)
		}
	}
	return out
}

func (d Decision) validForProjectOwner(owner string) bool {
	if owner == "" || d.OwnerID != owner || d.Kind != KindDoneWhen || (d.Basis != BasisOwner && d.Basis != BasisCheck) ||
		len(d.Quote) > maxProjectQuoteBytes || len(d.SourceTitle) > maxProjectSourceTitleBytes || !ValidDecisionText(d.Text) {
		return false
	}
	_, err := understandingLine(d.Text, "project condition", MaxUnderstandingConditionRunes, true)
	return err == nil && d.Key == ProjectConditionKey(d.Basis, d.Text)
}

func (s State) projectConditionIndex(key string) int {
	return slices.IndexFunc(s.Decisions, func(d Decision) bool {
		return d.Kind == KindDoneWhen && d.Key == key && d.OwnerID == s.Work.OwnerID
	})
}

// projectConditionWasDropped uses the latest removal across Works, keeping a local owner removal if the shared read lacks a newer entry.
func (s State) projectConditionWasDropped(key string, m ProjectMemoryInput) bool {
	if slices.Contains(m.RemovedKeys, key) {
		return true
	}
	i := s.projectConditionIndex(key)
	if i < 0 || s.Decisions[i].RemovedBy != RemovedByOwner {
		return false
	}
	return !slices.ContainsFunc(m.Conditions, func(d Decision) bool {
		return d.Key == key && d.validForProjectOwner(m.OwnerID) && !d.Removed && d.AtMs > s.Decisions[i].RemovedAtMs
	})
}

func (s State) classifyProjectConditions(u Understanding, m ProjectMemoryInput) ([]ProjectCondition, error) {
	if len(u.FromProject) > maxAppliedProjectConditions || len(u.NotHere) > MaxProjectConditions {
		return nil, fmt.Errorf("%w: too many project conditions in understanding", ErrInvalid)
	}
	var applied []ProjectCondition
	var unsorted []string
	for _, d := range s.activeProjectConditions(m.Conditions) {
		if s.projectConditionWasDropped(d.Key, m) {
			continue
		}
		id := projectConditionPrefix + d.Key
		fromProject, notHere := slices.Contains(u.FromProject, id), slices.Contains(u.NotHere, id)
		switch {
		case fromProject && !notHere:
			applied = append(applied, d)
		case !notHere || fromProject:
			unsorted = append(unsorted, id+": "+d.Text)
		}
	}
	if len(unsorted) > 0 {
		return nil, coded(ErrInvalid, CodeProjectConditionsUnsorted, "classify each condition exactly once: %s", strings.Join(unsorted, "; "))
	}
	return applied, nil
}

func (s State) keptProjectConditions(root Item, u Understanding, m ProjectMemoryInput) ([]ProjectCondition, error) {
	if len(u.Keep) == 0 {
		return nil, nil
	}
	mi := s.messageIndex(root.SourceMessageID)
	if !s.projectMemoryAllowed(m) || mi < 0 || !s.isOwnerConditionMessage(s.Messages[mi]) || !s.earlierOwnerResult(root) {
		return nil, coded(ErrForbidden, CodeConditionNeedsOwnerWords, "remember a preference from the owner's message after a previous result")
	}
	if len(u.Keep) > maxKeptProjectConditions {
		return nil, fmt.Errorf("%w: keep names at most %d completion conditions", ErrInvalid, maxKeptProjectConditions)
	}
	msg := s.Messages[mi]
	var kept []ProjectCondition
	for _, number := range u.Keep {
		if number < 1 || number > len(u.DoneWhen) {
			return nil, fmt.Errorf("%w: keep must name a numbered doneWhen condition", ErrInvalid)
		}
		d, ok := s.newProjectCondition(BasisOwner, u.DoneWhen[number-1], msg.Text, msg.ID, m)
		if !ok {
			return nil, fmt.Errorf("%w: keep needs a one-line project condition within %d bytes", ErrInvalid, MaxDecisionBytes)
		}
		kept = append(kept, d)
	}
	return kept, nil
}

func (s State) earlierOwnerResult(root Item) bool {
	for i, it := range s.Items {
		if it.AuthorID == s.Work.OwnerID && isHumanRoot(it) && it.AcceptedSeq < root.AcceptedSeq {
			r := s.standingResult(i)
			if r != nil && r.SubmittedBy == s.Work.RepresentativeID && r.ServiceAction == "" && strings.TrimSpace(r.Text) != "" {
				return true
			}
		}
	}
	// An inbox result can also be the exact publication the owner replied to.
	mi := s.messageIndex(root.SourceMessageID)
	return mi >= 0 && s.Messages[mi].Reply != nil && s.Messages[mi].Reply.ResultRootID != ""
}

func (s State) isOwnerConditionMessage(msg Message) bool {
	return msg.AuthorID == s.Work.OwnerID && msg.AuthorID != "" && !msg.NeedsClarification && strings.TrimSpace(msg.Text) != ""
}

func (s State) newProjectCondition(basis, text, quote, source string, m ProjectMemoryInput) (ProjectCondition, bool) {
	line, err := understandingLine(text, "project condition", MaxUnderstandingConditionRunes, true)
	if err != nil || !ValidDecisionText(line) {
		return ProjectCondition{}, false
	}
	title := m.Title
	if title == "" {
		title = NoteWorkTitle(s)
	}
	boundedQuote, _ := clipText(strings.Join(strings.Fields(quote), " "), maxProjectQuoteBytes)
	return ProjectCondition{
		Kind: KindDoneWhen, Basis: basis, Key: ProjectConditionKey(basis, line), Text: line,
		Quote: boundedQuote, SourceMessageID: source,
		SourceWorkID: s.Work.ID, SourceTitle: oneLine(title, maxProjectSourceTitleBytes-len("…")), OwnerID: m.OwnerID,
	}, true
}

func (s *State) saveProjectCondition(d ProjectCondition, rootID string, m ProjectMemoryInput) bool {
	if s.projectConditionWasDropped(d.Key, m) {
		return false
	}
	// A repeated lesson keeps the original source wherever it was first recorded.
	if j := slices.IndexFunc(m.Conditions, func(other Decision) bool {
		return other.Key == d.Key && other.validForProjectOwner(m.OwnerID) && !other.Removed
	}); j >= 0 {
		d = m.Conditions[j]
	}
	s.upsertProjectCondition(d, rootID, m.NowMs)
	return true
}

func (s *State) upsertProjectCondition(d ProjectCondition, rootID string, now int64) {
	i := s.projectConditionIndex(d.Key)
	if i < 0 {
		d.ID, d.Roots = nextDecisionID(s.Decisions), nil
		s.Decisions = append(s.Decisions, d)
		i = len(s.Decisions) - 1
	}
	current := &s.Decisions[i]
	current.AtMs = max(current.AtMs, now)
	current.Removed, current.RemovedAtMs, current.RemovedBy = false, 0, ""
	if rootID != "" && !slices.Contains(current.Roots, rootID) {
		current.Roots = append(current.Roots, rootID)
	}
}

// enforceProjectConditionLimit stamps the least recently used conditions with a local removal for repository-wide folding.
func (s *State) enforceProjectConditionLimit(m ProjectMemoryInput, protected []string) {
	active := s.activeProjectConditions(m.Conditions)
	for _, d := range s.Decisions {
		if !d.validForProjectOwner(s.Work.OwnerID) || slices.Contains(m.RemovedKeys, d.Key) && !slices.Contains(protected, d.Key) {
			continue
		}
		i := slices.IndexFunc(active, func(other Decision) bool { return other.Key == d.Key })
		if i >= 0 && max(active[i].AtMs, active[i].RemovedAtMs) > max(d.AtMs, d.RemovedAtMs) {
			continue
		}
		switch {
		case i >= 0 && d.Removed:
			active = slices.Delete(active, i, i+1)
		case i >= 0:
			active[i] = d
		case !d.Removed:
			active = append(active, d)
		}
	}
	slices.SortFunc(active, func(a, b Decision) int {
		if slices.Contains(protected, a.Key) != slices.Contains(protected, b.Key) {
			if slices.Contains(protected, a.Key) {
				return -1
			}
			return 1
		}
		if a.AtMs != b.AtMs {
			if a.AtMs > b.AtMs {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	for _, d := range active[min(len(active), MaxProjectConditions):] {
		s.removeProjectCondition(d, RemovedByLimit, m.NowMs)
	}
}

func (s *State) removeProjectCondition(d ProjectCondition, by string, now int64) {
	i := s.projectConditionIndex(d.Key)
	if i < 0 {
		d.ID, d.Roots = nextDecisionID(s.Decisions), nil
		s.Decisions = append(s.Decisions, d)
		i = len(s.Decisions) - 1
	}
	current := &s.Decisions[i]
	current.Removed, current.RemovedAtMs, current.RemovedBy = true, max(now, current.AtMs), by
}

// DropProjectCondition removes a project condition at the word of the owner.
func (s State) DropProjectCondition(cmd ProjectConditionInput) (State, []Event, []Outgoing, error) {
	return s.setProjectCondition(cmd, true)
}

// RestoreProjectCondition restores a project condition the owner removed.
func (s State) RestoreProjectCondition(cmd ProjectConditionInput) (State, []Event, []Outgoing, error) {
	return s.setProjectCondition(cmd, false)
}

func (s State) setProjectCondition(cmd ProjectConditionInput, drop bool) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	m := cmd.ProjectMemory
	if !s.projectMemoryAllowed(m) || cmd.Origin != threadcore.OriginHuman || cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: only the owner of a personal Work can change project conditions", ErrForbidden)
	}
	i := s.projectConditionIndex(cmd.Key)
	if i < 0 || !s.Decisions[i].validForProjectOwner(s.Work.OwnerID) {
		return s, nil, nil, coded(ErrNotFound, CodeDecisionUnknown, "project condition %q does not exist in this Work", cmd.Key)
	}
	d := s.Decisions[i]
	if drop && s.projectConditionWasDropped(d.Key, m) || !drop && !d.Removed && !slices.Contains(m.RemovedKeys, d.Key) {
		return s, nil, nil, nil
	}
	next := s.clone()
	if drop {
		next.removeProjectCondition(d, RemovedByOwner, m.NowMs)
	} else {
		next.upsertProjectCondition(d, "", max(m.NowMs, d.RemovedAtMs))
		next.enforceProjectConditionLimit(m, []string{d.Key})
	}
	return next, []Event{newEvent(&next, EventDecisionsRevised, "", cmd.CommandRef, cmd.Origin)}, nil, nil
}

func (c *contextBuilder) projectConditionsSection(s State, ii int, conditions []ProjectCondition) {
	offered := s.activeProjectConditions(conditions)
	if len(offered) == 0 {
		return
	}
	it := s.Items[ii]
	if p, _ := s.participant(it.AssigneeID); p.kind() == ParticipantAmbient {
		return
	}
	root := s.Items[s.assignmentRoot(ii)]
	proposed := s.understandingDueFor(it)
	var lines []string
	lineCap := (projectConditionSectionBytes - 128) / len(offered)
	for _, d := range offered {
		if !proposed {
			i := s.projectConditionIndex(d.Key)
			if i < 0 || s.Decisions[i].Removed && s.Decisions[i].RemovedAtMs >= d.AtMs ||
				it.AssigneeID != s.cooperator() && !slices.Contains(s.Decisions[i].Roots, root.ID) {
				continue
			}
		}
		lines = append(lines, projectConditionLine(d, lineCap))
	}
	title := "Conditions of this project that hold for this task (the result is not done while one is not met)"
	if proposed {
		title = "Conditions this project already has"
	}
	c.section(title, lines, lineCap)
}

func projectConditionLine(d Decision, lineCap int) string {
	id := "- " + projectConditionPrefix + d.Key + ": "
	label := "the owner wrote"
	if d.Basis == BasisCheck {
		label = "the computer ran; the checker must rerun"
	}
	text := oneLine(d.Text, max(0, lineCap-len(id)-len(label)-48))
	source := " [" + label + ": " + quoteReply(oneLine(d.Quote, 36)) + "; work " + quoteReply(oneLine(d.SourceTitle, 32)) + "]"
	rendered, _ := clipText(id+text+source, lineCap)
	return rendered
}

func (s State) delegationUnderstanding(pi int, cmd DelegatePartsInput) (body string, recorded []ProjectCondition, err error) {
	if !s.UnderstandingDue(cmd.ExecutionRequestID) {
		return "", nil, nil
	}
	root := s.Items[pi]
	m := cmd.ProjectMemory
	u := Understanding{}
	if cmd.Understanding != nil {
		u = *cmd.Understanding
	}
	var applied []ProjectCondition
	if s.projectMemoryAllowed(m) {
		applied, err = s.classifyProjectConditions(u, m)
		if err != nil {
			return "", nil, err
		}
	}
	if cmd.Understanding == nil {
		return "", nil, nil
	}
	kept, err := s.keptProjectConditions(root, u, m)
	if err != nil {
		return "", nil, err
	}
	body, err = composeUnderstanding(u, applied)
	if err == nil && s.humanMessageUsed(understandingID(root.ID)) {
		err = fmt.Errorf("%w: duplicate understanding message", ErrConflict)
	}
	return body, append(applied, kept...), err
}

func (s *State) recordProjectConditions(conditions []ProjectCondition, root string, m ProjectMemoryInput, ref string, origin threadcore.Origin) []Event {
	if !s.projectMemoryAllowed(m) || len(conditions) == 0 {
		return nil
	}
	var keys []string
	for _, d := range conditions {
		if s.saveProjectCondition(d, root, m) {
			keys = append(keys, d.Key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	s.enforceProjectConditionLimit(m, keys)
	return []Event{newEvent(s, EventDecisionsRevised, root, ref, origin)}
}

func (s *State) keepReturnCondition(ii int, m ProjectMemoryInput, ref string, origin threadcore.Origin) []Event {
	if !s.projectMemoryAllowed(m) {
		return nil
	}
	fix := s.Items[ii]
	part := fix
	if fix.FixOf != "" {
		if pi := s.itemIndex(fix.ParentID); pi >= 0 {
			part = s.Items[pi]
		}
	}
	ret := part.Return
	if ret == nil || ret.By != s.Work.RepresentativeID || ret.OwnerQuote == nil || ret.ResultAttempt == "" {
		return nil
	}
	accepted := s.standingResult(ii)
	if accepted == nil || accepted.AttemptID == "" || accepted.AttemptID == ret.ResultAttempt {
		return nil
	}
	quote := ret.OwnerQuote
	mi := s.messageIndex(quote.MessageID)
	words := strings.Join(strings.Fields(quote.Text), " ")
	if mi < 0 || !s.isOwnerConditionMessage(s.Messages[mi]) || words == "" ||
		!strings.Contains(strings.Join(strings.Fields(s.Messages[mi].Text), " "), words) {
		return nil
	}
	ri := s.assignmentRoot(ii)
	if answer := s.itemIndex(part.AnswerOf); answer >= 0 {
		ri = answer
	}
	root := s.Items[ri]
	if !isHumanRoot(root) {
		return nil
	}
	line := s.returnCriterion(root, ret.Criterion)
	if line == "" {
		line = oneLine(words, MaxDecisionBytes-len("…"))
		line, _ = cutRunes(line, MaxUnderstandingConditionRunes)
	}
	d, ok := s.newProjectCondition(BasisOwner, line, words, quote.MessageID, m)
	if !ok {
		return nil
	}
	return s.recordProjectConditions([]ProjectCondition{d}, root.ID, m, ref, origin)
}

// KeepCheckedCondition remembers a failed and then passed named run when its correction just received approval.
// ReviewVerdict calls it within the same transition, using the computer's journal and live project scope.
func (s State) KeepCheckedCondition(cmd ReviewVerdictInput) (State, []Event) {
	m := cmd.ProjectMemory
	if !s.projectMemoryAllowed(m) || cmd.Verdict != VerdictApproved || len(cmd.Runs) == 0 {
		return s, nil
	}
	ri := s.attemptIndex(cmd.ExecutionRequestID)
	if ri < 0 || s.Attempts[ri].Result == nil || !isApprovedVerdict(s.Attempts[ri].Result.Text) {
		return s, nil
	}
	reviewer := s.Attempts[ri]
	vi := s.itemIndex(reviewer.ItemID)
	if vi < 0 || s.Items[vi].State != ItemDone {
		return s, nil
	}
	xi := s.itemIndex(s.Items[vi].ReviewOf)
	if xi < 0 || s.Items[xi].FixOf == "" || s.Items[xi].State != ItemDone {
		return s, nil
	}
	ai := s.standingAttempt(xi)
	if ai < 0 || s.Attempts[ai].StartedAtMs <= 0 {
		return s, nil
	}
	fix := s.Items[xi]
	name := s.passingProjectCheck(cmd.Runs, s.reviewChainRoot(fix), fix.ID, reviewer.ItemID, s.Attempts[ai].StartedAtMs, m.NowMs)
	if name == "" {
		return s, nil
	}
	d, ok := s.newProjectCondition(BasisCheck, checkedConditionText(name), name, "", m)
	if !ok {
		return s, nil
	}
	root := s.Items[s.assignmentRoot(xi)]
	next := s.clone()
	events := next.recordProjectConditions([]ProjectCondition{d}, root.ID, m, cmd.CommandRef, cmd.Origin)
	return next, events
}

func (s State) passingProjectCheck(runs []RunFact, partID, fixID, reviewID string, started, now int64) string {
	type runName struct{ name, dir string }
	failed := map[runName]bool{}
	for _, run := range runs {
		if namedProjectCheck(run) && run.AtMs > 0 && run.AtMs < started && (run.ExitCode > 0 || run.TimedOut) {
			if ii := s.itemIndex(run.ItemID); ii >= 0 && s.reviewChainRoot(s.Items[ii]) == partID {
				failed[runName{run.Name, run.Dir}] = true
			}
		}
	}
	var chosen RunFact
	for _, run := range runs {
		if !namedProjectCheck(run) || run.AtMs < started || run.AtMs > now || run.ExitCode != 0 || run.TimedOut ||
			(run.ItemID != fixID && run.ItemID != reviewID) || !failed[runName{run.Name, run.Dir}] {
			continue
		}
		if run.AtMs > chosen.AtMs || run.AtMs == chosen.AtMs && run.Name < chosen.Name {
			chosen = run
		}
	}
	return chosen.Name
}

func namedProjectCheck(run RunFact) bool {
	return (run.Kind == "run" || run.Kind == "check") && run.Name != "" && len(run.Name) <= 96 &&
		!strings.ContainsAny(run.Name, "/\\") && ValidDecisionText(run.Name)
}

func checkedConditionText(name string) string {
	switch name {
	case "test":
		return "Проверки проекта проходят"
	case "build":
		return "Проект собирается"
	case "lint":
		return "Проверка кода проходит без ошибок"
	default:
		return "Команда «" + name + "» проходит без ошибок"
	}
}
