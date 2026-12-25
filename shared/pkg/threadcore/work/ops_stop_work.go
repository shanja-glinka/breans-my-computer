package work

import (
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// StopWork stops the whole work at the word of its owner, when the owner deleted the conversation of the work (IMPL-072, P9 of 17
// November: the cooperators of a deleted conversation went on waking up by their timers). The mark of the work (StoppedSeq) stops it at
// once: from then on the work takes no message, clarification or exchange (CodeWorkStopped), Schedule starts nothing, no wait wakes and no
// hold ends into a turn, and Settle raises no signal. The open items then stop as Stop stops one, in portions of at most MaxStopsPerStep: a
// running item becomes stopping and its attempt gets a cancel request, so a running turn ends the usual way, and every other open item,
// waiting ones included, becomes stopped. The running items come first, so their turns are asked to cancel by this command, then the items
// that wait for an answer to a question (a window of the person may be open on one); what does not
// fit is stopped by the next ticks (Due is true while an open item is left, and Tick stops the next portion), so one transition never
// changes more entities than the journal takes however many items the work has. The confirmations of the stopping attempts and their late
// reports are taken as for a stopped item. Nothing of the history is removed. Stopping a stopped work again changes nothing, so the command
// may be delivered twice.
func (s State) StopWork(cmd StopWorkInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ActorID == "" || cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: only the owner stops the work", ErrForbidden)
	}
	if s.Stopped() {
		return s, nil, nil, nil
	}
	next := s.clone()
	ev := newEvent(&next, EventWorkStopped, "", cmd.CommandRef, cmd.Origin)
	next.StoppedSeq = ev.Seq
	more, outs := next.stopPortion(cmd.CommandRef, cmd.Origin)
	return next, append([]Event{ev}, more...), outs, nil
}

// MaxStopsPerStep bounds the open items one transition of a stopped work stops (StopWork, then Tick), so its entities stay within the
// bounds of the journal (workbridgev1.MaxPayloadListEntries entities of a kind, and the bytes of one event) however many items the work has.
const MaxStopsPerStep = MaxWakesPerTick

// stopPortion stops at most MaxStopsPerStep open items of a stopped work, the running ones first and then the others in the order of the
// items, and returns their events and the cancel requests of the running ones.
func (s *State) stopPortion(ref string, origin threadcore.Origin) ([]Event, []Outgoing) {
	var evs []Event
	var outs []Outgoing
	// Running items first, then the items that wait for an answer to a question of the person (a window may be open on it: the owner is shown it
	// as answerable until its item stops), then the rest in the order of the items.
	rank := func(it Item) int {
		switch {
		case it.State == ItemRunning:
			return 0
		case it.State == ItemWaiting && it.WaitReason == WaitQuestion:
			return 1
		}
		return 2
	}
	for phase := range 3 {
		for i := range s.Items {
			if len(evs) == MaxStopsPerStep {
				return evs, outs
			}
			if !openItem(s.Items[i]) || rank(s.Items[i]) != phase {
				continue
			}
			stopped, out := stopOne(s, i, ref, origin)
			evs = append(evs, stopped)
			if out != nil {
				outs = append(outs, *out)
			}
		}
	}
	return evs, outs
}

// ExecutionStopped reports the durable owner stop that applies to this
// assignment, even if the bounded sweep has not reached it yet. The owner's
// project stop confirmation and status requests still have to be delivered.
func (s State) ExecutionStopped(itemID string) bool {
	if s.Stopped() {
		return true
	}
	if s.Project == nil || !s.Project.Paused {
		return false
	}
	i := s.itemIndex(itemID)
	return i >= 0 && s.projectHeld(i)
}

// StopAttemptOfStoppedWork stops, in a stopped work or project, the running item of the open attempt of the execution request at once, as Stop
// stops one: the item becomes stopping and its attempt gets a cancel request. The delivery of the outbox asks it before it would hand an execute
// request to the executor (review of the stop, 17 November: a turn whose item the portions of the stop had not reached yet could start between
// them), so no turn of a stopped work starts and its attempt ends the usual way. A work that is not stopped, an attempt that is not open, and an
// item that is no longer running on it change nothing, so a repeated delivery is harmless.
func (s State) StopAttemptOfStoppedWork(cmd StopAttemptOfStoppedWorkInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if !s.Stopped() && (s.Project == nil || !s.Project.Paused) {
		return s, nil, nil, nil
	}
	for _, a := range s.Attempts {
		if a.ExecutionRequestID != cmd.ExecutionRequestID || a.Outcome != OutcomeOpen || !s.ExecutionStopped(a.ItemID) {
			continue
		}
		i := s.itemIndex(a.ItemID)
		if i < 0 || s.Items[i].State != ItemRunning || s.Items[i].Generation != a.Generation {
			return s, nil, nil, nil
		}
		next := s.clone()
		ev, out := stopOne(&next, i, cmd.CommandRef, cmd.Origin)
		var outs []Outgoing
		if out != nil {
			outs = append(outs, *out)
		}
		return next, []Event{ev}, outs, nil
	}
	return s, nil, nil, nil
}

// stopLeft reports whether a stopped work still has an open item its stop did not reach (stopPortion).
func (s State) stopLeft() bool {
	return slices.ContainsFunc(s.Items, openItem)
}

// Stopped reports whether the owner stopped the whole work (StopWork).
func (s State) Stopped() bool {
	return s.StoppedSeq > 0
}

// refuseStopped refuses what would give a stopped work something to do.
func (s State) refuseStopped(what string) error {
	if s.Stopped() {
		return coded(ErrInvalidTransition, CodeWorkStopped, "the owner stopped the work; it takes no %s", what)
	}
	return nil
}
