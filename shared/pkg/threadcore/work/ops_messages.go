package work

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// Bounds of the messages between participants (K84). The package cannot import the wire contract, so a test outside
// the package asserts that each constant equals the wire one when the wire defines it.
const (
	// MaxMessagesPerTurn bounds the messages one turn sends.
	MaxMessagesPerTurn = 8
	// MaxMessageBytes bounds the text of one message.
	MaxMessageBytes = 8 << 10
)

// SendMessages sends one to MaxMessagesPerTurn messages from the participant of the current attempt to other participants
// of this work (K80). The attempt does not end and its item does not change, so a turn sends its messages and then
// does its action in one transition, under one receipt (K82); the caller applies SendMessages before the action,
// while the attempt is current. A message is a note, a request or an answer:
//
//   - a note is read at the next attempt of the recipient and wakes nobody (K103);
//   - a request opens the inbox item of the recipient when it has none, and creates no obligation; only AcceptRequest
//     does (K81);
//   - an answer answers an open internal question addressed to the sender, and returns the item that asked to ready.
//
// A recipient that is not a participant of the work, the sender itself and a condition are invalid; the ambient is
// never a recipient (ErrForbidden, CodeAmbientNotAddressable). A message already kept with the same content is skipped,
// so a repeated report creates no duplicate; the same identifier with other content is a conflict. A refused command
// changes nothing.
func (s State) SendMessages(cmd SendMessagesInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || len(cmd.Messages) == 0 {
		return s, nil, nil, fmt.Errorf("%w: messages need an attempt and at least one message", ErrInvalid)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "message"); err != nil {
		return s, nil, nil, err
	}
	if len(cmd.Messages) > MaxMessagesPerTurn {
		return s, nil, nil, fmt.Errorf("%w: a turn sends %d messages, more than %d", ErrInvalid, len(cmd.Messages), MaxMessagesPerTurn)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	att := s.Attempts[ai]
	sender := att.ParticipantID
	planned := map[string]string{}
	answered := map[string]bool{}
	var fresh []OutMessage
	for i, m := range cmd.Messages {
		if err := s.checkOutMessage(sender, m); err != nil {
			return s, nil, nil, err
		}
		for _, other := range cmd.Messages[:i] {
			if other.ID == m.ID {
				return s, nil, nil, fmt.Errorf("%w: message %q is listed twice", ErrConflict, m.ID)
			}
		}
		if pi := s.peerIndex(m.ID); pi >= 0 {
			if !samePeerMessage(s.PeerMessages[pi], sender, att.ItemID, m) {
				return s, nil, nil, fmt.Errorf("%w: message %q is kept with another content", ErrConflict, m.ID)
			}
			continue
		}
		if s.humanMessageUsed(m.ID) {
			return s, nil, nil, fmt.Errorf("%w: id %q is already the id of a message of a person", ErrConflict, m.ID)
		}
		switch m.Kind {
		case PeerRequest:
			if _, err := s.inboxPlan(m.To, m.InboxItemID, planned); err != nil {
				return s, nil, nil, err
			}
		case PeerAnswer:
			if answered[m.QuestionID] {
				return s, nil, nil, fmt.Errorf("%w: question %q is answered twice in one turn", ErrConflict, m.QuestionID)
			}
			if err := s.checkAnswer(sender, m); err != nil {
				return s, nil, nil, err
			}
			answered[m.QuestionID] = true
		}
		fresh = append(fresh, m)
	}
	if len(fresh) == 0 {
		return s, nil, nil, nil
	}
	next := s.clone()
	var evs []Event
	woken := 0
	for _, m := range fresh {
		ev := newEvent(&next, EventPeerMessageSent, att.ItemID, cmd.CommandRef, cmd.Origin)
		forAnswer := ""
		if m.Kind == PeerRequest && m.To == s.Work.RepresentativeID {
			// The request keeps the assignment it is about, so a check of it follows that assignment (IMPL-077 O2).
			forAnswer = s.requestAnswerOf(att.ItemID)
		}
		next.PeerMessages = append(next.PeerMessages, PeerMessage{
			ID: m.ID, From: sender, To: m.To, Kind: m.Kind, Text: m.Text,
			ItemID: att.ItemID, ReplyTo: m.ReplyTo, QuestionID: m.QuestionID, Seq: ev.Seq, ForAnswer: forAnswer,
		})
		evs = append(evs, ev)
		switch m.Kind {
		case PeerRequest:
			if next.openInbox(m.To) < 0 {
				evs = append(evs, openInboxFor(&next, m.To, sender, m.InboxItemID, cmd.CommandRef, cmd.Origin)...)
			}
		case PeerAnswer:
			qi := next.questionIndex(m.QuestionID)
			evs = append(evs, answerQuestion(&next, qi, m.ID, cmd.CommandRef, cmd.Origin))
		}
		if woken < MaxObligationWakes && next.answersStall(sender, m) {
			wake := wakeStalledWait(&next, m, cmd.CommandRef, cmd.Origin)
			woken += len(wake)
			evs = append(evs, wake...)
		}
	}
	return next, evs, nil, nil
}

// answersStall reports whether the message is the cooperator's answer to a stalled wait (IMPL-071, liveness): the cooperator
// sends it, and its ReplyTo is the id of the stalled signal the core raised for the wait a task of the addressee stands in now.
// Naming the signal is what makes the answer explicit: any other message of the cooperator, to the same participant and about
// anything, ends no wait.
func (s State) answersStall(sender string, m OutMessage) bool {
	if m.ReplyTo == "" || sender == "" || sender != s.cooperator() {
		return false
	}
	return s.stalledWaitNamed(m.To, m.ReplyTo) >= 0
}

// stalledWaitNamed returns the position of the task of the participant whose current wait the stalled signal signalID was
// raised for, or -1.
func (s State) stalledWaitNamed(participant, signalID string) int {
	for i, x := range s.Items {
		if x.AssigneeID != participant || x.State != ItemWaiting || x.WaitReason != WaitCondition {
			continue
		}
		if gi := s.stalledWait(i); gi >= 0 && s.Signals[gi].ID == signalID {
			return i
		}
	}
	return -1
}

// wakeStalledWait ends the one wait the cooperator's message answers ([State.answersStall]): the task becomes ready, and the
// participant reads the message on the turn that follows (the condition is true, or it will not become true and the task is to
// be handed in as it stands). Every other wait stays, whatever the cooperator writes: a wait for the owner's decision is not
// the cooperator's to end by a note about something else.
func wakeStalledWait(next *State, m OutMessage, ref string, origin threadcore.Origin) []Event {
	i := next.stalledWaitNamed(m.To, m.ReplyTo)
	if i < 0 {
		return nil
	}
	return []Event{endWait(next, i, EventWaitSatisfied, ref, origin)}
}

// checkOutMessage checks the fields of one message of a turn that depend on the sender and the participants only.
func (s State) checkOutMessage(sender string, m OutMessage) error {
	if m.ID == "" || m.To == "" || m.Text == "" {
		return fmt.Errorf("%w: a message needs an id, a recipient and a text", ErrInvalid)
	}
	if strings.HasPrefix(m.ID, OwnerProgressIDPrefix) || strings.HasPrefix(m.ID, UnderstandingIDPrefix) {
		return fmt.Errorf("%w: the message id has a reserved prefix", ErrInvalid)
	}
	if len(m.Text) > MaxMessageBytes {
		return fmt.Errorf("%w: a message is longer than %d bytes", ErrInvalid, MaxMessageBytes)
	}
	if quotedLen(m.Text) > maxRecordQuoted {
		// The layer shows a record whole, with its lines quoted; a record that could never fit is refused here.
		return fmt.Errorf("%w: a message takes %d bytes of the data layer, more than %d", ErrInvalid, quotedLen(m.Text), maxRecordQuoted)
	}
	switch m.Kind {
	case PeerNote, PeerRequest, PeerAnswer:
	case PeerCondition:
		return fmt.Errorf("%w: a condition is not a message of a turn", ErrInvalid)
	default:
		return fmt.Errorf("%w: unknown message kind %q", ErrInvalid, m.Kind)
	}
	if err := s.refuseAmbient(m.To, "a message"); err != nil {
		return err
	}
	if !s.isParticipant(m.To) {
		return fmt.Errorf("%w: recipient %q is not a participant of this work", ErrInvalid, m.To)
	}
	if err := s.refuseUnreadable(m.To, "a message"); err != nil {
		return err
	}
	if m.To == sender {
		return fmt.Errorf("%w: a message to the sender itself", ErrInvalid)
	}
	if m.Kind != PeerAnswer && m.QuestionID != "" {
		return fmt.Errorf("%w: only an answer names a question", ErrInvalid)
	}
	// A reply of the cooperator that names a signal (the answer to a stalled wait) is a plain message when the wait is gone:
	// the participant may have been woken and wait anew meanwhile, and that ordinary race must not refuse the whole turn.
	staleStall := sender != "" && sender == s.cooperator() && strings.HasPrefix(m.ReplyTo, signalIDPrefix)
	if m.ReplyTo != "" && s.peerIndex(m.ReplyTo) < 0 && !s.answersStall(sender, m) && !staleStall {
		return fmt.Errorf("%w: the message %q replies to is unknown", ErrInvalid, m.ReplyTo)
	}
	return nil
}

// checkAnswer checks an answer against its question: the question is internal, open and addressed to the sender, its
// asker is the recipient, and the item that asked waits for the answer. Another participant's answer is refused.
func (s State) checkAnswer(sender string, m OutMessage) error {
	qi := s.questionIndex(m.QuestionID)
	if m.QuestionID == "" || qi < 0 {
		return fmt.Errorf("%w: question %q", ErrNotFound, m.QuestionID)
	}
	q := s.Questions[qi]
	if !q.internal() || q.AddressedTo != sender {
		return fmt.Errorf("%w: question %q is not addressed to %q", ErrForbidden, q.ID, sender)
	}
	if m.To != q.AskedBy {
		return fmt.Errorf("%w: an answer to question %q goes to its asker %q", ErrInvalid, q.ID, q.AskedBy)
	}
	if q.AnswerMessageID != "" {
		return fmt.Errorf("%w: question %q is already answered", ErrInvalidTransition, q.ID)
	}
	if !s.questionWaiting(qi) {
		return fmt.Errorf("%w: the item of question %q does not wait for an answer", ErrInvalidTransition, q.ID)
	}
	return nil
}

// peerIndex returns the position of the peer message with the given id, or -1.
func (s State) peerIndex(id string) int {
	for i := range s.PeerMessages {
		if s.PeerMessages[i].ID == id {
			return i
		}
	}
	return -1
}

// samePeerMessage reports whether a kept message equals the message a turn of sender sends again from the item itemID.
// The item is part of the identity: the same text from another item is another message.
func samePeerMessage(kept PeerMessage, sender, itemID string, m OutMessage) bool {
	return kept.From == sender && kept.ItemID == itemID && kept.To == m.To && kept.Kind == m.Kind && kept.Text == m.Text &&
		kept.ReplyTo == m.ReplyTo && kept.QuestionID == m.QuestionID
}

// AnswerQuestion answers an internal question with the participant of the current attempt: the answer is kept as a
// message from that participant to the asker, and the item that asked becomes ready. Only the participant the
// question is addressed to answers; the answer of another participant is ErrForbidden. The attempt does not end.
// Repeating the same answer changes nothing.
func (s State) AnswerQuestion(cmd AnswerQuestionInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || cmd.QuestionID == "" || cmd.AnswerMessageID == "" || cmd.Text == "" {
		return s, nil, nil, fmt.Errorf("%w: an answer needs an attempt, a question, a message id and a text", ErrInvalid)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "answer"); err != nil {
		return s, nil, nil, err
	}
	qi := s.questionIndex(cmd.QuestionID)
	if qi < 0 {
		return s, nil, nil, fmt.Errorf("%w: question %q", ErrNotFound, cmd.QuestionID)
	}
	return s.SendMessages(SendMessagesInput{
		CommandRef: cmd.CommandRef, Origin: cmd.Origin, ExecutionRequestID: cmd.ExecutionRequestID,
		Messages: []OutMessage{{
			ID: cmd.AnswerMessageID, To: s.Questions[qi].AskedBy, Kind: PeerAnswer, Text: cmd.Text, QuestionID: cmd.QuestionID,
		}},
	})
}

// AcceptRequest makes the participant of the current attempt take a request addressed to it: it creates the
// obligation, a task for that participant with the request as its goal, the item that sent the request as its
// parent and the request in RequestMessageID (K81). The delivery of a request, and its provision to the model, create
// no obligation. The obligation is not a dependency of the item that asked; that item waits for it explicitly with
// WaitFor (K108). The ambient accepts nothing (K99). The attempt does not end. Repeating the same acceptance changes
// nothing; accepting a request twice under another item id is refused.
func (s State) AcceptRequest(cmd AcceptRequestInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || cmd.RequestMessageID == "" || cmd.ItemID == "" {
		return s, nil, nil, fmt.Errorf("%w: an acceptance needs an attempt, a request and an item id", ErrInvalid)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "acceptance of a request"); err != nil {
		return s, nil, nil, err
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	actor := s.Attempts[ai].ParticipantID
	if err := s.refuseAmbient(actor, "the acceptance of a request by the participant"); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseUnreadable(actor, "the acceptance of a request"); err != nil {
		return s, nil, nil, err
	}
	mi := s.peerIndex(cmd.RequestMessageID)
	if mi < 0 {
		return s, nil, nil, fmt.Errorf("%w: request %q", ErrNotFound, cmd.RequestMessageID)
	}
	req := s.PeerMessages[mi]
	if req.Kind != PeerRequest {
		return s, nil, nil, fmt.Errorf("%w: message %q is a %s, not a request", ErrInvalid, req.ID, req.Kind)
	}
	if req.To != actor {
		return s, nil, nil, fmt.Errorf("%w: request %q is addressed to %q", ErrForbidden, req.ID, req.To)
	}
	for _, it := range s.Items {
		if it.RequestMessageID != req.ID {
			continue
		}
		if it.ID == cmd.ItemID && it.AssigneeID == actor {
			return s, nil, nil, nil
		}
		return s, nil, nil, fmt.Errorf("%w: request %q is already accepted as item %q", ErrInvalidTransition, req.ID, it.ID)
	}
	if s.itemIndex(cmd.ItemID) >= 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, cmd.ItemID)
	}
	role, err := s.roleFor(actor, "", "")
	if err != nil {
		return s, nil, nil, err
	}
	lead, parent, source := actor, "", ""
	if pi := s.itemIndex(req.ItemID); pi >= 0 {
		lead, parent, source = s.Items[pi].LeadID, s.Items[pi].ID, s.Items[pi].SourceMessageID
	}
	next := s.clone()
	ev := newEvent(&next, EventRequestAccepted, cmd.ItemID, cmd.CommandRef, cmd.Origin)
	next.Items = append(next.Items, Item{
		ID:               cmd.ItemID,
		WorkID:           s.Work.ID,
		AuthorID:         req.From,
		LeadID:           lead,
		AddressedTo:      actor,
		ParentID:         parent,
		Goal:             req.Text,
		SourceMessageID:  source,
		RequestMessageID: req.ID,
		State:            ItemAccepted,
		Revision:         1,
		AcceptedSeq:      ev.Seq,
	})
	assigned := assignTo(&next, len(next.Items)-1, actor, role, cmd.CommandRef, cmd.Origin)
	return next, []Event{ev, assigned}, nil, nil
}

// Bounds of the conditions (W06). MaxConditionsPerRoot keeps the section of standing conditions of the data layer
// within its share of the bound of the layer, so a condition never has to be cut from the layer to make room (K86).
const (
	// MaxConditionsPerRoot bounds the conditions bound to one root assignment.
	MaxConditionsPerRoot = 6
	// MaxInterpretationBytes bounds the interpretation of a condition; with its lines quoted it is bound again by
	// maxConditionNoteQuoted. The message a condition cites is bound by maxConditionOriginalQuoted. The bounds are on the
	// record and not on the display, so the layer shows a condition whole (K86).
	MaxInterpretationBytes = maxConditionNoteQuoted
)

// RecordCondition records a standing condition of a root assignment: the accepted message of a person MessageID, kept
// by its id, with the interpretation of the recorder, which is shown apart from the original and never replaces it
// (W06, AFD 08:83). Only the owner and the representative record a condition; the cooperator, the ambient and any other
// participant are refused (ErrForbidden), so a message of a colleague is never a condition.
//
// The condition is bound to a root assignment, an item a message of a person created. It cites a message that the work
// accepted and that is not waiting for a clarification, and it applies only to the roots whose own message has the same
// author (INV-02): the condition of one person does not change the assignment of another. A closed root takes none.
// Recording the same condition again changes nothing; the same identifier with other content is a conflict. It wakes
// nobody (K103): the attempts below the root read it at their next turn, and a result that arrives before that is marked
// stale_conditions (RecordResult). A work whose Core did not announce the protocol (Work.Coop) records none, whoever
// sends the command. A refused command changes nothing.
func (s State) RecordCondition(cmd RecordConditionInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !s.Work.Coop {
		return s, nil, nil, coded(ErrForbidden, CodeCoopUnavailable, "work %q did not announce the cooperation protocol, so it records no condition", s.Work.ID)
	}
	if cmd.ExecutionRequestID != "" {
		if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "condition"); err != nil {
			return s, nil, nil, err
		}
	}
	if cmd.ConditionID == "" || cmd.RootItemID == "" || cmd.MessageID == "" {
		return s, nil, nil, fmt.Errorf("%w: a condition needs an id, a root assignment and a message of a person", ErrInvalid)
	}
	if len(cmd.Interpretation) > MaxInterpretationBytes || quotedLen(cmd.Interpretation) > maxConditionNoteQuoted {
		return s, nil, nil, fmt.Errorf("%w: an interpretation takes more than %d bytes of the data layer", ErrInvalid, maxConditionNoteQuoted)
	}
	if !utf8.ValidString(cmd.Interpretation) || strings.ContainsRune(cmd.Interpretation, 0) {
		// Core refuses a payload with a NUL or invalid UTF-8 as a whole, which would hold back the projection of the work.
		return s, nil, nil, fmt.Errorf("%w: an interpretation is not text", ErrInvalid)
	}
	actor, err := s.conditionActor(cmd)
	if err != nil {
		return s, nil, nil, err
	}
	ri := s.itemIndex(cmd.RootItemID)
	if ri < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.RootItemID)
	}
	mi := s.messageIndex(cmd.MessageID)
	if mi < 0 {
		return s, nil, nil, fmt.Errorf("%w: message %q", ErrNotFound, cmd.MessageID)
	}
	if ci := s.conditionIndex(cmd.ConditionID); ci >= 0 {
		kept := s.Conditions[ci]
		if kept.RootItemID == cmd.RootItemID && kept.MessageID == cmd.MessageID && kept.Interpretation == cmd.Interpretation &&
			kept.AuthorID == actor && kept.ExecutionRequestID == cmd.ExecutionRequestID {
			return s, nil, nil, nil
		}
		return s, nil, nil, fmt.Errorf("%w: condition %q is kept with another content", ErrConflict, cmd.ConditionID)
	}
	if s.messageUsed(cmd.ConditionID) {
		return s, nil, nil, fmt.Errorf("%w: id %q is already the id of a message", ErrConflict, cmd.ConditionID)
	}
	root, msg := s.Items[ri], s.Messages[mi]
	if !isHumanRoot(root) {
		return s, nil, nil, fmt.Errorf("%w: item %q is not a root assignment of a person", ErrInvalid, root.ID)
	}
	if msg.NeedsClarification || msg.AuthorID == "" {
		return s, nil, nil, fmt.Errorf("%w: message %q is not accepted yet", ErrInvalidTransition, msg.ID)
	}
	if quotedLen(msg.Text) > maxConditionOriginalQuoted {
		return s, nil, nil, fmt.Errorf("%w: message %q takes %d bytes of the data layer, more than the %d a condition keeps of its original", ErrInvalid, msg.ID, quotedLen(msg.Text), maxConditionOriginalQuoted)
	}
	rootMsg := s.messageIndex(root.SourceMessageID)
	if rootMsg < 0 {
		return s, nil, nil, fmt.Errorf("%w: the message of root %q is unknown", ErrInvalid, root.ID)
	}
	if s.Messages[rootMsg].AuthorID != msg.AuthorID {
		return s, nil, nil, fmt.Errorf("%w: a condition of %q does not apply to the assignment of %q", ErrForbidden, msg.AuthorID, s.Messages[rootMsg].AuthorID)
	}
	switch root.State {
	case ItemDone, ItemStopped, ItemFailed, ItemStopping:
		return s, nil, nil, fmt.Errorf("%w: root %q is %s and takes no condition", ErrInvalidTransition, root.ID, root.State)
	}
	n := 0
	for _, c := range s.Conditions {
		if c.RootItemID == root.ID {
			n++
		}
	}
	if n >= MaxConditionsPerRoot {
		return s, nil, nil, coded(ErrInvalidTransition, CodeCoopLimit, "root %q already holds %d conditions", root.ID, n)
	}
	next := s.clone()
	ev := newEvent(&next, EventConditionRecorded, root.ID, cmd.CommandRef, cmd.Origin)
	next.Conditions = append(next.Conditions, Condition{
		ID: cmd.ConditionID, RootItemID: root.ID, MessageID: msg.ID, Interpretation: cmd.Interpretation, AuthorID: actor, Seq: ev.Seq,
		ExecutionRequestID: cmd.ExecutionRequestID,
	})
	return next, []Event{ev}, nil, nil
}

// conditionActor resolves who records the condition and checks that they may: the owner, or the representative when it is
// a member of the team. An agent action names an attempt, which must be current, and its participant is the recorder.
func (s State) conditionActor(cmd RecordConditionInput) (string, error) {
	actor := cmd.ActorID
	if cmd.ExecutionRequestID != "" {
		ai := s.attemptIndex(cmd.ExecutionRequestID)
		if ai < 0 {
			return "", fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
		}
		if s.disposition(ai) != threadcore.DispositionJudge {
			return "", fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
		}
		holder := s.Attempts[ai].ParticipantID
		if actor != "" && actor != holder {
			return "", fmt.Errorf("%w: %q records a condition from the attempt of %q", ErrForbidden, actor, holder)
		}
		actor = holder
	}
	if actor == "" {
		return "", fmt.Errorf("%w: a condition needs the one who records it", ErrInvalid)
	}
	if actor == s.Work.OwnerID {
		return actor, nil
	}
	if p, ok := s.participant(actor); ok && actor == s.Work.RepresentativeID && p.kind() == ParticipantMember {
		return actor, nil
	}
	return "", fmt.Errorf("%w: %q is neither the owner nor the representative and records no condition", ErrForbidden, actor)
}
