package work

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// SignalOwnerFollowup names an unquoted owner message held for the representative
// to distinguish an actual answer from a separate assignment.
const SignalOwnerFollowup SignalKind = "owner_followup"

const (
	signalQuestionDismissed  SignalKind = "question_dismissed"
	signalPartialOwnerAnswer SignalKind = "partial_owner_answer"
)

const ownerRelayPrefix = "owner-question-"

// followupIDPrefix starts the id of the root task an owner message becomes when the turn that was shown it left it alone; the sequence of the
// event that opens it follows (derivedItemID).
const followupIDPrefix = "followup:"

func (s State) shouldCoordinateOwnerFollowup(cmd AcceptMessageInput) bool {
	representative, exists := s.participant(s.Work.RepresentativeID)
	if s.Project != nil && s.Project.Paused {
		return false // nothing of a stopped project runs: the message is refused with the way to resume, as without a question (acceptProject)
	}
	if !cmd.CoordinateOwnerFollowup || cmd.Origin != threadcore.OriginHuman || cmd.AuthorID != s.Work.OwnerID ||
		cmd.AddressedTo != "" || cmd.Reply != nil || strings.TrimSpace(cmd.Text) == "" ||
		!exists || representative.DefaultRole == "" && len(representative.RoleGrants) == 0 ||
		s.refuseUnreadable(s.Work.RepresentativeID, "an owner's follow-up") != nil {
		return false
	}
	return slices.ContainsFunc(s.Questions, func(q Question) bool {
		_, open := s.linkedQuestion(q.ID, "")
		return open
	})
}

func (s State) keepOwnerFollowup(cmd AcceptMessageInput) (State, []Event, []Outgoing, error) {
	next, events, outgoing, err := s.keepUnclear(cmd)
	if err != nil {
		return s, nil, nil, err
	}
	r := raiser{next: &next, ref: cmd.CommandRef, origin: cmd.Origin}
	r.raise(SignalOwnerFollowup, "", events[0].Seq, s.Work.RepresentativeID, cmd.MessageID)
	events = append(events, r.evs...)
	events = append(events, openForOwner(&next, cmd.CommandRef, cmd.Origin)...)
	return next, events, outgoing, nil
}

// openForOwner opens an inbox item for the representative when words of the owner wait unread and no inbox turn will take them: none is ready or
// runs, and the one that waits is not woken by them (servingWait). An inbox that asked a question cannot judge the unquoted answer to it, and one
// that waits for a part or for its session would keep the owner waiting with it. It is called when the words come and when an inbox turn goes to
// wait, because the words may have come while it ran.
func openForOwner(next *State, ref string, origin threadcore.Origin) []Event {
	representative := next.Work.RepresentativeID
	p, ok := next.participant(representative)
	if !ok || next.Stopped() || !next.followupShown(representative, p.InboxCursor, math.MaxInt64) || next.servingWait(representative) >= 0 ||
		slices.ContainsFunc(next.Items, func(it Item) bool {
			return it.AssigneeID == representative && it.serving() && (it.State == ItemReady || it.State == ItemRunning)
		}) {
		return nil
	}
	return openInboxFor(next, representative, representative, next.derivedItemID(inboxIDPrefix), ref, origin)
}

func (s State) ownerFollowupEntry(signal Signal) string {
	i := s.messageIndex(signal.Detail)
	if i < 0 || !s.Messages[i].NeedsClarification {
		return signal.entry()
	}
	m := s.Messages[i]
	const instruction = "Unquoted owner follow-up. Compare it with the owner questions below. If the owner tells you to close, withdraw or stop questions, do that first: use dismiss_question with requestMessageId set to this Source ID and questionId set to the exact question or to all; it is the owner's instruction, not an answer or a new task. Use route_owner_message with requestMessageId and the exact questionId for a sufficient answer. For a partial answer with a known questionId, also set question to just the missing detail. Use only requestMessageId for a separate assignment. A question to you, such as how it is going, or a remark needs no routing: end this turn with a short submit, the message then becomes your own task by itself and you reply to the owner there in your next turn. The owner never sees the result of this turn. Clarify which question the owner means only when you cannot determine it from their words."
	var out strings.Builder
	fmt.Fprintf(&out, "%s Source ID: %s.\n", instruction, frameToken(m.ID))
	owner, _ := frame(m.ID, framePersonMessage, m.AuthorID, sourceHuman, m.Text, min(len(m.Text), 4096))
	out.WriteString(owner)
	const maxCandidates = 8
	count := 0
	for i := len(s.Questions) - 1; i >= 0 && count < maxCandidates; i-- {
		q := s.Questions[i]
		if _, open := s.linkedQuestion(q.ID, ""); !open {
			continue
		}
		fmt.Fprintf(&out, "\nOwner question %s on [%s] from %s:\n", frameToken(q.ID), frameToken(q.ItemID), frameToken(q.AskedBy))
		body, _ := frame(q.ID, framePeerMessage, q.AskedBy, sourceParticipant, q.Text, min(len(q.Text), 1024))
		out.WriteString(body)
		count++
	}
	return out.String()
}

// RouteOwnerMessageInput resolves one pending original Messenger message as an
// answer to an exact question or as a separate assignment for the representative.
type RouteOwnerMessageInput struct {
	CommandRef, ExecutionRequestID, MessageID, QuestionID, NewItemID string
	// Followup replaces the old question when the message provided only some of the answer.
	Followup *AskInput
	Origin   threadcore.Origin
}

// RouteOwnerMessage applies the decision of the current representative to a
// pending owner message it actually received, preserving the original author and text.
func (s State) RouteOwnerMessage(cmd RouteOwnerMessageInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	att, ok := s.representativeAttempt(cmd.ExecutionRequestID)
	if !ok {
		return s, nil, nil, fmt.Errorf("%w: routing requires the current representative", ErrForbidden)
	}
	if err := s.refuseStopped("routing an owner message"); err != nil {
		return s, nil, nil, err
	}
	i := s.messageIndex(cmd.MessageID)
	if i < 0 || !s.Messages[i].NeedsClarification || s.Messages[i].AuthorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: the owner message is no longer waiting for routing", ErrInvalidTransition)
	}
	if !slices.ContainsFunc(s.Signals, func(signal Signal) bool {
		return signal.Kind == SignalOwnerFollowup && signal.Detail == cmd.MessageID &&
			signal.To == att.ParticipantID && signal.Seq <= att.Snapshot.InboxUpTo
	}) {
		return s, nil, nil, fmt.Errorf("%w: the message was not delivered to this representative", ErrForbidden)
	}
	change := ClarifyInput{CommandRef: cmd.CommandRef, Origin: cmd.Origin, MessageID: cmd.MessageID}
	if cmd.Followup != nil {
		return s.keepPartialOwnerAnswer(i, cmd)
	}
	if cmd.QuestionID != "" {
		change.ReplyToQuestionID = cmd.QuestionID
		return s.clarifyReply(i, change)
	}
	change.ItemID, change.AddressedTo = cmd.NewItemID, att.ParticipantID
	next, events, out, err := s.clarifyNew(i, change)
	if err != nil || next.Project == nil {
		return next, events, out, err
	}
	if next.Project.Paused {
		return s, nil, nil, fmt.Errorf("%w: project stopped, use /проект продолжить", ErrInvalidTransition)
	}
	goal, lines := projectLines(s.Messages[i].Text)
	if len(lines) == 0 {
		return s, nil, nil, fmt.Errorf("%w: missing project assignment", ErrInvalid)
	}
	next.Project.Version++
	next.Project.attachBatch(&next.Items[len(next.Items)-1], events[0].Seq, goal, lines, false)
	return next, events, out, nil
}

func (s State) keepPartialOwnerAnswer(messageIndex int, cmd RouteOwnerMessageInput) (State, []Event, []Outgoing, error) {
	qi, ok := s.linkedQuestion(cmd.QuestionID, "")
	if !ok {
		return s, nil, nil, fmt.Errorf("%w: the question for the partial answer is no longer waiting", ErrInvalidTransition)
	}
	f := cmd.Followup
	if f.QuestionID == "" || s.questionIndex(f.QuestionID) >= 0 || f.Text == "" || len(f.Text) > MaxTextBytes {
		return s, nil, nil, fmt.Errorf("%w: a follow-up needs a new id and bounded text", ErrInvalid)
	}
	if err := checkOptions(f.Options, false); err != nil {
		return s, nil, nil, err
	}
	if err := checkSheet(f.Sheet, false, len(f.Options) > 0); err != nil {
		return s, nil, nil, err
	}
	if old := s.Questions[qi]; old.Choice || old.ServiceAction == ServiceInterruptedAction {
		return s, nil, nil, fmt.Errorf("%w: question %q takes only one of its offered answers, a partial answer does not replace it", ErrInvalid, old.ID)
	}
	next := s.clone()
	old := s.Questions[qi]
	m := &next.Messages[messageIndex]
	m.ItemID, m.NeedsClarification = old.ItemID, false
	events := []Event{
		newEvent(&next, EventMessageClarified, old.ItemID, cmd.CommandRef, cmd.Origin),
		newEvent(&next, EventQuestionDismissed, old.ItemID, cmd.CommandRef, cmd.Origin),
		newEvent(&next, EventQuestionAsked, old.ItemID, cmd.CommandRef, cmd.Origin),
	}
	r := raiser{next: &next, ref: cmd.CommandRef, origin: cmd.Origin}
	r.raise(signalQuestionDismissed, old.ItemID, events[1].Seq, "", old.ID)
	r.raise(signalPartialOwnerAnswer, old.ItemID, events[0].Seq, "", m.ID)
	next.Questions = append(next.Questions, Question{
		ID: f.QuestionID, ItemID: old.ItemID, AskedBy: old.AskedBy, AddressedTo: old.AddressedTo,
		ToPerson: old.ToPerson, Text: f.Text, Options: slices.Clone(f.Options), Sheet: f.Sheet,
	})
	return next, append(events, r.evs...), nil, nil
}

func (s State) representativeAttempt(id string) (Attempt, bool) {
	i := s.attemptIndex(id)
	if i < 0 || s.Attempts[i].ParticipantID != s.Work.RepresentativeID || s.disposition(i) != threadcore.DispositionJudge {
		return Attempt{}, false
	}
	att := s.Attempts[i]
	item, ok := s.Item(att.ItemID)
	return att, ok && item.serving()
}

// RelayOwnerQuestionInput delivers an exact internal question addressed to the
// current representative to the owner, with its original author and assignment.
type RelayOwnerQuestionInput struct {
	CommandRef, ExecutionRequestID, QuestionID string
	Origin                                     threadcore.Origin
}

// RelayOwnerQuestion opens the owner copy of a question while the original
// participant continues waiting on the same assignment.
func (s State) RelayOwnerQuestion(cmd RelayOwnerQuestionInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if !s.isCurrentRepresentativeAttempt(ai) {
		return s, nil, nil, fmt.Errorf("%w: only the current representative forwards a question", ErrForbidden)
	}
	if err := s.refuseStopped("forwarding a question to the owner"); err != nil {
		return s, nil, nil, err
	}
	att := s.Attempts[ai]
	q, ok := s.unrelayedOwnerQuestion(cmd.QuestionID, att.ParticipantID)
	if !ok || q.Seq <= 0 || q.Seq > att.Snapshot.InboxUpTo {
		return s, nil, nil, fmt.Errorf("%w: the original question was not delivered or no longer awaits forwarding", ErrInvalidTransition)
	}
	next := s.clone()
	q.ID = ownerRelayID(q.ID)
	q.ToPerson = true
	next.Questions = append(next.Questions, q)
	ev := newEvent(&next, EventQuestionAsked, q.ItemID, cmd.CommandRef, cmd.Origin)
	return next, []Event{ev}, nil, nil
}

func ownerRelayID(questionID string) string {
	sum := sha256.Sum256([]byte(questionID))
	return ownerRelayPrefix + hex.EncodeToString(sum[:16])
}

func (s State) unrelayedOwnerQuestion(id, representative string) (Question, bool) {
	i := s.questionIndex(id)
	if i < 0 {
		return Question{}, false
	}
	q := s.Questions[i]
	return q, q.internal() && q.AddressedTo == representative && q.AnswerMessageID == "" &&
		s.questionIndex(ownerRelayID(q.ID)) < 0 && s.questionWaiting(i)
}

// questionWaiting accounts for a forwarded or dismissed question even if its
// item later waits again.
func (s State) questionWaiting(qi int) bool {
	q := s.Questions[qi]
	ii := s.itemIndex(q.ItemID)
	if q.AnswerMessageID != "" || ii < 0 || s.Items[ii].State != ItemWaiting || s.Items[ii].WaitReason != WaitQuestion {
		return false
	}
	if q.internal() && s.questionIndex(ownerRelayID(q.ID)) >= 0 {
		return false
	}
	return !slices.ContainsFunc(s.Signals, func(signal Signal) bool {
		return signal.Kind == signalQuestionDismissed && signal.ItemID == q.ItemID && signal.Detail == q.ID
	})
}

// AllOwnerQuestions is the QuestionID of a dismissal by the owner's word that takes down every open question to the owner.
const AllOwnerQuestions = "all"

// DismissQuestionInput names the exact obsolete question and the acting attempt.
type DismissQuestionInput struct {
	CommandRef, ExecutionRequestID, QuestionID string
	// KeepQuestionID optionally keeps an earlier question on the same concern
	// and stops the otherwise independent duplicate assignment. When it names a pending owner message instead of a
	// question, it is read as OwnerMessageID.
	KeepQuestionID string
	// OwnerMessageID names the pending owner follow-up that ordered the dismissal (D-187 item 5): the representative that
	// received it takes down the named open question to the owner, or every one with QuestionID AllOwnerQuestions,
	// whoever asked it, and the message is settled with it.
	OwnerMessageID string
	Origin         threadcore.Origin
}

// DismissQuestion takes down a question without recording a human answer.
// Its asker can dismiss it, as can the representative who forwarded it, and the representative on the owner's word.
func (s State) DismissQuestion(cmd DismissQuestionInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseStopped("dismissing a question"); err != nil {
		return s, nil, nil, err
	}
	if cmd.OwnerMessageID == "" && cmd.KeepQuestionID != "" && s.messageIndex(cmd.KeepQuestionID) >= 0 {
		cmd.OwnerMessageID, cmd.KeepQuestionID = cmd.KeepQuestionID, ""
	}
	if cmd.OwnerMessageID != "" {
		return s.dismissByOwnerWord(cmd)
	}
	ai, qi := s.attemptIndex(cmd.ExecutionRequestID), s.questionIndex(cmd.QuestionID)
	if ai < 0 || qi < 0 {
		return s, nil, nil, fmt.Errorf("%w: an attempt and a question are required", ErrNotFound)
	}
	if s.disposition(ai) != threadcore.DispositionJudge || !s.questionWaiting(qi) {
		return s, nil, nil, fmt.Errorf("%w: the question is no longer waiting", ErrInvalidTransition)
	}
	att, q := s.Attempts[ai], s.Questions[qi]
	actor := att.ParticipantID
	if err := s.refuseAmbient(actor, "dismissing a question"); err != nil {
		return s, nil, nil, err
	}
	_, representative := s.representativeAttempt(cmd.ExecutionRequestID)
	forwardedByRepresentative := representative && q.ToPerson && q.AddressedTo == actor &&
		strings.HasPrefix(q.ID, ownerRelayPrefix)
	shownToRepresentative := s.isCurrentRepresentativeAttempt(ai) && q.internal() && q.AddressedTo == actor &&
		q.Seq > 0 && q.Seq <= att.Snapshot.InboxUpTo
	if actor != q.AskedBy && !forwardedByRepresentative && !shownToRepresentative {
		return s, nil, nil, fmt.Errorf("%w: only the asker or the representative handling the question can dismiss it", ErrForbidden)
	}
	next := s.clone()
	itemIndex := s.itemIndex(q.ItemID)
	events := make([]Event, 0, 3)
	if cmd.KeepQuestionID == "" {
		events = append(events, endWait(&next, itemIndex, EventQuestionDismissed, cmd.CommandRef, cmd.Origin))
		settleAskedAction(&next, q, "")
	} else {
		keep := s.questionIndex(cmd.KeepQuestionID)
		item := s.Items[itemIndex]
		if keep < 0 || keep >= qi || !s.questionWaiting(keep) || s.Questions[keep].AskedBy != q.AskedBy ||
			s.Questions[keep].ItemID == q.ItemID || item.AuthorID != s.Work.OwnerID || item.ParentID != "" ||
			item.kind() != ItemKindTask || len(s.stopOrder(itemIndex)) != 1 {
			return s, nil, nil, fmt.Errorf("%w: the duplicate must be a separate owner assignment with an earlier open question from the same asker", ErrInvalidTransition)
		}
		stopped, cancel := stopOne(&next, itemIndex, cmd.CommandRef, cmd.Origin)
		if cancel != nil {
			return s, nil, nil, fmt.Errorf("%w: a duplicate that is executing cannot be dismissed this way", ErrInvalidTransition)
		}
		events = append(events, stopped, newEvent(&next, EventQuestionDismissed, q.ItemID, cmd.CommandRef, cmd.Origin))
	}
	r := raiser{next: &next, ref: cmd.CommandRef, origin: cmd.Origin}
	r.raise(signalQuestionDismissed, q.ItemID, events[len(events)-1].Seq, "", q.ID)
	return next, append(events, r.evs...), nil, nil
}

// ownerFacing reports whether the question waits for the owner: asked of the owner directly or forwarded to them.
func (q Question) ownerFacing() bool { return q.ToPerson || !q.internal() }

// ownerFollowupDelivered reports whether the pending owner message reached this attempt of the representative.
func (s State) ownerFollowupDelivered(att Attempt, messageID string) bool {
	return slices.ContainsFunc(s.Signals, func(signal Signal) bool {
		return signal.Kind == SignalOwnerFollowup && signal.Detail == messageID &&
			signal.To == att.ParticipantID && signal.Seq <= att.Snapshot.InboxUpTo
	})
}

// dismissByOwnerWord carries out the owner's instruction to take questions down (D-187 item 5): the representative that
// received the owner's pending follow-up takes down the named open question to the owner, or all of them, whoever asked
// it. Each waiting assignment goes on without an answer and its asker is told; the owner's message settles into the first
// of them, so the asker reads the owner's own words.
func (s State) dismissByOwnerWord(cmd DismissQuestionInput) (State, []Event, []Outgoing, error) {
	att, ok := s.representativeAttempt(cmd.ExecutionRequestID)
	if !ok {
		return s, nil, nil, fmt.Errorf("%w: only the current representative carries out the owner's word on questions", ErrForbidden)
	}
	mi := s.messageIndex(cmd.OwnerMessageID)
	if mi < 0 || !s.Messages[mi].NeedsClarification || s.Messages[mi].AuthorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: the owner message is no longer waiting for routing", ErrInvalidTransition)
	}
	if !s.ownerFollowupDelivered(att, cmd.OwnerMessageID) {
		return s, nil, nil, fmt.Errorf("%w: the message was not delivered to this representative", ErrForbidden)
	}
	var targets []int
	for qi, q := range s.Questions {
		if (cmd.QuestionID == AllOwnerQuestions || q.ID == cmd.QuestionID) && q.ownerFacing() && s.questionWaiting(qi) {
			targets = append(targets, qi)
		}
	}
	if len(targets) == 0 {
		// The questions closed while the representative read the owner's word: nothing is left to take down, and the word itself
		// is carried out. It settles into the representative's own item, so it neither waits for routing nor comes back.
		if s.itemIndex(att.ItemID) < 0 {
			return s, nil, nil, fmt.Errorf("%w: no open question to the owner matches %q", ErrInvalidTransition, cmd.QuestionID)
		}
		next := s.clone()
		m := &next.Messages[mi]
		m.ItemID, m.NeedsClarification = att.ItemID, false
		return next, []Event{newEvent(&next, EventMessageClarified, att.ItemID, cmd.CommandRef, cmd.Origin)}, nil, nil
	}
	next := s.clone()
	first := s.Questions[targets[0]]
	m := &next.Messages[mi]
	m.ItemID, m.NeedsClarification = first.ItemID, false
	events := []Event{newEvent(&next, EventMessageClarified, first.ItemID, cmd.CommandRef, cmd.Origin)}
	r := raiser{next: &next, ref: cmd.CommandRef, origin: cmd.Origin}
	for _, qi := range targets {
		q := s.Questions[qi]
		ii := next.itemIndex(q.ItemID)
		var ev Event
		if x := next.Items[ii]; x.State == ItemWaiting && x.WaitReason == WaitQuestion {
			ev = endWait(&next, ii, EventQuestionDismissed, cmd.CommandRef, cmd.Origin)
			settleAskedAction(&next, q, "")
		} else {
			ev = newEvent(&next, EventQuestionDismissed, q.ItemID, cmd.CommandRef, cmd.Origin)
		}
		events = append(events, ev)
		r.raise(signalQuestionDismissed, q.ItemID, ev.Seq, "", q.ID)
	}
	return next, append(events, r.evs...), nil, nil
}

// leftFollowups returns the positions of the owner messages that the inbox item of the turn at position ai was shown and that are neither an
// answer nor an assignment yet. A message shown before the item began is not among them: an answer to it would come out of the blue.
func (s State) leftFollowups(ai int) []int {
	att, representative := s.Attempts[ai], s.Work.RepresentativeID
	ii := s.itemIndex(att.ItemID)
	if representative == "" || att.ParticipantID != representative || ii < 0 || s.Items[ii].kind() != ItemKindInbox || s.Stopped() {
		return nil
	}
	first := slices.IndexFunc(s.Attempts, func(a Attempt) bool { return a.ItemID == att.ItemID })
	floor := s.inboxBefore(representative, first)
	var left []int
	for _, g := range s.Signals {
		if g.Kind != SignalOwnerFollowup || g.To != representative || g.Seq <= floor || g.Seq > att.Snapshot.InboxUpTo {
			continue
		}
		if mi := s.messageIndex(g.Detail); mi >= 0 && s.Messages[mi].NeedsClarification {
			left = append(left, mi)
		}
	}
	return left
}

// takeLeftFollowups makes a root task of the representative out of every message leftFollowups names, when the turn at position ai ended. The
// result of an inbox item reaches nobody (K101) and no later turn is shown the message, so a question to the representative asked while another
// question is open, or the second of two messages of which one was routed, would stay without a word for good. The representative takes the task
// in its next turn as any other message of the owner.
func takeLeftFollowups(next *State, ai int, ref string, origin threadcore.Origin) []Event {
	left, representative := next.leftFollowups(ai), next.Work.RepresentativeID
	if len(left) == 0 {
		return nil
	}
	role, err := next.roleFor(representative, "", "")
	if err != nil {
		return nil // the representative can take no task now: the message waits for the owner, as before
	}
	var events []Event
	for _, mi := range left {
		id := next.derivedItemID(followupIDPrefix)
		events = append(events, openClarified(next, mi, id, representative, role, ref, origin)...)
		if p := next.Project; p != nil {
			// In a project the words are for its coordinator and are no new need: the turn answers them from the state of the project.
			p.Reviews = append(p.Reviews, ProjectReview{ItemID: id, Cause: "owner:status", Version: p.Version})
		}
	}
	return events
}

// followupInboxes returns the inbox items that were shown the follow-up of the owner the item came from (RouteOwnerMessage, takeLeftFollowups): a
// question one of them asked may be about that very message. It is empty for any other item.
func (s State) followupInboxes(it Item) map[string]bool {
	shown := map[string]bool{}
	if !isHumanRoot(it) {
		return shown
	}
	for _, g := range s.Signals {
		// Whoever takes the item over later was not given the follow-up and is shown nothing of that inbox.
		if g.Kind != SignalOwnerFollowup || g.Detail != it.SourceMessageID || g.To != it.AssigneeID {
			continue
		}
		for i, a := range s.Attempts {
			if ii := s.itemIndex(a.ItemID); a.ParticipantID == g.To && ii >= 0 && s.Items[ii].kind() == ItemKindInbox &&
				g.Seq > s.inboxBefore(g.To, i) && g.Seq <= a.Snapshot.InboxUpTo {
				shown[a.ItemID] = true
			}
		}
	}
	return shown
}

// followupShown reports whether the records addressed to the participant after the first sequence and up to the last hold a follow-up of the owner.
func (s State) followupShown(participantID string, after, upTo int64) bool {
	return slices.ContainsFunc(s.Signals, func(g Signal) bool {
		return g.Kind == SignalOwnerFollowup && g.To == participantID && g.Seq > after && g.Seq <= upTo
	})
}

// ownerFollowupPending reports whether an owner's follow-up still waits for the participant to route it.
func (s State) ownerFollowupPending(participantID string) bool {
	return slices.ContainsFunc(s.Signals, func(signal Signal) bool {
		if signal.Kind != SignalOwnerFollowup || signal.To != participantID {
			return false
		}
		i := s.messageIndex(signal.Detail)
		return i >= 0 && s.Messages[i].NeedsClarification
	})
}
