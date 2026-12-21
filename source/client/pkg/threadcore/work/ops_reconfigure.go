package work

import (
	"fmt"
	"slices"
)

// Reconfigure replaces the configuration of a registered work with a new revision of its assembly (AFD A3: adding a
// participant to a running work is a new revision and a new registration). The identity of the work, its owner and
// its items, attempts, questions and messages stay as they are, and so does the Snapshot frozen with every attempt:
// an attempt scheduled before the change is resent with its old revision, role and data layer (B4 N3). Only the
// attempts scheduled after the change use the new configuration.
//
// The same configuration again changes nothing and journals nothing. A configuration with the revision of the
// registered one but another content is a conflict, because a revision names one configuration. The identifier
// and the owner of the work cannot change. A participant who is removed, or whose agent changes, or who no longer
// holds the role of an unfinished item assigned to or led by it, is a conflict: finish or stop that item first.
//
// The conditions of an unfinished item are not changed silently (contract section 5, B6): while an item of a role
// is unfinished, the review policy of that role keeps its reviewing role, and Limits.MaxReviewRounds does not fall.
// The policy is read from the current configuration when a result is recorded, so this keeps the review of a result
// that an attempt scheduled under the old revision delivers, and the reviewing role of an existing review item.
// A policy that no unfinished item uses may change freely.
func (s State) Reconfigure(cmd ReconfigureInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if err := validateWork(cmd.Work); err != nil {
		return s, nil, nil, err
	}
	if cmd.Work.ID != s.Work.ID {
		return s, nil, nil, fmt.Errorf("%w: the state belongs to work %q", ErrConflict, s.Work.ID)
	}
	if cmd.Work.OwnerID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: the owner of work %q cannot change", ErrConflict, s.Work.ID)
	}
	if cmd.Work.LocalOnly != s.Work.LocalOnly {
		return s, nil, nil, fmt.Errorf("%w: the Work's execution boundary cannot change in a reconfiguration", ErrConflict)
	}
	if sameConfig(s.Work, cmd.Work) {
		return s, nil, nil, nil
	}
	if cmd.Work.ConfigRevision == s.Work.ConfigRevision {
		return s, nil, nil, fmt.Errorf("%w: revision %q of work %q is registered with another configuration", ErrConflict, s.Work.ConfigRevision, s.Work.ID)
	}
	if err := s.checkReconfigure(cmd.Work); err != nil {
		return s, nil, nil, err
	}
	next := s.clone()
	next.Work = cloneWork(cmd.Work)
	// The policy of sessions at their budget is the cooperator's choice, not configuration (IMPL-072 A2): the new revision keeps it.
	next.Work.SessionPolicy = s.Work.SessionPolicy
	// A new revision starts the sessions of tasks anew (IMPL-072, D-148; review of 17 November): the local Work does not hold what the revision of
	// the assembly fixes (the models, the instructions and the tools of the participants), so a revision of the same Work may still change them.
	// Only the owner's change of the policy knows that it changes at most the memory of a task, and it keeps the sessions itself
	// (workruntime registerPolicy).
	next.Work.SessionRevision = ""
	// A local agent only sees records addressed to its current identity. The next event is the reconfiguration itself.
	for i := range next.Work.Participants {
		p := &next.Work.Participants[i]
		old, found := s.participant(p.ID)
		p.InboxCursor = old.InboxCursor
		if s.Work.LocalOnly && (!found || old.AgentID != p.AgentID) {
			p.InboxCursor = s.NextSeq - 1
		}
	}
	ev := newEvent(&next, EventWorkReconfigured, "", cmd.CommandRef, cmd.Origin)
	return next, []Event{ev}, nil, nil
}

// checkReconfigure refuses a configuration that would take the ground from an unfinished item.
func (s State) checkReconfigure(w Work) error {
	reviewed := false
	for _, it := range s.Items {
		if it.State == ItemDone || it.State == ItemStopped || it.State == ItemFailed || it.State == ItemSplitInto {
			continue
		}
		for _, id := range []string{it.AssigneeID, it.LeadID} {
			if id == "" {
				continue
			}
			old, _ := s.participant(id)
			i := slices.IndexFunc(w.Participants, func(p Participant) bool { return p.ID == id })
			if i < 0 {
				return fmt.Errorf("%w: participant %q has the unfinished item %q", ErrConflict, id, it.ID)
			}
			now := w.Participants[i]
			if now.AgentID != old.AgentID {
				return fmt.Errorf("%w: the agent of participant %q cannot change while item %q is unfinished", ErrConflict, id, it.ID)
			}
			if id == it.AssigneeID && it.Role != "" && !slices.Contains(now.Roles, it.Role) {
				return fmt.Errorf("%w: participant %q no longer holds role %q of the unfinished item %q", ErrConflict, id, it.Role, it.ID)
			}
		}
		if q := s.reviewBy(it.Role); q != "" {
			reviewed = true
			if now := slices.IndexFunc(w.Roles, func(spec RoleSpec) bool { return spec.Key == it.Role }); now < 0 || w.Roles[now].ReviewBy != q {
				return fmt.Errorf("%w: role %q of the unfinished item %q keeps its review by role %q", ErrConflict, it.Role, it.ID, q)
			}
		}
	}
	if reviewed && w.Limits.MaxReviewRounds < s.Work.Limits.MaxReviewRounds {
		return fmt.Errorf("%w: the review rounds of work %q cannot fall while a reviewed item is unfinished", ErrConflict, s.Work.ID)
	}
	return nil
}
