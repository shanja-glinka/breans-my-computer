package work

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// RegisterWork registers the configuration in cmd on the zero State, which is a
// work nobody has registered yet. Registering the same configuration again changes
// nothing and returns the State as it is; registering another configuration under
// the same identifier is a conflict.
func (s State) RegisterWork(cmd RegisterWorkInput) (State, []Event, []Outgoing, error) {
	if err := checkCommand(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if err := validateWork(cmd.Work); err != nil {
		return s, nil, nil, err
	}
	if s.registered() {
		if s.Work.ID != cmd.Work.ID {
			return s, nil, nil, fmt.Errorf("%w: the state belongs to work %q", ErrConflict, s.Work.ID)
		}
		if sameRegistrationReplay(s.Work, cmd.Work) {
			return s, nil, nil, nil
		}
		return s, nil, nil, fmt.Errorf("%w: work %q is registered with another configuration", ErrConflict, s.Work.ID)
	}
	next := s.clone()
	if next.NextSeq < 1 {
		next.NextSeq = 1
	}
	next.Work = cloneWork(cmd.Work)
	for i := range next.Work.Participants {
		next.Work.Participants[i].InboxCursor = 0 // a registration starts every cursor at zero
	}
	ev := newEvent(&next, EventWorkRegistered, "", cmd.CommandRef, cmd.Origin)
	return next, []Event{ev}, nil, nil
}

// Item returns a copy of the item with the given identifier and reports whether it
// exists. Changing the copy does not change the State.
func (s State) Item(id string) (Item, bool) {
	i := s.itemIndex(id)
	if i < 0 {
		return Item{}, false
	}
	return cloneItem(s.Items[i]), true
}

// AcceptMessage accepts one human message and keeps it in Messages with its author,
// its addressing and its text. A message that names no participant goes to the
// representative, and a message that names one goes to that participant at once as a
// new item that is ready in the same transition. A message that answers an open
// question continues the item that asked it and creates no item. A reply whose link
// does not resolve to one open question of a waiting item, and a message that names an
// unknown participant, are kept with NeedsClarification and create nothing. A repeated
// message identifier is a conflict.
func (s State) AcceptMessage(cmd AcceptMessageInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.MessageID == "" || cmd.AuthorID == "" {
		return s, nil, nil, fmt.Errorf("%w: a message needs an id and an author", ErrInvalid)
	}
	if err := s.refuseStopped("message"); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseAmbient(cmd.AddressedTo, "a message of a person"); err != nil {
		return s, nil, nil, err
	}
	if s.messageUsed(cmd.MessageID) {
		return s, nil, nil, fmt.Errorf("%w: message %q is already accepted", ErrConflict, cmd.MessageID)
	}
	if err := s.checkFileFacts(cmd.Files); err != nil {
		return s, nil, nil, err
	}
	if err := s.checkReplyInput(cmd); err != nil {
		return s, nil, nil, err
	}
	if cmd.Reply != nil {
		reply := *cmd.Reply
		reply.ResultRootID = ""
		if cmd.ReplyToQuestionID == "" && reply.Entries[0].State == ReplyLive {
			reply.ResultRootID = s.publishedResultRoot(cmd.ReplyResultTextID)
		}
		cmd.Reply = &reply
	}
	if cmd.ReplyToQuestionID != "" {
		return s.acceptReply(cmd)
	}
	if in, ok := s.projectInput(cmd); ok {
		return s.acceptProject(cmd, in)
	}
	if s.shouldCoordinateOwnerFollowup(cmd) {
		return s.keepOwnerFollowup(cmd)
	}
	return s.acceptNew(cmd)
}

// acceptReply continues the item of the question named by cmd.ReplyToQuestionID, or
// keeps the message as unclear when the link does not resolve to one open question.
// The owner answers any question for the person. Any other author (a person the owner
// allowed to assign work, D-114) answers only a question asked on an assignment of its
// own: the root of the asking item is a task that a message of that author created
// (questionOfAuthor). A linked reply to the question of anyone else's assignment is
// refused and changes nothing.
func (s State) acceptReply(cmd AcceptMessageInput) (State, []Event, []Outgoing, error) {
	qi, ok := s.linkedQuestion(cmd.ReplyToQuestionID, cmd.AddressedTo)
	if !ok {
		return s.keepUnclear(cmd)
	}
	q := s.Questions[qi]
	if err := s.refuseSheetAnswer(q, cmd.AuthorID); err != nil {
		return s, nil, nil, err
	}
	if cmd.AuthorID != s.Work.OwnerID && !s.questionOfAuthor(q, cmd.AuthorID) {
		return s, nil, nil, fmt.Errorf("%w: %q answers only the questions of its own assignments, not question %q", ErrForbidden, cmd.AuthorID, q.ID)
	}
	if err := s.refuseChoice(q, cmd.AuthorID, cmd.Text); err != nil {
		return s, nil, nil, err
	}
	next := s.clone()
	ev := newEvent(&next, EventMessageAccepted, q.ItemID, cmd.CommandRef, cmd.Origin)
	evs := []Event{ev, answerQuestion(&next, qi, cmd.MessageID, cmd.CommandRef, cmd.Origin)}
	settleAskedAction(&next, q, cmd.Text)
	next.Messages = append(next.Messages, Message{
		ID:                cmd.MessageID,
		AuthorID:          cmd.AuthorID,
		Text:              cmd.Text,
		AddressedTo:       q.AskedBy,
		ReplyToQuestionID: q.ID,
		ItemID:            q.ItemID,
		Seq:               ev.Seq,
		Reply:             cmd.Reply,
	})
	withFiles(&next, cmd.MessageID, cmd.Files)
	withReplyFiles(&next, cmd.MessageID, quotedID(cmd.Reply), cmd.ReplyFiles)
	return next, evs, nil, nil
}

// refuseSheetAnswer is the judgement of the work on who may answer a question that opened a window (D-183, spec 09 §4.3 item 4): the owner of
// the work alone, whatever the way the answer comes (the window, the owner's own words through a command, or a reply in the conversation
// of the work that a person the owner allowed to assign work wrote). It is the one place that decides it, because every way of answering
// ends in a transition of the core; the scenarios before it only choose what to show. Any other author is [ErrForbidden] and nothing changes.
func (s State) refuseSheetAnswer(q Question, authorID string) error {
	if q.Sheet != "" && authorID != s.Work.OwnerID {
		return fmt.Errorf("%w: %q does not answer the window of question %q, only the owner of the work does", ErrForbidden, authorID, q.ID)
	}
	return nil
}

// linkedQuestion returns the position of the open question that questionID names when
// the item of that question waits for an answer and, if addressed is named, that
// participant is the asker of the question.
func (s State) linkedQuestion(questionID, addressed string) (int, bool) {
	qi := s.questionIndex(questionID)
	if qi < 0 || s.Questions[qi].AnswerMessageID != "" {
		return -1, false
	}
	q := s.Questions[qi]
	if q.internal() {
		// A person answers a question for the person; an internal one is closed by its addressee only (AnswerQuestion).
		return -1, false
	}
	if addressed != "" && addressed != q.AskedBy {
		return -1, false
	}
	if !s.questionWaiting(qi) {
		return -1, false
	}
	return qi, true
}

// questionOfAuthor reports whether the question was asked on an assignment of authorID: the root of its item, following
// ParentID and ReviewOf upward (assignmentRoot), is a task that a message of that author created (isHumanRoot). A
// question whose item is missing, or whose root is not such a task, belongs to nobody but the owner.
func (s State) questionOfAuthor(q Question, authorID string) bool {
	ii := s.itemIndex(q.ItemID)
	if authorID == "" || ii < 0 {
		return false
	}
	root := s.Items[s.assignmentRoot(ii)]
	return isHumanRoot(root) && root.AuthorID == authorID
}

// keepUnclear keeps a message whose reply link or addressee does not resolve. The
// message has no item and is marked NeedsClarification; it journals
// message_needs_clarification, answers no question and creates no item.
func (s State) keepUnclear(cmd AcceptMessageInput) (State, []Event, []Outgoing, error) {
	next := s.clone()
	ev := newEvent(&next, EventMessageNeedsClarification, "", cmd.CommandRef, cmd.Origin)
	next.Messages = append(next.Messages, Message{
		ID:                 cmd.MessageID,
		AuthorID:           cmd.AuthorID,
		Text:               cmd.Text,
		AddressedTo:        cmd.AddressedTo,
		ReplyToQuestionID:  cmd.ReplyToQuestionID,
		Seq:                ev.Seq,
		NeedsClarification: true,
		Reply:              cmd.Reply,
	})
	withFiles(&next, cmd.MessageID, cmd.Files)
	withReplyFiles(&next, cmd.MessageID, quotedID(cmd.Reply), cmd.ReplyFiles)
	return next, []Event{ev}, nil, nil
}

// goalOfMessage is the goal of the item a message creates: its text, and for a message of files alone, which has none, a line that
// says so, so the goal of an item is never empty.
func goalOfMessage(cmd AcceptMessageInput) string {
	if cmd.Text == "" && len(cmd.Files) > 0 {
		return "(the message has no text; it carries the files listed below)"
	}
	return cmd.Text
}

// acceptNew creates the item for a message that names a participant or falls to the
// representative, and assigns it to that participant at once, so the item is ready
// in the same transition.
func (s State) acceptNew(cmd AcceptMessageInput) (State, []Event, []Outgoing, error) {
	addressee := cmd.AddressedTo
	if addressee == "" {
		addressee = s.Work.RepresentativeID
	}
	if !s.isParticipant(addressee) {
		return s.keepUnclear(cmd)
	}
	if cmd.ItemID == "" {
		return s, nil, nil, fmt.Errorf("%w: a new item needs an id", ErrInvalid)
	}
	if s.itemIndex(cmd.ItemID) >= 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, cmd.ItemID)
	}
	role, err := s.roleFor(addressee, cmd.Role, "")
	if err != nil {
		return s, nil, nil, err
	}
	next := s.clone()
	ev := newEvent(&next, EventMessageAccepted, cmd.ItemID, cmd.CommandRef, cmd.Origin)
	next.Items = append(next.Items, Item{
		ID:              cmd.ItemID,
		WorkID:          s.Work.ID,
		AuthorID:        cmd.AuthorID,
		LeadID:          addressee,
		AddressedTo:     addressee,
		Goal:            goalOfMessage(cmd),
		SourceMessageID: cmd.MessageID,
		State:           ItemAccepted,
		Revision:        1,
		AcceptedSeq:     ev.Seq,
	})
	next.Messages = append(next.Messages, Message{
		ID:          cmd.MessageID,
		AuthorID:    cmd.AuthorID,
		Text:        cmd.Text,
		AddressedTo: addressee,
		ItemID:      cmd.ItemID,
		Seq:         ev.Seq,
		Reply:       cmd.Reply,
	})
	withFiles(&next, cmd.MessageID, cmd.Files)
	withReplyFiles(&next, cmd.MessageID, quotedID(cmd.Reply), cmd.ReplyFiles)
	assigned := assignTo(&next, len(next.Items)-1, addressee, role, cmd.CommandRef, cmd.Origin)
	return next, []Event{ev, assigned}, nil, nil
}

// AskGoesToLead reports whether an owner-directed question from this attempt goes through the representative.
func (s State) AskGoesToLead(executionRequestID, addressedTo string) bool {
	lead := s.Work.RepresentativeID
	if lead == "" || s.Work.LocalOnly || addressedTo != "" && addressedTo != s.Work.OwnerID && addressedTo != lead {
		return false
	}
	if p, ok := s.participant(lead); !ok || !p.reads() {
		return false
	}
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 || s.Attempts[ai].ParticipantID == lead || s.disposition(ai) != threadcore.DispositionJudge {
		return false
	}
	it, ok := s.Item(s.Attempts[ai].ItemID)
	if !ok {
		return false
	}
	if isHumanRoot(it) {
		if mi := s.messageIndex(it.SourceMessageID); mi >= 0 && s.Messages[mi].AddressedTo == s.Attempts[ai].ParticipantID {
			return false
		}
	}
	return true
}

// Ask records a question that the executor of the current attempt asks. The attempt
// ends as suspended and the item waits for an answer; a stale attempt is refused.
//
// AddressedTo names the question's recipient. A question for the owner may go through the representative.
// Any other id must be a participant of this work other than the asker (ErrInvalid otherwise) and never the
// ambient (ErrForbidden, CodeAmbientNotAddressable): the question is internal, no person sees it by itself (K80,
// K85), and it opens the inbox item of the addressee when it has none (InboxItemID, see NeedsInbox) so the
// addressee is woken for it (K103).
func (s State) Ask(cmd AskInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || cmd.QuestionID == "" || cmd.Text == "" {
		return s, nil, nil, fmt.Errorf("%w: a question needs an attempt, an id and a text", ErrInvalid)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "question"); err != nil {
		return s, nil, nil, err
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.Attempts[ai].Snapshot.Schema && len(cmd.Text) > MaxTextBytes {
		return s, nil, nil, fmt.Errorf("%w: a question is longer than %d bytes", ErrInvalid, MaxTextBytes)
	}
	// A question addressed to the owner of the work is a question to the person, as one with no addressee is: the owner is no
	// participant, and a participant that names them means exactly that (found on the live stand on 11 November 2026: the
	// representative's question to the owner was refused as "not a participant", and the owner never heard of a review that
	// did not converge).
	if cmd.AddressedTo == s.Work.OwnerID {
		cmd.AddressedTo = ""
	}
	if !cmd.ViaCoordinator && s.AskGoesToLead(cmd.ExecutionRequestID, cmd.AddressedTo) {
		cmd.ViaCoordinator, cmd.AddressedTo = true, ""
		if cmd.InboxItemID == "" {
			cmd.InboxItemID = s.derivedItemID(inboxIDPrefix)
		}
	}
	if cmd.ViaCoordinator {
		if cmd.AddressedTo != "" || s.Work.RepresentativeID == "" || s.Work.RepresentativeID == s.Attempts[ai].ParticipantID {
			return s, nil, nil, fmt.Errorf("%w: forwarding requires a different representative and a question for the owner", ErrInvalid)
		}
		cmd.AddressedTo = s.Work.RepresentativeID
	}
	internal := cmd.ViaCoordinator || cmd.AddressedTo != "" && cmd.AddressedTo != s.Work.RepresentativeID
	if internal {
		if err := s.refuseAmbient(cmd.AddressedTo, "a question"); err != nil {
			return s, nil, nil, err
		}
		if !s.isParticipant(cmd.AddressedTo) {
			return s, nil, nil, fmt.Errorf("%w: %q is not a participant of this work", ErrInvalid, cmd.AddressedTo)
		}
		if err := s.refuseUnreadable(cmd.AddressedTo, "a question"); err != nil {
			return s, nil, nil, err
		}
		if quotedLen(cmd.Text) > maxRecordQuoted {
			return s, nil, nil, fmt.Errorf("%w: a question to a participant takes %d bytes of the data layer, more than %d", ErrInvalid, quotedLen(cmd.Text), maxRecordQuoted)
		}
		if cmd.AddressedTo == s.Attempts[ai].ParticipantID {
			return s, nil, nil, fmt.Errorf("%w: a participant does not ask itself", ErrInvalid)
		}
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	if err := s.fromCoordination(ai, "question"); err != nil {
		return s, nil, nil, err
	}
	if err := checkOptions(cmd.Options, internal && !cmd.ViaCoordinator); err != nil {
		return s, nil, nil, err
	}
	if err := checkSheet(cmd.Sheet, internal && !cmd.ViaCoordinator, len(cmd.Options) > 0); err != nil {
		return s, nil, nil, err
	}
	if cmd.NowMs < 0 {
		return s, nil, nil, fmt.Errorf("%w: the time of a question cannot be negative", ErrInvalid)
	}
	if s.questionIndex(cmd.QuestionID) >= 0 {
		return s, nil, nil, fmt.Errorf("%w: question %q exists", ErrConflict, cmd.QuestionID)
	}
	opens := false
	if internal {
		var err error
		if opens, err = s.inboxPlan(cmd.AddressedTo, cmd.InboxItemID, map[string]string{}); err != nil {
			return s, nil, nil, err
		}
	}
	next := s.clone()
	att := &next.Attempts[ai]
	att.Outcome = OutcomeSuspended
	advanceCursor(&next, ai)
	var evs []Event // in the order of their numbers: the journal takes no other
	questionItem := att.ItemID
	if !internal {
		// A question to the person asked while the participant reads its inbox belongs to the owner's assignment it is about
		// (D-187 item 5): that assignment waits for the answer and the answer continues it, with its authority, instead of an
		// inbox turn that may neither act on the assignment nor report to the owner. The inbox item settles as a submitted one.
		if ii := next.itemIndex(att.ItemID); next.Items[ii].kind() == ItemKindInbox {
			left := next.leftFollowups(ai)
			if len(left) > 1 {
				// The question is about one of the messages of the owner at most, and none of them waits for the answer to another: each becomes
				// a task of its own, and the question goes with the newest one.
				evs = takeLeftFollowups(&next, ai, cmd.CommandRef, cmd.Origin)
			}
			// A question about the one message the turn was shown stays with the inbox: the answer brings the item its next turn, which can
			// still make the message an answer or an assignment, and what that turn leaves is taken with the answer in sight (personAnswersFor).
			if oi, ok := next.ownerTaskAwaitingAsker(att.ParticipantID); ok && len(left) != 1 {
				evs = append(evs, settleSubmitted(&next, ii, cmd.CommandRef, cmd.Origin)...)
				questionItem = next.Items[oi].ID
			}
		}
	}
	it := &next.Items[next.itemIndex(questionItem)]
	it.State = ItemWaiting
	it.WaitReason = WaitQuestion
	it.WaitDetail = "" // the hold of a running attempt ends with it
	it.Revision++
	itemID, asker := it.ID, att.ParticipantID
	ev := newEvent(&next, EventQuestionAsked, itemID, cmd.CommandRef, cmd.Origin)
	// Seq places a question against the inbox cursor of its addressee, and AskedAtMs against the answer window (S4), so
	// only an internal question has them: the encoding of a question for the person is what it was before cooperation (M1).
	var seq, askedAt int64
	if internal {
		seq, askedAt = ev.Seq, cmd.NowMs
	}
	next.Questions = append(next.Questions, Question{
		ID:          cmd.QuestionID,
		ItemID:      itemID,
		AskedBy:     asker,
		Text:        cmd.Text,
		AddressedTo: cmd.AddressedTo,
		ToPerson:    cmd.AddressedTo != "" && !internal,
		Seq:         seq,
		AskedAtMs:   askedAt,
		Options:     slices.Clone(cmd.Options),
		Sheet:       cmd.Sheet,
	})
	next.bindActionClarification(&next.Questions[len(next.Questions)-1])
	evs = append(evs, ev)
	if opens {
		evs = append(evs, openInboxFor(&next, cmd.AddressedTo, asker, cmd.InboxItemID, cmd.CommandRef, cmd.Origin)...)
	}
	if internal {
		evs = append(evs, takeLeftFollowups(&next, ai, cmd.CommandRef, cmd.Origin)...) // the owner does not wait for the answer of a colleague
	}
	evs = append(evs, openForOwner(&next, cmd.CommandRef, cmd.Origin)...)
	return next, evs, nil, nil
}

// ownerTaskAwaitingAsker returns the owner's assignment a question of the participant from its inbox is about: the latest
// open root task of the owner assigned to the participant that no attempt is working on now. There is none when the
// participant serves no such task, and the question then stays with the inbox.
func (s State) ownerTaskAwaitingAsker(participantID string) (int, bool) {
	best := -1
	for i, it := range s.Items {
		if it.ParentID != "" || it.kind() != ItemKindTask || it.SourceMessageID == "" || it.AssigneeID != participantID {
			continue
		}
		switch it.State {
		case ItemReady, ItemAccepted, ItemSubmitted:
		default:
			continue
		}
		if s.itemHasLiveAttempt(it.ID) || !s.ownerSourced(it) {
			continue
		}
		if best < 0 || it.AcceptedSeq > s.Items[best].AcceptedSeq {
			best = i
		}
	}
	return best, best >= 0
}

// ownerSourced reports whether the item rests on a message the owner wrote.
func (s State) ownerSourced(it Item) bool {
	mi := s.messageIndex(it.SourceMessageID)
	return mi >= 0 && s.Messages[mi].AuthorID == s.Work.OwnerID
}

// itemHasLiveAttempt reports whether an attempt of the item has not ended yet.
func (s State) itemHasLiveAttempt(itemID string) bool {
	return slices.ContainsFunc(s.Attempts, func(a Attempt) bool { return a.ItemID == itemID && a.Outcome == "" })
}

// Answer links an answer message to the open question it answers and returns the
// item that asked to ready. The answer is kept as a message with its author and its
// text, addressed to the asker of the question. Repeating the same answer changes nothing.
func (s State) Answer(cmd AnswerInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.QuestionID == "" || cmd.AnswerMessageID == "" || cmd.AuthorID == "" {
		return s, nil, nil, fmt.Errorf("%w: an answer needs a question, a message and an author", ErrInvalid)
	}
	qi := s.questionIndex(cmd.QuestionID)
	if qi < 0 {
		return s, nil, nil, fmt.Errorf("%w: question %q", ErrNotFound, cmd.QuestionID)
	}
	q := s.Questions[qi]
	if q.internal() {
		return s, nil, nil, fmt.Errorf("%w: question %q is for participant %q, a human answer does not close it", ErrForbidden, q.ID, q.AddressedTo)
	}
	if err := s.refuseSheetAnswer(q, cmd.AuthorID); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseChoice(q, cmd.AuthorID, cmd.Text); err != nil {
		return s, nil, nil, err
	}
	if cmd.SourceSheetID != "" && (cmd.SourceSheetID != q.ID || q.Sheet == "" || cmd.AuthorID != s.Work.OwnerID || cmd.Origin != threadcore.OriginHuman) {
		return s, nil, nil, fmt.Errorf("%w: the answer does not match the owner's form for question %q", ErrInvalid, q.ID)
	}
	if q.AnswerMessageID == cmd.AnswerMessageID {
		if i := s.messageIndex(cmd.AnswerMessageID); i < 0 && cmd.SourceSheetID != "" || i >= 0 && s.Messages[i].SourceSheetID != cmd.SourceSheetID {
			return s, nil, nil, fmt.Errorf("%w: answer %q has different form provenance", ErrConflict, cmd.AnswerMessageID)
		}
		return s, nil, nil, nil
	}
	if q.AnswerMessageID != "" {
		return s, nil, nil, fmt.Errorf("%w: question %q is already answered", ErrInvalidTransition, q.ID)
	}
	if q.Sheet != "" {
		// The owner stopped the whole work: the portions of the stop have not reached every item yet, so the item of the window may still
		// look as if it waited. A stopped work takes no answer to a window, the window is closed (D-131 item 5).
		if err := s.refuseStopped("answer to a window"); err != nil {
			return s, nil, nil, err
		}
	}
	if s.messageUsed(cmd.AnswerMessageID) {
		return s, nil, nil, fmt.Errorf("%w: message %q is already accepted", ErrConflict, cmd.AnswerMessageID)
	}
	if !s.questionWaiting(qi) {
		return s, nil, nil, fmt.Errorf("%w: the item of question %q does not wait for an answer", ErrInvalidTransition, q.ID)
	}
	next := s.clone()
	ev := newEvent(&next, EventMessageAccepted, q.ItemID, cmd.CommandRef, cmd.Origin)
	evs := []Event{ev, answerQuestion(&next, qi, cmd.AnswerMessageID, cmd.CommandRef, cmd.Origin)}
	settleAskedAction(&next, q, cmd.Text)
	next.Messages = append(next.Messages, Message{
		ID:                cmd.AnswerMessageID,
		AuthorID:          cmd.AuthorID,
		Text:              cmd.Text,
		AddressedTo:       q.AskedBy,
		ReplyToQuestionID: q.ID,
		SourceSheetID:     cmd.SourceSheetID,
		ItemID:            q.ItemID,
		Seq:               ev.Seq,
	})
	return next, evs, nil, nil
}

// Delegate hands a part of the item of the current attempt to another participant
// as a child item. The child is accepted for the target, its result returns to the
// parent's lead, and the parent keeps its lead while it waits for the child through
// a dependency. The child's result alone does not finish the parent.
func (s State) Delegate(cmd DelegateInput) (State, []Event, []Outgoing, error) {
	return s.DelegateParts(DelegatePartsInput{
		CommandRef: cmd.CommandRef, Origin: cmd.Origin, ExecutionRequestID: cmd.ExecutionRequestID,
		Parts: []DelegatePart{{ChildItemID: cmd.ChildItemID, TargetID: cmd.TargetID, Goal: cmd.Goal, Role: cmd.Role}},
	})
}

// DelegateParts hands one to MaxDelegatedParts parts of the item of the current attempt to other participants
// in one step. A part posted to a role may follow the parts listed before it, or an existing task child of the same item (IMPL-071, F8). Each part becomes a child item accepted for its target in the role the part selects among the target's
// roles, or in the target's default role. A part with an empty TargetID and a Role is a task posted to the queue of that
// role and only the cooperator may post one (IMPL-070, D-126, ops_queue.go). The attempt ends as suspended and the parent waits for all the children
// through its dependencies. The parent may not depend on more than MaxDependsOn items. For a run sent with the action
// schema the children may not nest deeper than MaxDelegationDepth below a top item and a goal is bounded by
// MaxTextBytes; a run without the schema keeps the delegation it had before roles.
func (s State) DelegateParts(cmd DelegatePartsInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseStopped("delegate parts"); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || len(cmd.Parts) == 0 {
		return s, nil, nil, fmt.Errorf("%w: a delegation needs an attempt and at least one part", ErrInvalid)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "delegation"); err != nil {
		return s, nil, nil, err
	}
	if len(cmd.Parts) > MaxDelegatedParts {
		return s, nil, nil, fmt.Errorf("%w: a delegation has %d parts, more than %d", ErrInvalid, len(cmd.Parts), MaxDelegatedParts)
	}
	// The bounds of the structured actions (the size of a goal, the depth of delegation) hold for a run sent with the
	// action schema, and before the attempt is matched when it is unknown. An attempt known to be a run without the
	// schema keeps the delegation it had before B4 (a work without roles).
	strict := true
	if ai := s.attemptIndex(cmd.ExecutionRequestID); ai >= 0 && !s.Attempts[ai].Snapshot.Schema {
		strict = false
	}
	// The parts of the delegation are children of the item of the attempt, so an existing task that a part follows must be one of
	// its children (IMPL-071, F8); an unknown attempt is refused below, after this check.
	parentID := ""
	if ai := s.attemptIndex(cmd.ExecutionRequestID); ai >= 0 {
		parentID = s.Attempts[ai].ItemID
	}
	for i, part := range cmd.Parts {
		if part.ChildItemID == "" || (part.TargetID == "" && part.Role == "") || part.Goal == "" {
			return s, nil, nil, fmt.Errorf("%w: a delegation needs an attempt, a child id, a target or a role to post to, and a goal", ErrInvalid)
		}
		if strict && len(part.Goal) > MaxTextBytes {
			return s, nil, nil, fmt.Errorf("%w: a goal is longer than %d bytes", ErrInvalid, MaxTextBytes)
		}
		for _, other := range cmd.Parts[:i] {
			if other.ChildItemID == part.ChildItemID {
				return s, nil, nil, fmt.Errorf("%w: item %q is listed twice", ErrConflict, part.ChildItemID)
			}
		}
		if err := s.checkAfter(parentID, cmd.Parts[:i], part); err != nil {
			return s, nil, nil, err
		}
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	if err := s.fromCoordination(ai, "delegation"); err != nil {
		return s, nil, nil, err
	}
	parts := slices.Clone(cmd.Parts)
	actor, coop := s.Attempts[ai].ParticipantID, s.cooperator()
	for i, part := range cmd.Parts {
		if part.TargetID == "" {
			// A task posted to a role: no target, the queue of the role takes it (IMPL-070, D-126).
			if err := s.checkPost(actor, part); err != nil {
				return s, nil, nil, err
			}
			if s.itemIndex(part.ChildItemID) >= 0 {
				return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, part.ChildItemID)
			}
			continue
		}
		if err := s.refuseAmbient(part.TargetID, "a delegated part"); err != nil {
			return s, nil, nil, err
		}
		if k, _ := s.kindOf(part.TargetID); coop != "" && actor == coop && k.Service() {
			// The cooperator hands its parts to the team, never to itself or to another service participant (K124).
			return s, nil, nil, fmt.Errorf("%w: the cooperator hands no part to the service participant %q", ErrForbidden, part.TargetID)
		}
		if coop != "" && actor == s.Work.RepresentativeID && part.TargetID != coop {
			return s, nil, nil, coded(ErrForbidden, CodeDelegateViaCooperator, "the representative hands a part to %q, not to the cooperator %q", part.TargetID, coop)
		}
		if !s.isParticipant(part.TargetID) {
			return s, nil, nil, fmt.Errorf("%w: participant %q", ErrNotFound, part.TargetID)
		}
		if s.itemIndex(part.ChildItemID) >= 0 {
			return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, part.ChildItemID)
		}
		role, err := s.roleFor(part.TargetID, part.Role, "")
		if err != nil {
			return s, nil, nil, err
		}
		parts[i].Role = role
	}
	pi := s.itemIndex(s.Attempts[ai].ItemID)
	if err := s.checkProjectDelegate(pi, parts); err != nil {
		return s, nil, nil, err
	}
	if err := s.checkDevelopmentDelegate(pi, parts); err != nil {
		return s, nil, nil, err
	}
	if pi >= 0 && len(s.Items[pi].DependsOn)+len(cmd.Parts) > MaxDependsOn {
		return s, nil, nil, fmt.Errorf("%w: item %q already depends on %d items", ErrInvalid, s.Items[pi].ID, len(s.Items[pi].DependsOn))
	}
	if strict && pi >= 0 && s.depth(pi) >= MaxDelegationDepth {
		return s, nil, nil, fmt.Errorf("%w: delegation below item %q is deeper than %d levels", ErrInvalid, s.Items[pi].ID, MaxDelegationDepth)
	}
	if err := s.applyDecision(ai, parts, cmd.Decision); err != nil {
		return s, nil, nil, err
	}
	understanding, conditions, err := s.delegationUnderstanding(pi, cmd)
	if err != nil {
		return s, nil, nil, err
	}
	next := s.clone()
	att := next.Attempts[ai]
	next.Attempts[ai].Outcome = OutcomeSuspended
	advanceCursor(&next, ai)
	parentIdx := next.itemIndex(att.ItemID)
	// The root task of the person a part of the representative belongs to is fixed now (IMPL-077 O2).
	answerOf := s.answerOfDelegation(parentIdx, ai)
	cmd.Parts = parts
	done, evs, outs, err := next.applyDelegation(parentIdx, att.ParticipantID, answerOf, cmd)
	if err != nil {
		return s, nil, nil, err
	}
	if understanding != "" {
		event := newEvent(&done, EventPeerMessageSent, att.ItemID, cmd.CommandRef, cmd.Origin)
		done.PeerMessages = append(done.PeerMessages, PeerMessage{
			ID: understandingID(att.ItemID), From: att.ParticipantID, To: done.Work.OwnerID,
			Kind: PeerNote, Text: understanding, ItemID: att.ItemID, Seq: event.Seq,
		})
		evs = append(evs, event)
		evs = append(evs, done.recordProjectConditions(conditions, att.ItemID, cmd.ProjectMemory, cmd.CommandRef, cmd.Origin)...)
	}
	evs = append(evs, takeLeftFollowups(&done, ai, cmd.CommandRef, cmd.Origin)...) // the owner does not wait for the parts
	evs = append(evs, openForOwner(&done, cmd.CommandRef, cmd.Origin)...)
	return done, evs, outs, nil
}

// applyDelegation writes the dependency and child transitions after the caller
// checks their permissions, titles, roles and limits.
func (s State) applyDelegation(parentIdx int, actor, answerOf string, cmd DelegatePartsInput) (State, []Event, []Outgoing, error) {
	parent := &s.Items[parentIdx]
	if page := s.Project.page(parent.ID); page >= 0 && actor == s.Work.RepresentativeID {
		s.Project.Pages[page].Organizer = cmd.Parts[0].ChildItemID
	}
	for _, part := range cmd.Parts {
		if err := appendDependency(parent, Item{ID: part.ChildItemID}); err != nil {
			return s, nil, nil, err
		}
	}
	parentID, parentLead, parentSource := parent.ID, parent.LeadID, parent.SourceMessageID
	evs := []Event{waitForDelegatedParts(&s, parentIdx, cmd.CommandRef, cmd.Origin)}
	for _, part := range cmd.Parts {
		child := Item{
			ID:              part.ChildItemID,
			WorkID:          s.Work.ID,
			AuthorID:        actor,
			LeadID:          parentLead,
			AddressedTo:     part.TargetID,
			ParentID:        parentID,
			Goal:            part.Goal,
			SourceMessageID: parentSource,
			State:           ItemAccepted,
			Revision:        1,
			AnswerOf:        answerOf,
		}
		accepted := newEvent(&s, EventItemAccepted, child.ID, cmd.CommandRef, cmd.Origin)
		child.AcceptedSeq = accepted.Seq
		evs = append(evs, accepted)
		if part.TargetID == "" {
			// A posted task waits in its role's queue until the core or the cooperator assigns it.
			child.Role, child.QueueRole = part.Role, part.Role
			child.After = slices.Clone(part.After)
			s.Items = append(s.Items, child)
			evs = append(evs, newEvent(&s, EventItemQueued, child.ID, cmd.CommandRef, cmd.Origin))
			continue
		}
		s.Items = append(s.Items, child)
		evs = append(evs, assignTo(&s, len(s.Items)-1, part.TargetID, part.Role, cmd.CommandRef, cmd.Origin))
	}
	return s, evs, nil, nil
}

// answerQuestion links the answer message msgID to the question at position qi and
// returns the item that asked to ready. The caller checks that the item waits for
// the question.
func answerQuestion(next *State, qi int, msgID, ref string, origin threadcore.Origin) Event {
	q := &next.Questions[qi]
	q.AnswerMessageID = msgID
	it := &next.Items[next.itemIndex(q.ItemID)]
	it.State = ItemReady
	it.WaitReason = ""
	it.Revision++
	ev := newEvent(next, EventQuestionAnswered, it.ID, ref, origin)
	q.AnsweredSeq = ev.Seq
	if strings.HasPrefix(q.ID, ownerRelayPrefix) && q.ToPerson {
		for i, original := range next.Questions[:qi] {
			if original.internal() && original.ItemID == q.ItemID && original.AskedBy == q.AskedBy &&
				original.AnswerMessageID == "" && ownerRelayID(original.ID) == q.ID {
				next.Questions[i].AnswerMessageID, next.Questions[i].AnsweredSeq = msgID, ev.Seq
				break
			}
		}
	}
	return ev
}

// checkSheet refuses the window of a question that cannot hold one: it is for the person only (an agent answers in its own words, and
// only a person opens a window), it comes instead of buttons, not with them, and it is one JSON object of valid text within its bound.
// The runtime of the asker checked the whole specification (the limits and the shape of the window are not the work core's to know);
// this is the judgement of the core on what it stores and sends on.
func checkSheet(sheet string, internal, withOptions bool) error {
	if sheet == "" {
		return nil
	}
	if internal {
		return fmt.Errorf("%w: only a question for the person opens a window", ErrInvalid)
	}
	if withOptions {
		return fmt.Errorf("%w: a question offers buttons or a window, not both", ErrInvalid)
	}
	if len(sheet) > MaxSheetBytes || !utf8.ValidString(sheet) || strings.ContainsRune(sheet, 0) {
		return fmt.Errorf("%w: the window of a question is longer than %d bytes or not text", ErrInvalid, MaxSheetBytes)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(sheet), &object); err != nil || object == nil {
		return fmt.Errorf("%w: the window of a question is not one JSON object", ErrInvalid)
	}
	return nil
}

// refuseChoice enforces the options of a closed choice. Only the owner may answer an interrupted action,
// including questions stored as closed choices by earlier versions.
func (s State) refuseChoice(q Question, authorID, text string) error {
	if q.ServiceAction == ServiceInterruptedAction {
		if authorID != s.Work.OwnerID {
			return fmt.Errorf("%w: only the owner can settle an interrupted action", ErrForbidden)
		}
		return nil
	}
	if !q.Choice {
		return nil
	}
	for _, o := range q.Options {
		if o.Value == text {
			return nil
		}
	}
	return fmt.Errorf("%w: question %q takes only one of its offered answers", ErrInvalid, q.ID)
}

// checkOptions refuses offered answers that are out of their bounds, repeat a label or come with a question for a
// participant: an agent answers in its own words, and only a person is shown buttons.
func checkOptions(options []QuestionOption, internal bool) error {
	if len(options) == 0 {
		return nil
	}
	if internal {
		return fmt.Errorf("%w: only a question for the person offers answers to choose from", ErrInvalid)
	}
	if len(options) > MaxQuestionOptions {
		return fmt.Errorf("%w: a question offers %d answers, more than %d", ErrInvalid, len(options), MaxQuestionOptions)
	}
	for i, o := range options {
		label := strings.TrimSpace(o.Label)
		if label == "" || label != o.Label || utf8.RuneCountInString(label) > MaxOptionLabelRunes || strings.ContainsAny(label, "\n\r") {
			return fmt.Errorf("%w: the label of offered answer %d is empty, padded, longer than %d characters or holds a line break", ErrInvalid, i+1, MaxOptionLabelRunes)
		}
		if strings.TrimSpace(o.Value) == "" || len(o.Value) > MaxOptionValueBytes {
			return fmt.Errorf("%w: the text of offered answer %d is empty or longer than %d bytes", ErrInvalid, i+1, MaxOptionValueBytes)
		}
		for _, before := range options[:i] {
			if before.Label == o.Label {
				return fmt.Errorf("%w: two offered answers have the label %q", ErrInvalid, o.Label)
			}
		}
	}
	return nil
}

// waitForDelegatedParts puts an assignment back behind the parts it must report.
func waitForDelegatedParts(next *State, ii int, ref string, origin threadcore.Origin) Event {
	item := &next.Items[ii]
	item.State, item.WaitReason, item.WaitDetail = ItemWaiting, WaitDependency, ""
	item.Revision++
	return newEvent(next, EventItemDelegated, item.ID, ref, origin)
}
