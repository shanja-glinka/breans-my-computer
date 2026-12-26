package work

import (
	"fmt"
	"math"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// MaxConditionBytes bounds the condition of a wait.
const MaxConditionBytes = 1024

// MaxWakesPerTick bounds the events one Tick writes, and so the waits it wakes. Every event of a command carries the
// entities the whole command changed, so the stored size grows with the square of this number; it is small enough that one
// command stays far below the bounds of an event and of a push.
const MaxWakesPerTick = 32

// tickSignalReserve is the room a tick of a work with the cooperation protocol keeps for what Settle adds: the one event of
// the signals and the two events that open a coordination item.
const tickSignalReserve = 3

// Continue ends the current attempt with the continue action: the item stays ready for the next attempt, nothing is
// submitted, no attempt counts as failed (Attempts does not grow) and Continues grows by one (K115). The attempt ends as
// OutcomeContinued, which moves the inbox cursor. An item takes at most Limits.ContinuesPerItem continues; the next
// one is refused with ErrInvalidTransition and CodeCoopLimit, and the attempt stays as it was.
func (s State) Continue(cmd ContinueInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" {
		return s, nil, nil, fmt.Errorf("%w: a continue needs an attempt", ErrInvalid)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "continue"); err != nil {
		return s, nil, nil, err
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	ii := s.itemIndex(s.Attempts[ai].ItemID)
	if s.Items[ii].Continues >= s.Work.Limits.continues() {
		return s, nil, nil, coded(ErrInvalidTransition, CodeCoopLimit, "item %q took %d continues", s.Items[ii].ID, s.Items[ii].Continues)
	}
	next := s.clone()
	next.Attempts[ai].Outcome = OutcomeContinued
	advanceCursor(&next, ai)
	x := &next.Items[ii]
	x.State = ItemReady
	x.WaitReason = ""
	x.WaitDetail = "" // the hold of a running attempt ends with it
	x.Continues++
	x.Revision++
	evs := []Event{newEvent(&next, EventItemContinued, x.ID, cmd.CommandRef, cmd.Origin)}
	// An inbox item with nothing new to show closes without its next turn (closeEmptyInboxes), so what this one left is taken now.
	evs = append(evs, takeLeftFollowups(&next, ai, cmd.CommandRef, cmd.Origin)...)
	return next, evs, nil, nil
}

// WaitFor ends the current attempt with the wait action: the attempt ends as OutcomeSuspended, which moves the inbox
// cursor, and the item waits with WaitReason WaitCondition, the condition and the time the work looks at it again
// (INV-11). A wait is never kept without a time to look at it again: NowMs is required, the reconsideration is held in
// [NowMs+ReconsiderMin, NowMs+ReconsiderMax] of the limits (held, not refused: an accepted deviation from K103, since the
// model does not know the time of the host), and a missing one is the furthest. A time that would overflow is refused.
// A condition is required. The wait wakes at its time through Tick, and a wait for an obligation
// (ObligationConditionPrefix) wakes as soon as the obligation is done (K119). The coordination item never waits (K123).
func (s State) WaitFor(cmd WaitForInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || cmd.Condition == "" {
		return s, nil, nil, fmt.Errorf("%w: a wait needs an attempt and a condition", ErrInvalid)
	}
	if err := s.refuseAmbientAction(cmd.ExecutionRequestID, "wait"); err != nil {
		return s, nil, nil, err
	}
	if len(cmd.Condition) > MaxConditionBytes {
		return s, nil, nil, fmt.Errorf("%w: a condition is longer than %d bytes", ErrInvalid, MaxConditionBytes)
	}
	if cmd.NowMs <= 0 || cmd.ReconsiderAtMs < 0 {
		return s, nil, nil, fmt.Errorf("%w: a wait needs the time of the command, and no time is negative", ErrInvalid)
	}
	lo, hi := s.Work.Limits.reconsiderBounds()
	if cmd.NowMs > math.MaxInt64-hi {
		return s, nil, nil, fmt.Errorf("%w: the time of the command is too large for a reconsideration", ErrInvalid)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	if err := s.fromCoordination(ai, "wait"); err != nil {
		return s, nil, nil, err
	}
	at := min(max(cmd.ReconsiderAtMs, cmd.NowMs+lo), cmd.NowMs+hi)
	if cmd.ReconsiderAtMs == 0 {
		at = cmd.NowMs + hi
	}
	next := s.clone()
	next.Attempts[ai].Outcome = OutcomeSuspended
	advanceCursor(&next, ai)
	x := &next.Items[next.itemIndex(s.Attempts[ai].ItemID)]
	x.State = ItemWaiting
	x.WaitReason = WaitCondition
	x.WaitDetail = ""
	x.Condition = cmd.Condition
	x.ReconsiderAtMs = at
	x.Revision++
	evs := []Event{newEvent(&next, EventItemWaiting, x.ID, cmd.CommandRef, cmd.Origin)}
	evs = append(evs, takeComputerAnswer(&next, next.itemIndex(x.ID), cmd.CommandRef, cmd.Origin)...)
	evs = append(evs, takeLeftFollowups(&next, ai, cmd.CommandRef, cmd.Origin)...)
	evs = append(evs, openForOwner(&next, cmd.CommandRef, cmd.Origin)...)
	return next, evs, nil, nil
}

// Tick reconsiders what is due at NowMs (Due): every item that waits with WaitCondition and whose obligation is done
// (wait_satisfied) or whose reconsideration time is not after NowMs (wait_reconsidered) becomes ready, with its condition
// cleared; the hold of the whole work ends when its time came (work_released), and the attempts it held are released.
// The signals of the transition, among them the overdue waits and questions (S4), follow at once (Settle). It changes
// nothing when nothing is due. NowMs is required. A tick writes at most MaxWakesPerTick events: the end of a hold, the
// attempts it held and the waits, in the order of the items, take what is left of that bound after tickSignalReserve in a
// work with the cooperation protocol; what is left is due still, and the caller ticks again. The bound keeps the entities
// of one event within the bounds of the journal whatever has piled up, for instance while the computer was off (F4).
func (s State) Tick(cmd TickInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.NowMs <= 0 {
		return s, nil, nil, fmt.Errorf("%w: a tick needs the time of the command", ErrInvalid)
	}
	if s.Stopped() {
		// The owner stopped the whole work (StopWork): no wait wakes and no hold ends into a turn; the tick stops the next portion of the
		// open items the stop did not reach.
		if !s.stopLeft() {
			return s, nil, nil, nil
		}
		next := s.clone()
		evs, outs := next.stopPortion(cmd.CommandRef, cmd.Origin)
		return next, evs, outs, nil
	}
	// The events of one tick stay within MaxWakesPerTick: the end of a hold and the attempts it releases come first, and
	// in a work with the cooperation protocol the event of the signals and the opening of a coordination item are kept free.
	// What does not fit stays due for the next tick.
	budget := MaxWakesPerTick
	if s.Work.Coop {
		budget -= tickSignalReserve
	}
	next := s.clone()
	var evs []Event
	if s.projectDeliveryObservationAllowed(cmd) {
		evs = append(evs, next.observeProjectDelivery(cmd))
		budget--
	}
	if next.Hold != nil && next.Hold.UntilMs <= cmd.NowMs {
		next.Hold = nil
		evs = append(evs, newEvent(&next, EventWorkReleased, "", cmd.CommandRef, cmd.Origin))
	}
	if next.Hold == nil {
		for i := range next.Items {
			if len(evs) >= budget {
				break
			}
			if x := &next.Items[i]; x.State == ItemRunning && x.WaitDetail == WorkHoldLimits {
				x.WaitDetail = ""
				x.Revision++
				evs = append(evs, newEvent(&next, EventAttemptReleased, x.ID, cmd.CommandRef, cmd.Origin))
			}
		}
	}
	for i := range next.Items {
		if len(evs) >= budget {
			break
		}
		if !next.waitDue(next.Items[i], cmd.NowMs) {
			continue
		}
		kind := EventWaitReconsidered
		if next.obligationDone(next.Items[i]) {
			kind = EventWaitSatisfied
		}
		evs = append(evs, endWait(&next, i, kind, cmd.CommandRef, cmd.Origin))
	}
	// A serving item that waits on a condition of its own while a record for its participant is unread is due as well
	// (servingWakeDue): the tick ends the wait within the same bound, in the order of the participants; a participant that
	// did not fit is reached by the next tick, since the ones woken now wait no longer.
	if next.Work.Coop {
		for _, p := range next.Work.Participants {
			if len(evs) >= budget {
				break
			}
			if ii := next.servingWait(p.ID); ii >= 0 {
				evs = append(evs, endWait(&next, ii, EventWaitSatisfied, cmd.CommandRef, cmd.Origin))
			}
		}
	}
	var outgoing []Outgoing
	if len(evs) == 0 && next.Project != nil {
		evs, outgoing = next.advanceProject(cmd)
	}
	settled, more := next.Settle(s, evs, SettleInput{CommandRef: cmd.CommandRef, Origin: cmd.Origin, NowMs: cmd.NowMs})
	evs = append(evs, more...)
	if len(evs) == 0 {
		return s, nil, nil, nil
	}
	return settled, evs, outgoing, nil
}
