package work

import (
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// OwnerProgressIDPrefix reserves the journal identities published by the
// representative as progress while its assignment is still running.
const OwnerProgressIDPrefix = "progress-"

// MaxOwnerProgressBytes bounds one progress line the representative sends to the owner.
const MaxOwnerProgressBytes = 480

// ReportOwnerProgress records an update to the owner without submitting a
// result or changing the running assignment. The execution fixes its author.
func (s State) ReportOwnerProgress(ref string, origin threadcore.Origin, executionID, messageID, text string) (State, []Event, error) {
	if err := s.begin(ref, origin); err != nil {
		return s, nil, err
	}
	if err := s.refuseStopped("report progress"); err != nil {
		return s, nil, err
	}
	ai := s.attemptIndex(executionID)
	if ai < 0 || s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, fmt.Errorf("%w: the Work attempt is no longer current", ErrInvalidTransition)
	}
	attempt := s.Attempts[ai]
	item, ok := s.Item(attempt.ItemID)
	if ok && item.kind() == ItemKindInbox && attempt.ParticipantID == s.Work.RepresentativeID {
		return s, nil, fmt.Errorf("%w: to tell the owner from the inbox, use submit with audience=owner", ErrForbidden)
	}
	if !ok || attempt.ParticipantID != s.Work.RepresentativeID || s.Work.OwnerID == "" ||
		(item.Kind != "" && item.Kind != ItemKindTask) || item.ParentID != "" || item.SourceMessageID == "" {
		return s, nil, fmt.Errorf("%w: only the representative of an owner assignment can report progress", ErrForbidden)
	}
	if !strings.HasPrefix(messageID, OwnerProgressIDPrefix) || strings.HasPrefix(messageID, TeamOrderPrefix) || text == "" || len(text) > MaxOwnerProgressBytes {
		return s, nil, fmt.Errorf("%w: invalid progress message", ErrInvalid)
	}
	if s.peerIndex(messageID) >= 0 || s.humanMessageUsed(messageID) {
		return s, nil, fmt.Errorf("%w: duplicate progress message", ErrConflict)
	}
	next := s.clone()
	event := newEvent(&next, EventPeerMessageSent, attempt.ItemID, ref, origin)
	next.PeerMessages = append(next.PeerMessages, PeerMessage{
		ID: messageID, From: attempt.ParticipantID, To: s.Work.OwnerID,
		Kind: PeerNote, Text: text, ItemID: attempt.ItemID, Seq: event.Seq,
	})
	return next, []Event{event}, nil
}
