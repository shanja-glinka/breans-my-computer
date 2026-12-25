package work

import (
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// IsLocalCooperator reports whether id was explicitly selected to coordinate
// this local Work. It does not consult the credentials of the requesting caller.
func (s State) IsLocalCooperator(id string) bool {
	return id != "" && s.Work.LocalOnly && id == s.Work.LocalCooperatorID
}

// LocalCoordinationItem is an item visible to the local cooperator and the
// operations its current Work state permits. A mutation still checks its revision.
type LocalCoordinationItem struct {
	Item     Item
	Assign   bool
	Delegate bool
}

// LocalCoordination returns one page of items that the selected cooperator can
// see. Items outside its own assignments, their subtrees and obstructed roots
// of people are excluded.
func (s State) LocalCoordination(actor string, after int64, limit int) ([]LocalCoordinationItem, error) {
	if !s.IsLocalCooperator(actor) {
		return nil, ErrForbidden
	}
	var out []LocalCoordinationItem
	for i, item := range s.Items {
		if item.AcceptedSeq <= after || !openItem(item) {
			continue
		}
		assign := s.canCooperatorAssign(AssignInput{ActorID: actor, Origin: threadcore.OriginAgent}, i)
		if item.AssigneeID != actor && !assign {
			continue
		}
		out = append(out, LocalCoordinationItem{
			Item:     cloneItem(item),
			Assign:   !s.Stopped() && assign && assignable(item) && !item.kind().SelfClosing(),
			Delegate: !s.Stopped() && canLocalCooperatorDelegate(item, actor),
		})
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// LocalDelegationInput specifies one direct child for a human assignment of
// the local cooperator. No managed attempt or service identity is fabricated.
type LocalDelegationInput struct {
	CommandRef       string
	ActorID          string
	ParentID         string
	ExpectedRevision int64
	Part             DelegatePart
}

// DelegateLocal hands part of an owned, ready or dependency-waiting Work task
// to one other ordinary member, under the same dependency and role rules as
// delegation from a managed attempt.
func (s State) DelegateLocal(cmd LocalDelegationInput) (State, []Event, []Outgoing, error) {
	origin := threadcore.OriginAgent
	if err := s.begin(cmd.CommandRef, origin); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseStopped("delegation"); err != nil {
		return s, nil, nil, err
	}
	if !s.IsLocalCooperator(cmd.ActorID) {
		return s, nil, nil, ErrForbidden
	}
	return s.delegateGrantedTask(cmd, "")
}

// ManagedDelegationInput freezes the registered identities, roles and managed revision selected by the owner.
type ManagedDelegationInput struct {
	LocalDelegationInput
	Revision, ActorAgentID, ActorRole, TargetAgentID string
}

// DelegateManaged applies a leased native action to one ordinary participant's eligible managed task.
func (s State) DelegateManaged(cmd ManagedDelegationInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, threadcore.OriginAgent); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseStopped("delegation"); err != nil {
		return s, nil, nil, err
	}
	if s.Work.LocalOnly || cmd.Revision == "" || s.Work.ConfigRevision != cmd.Revision || cmd.ActorID == s.Work.RepresentativeID {
		return s, nil, nil, ErrForbidden
	}
	actor, err := s.AgentPostParticipant(cmd.ActorID)
	if err != nil {
		return s, nil, nil, err
	}
	target, err := s.AgentPostParticipant(cmd.Part.TargetID)
	if err != nil {
		return s, nil, nil, err
	}
	if actor.AgentID != cmd.ActorAgentID || target.AgentID != cmd.TargetAgentID || actor.AgentID == target.AgentID ||
		cmd.ActorRole == "" || cmd.Part.Role == "" || cmd.ActorID == cmd.Part.TargetID {
		return s, nil, nil, ErrForbidden
	}
	if _, err := s.roleFor(cmd.ActorID, cmd.ActorRole, ""); err != nil {
		return s, nil, nil, err
	}
	return s.delegateGrantedTask(cmd.LocalDelegationInput, cmd.ActorRole)
}

func (s State) delegateGrantedTask(cmd LocalDelegationInput, actorRole string) (State, []Event, []Outgoing, error) {
	pi := s.itemIndex(cmd.ParentID)
	if pi < 0 {
		return s, nil, nil, fmt.Errorf("%w: parent task %q", ErrNotFound, cmd.ParentID)
	}
	parent, part := s.Items[pi], cmd.Part
	if !canLocalCooperatorDelegate(parent, cmd.ActorID) || actorRole != "" && parent.Role != actorRole {
		return s, nil, nil, fmt.Errorf("%w: a local cooperator delegates only its own ready task or one waiting on parts", ErrForbidden)
	}
	if parent.Revision != cmd.ExpectedRevision {
		return s, nil, nil, StaleRevisionError{Current: cloneItem(parent)}
	}
	if part.ChildItemID == "" || strings.TrimSpace(part.Goal) == "" || len(part.Goal) > MaxTextBytes || len(part.After) != 0 ||
		len(parent.DependsOn) >= MaxDependsOn || s.depth(pi) >= MaxDelegationDepth {
		return s, nil, nil, fmt.Errorf("%w: a local delegation needs one bounded goal within the Work depth and dependency limits", ErrInvalid)
	}
	if s.itemIndex(part.ChildItemID) >= 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q exists", ErrConflict, part.ChildItemID)
	}
	target, found := s.participant(part.TargetID)
	if !found || target.kind().Service() || target.ID == cmd.ActorID || target.ID == s.Work.OwnerID || strings.HasPrefix(target.ID, ServiceIDPrefix) {
		return s, nil, nil, fmt.Errorf("%w: a local cooperator delegates to another ordinary team agent", ErrForbidden)
	}
	role, err := s.roleFor(part.TargetID, part.Role, "")
	if err != nil {
		return s, nil, nil, err
	}
	part.Role = role
	return s.clone().applyDelegation(pi, cmd.ActorID, "", DelegatePartsInput{
		CommandRef: cmd.CommandRef, Origin: threadcore.OriginAgent, Parts: []DelegatePart{part},
	})
}

func canLocalCooperatorDelegate(item Item, actor string) bool {
	return item.AssigneeID == actor && item.kind() == ItemKindTask &&
		(item.State == ItemReady || item.State == ItemWaiting && item.WaitReason == WaitDependency)
}
