package agent

import "github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"

// Access is the single owner of the agent ownership and visibility rules of
// block E (IMPL-037, AGENTS.md «creator and owner of an agent, publicity and
// enabled state»): a private agent is visible only to its owner and
// administrators; a public agent is visible to every approved user but
// editable only by its owner or an administrator; only a visible, enabled
// agent may be connected to a thread. Visibility and Enabled never
// substitute for one another: a public agent may be disabled, a private one
// may be enabled. Every scenario asks Access and never re-implements these
// checks.
type Access struct{}

// CanSee reports whether actor may see a in a catalogue listing or read its
// detail: the owner, an administrator, or anyone when a is public.
// A system agent is visible only to its owner, including for administrators.
func (Access) CanSee(a Agent, actor user.User) bool {
	if a.SourceAgentID != "" {
		return actor.ID != "" && actor.ID == a.OwnerID && a.Lifecycle.IsActive() && a.DetachedAt.IsZero()
	}
	if a.SystemRole != "" {
		return actor.ID != "" && actor.ID == a.OwnerID
	}
	return a.Visibility == VisibilityPublic || actor.OwnsOrAdministers(a.OwnerID)
}

// CanList reports whether actor may find a in the agent catalogue (D-123,
// refining D-64): the owner and an administrator always, anyone else only
// a public enabled agent. A disabled agent is absent for everyone else, in
// the catalogue as in every list that offers agents; its history and the
// messages it already wrote stay where they were. The storage queries of
// the catalogue apply the same predicate before the page limit. System
// agents never appear in any listing, including the owner's.
func (Access) CanList(a Agent, actor user.User) bool {
	if a.SystemRole != "" || !a.Lifecycle.IsActive() {
		// System agents are never listed; D-149: an archived agent is listed only in its owner's archive, a deleted one nowhere.
		return false
	}
	if a.SourceAgentID != "" {
		return (Access{}).CanSee(a, actor)
	}
	return actor.OwnsOrAdministers(a.OwnerID) || (a.Visibility == VisibilityPublic && a.Enabled)
}

// CanManage reports whether actor may change a's profile, visibility,
// enabled switch or behaviour: the owner or an administrator. System agents
// exclude administrators; their use cases restrict owners to runtime edits.
func (Access) CanManage(a Agent, actor user.User) bool {
	if a.SourceAgentID != "" {
		return actor.ID != "" && actor.ID == a.OwnerID && a.Lifecycle.IsActive() && a.DetachedAt.IsZero()
	}
	if a.SystemRole != "" {
		return actor.ID != "" && actor.ID == a.OwnerID
	}
	return actor.OwnsOrAdministers(a.OwnerID)
}

// CanConnect reports whether actor may add a as a new participant of a
// thread or find it offered as a candidate to connect: a may not be
// enabled without being visible to actor. System agents cannot be connected.
func (Access) CanConnect(a Agent, actor user.User) bool {
	return a.SystemRole == "" && a.Enabled && (Access{}).CanSee(a, actor)
}

// AuthorizeManage checks that actor may change a. It returns [ErrNotFound]
// for a private agent actor may not even see, indistinguishable from an
// unknown id, and [ErrNotOwner] for a visible agent actor does not own and
// is not an administrator for.
func (ac Access) AuthorizeManage(a Agent, actor user.User) error {
	if ac.CanManage(a, actor) {
		return nil
	}
	if !ac.CanSee(a, actor) {
		return ErrNotFound
	}
	return ErrNotOwner
}

// AuthorizeConnect checks that actor may connect a to a thread. It returns
// [ErrNotFound] when a is invisible to actor (a private agent actor does
// not own, indistinguishable from an unknown id) and [ErrDisabled] for a
// visible but disabled agent.
func (ac Access) AuthorizeConnect(a Agent, actor user.User) error {
	if !ac.CanSee(a, actor) {
		return ErrNotFound
	}
	if a.SystemRole != "" {
		return ErrNotOwner
	}
	if !a.Enabled {
		return ErrDisabled
	}
	return nil
}

// CanDeliverPackage reports whether a's imitation package — the package
// text and the character traits derived from its profile — may reach a
// thread authored by recipient (AP-I11 of IMPL-040): for the owner or an
// administrator, and for anyone while a is public and enabled. It never
// decides whether the participation runs: a stranger's thread keeps running
// its pinned version, only without the package
// ([Behavior.WithoutPersonaPackage]); whether the participation may run at
// all is [Participant.MayRun]'s separate question.
func (ac Access) CanDeliverPackage(a Agent, recipient user.User) bool {
	if a.SystemRole != "" {
		return ac.CanManage(a, recipient)
	}
	return ac.CanManage(a, recipient) || (a.Visibility == VisibilityPublic && a.Enabled)
}

// CanPersonalize grants the use of an ordinary available community agent only.
func (Access) CanPersonalize(a Agent, actor user.User) bool {
	return actor.IsApproved() && actor.ID != "" && a.ID != "" && actor.ID != a.OwnerID &&
		a.SourceAgentID == "" && a.SystemRole == "" && a.Enabled && a.Lifecycle.IsActive() && a.Visibility == VisibilityPublic
}
