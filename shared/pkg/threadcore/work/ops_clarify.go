package work

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// Clarify settles a kept message that needs a clarification. Only the owner clarifies,
// and exactly one target is named. ReplyToQuestionID continues the item of that
// question as Answer does, and AddressedTo starts a new item under ItemID for that
// participant, assigned at once as acceptNew does. The message keeps its author, its
// addressing, its reply reference and its text, and keeps the sequence of the event
// that first recorded it. A refused clarification changes nothing. A message that needs
// no clarification is refused with ErrInvalidTransition, so a second clarification of the
// same message is refused.
func (s State) Clarify(cmd ClarifyInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.MessageID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: a clarification needs a message and an actor", ErrInvalid)
	}
	if cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: only the owner clarifies messages", ErrForbidden)
	}
	if err := s.refuseStopped("clarification"); err != nil {
		return s, nil, nil, err
	}
	if (cmd.ReplyToQuestionID == "") == (cmd.AddressedTo == "") {
		return s, nil, nil, fmt.Errorf("%w: a clarification names exactly one of a question and an addressee", ErrInvalid)
	}
	if err := s.refuseAmbient(cmd.AddressedTo, "a clarification"); err != nil {
		return s, nil, nil, err
	}
	mi := s.messageIndex(cmd.MessageID)
	if mi < 0 {
		return s, nil, nil, fmt.Errorf("%w: message %q", ErrNotFound, cmd.MessageID)
	}
	if !s.Messages[mi].NeedsClarification {
		return s, nil, nil, fmt.Errorf("%w: message %q does not need a clarification", ErrInvalidTransition, cmd.MessageID)
	}
	if cmd.ReplyToQuestionID != "" {
		return s.clarifyReply(mi, cmd)
	}
	return s.clarifyNew(mi, cmd)
}

// clarifyReply continues the item of the question that cmd names, the way Answer does.
func (s State) clarifyReply(mi int, cmd ClarifyInput) (State, []Event, []Outgoing, error) {
	if cmd.ItemID != "" {
		return s, nil, nil, fmt.Errorf("%w: a reply clarification takes the item of its question and no item id", ErrInvalid)
	}
	qi := s.questionIndex(cmd.ReplyToQuestionID)
	if qi < 0 {
		return s, nil, nil, fmt.Errorf("%w: question %q", ErrNotFound, cmd.ReplyToQuestionID)
	}
	q := s.Questions[qi]
	if q.internal() {
		return s, nil, nil, fmt.Errorf("%w: question %q is for participant %q, a clarification does not close it", ErrForbidden, q.ID, q.AddressedTo)
	}
	if err := s.refuseChoice(q, s.Messages[mi].AuthorID, s.Messages[mi].Text); err != nil {
		return s, nil, nil, err
	}
	if !s.questionWaiting(qi) {
		return s, nil, nil, fmt.Errorf("%w: the item of question %q does not wait for an answer", ErrInvalidTransition, q.ID)
	}
	next := s.clone()
	ev := newEvent(&next, EventMessageClarified, q.ItemID, cmd.CommandRef, cmd.Origin)
	evs := []Event{ev, answerQuestion(&next, qi, cmd.MessageID, cmd.CommandRef, cmd.Origin)}
	settleAskedAction(&next, q, s.Messages[mi].Text)
	next.Messages[mi].ItemID = q.ItemID
	next.Messages[mi].NeedsClarification = false
	return next, evs, nil, nil
}

// clarifyNew starts the item of the message for the participant that cmd names, under
// the item identifier that cmd gives, and assigns it at once.
func (s State) clarifyNew(mi int, cmd ClarifyInput) (State, []Event, []Outgoing, error) {
	if cmd.ItemID == "" {
		return s, nil, nil, fmt.Errorf("%w: a new item needs an id", ErrInvalid)
	}
	if s.itemIndex(cmd.ItemID) >= 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, cmd.ItemID)
	}
	if !s.isParticipant(cmd.AddressedTo) {
		return s, nil, nil, fmt.Errorf("%w: participant %q", ErrNotFound, cmd.AddressedTo)
	}
	role, err := s.roleFor(cmd.AddressedTo, cmd.Role, "")
	if err != nil {
		return s, nil, nil, err
	}
	next := s.clone()
	evs := openClarified(&next, mi, cmd.ItemID, cmd.AddressedTo, role, cmd.CommandRef, cmd.Origin)
	return next, evs, nil, nil
}

// openClarified settles the kept message at position mi into the new root task itemID and assigns it to the participant at once. The caller
// checked the participant, its role and that the id is free.
func openClarified(next *State, mi int, itemID, participantID, role, ref string, origin threadcore.Origin) []Event {
	msg := &next.Messages[mi]
	msg.ItemID, msg.NeedsClarification = itemID, false
	ev := newEvent(next, EventMessageClarified, itemID, ref, origin)
	next.Items = append(next.Items, Item{
		ID:              itemID,
		WorkID:          next.Work.ID,
		AuthorID:        msg.AuthorID,
		LeadID:          participantID,
		AddressedTo:     participantID,
		Goal:            msg.Text,
		SourceMessageID: msg.ID,
		State:           ItemAccepted,
		Revision:        1,
		AcceptedSeq:     ev.Seq,
	})
	return []Event{ev, assignTo(next, len(next.Items)-1, participantID, role, ref, origin)}
}
