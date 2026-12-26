package work

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// OwnerNoteInput is the command by which the representative tells the owner one line about a write its assignment made outside the
// Work, such as the receipt of a Telegram message. ItemID is the root task of the assignment, MessageID a progress id (it starts with
// OwnerProgressIDPrefix), and Text one line of at most MaxOwnerProgressBytes bytes. It needs no open attempt.
type OwnerNoteInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ItemID     string
	MessageID  string
	Text       string
	// ServiceAction and ServiceParams are the service code of the line (PeerMessage.ServiceAction); the Text stays as its fallback.
	ServiceAction string
	ServiceParams []ServiceParam
}

// OwnerQuestionInput is the command by which the core asks the owner a question about the root task of an assignment when no attempt
// is open. The root task waits for the answer as it waits for a question of an attempt, and the answer makes it ready again. QuestionID
// names the question, so a repeated command asks once. Options are the answers the owner chooses from; when the question is about the
// action an interrupted attempt of the root task began, the first of them says that the action happened.
type OwnerQuestionInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ItemID     string
	QuestionID string
	Text       string
	Options    []QuestionOption
	// ServiceAction and ServiceParams are the service code of the question (Question.ServiceAction); the Text stays as its fallback.
	ServiceAction string
	ServiceParams []ServiceParam
}

// NoteOwnerOutcome records a progress line of the representative for the owner on the root task of an assignment. The Work thread shows
// it as progress (a peer message of the representative on a root task, addressed to the owner, with a progress id). A line whose message
// id is recorded already is refused with ErrConflict, so a repeated report adds nothing.
func (s State) NoteOwnerOutcome(cmd OwnerNoteInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	root, err := s.ownerAssignment(cmd.ItemID)
	if err != nil {
		return s, nil, nil, err
	}
	if !strings.HasPrefix(cmd.MessageID, OwnerProgressIDPrefix) || len(cmd.MessageID) == len(OwnerProgressIDPrefix) ||
		cmd.Text == "" || len(cmd.Text) > MaxOwnerProgressBytes || strings.ContainsAny(cmd.Text, "\r\n") {
		return s, nil, nil, fmt.Errorf("%w: invalid owner note", ErrInvalid)
	}
	if err := checkServiceCode(cmd.ServiceAction, cmd.ServiceParams); err != nil {
		return s, nil, nil, err
	}
	if s.peerIndex(cmd.MessageID) >= 0 || s.humanMessageUsed(cmd.MessageID) {
		return s, nil, nil, fmt.Errorf("%w: owner note %q exists", ErrConflict, cmd.MessageID)
	}
	next := s.clone()
	event := newEvent(&next, EventPeerMessageSent, root.ID, cmd.CommandRef, cmd.Origin)
	next.PeerMessages = append(next.PeerMessages, PeerMessage{
		ID: cmd.MessageID, From: s.Work.RepresentativeID, To: s.Work.OwnerID,
		Kind: PeerNote, Text: cmd.Text, ItemID: root.ID, Seq: event.Seq,
		ServiceAction: cmd.ServiceAction, ServiceParams: slices.Clone(cmd.ServiceParams),
	})
	return next, []Event{event}, nil, nil
}

// AskOwnerOutcome asks the owner a question about the root task of an assignment when no attempt is open. The question is asked by the
// representative, belongs to the root task and waits for the answer: an answer to it makes the root task ready again through the same
// path as an answer to a question of an attempt. The root task must be ready, accepted, submitted, or wait on an external action its last
// attempt began; a running, stopped or finished task is refused with ErrInvalidTransition, and the caller asks again later. A question with
// the same id is refused with ErrConflict.
func (s State) AskOwnerOutcome(cmd OwnerQuestionInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.QuestionID == "" || cmd.Text == "" || len(cmd.Text) > MaxTextBytes {
		return s, nil, nil, fmt.Errorf("%w: a question needs an id and a text of at most %d bytes", ErrInvalid, MaxTextBytes)
	}
	root, err := s.ownerAssignment(cmd.ItemID)
	if err != nil {
		return s, nil, nil, err
	}
	if s.questionIndex(cmd.QuestionID) >= 0 {
		return s, nil, nil, fmt.Errorf("%w: question %q exists", ErrConflict, cmd.QuestionID)
	}
	if err := s.refuseStopped("question"); err != nil {
		return s, nil, nil, err
	}
	interrupted := s.unconfirmedAttempt(root)
	switch root.State {
	case ItemReady, ItemAccepted, ItemSubmitted:
	default:
		if interrupted < 0 {
			return s, nil, nil, fmt.Errorf("%w: item %q is %s, not open for a question", ErrInvalidTransition, root.ID, root.State)
		}
	}
	if err := checkOptions(cmd.Options, false); err != nil {
		return s, nil, nil, err
	}
	if err := checkServiceCode(cmd.ServiceAction, cmd.ServiceParams); err != nil {
		return s, nil, nil, err
	}
	next := s.clone()
	it := &next.Items[next.itemIndex(root.ID)]
	if interrupted >= 0 {
		closeAskedAttempt(next, it, &next.Attempts[interrupted], nil)
	}
	it.State, it.WaitReason, it.WaitDetail = ItemWaiting, WaitQuestion, ""
	it.Revision++
	ev := newEvent(&next, EventQuestionAsked, root.ID, cmd.CommandRef, cmd.Origin)
	next.Questions = append(next.Questions, Question{
		ID: cmd.QuestionID, ItemID: root.ID, AskedBy: s.Work.RepresentativeID, Text: cmd.Text,
		Options: slices.Clone(cmd.Options), Choice: len(cmd.Options) > 0,
		ServiceAction: cmd.ServiceAction, ServiceParams: slices.Clone(cmd.ServiceParams),
	})
	return next, []Event{ev}, nil, nil
}

// ownerAssignment returns the root task of an owner assignment with a representative: a task with no parent and a source message, of
// a work that has an owner and a representative. Only such a task takes the lines and the questions of its own writes.
func (s State) ownerAssignment(itemID string) (Item, error) {
	i := s.itemIndex(itemID)
	if i < 0 {
		return Item{}, fmt.Errorf("%w: item %q", ErrNotFound, itemID)
	}
	it := s.Items[i]
	if s.Work.OwnerID == "" || s.Work.RepresentativeID == "" || it.ParentID != "" || it.SourceMessageID == "" ||
		(it.Kind != "" && it.Kind != ItemKindTask) {
		return Item{}, fmt.Errorf("%w: only the root task of an owner assignment takes the owner's lines and questions", ErrForbidden)
	}
	return it, nil
}

// checkServiceCode refuses a service code that is out of its bounds: a word of at most MaxServiceActionBytes lower-case letters, digits
// and underscores, and at most MaxServiceParams values with distinct keys of lower-case letters and underscores and values of at most
// MaxServiceParamValueBytes bytes without control characters. Values come only with a word: a line without a word has none.
func checkServiceCode(action string, params []ServiceParam) error {
	if action == "" {
		if len(params) > 0 {
			return fmt.Errorf("%w: service values need a service action", ErrInvalid)
		}
		return nil
	}
	if len(action) > MaxServiceActionBytes || strings.IndexFunc(action, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	}) >= 0 {
		return fmt.Errorf("%w: invalid service action", ErrInvalid)
	}
	if len(params) > MaxServiceParams {
		return fmt.Errorf("%w: a service line carries %d values, more than %d", ErrInvalid, len(params), MaxServiceParams)
	}
	for i, p := range params {
		if p.Key == "" || len(p.Key) > MaxServiceParamKeyBytes || strings.IndexFunc(p.Key, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' }) >= 0 {
			return fmt.Errorf("%w: invalid service value key", ErrInvalid)
		}
		if len(p.Value) > MaxServiceParamValueBytes || strings.IndexFunc(p.Value, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0 {
			return fmt.Errorf("%w: invalid service value %q", ErrInvalid, p.Key)
		}
		for _, q := range params[:i] {
			if q.Key == p.Key {
				return fmt.Errorf("%w: service value %q repeats", ErrInvalid, p.Key)
			}
		}
	}
	return nil
}
