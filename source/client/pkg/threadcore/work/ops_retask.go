package work

import "fmt"

// Retask rewrites the goal of a task nobody has started (IMPL-070, D-126: the cooperator keeps the board and edits its
// tasks). The owner rewrites any such task, the cooperator a task below an item of its own. Only a task changes: an inbox
// or coordination item has no goal of this kind, a review item repeats the goal it reviews, and the goal of a fix is the
// remarks of its reviewer. A task that has had an attempt keeps its goal, because a result was or is being written for it;
// the cooperator stops it and posts another. The expected revision is checked as in Assign, and the task keeps its place
// in the queue, its role, its executor and the tasks it follows.
func (s State) Retask(cmd RetaskInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ItemID == "" || cmd.Goal == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: a new goal needs an item, a text and an actor", ErrInvalid)
	}
	if len(cmd.Goal) > MaxTextBytes {
		return s, nil, nil, fmt.Errorf("%w: a goal is longer than %d bytes", ErrInvalid, MaxTextBytes)
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	switch {
	case cmd.ActorID == s.Work.OwnerID:
	case cmd.ActorID == CooperatorID && s.cooperator() == CooperatorID && s.inCooperatorSubtree(ii):
	default:
		return s, nil, nil, fmt.Errorf("%w: %q rewrites a task neither as the owner nor as the cooperator below its own item", ErrForbidden, cmd.ActorID)
	}
	it := s.Items[ii]
	if it.Revision != cmd.ExpectedRevision {
		return s, nil, nil, StaleRevisionError{Current: cloneItem(it)}
	}
	if it.kind() != ItemKindTask || it.ReviewOf != "" || it.FixOf != "" {
		return s, nil, nil, fmt.Errorf("%w: item %q is not a task whose goal can be rewritten", ErrInvalid, it.ID)
	}
	projectWait := it.State == ItemWaiting && (it.WaitReason == WaitProjectPaths || it.WaitReason == WaitProjectExchange)
	if it.State != ItemAccepted && it.State != ItemReady && !projectWait {
		return s, nil, nil, fmt.Errorf("%w: item %q is %s and keeps its goal", ErrInvalidTransition, it.ID, it.State)
	}
	for _, a := range s.Attempts {
		if a.ItemID == it.ID {
			return s, nil, nil, fmt.Errorf("%w: item %q has had an attempt and keeps its goal", ErrInvalidTransition, it.ID)
		}
	}
	next := s.clone()
	x := &next.Items[ii]
	x.Goal = cmd.Goal
	x.Revision++
	if x.WaitReason == WaitProjectExchange {
		next.retaskWithProjectHandoff(cmd)
	}
	return next, []Event{newEvent(&next, EventItemRetasked, x.ID, cmd.CommandRef, cmd.Origin)}, nil, nil
}
