package work

import (
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// PauseCooperatorInput is the command of the owner that pauses the cooperator of the work.
type PauseCooperatorInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ActorID    string
}

// ResumeCooperatorInput is the command of the owner that runs the cooperator of the work again.
type ResumeCooperatorInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ActorID    string
}

// ownerOfCooperator checks the actor of a command on the cooperator: it is the owner of the work, never a participant of it
// (the cooperator does not pause or resume itself), and the work has a cooperator.
func (s State) ownerOfCooperator(actorID, verb string) error {
	if actorID == "" {
		return fmt.Errorf("%w: %s the cooperator needs an actor", ErrInvalid, verb)
	}
	if actorID != s.Work.OwnerID {
		return fmt.Errorf("%w: only the owner %ss the cooperator", ErrForbidden, verb)
	}
	if s.cooperator() == "" {
		return fmt.Errorf("%w: the work has no cooperator to %s", ErrInvalid, verb)
	}
	return nil
}

// PauseCooperator pauses the cooperator of the work at the word of its owner: its coordination item does not start, while
// every other item of the team goes on. Only the owner does it; any other actor is refused with ErrForbidden, and a work
// without a cooperator with ErrInvalid. The pause is the one the core sets after idle turns (Paused) with the mark of the
// owner (OwnerPaused), which neither a signal, nor a message of a person, nor a review lifts: only ResumeCooperator does.
// A cooperator the owner paused already is refused with CodeAlreadyPaused (ErrInvalidTransition) and nothing changes. A
// cooperator the core paused itself becomes the owner's to resume.
func (s State) PauseCooperator(cmd PauseCooperatorInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if err := s.ownerOfCooperator(cmd.ActorID, "pause"); err != nil {
		return s, nil, nil, err
	}
	if s.Progress != nil && s.Progress.OwnerPaused {
		return s, nil, nil, OwnerRefusal(CodeAlreadyPaused)
	}
	next := s.clone()
	p := next.progress()
	p.Paused, p.OwnerPaused = true, true
	return next, []Event{newEvent(&next, EventCooperatorPaused, "", cmd.CommandRef, cmd.Origin)}, nil, nil
}

// ResumeCooperator runs the cooperator of the work again at the word of its owner, whatever paused it: the pause of the owner,
// the pause after idle turns and the escalation of a failed review all end, and the idle count starts again. The signals seen,
// the sequence of the last progress, the counters and the history stay. Only the owner does it (ErrForbidden for any other
// actor, ErrInvalid for a work without a cooperator). A cooperator that is not paused is refused with CodeNotPaused
// (ErrInvalidTransition): the command changes nothing, and the owner reads that there was nothing to lift.
func (s State) ResumeCooperator(cmd ResumeCooperatorInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if err := s.ownerOfCooperator(cmd.ActorID, "resume"); err != nil {
		return s, nil, nil, err
	}
	if p := s.Progress; p == nil || !p.Paused && !p.OwnerPaused && !p.Escalated {
		return s, nil, nil, OwnerRefusal(CodeNotPaused)
	}
	next := s.clone()
	p := next.progress()
	p.Paused, p.OwnerPaused, p.Escalated, p.Idle = false, false, false, 0
	return next, []Event{newEvent(&next, EventCooperatorResumed, "", cmd.CommandRef, cmd.Origin)}, nil, nil
}
