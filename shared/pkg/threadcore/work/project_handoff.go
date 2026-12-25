package work

import (
	"fmt"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

const projectHandoffWindowMs int64 = int64(30 * time.Minute / time.Millisecond)

// ProjectPathHandoff links an unstarted task to one outgoing request. The
// time limit survives restart, and keeping the record prevents a chain of
// exchanges from extending a wait on the same task.
type ProjectPathHandoff struct {
	ItemID, ExchangeID string
	UntilMs            int64
	Resolved           string `json:",omitempty"`
}

func (s State) projectHandoffIndex(itemID string) int {
	if s.Project == nil {
		return -1
	}
	return slices.IndexFunc(s.Project.PathHandoffs, func(h ProjectPathHandoff) bool { return h.ItemID == itemID })
}

// linkProjectHandoff runs in the same transition as the outgoing request.
// Only an unstarted task already held by a local path conflict can wait.
// The wait itself owns no paths, so the receiving Work can still finish.
func (s *State) linkProjectHandoff(cmd SendToWorkInput, exchangeID string) []Event {
	if cmd.Kind != ExchangeRequest || cmd.ReplyTo != "" || s.projectHandoffIndex(cmd.SourceItemID) >= 0 ||
		len(s.ProjectWaitingPaths(cmd.SourceItemID)) == 0 ||
		slices.ContainsFunc(s.Attempts, func(a Attempt) bool { return a.ItemID == cmd.SourceItemID }) {
		return nil
	}
	until := cmd.NowMs + projectHandoffWindowMs
	s.Project.PathHandoffs = append(s.Project.PathHandoffs, ProjectPathHandoff{
		ItemID: cmd.SourceItemID, ExchangeID: exchangeID, UntilMs: until,
	})
	item := &s.Items[s.itemIndex(cmd.SourceItemID)]
	item.WaitReason = WaitProjectExchange
	item.WaitDetail = fmt.Sprintf("Waiting for a requested result. If it is unresolved at %s, the task can resume in its isolated copy.", time.UnixMilli(until).UTC().Format(time.RFC3339))
	item.Revision++
	return []Event{newEvent(s, EventItemWaiting, item.ID, cmd.CommandRef, cmd.Origin)}
}

// projectHandoffPending is evaluated inside the normal scheduling transition,
// before any runnable tasks are selected. An exchange refusal or timeout
// releases only this dependency. The ordinary path conflict is checked again.
func (s *State) projectHandoffPending(itemID string, nowMs int64) bool {
	i := s.projectHandoffIndex(itemID)
	if i < 0 {
		return false
	}
	h := &s.Project.PathHandoffs[i]
	if h.Resolved != "" {
		return false
	}
	x, ok := s.Exchange(h.ExchangeID)
	switch {
	case !s.Work.Exchange, !ok, x.State == ExchangeRefused:
		h.Resolved = "refused"
	case x.State == ExchangeResultAccepted:
		h.Resolved = "accepted"
	case nowMs >= h.UntilMs:
		h.Resolved = "expired"
	default:
		return true
	}
	return false
}

// retaskWithProjectHandoff completes the local wait only when the cooperator's
// actual turn viewed a confirmed result from the corresponding peer.
func (s *State) retaskWithProjectHandoff(cmd RetaskInput) {
	i := s.projectHandoffIndex(cmd.ItemID)
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if i < 0 || ai < 0 || cmd.ActorID != s.cooperator() || s.Attempts[ai].ParticipantID != cmd.ActorID ||
		s.disposition(ai) != threadcore.DispositionJudge {
		return
	}
	h := &s.Project.PathHandoffs[i]
	request, ok := s.Exchange(h.ExchangeID)
	if h.Resolved != "" || !ok || request.State == ExchangeRefused {
		return
	}
	upTo := s.Attempts[ai].Snapshot.InboxUpTo
	for _, sig := range s.Signals {
		if sig.Kind != SignalWorkExchange || sig.Seq > upTo || sig.To != cmd.ActorID {
			continue
		}
		result, found := s.Exchange(sig.Detail)
		if found && !result.Out && result.Kind == ExchangeResult && result.State != ExchangePending && result.State != ExchangeRefused &&
			result.ReplyTo == request.ID && result.PeerWorkID == request.PeerWorkID {
			h.Resolved = "retasked"
			return
		}
	}
}
