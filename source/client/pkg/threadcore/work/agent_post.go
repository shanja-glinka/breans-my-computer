package work

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// AgentPostParticipant resolves the registered external posting actor or
// recipient. The owner and service identities are not external team agents.
func (s State) AgentPostParticipant(id string) (Participant, error) {
	p, ok := s.participant(id)
	if !ok || p.AgentID == "" || id == s.Work.OwnerID || p.kind().Service() || strings.HasPrefix(id, ServiceIDPrefix) {
		return Participant{}, fmt.Errorf("%w: %q is not an eligible agent participant", ErrForbidden, id)
	}
	if err := s.refuseUnreadable(id, "an agent post"); err != nil {
		return Participant{}, err
	}
	return p, nil
}

// PostAgentMessages records notes or one request from an authorized agent
// outside of a Work attempt. Only a request can open a new recipient inbox.
func (s State) PostAgentMessages(ref, actor string, messages []OutMessage) (State, []Event, []Outgoing, error) {
	if err := s.begin(ref, threadcore.OriginAgent); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseStopped("agent post"); err != nil {
		return s, nil, nil, err
	}
	if _, err := s.AgentPostParticipant(actor); err != nil {
		return s, nil, nil, err
	}
	if len(messages) == 0 || len(messages) > MaxMessagesPerTurn {
		return s, nil, nil, fmt.Errorf("%w: an agent post needs one to %d recipients", ErrInvalid, MaxMessagesPerTurn)
	}
	for i, m := range messages {
		if err := s.checkAgentMessage(actor, m, messages[:i], len(messages)); err != nil {
			return s, nil, nil, err
		}
	}

	next := s.clone()
	var events []Event
	for _, m := range messages {
		event := newEvent(&next, EventPeerMessageSent, "", ref, threadcore.OriginAgent)
		next.PeerMessages = append(next.PeerMessages, PeerMessage{
			ID: m.ID, From: actor, To: m.To, Kind: m.Kind, Text: m.Text, Seq: event.Seq,
		})
		events = append(events, event)
		if m.Kind == PeerRequest && next.NeedsInbox(m.To) {
			events = append(events, openInboxFor(&next, m.To, actor, m.InboxItemID, ref, threadcore.OriginAgent)...)
		}
	}
	return next, events, nil, nil
}

func (s State) checkAgentMessage(actor string, m OutMessage, previous []OutMessage, total int) error {
	if m.ReplyTo != "" || m.QuestionID != "" {
		return fmt.Errorf("%w: an external post does not quote or answer an earlier record", ErrInvalid)
	}
	if _, err := s.AgentPostParticipant(m.To); err != nil {
		return err
	}
	if err := s.checkOutMessage(actor, m); err != nil {
		return err
	}
	if slices.ContainsFunc(previous, func(other OutMessage) bool {
		return other.ID == m.ID || other.To == m.To
	}) || s.peerIndex(m.ID) >= 0 || s.humanMessageUsed(m.ID) {
		return fmt.Errorf("%w: duplicate external message %q", ErrConflict, m.ID)
	}
	switch {
	case m.Kind == PeerNote && m.InboxItemID == "":
		return nil
	case m.Kind == PeerRequest && total == 1:
		_, err := s.inboxPlan(m.To, m.InboxItemID, make(map[string]string, 1))
		return err
	default:
		return fmt.Errorf("%w: an external post accepts notes or one direct request", ErrInvalid)
	}
}
