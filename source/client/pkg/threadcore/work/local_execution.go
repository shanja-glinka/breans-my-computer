package work

import (
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// LocalReady lists the authenticated local member's claimable tasks without
// exposing the configuration, history or tasks assigned to anybody else.
func (s State) LocalReady(actor string, after int64, limit int) ([]Item, error) {
	if !s.Work.LocalOnly {
		return nil, ErrForbidden
	}
	if _, err := s.AgentPostParticipant(actor); err != nil {
		return nil, err
	}
	if s.Stopped() || s.activeCount(actor) >= s.Work.Limits.MaxParallelPerParticipant {
		return nil, nil
	}
	var out []Item
	for _, ii := range s.readyFor(actor) {
		it := s.Items[ii]
		if it.AcceptedSeq <= after || !s.localTaskEligible(it, actor) {
			continue
		}
		out = append(out, cloneItem(it))
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (s State) localTaskEligible(it Item, actor string) bool {
	p, exists := s.participant(actor)
	return exists && it.AssigneeID == actor && it.State == ItemReady &&
		it.Attempts < s.Work.Limits.MaxAttempts &&
		(it.Role == "" || slices.Contains(p.Roles, it.Role))
}

// LocalClaimInput starts one ready task of the local member. Execution is
// performed by that member's native client rather than the Core executor.
type LocalClaimInput struct {
	CommandRef       string
	ActorID          string
	ItemID           string
	ExpectedRevision int64
	Attempt          AttemptSlot
	NowMs            int64
}

// ClaimLocal takes one explicitly named item through the normal Work scheduler
// checks. No execution request is delivered to Core for a local claim.
func (s State) ClaimLocal(cmd LocalClaimInput) (State, []Event, []Outgoing, error) {
	if !s.Work.LocalOnly {
		return s, nil, nil, ErrForbidden
	}
	if _, err := s.AgentPostParticipant(cmd.ActorID); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseStopped("local claims"); err != nil {
		return s, nil, nil, err
	}
	it, found := s.Item(cmd.ItemID)
	if !found || it.AssigneeID != cmd.ActorID {
		return s, nil, nil, ErrForbidden
	}
	if it.Revision != cmd.ExpectedRevision {
		return s, nil, nil, StaleRevisionError{Current: it}
	}
	if !s.localTaskEligible(it, cmd.ActorID) {
		return s, nil, nil, fmt.Errorf("%w: the task is not ready for this local agent", ErrInvalidTransition)
	}
	next, events, _, err := s.scheduleReady(ScheduleInput{
		CommandRef: cmd.CommandRef, Origin: threadcore.OriginAgent, ParticipantID: cmd.ActorID,
		Attempts: []AttemptSlot{cmd.Attempt}, NowMs: cmd.NowMs,
	}, cmd.ItemID, true)
	return next, events, nil, err
}

// LocalClaimView gives the local claimant its current attempt and immutable
// context. A terminal attempt keeps its identity but has no new prompt.
type LocalClaimView struct {
	Attempt Attempt
	Item    Item
	Current bool
}

// LocalClaim returns only an attempt associated with the authenticated member.
func (s State) LocalClaim(actor, executionID string) (LocalClaimView, bool) {
	ai := s.attemptIndex(executionID)
	if !s.Work.LocalOnly || ai < 0 || s.Attempts[ai].ParticipantID != actor {
		return LocalClaimView{}, false
	}
	at := s.Attempts[ai]
	item, ok := s.Item(at.ItemID)
	if !ok {
		return LocalClaimView{}, false
	}
	return LocalClaimView{Attempt: at, Item: item, Current: s.disposition(ai) == threadcore.DispositionJudge}, true
}

// SubmitLocal accepts the agent's own current claim and applies the ordinary
// Work result and review transition. The caller proves its scoped identity.
func (s State) SubmitLocal(actor string, cmd RecordResultInput) (State, []Event, []Outgoing, error) {
	view, ok := s.LocalClaim(actor, cmd.ExecutionRequestID)
	if !ok {
		return s, nil, nil, ErrForbidden
	}
	if view.Item.ReviewOf != "" {
		return s, nil, nil, fmt.Errorf("%w: a local review ends with a verdict", ErrInvalidTransition)
	}
	if !view.Current && view.Attempt.Result == nil {
		return s, nil, nil, fmt.Errorf("%w: the local claim is no longer current", ErrInvalidTransition)
	}
	if err := checkResultBounds(cmd.Text, cmd.Evidence); err != nil {
		return s, nil, nil, err
	}
	return s.RecordResult(cmd)
}

// ReviewLocal delivers the verdict of an authenticated review claim.
func (s State) ReviewLocal(actor string, cmd ReviewVerdictInput) (State, []Event, []Outgoing, error) {
	if _, ok := s.LocalClaim(actor, cmd.ExecutionRequestID); !ok {
		return s, nil, nil, ErrForbidden
	}
	return s.ReviewVerdict(cmd)
}

// EndLocal closes an agent's own failed, unknown or confirmed-stopped claim.
func (s State) EndLocal(actor string, cmd FailAttemptInput, stopped bool) (State, []Event, []Outgoing, error) {
	view, ok := s.LocalClaim(actor, cmd.ExecutionRequestID)
	if !ok {
		return s, nil, nil, ErrForbidden
	}
	if stopped {
		return s.ConfirmStopped(ConfirmStoppedInput{
			CommandRef: cmd.CommandRef, Origin: cmd.Origin, ExecutionRequestID: cmd.ExecutionRequestID,
		})
	}
	if !view.Current && view.Item.State != ItemStopping {
		return s, nil, nil, fmt.Errorf("%w: the local claim is no longer current", ErrInvalidTransition)
	}
	return s.FailAttempt(cmd)
}
