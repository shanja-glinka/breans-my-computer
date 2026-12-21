package agent

import (
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
)

// Lifecycle is where an agent stands in its archive and deletion path (D-149, the owner's requirement of 17 November
// 2026). It is independent of [Agent.Enabled] and [Agent.Visibility]: an archived or deleted agent keeps both
// switches, so the instances it already has (participations of threads, members of running works, open personal
// conversations, pinned versions in pool teams) go on exactly as before; what changes is that it is no longer offered
// anywhere and that no new instance of it is created.
type Lifecycle string

// Supported lifecycle states.
const (
	// LifecycleActive is an ordinary agent: listed, offered and usable for new instances.
	LifecycleActive Lifecycle = "active"
	// LifecycleArchived is hidden from catalogues, pickers, search and publication; only its owner sees it, in the
	// archive, and may return it. Existing instances keep working; new ones are refused with [ErrArchived].
	LifecycleArchived Lifecycle = "archived"
	// LifecycleDeleted is final: nobody sees the agent anywhere, the archive included, and no new session of it
	// starts. Existing instances finish the sessions they already have; history keeps its snapshot of name and avatar.
	LifecycleDeleted Lifecycle = "deleted"
)

// ParseLifecycle converts a stored string. An empty string is [LifecycleActive] (a row written before migration
// 00126 has no other state); an unknown value is a validation error.
func ParseLifecycle(raw string) (Lifecycle, error) {
	switch l := Lifecycle(raw); l {
	case "":
		return LifecycleActive, nil
	case LifecycleActive, LifecycleArchived, LifecycleDeleted:
		return l, nil
	default:
		return "", newValidationError("lifecycle", fmt.Sprintf("unknown value %q", raw))
	}
}

// IsActive reports whether the agent may be offered and get new instances. The zero value counts as active, the same
// as an empty stored value, so an [Agent] built without a lifecycle is never hidden by accident.
func (l Lifecycle) IsActive() bool { return l == "" || l == LifecycleActive }

// IsDeleted reports whether the agent is deleted for good.
func (l Lifecycle) IsDeleted() bool { return l == LifecycleDeleted }

// RefuseNewInstance is the storage's half of [Access.AuthorizeNewUse] (D-149): the state read under the lock of the agent row, inside
// the transaction that writes a NEW instance (a participation of a thread, a published team), so an archive or a deletion committed
// after the use case's own check is not missed. A deleted agent is [ErrNotFound], an archived one [ErrArchived]; nil otherwise.
func (l Lifecycle) RefuseNewInstance() error {
	switch {
	case l.IsDeleted():
		return ErrNotFound
	case !l.IsActive():
		return ErrArchived
	default:
		return nil
	}
}

// LifecycleAction is one change the owner asks of the lifecycle.
type LifecycleAction string

// Supported lifecycle actions.
const (
	ActionArchive   LifecycleAction = "archive"
	ActionUnarchive LifecycleAction = "unarchive"
	ActionDelete    LifecycleAction = "delete"
)

// Next returns the state the action leads to from l, or [ErrLifecycleState] when the action does not apply: an agent
// is archived only when active, returned or deleted only from the archive. A deleted agent is [ErrNotFound] for every
// action, as it is for every other reader.
func (l Lifecycle) Next(action LifecycleAction) (Lifecycle, error) {
	if l.IsDeleted() {
		return "", ErrNotFound
	}
	switch action {
	case ActionArchive:
		if l.IsActive() {
			return LifecycleArchived, nil
		}
	case ActionUnarchive:
		if l == LifecycleArchived {
			return LifecycleActive, nil
		}
	case ActionDelete:
		if l == LifecycleArchived {
			return LifecycleDeleted, nil
		}
	default:
		return "", newValidationError("action", fmt.Sprintf("unknown value %q", action))
	}
	return "", ErrLifecycleState
}

// LifecycleChange is a stored transition: the state before it (the storage applies it only while the row still holds
// From) and after it, with the moment it happened.
type LifecycleChange struct {
	AgentID string
	From    Lifecycle
	To      Lifecycle
	At      time.Time
}

// AuthorizeLifecycle checks that actor may archive, return or delete a: only the owner of the agent (D-149; an
// administrator manages the agent but does not remove it from its owner's catalogue). A deleted agent and a private
// agent actor may not see are [ErrNotFound]; a visible agent of someone else is [ErrNotOwner].
//
// A system agent (the computer cooperator, D-153) lives and goes with what owns it, never by these actions: its owner may
// change only its executor and model (as for its profile, [ErrNotOwner]).
func (ac Access) AuthorizeLifecycle(a Agent, actor user.User) error {
	if a.Lifecycle.IsDeleted() {
		return ErrNotFound
	}
	if actor.ID != "" && actor.ID == a.OwnerID {
		if a.SystemRole != "" || a.SourceAgentID != "" {
			return ErrNotOwner
		}
		return nil
	}
	if !ac.CanSee(a, actor) {
		return ErrNotFound
	}
	return ErrNotOwner
}

// CanOffer reports whether a may be offered to actor as a candidate for a new instance (a catalogue of agents to
// connect, a picker of a pool or work constructor): connectable and active.
func (ac Access) CanOffer(a Agent, actor user.User) bool {
	return a.Lifecycle.IsActive() && ac.CanConnect(a, actor)
}

// AuthorizeNewUse checks that actor may create a NEW instance of a: connect it to a thread, put it into a pool or a
// work team, start a conversation with it. A deleted agent is [ErrNotFound], as an unknown one; otherwise the
// connection rule applies ([Access.AuthorizeConnect]) and an archived agent is [ErrArchived]. Running an instance that
// already exists never asks this: it keeps [Access.AuthorizeConnect] and [Participant.MayRun].
func (ac Access) AuthorizeNewUse(a Agent, actor user.User) error {
	if a.Lifecycle.IsDeleted() {
		return ErrNotFound
	}
	if err := ac.AuthorizeConnect(a, actor); err != nil {
		return err
	}
	if !a.Lifecycle.IsActive() {
		return ErrArchived
	}
	return nil
}
