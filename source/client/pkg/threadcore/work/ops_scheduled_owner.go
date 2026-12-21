package work

import (
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

const signalScheduledOwnerInput SignalKind = "scheduled_owner_input"

// AcceptScheduledOwnerInput keeps the machine as the delivery author and
// records that the text of this particular item came from the owner's timer.
func (s State) AcceptScheduledOwnerInput(cmd AcceptMessageInput) (State, []Event, []Outgoing, error) {
	if cmd.Origin != threadcore.OriginSystem || cmd.AuthorID == s.Work.OwnerID || cmd.ReplyToQuestionID != "" {
		return s, nil, nil, fmt.Errorf("%w: an owner timer must arrive as a system assignment", ErrInvalid)
	}
	next, events, out, err := s.AcceptMessage(cmd)
	if err != nil {
		return s, nil, nil, err
	}
	if item, ok := next.Item(cmd.ItemID); !ok || item.SourceMessageID != cmd.MessageID {
		return s, nil, nil, fmt.Errorf("%w: the owner timer did not create its assignment", ErrInvalid)
	}
	r := raiser{next: &next, ref: cmd.CommandRef, origin: cmd.Origin}
	r.raise(signalScheduledOwnerInput, cmd.ItemID, events[0].Seq, "", cmd.MessageID)
	return next, append(events, r.evs...), out, nil
}

// IsScheduledOwnerInput identifies the original text delivered by an owner timer.
func (s State) IsScheduledOwnerInput(itemID, messageID string) bool {
	return slices.ContainsFunc(s.Signals, func(signal Signal) bool {
		return signal.Kind == signalScheduledOwnerInput && signal.ItemID == itemID && signal.Detail == messageID
	})
}
