package work

import "github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"

// ItemSplitInto is a superseded root whose work is represented by independent new roots.
const ItemSplitInto ItemState = "split_into"

// WaitAssistantBinding keeps an independent root out of the scheduler until its plan binding commits.
const WaitAssistantBinding WaitReason = "binding_pending"

// EventAssistantRootSplit records the source root and its replacement at one journal position.
const EventAssistantRootSplit EventKind = "assistant_root_split"

// AssistantRoot names an independent root derived from the same owner message.
type AssistantRoot struct {
	ItemID string
	Goal   string
}

// AssistantRootSplit freezes a two-root split of an unstarted owner request.
type AssistantRootSplit struct {
	CommandRef       string
	SourceItemID     string
	ExpectedRevision int64
	Roots            [2]AssistantRoot
}

// SplitAssistantRoot reserves two independent roots while the original is still unstarted.
func (s State) SplitAssistantRoot(cmd AssistantRootSplit) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, threadcore.OriginSystem); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseStopped("assignment split"); err != nil {
		return s, nil, nil, err
	}
	index := s.itemIndex(cmd.SourceItemID)
	if index < 0 {
		return s, nil, nil, ErrNotFound
	}
	source := s.Items[index]
	if source.Revision != cmd.ExpectedRevision {
		return s, nil, nil, StaleRevisionError{Current: cloneItem(source)}
	}
	if !isHumanRoot(source) || source.AuthorID != s.Work.OwnerID || source.AssigneeID != s.Work.RepresentativeID ||
		source.State != ItemReady || source.Attempts != 0 {
		return s, nil, nil, ErrInvalidTransition
	}
	if cmd.Roots[0].ItemID == cmd.Roots[1].ItemID {
		return s, nil, nil, ErrConflict
	}
	for _, root := range cmd.Roots {
		if root.ItemID == "" || root.Goal == "" || s.itemIndex(root.ItemID) >= 0 {
			return s, nil, nil, ErrInvalid
		}
	}
	next := s.clone()
	next.Items[index].State = ItemSplitInto
	next.Items[index].Revision++
	event := newEvent(&next, EventAssistantRootSplit, source.ID, cmd.CommandRef, threadcore.OriginSystem)
	for _, root := range cmd.Roots {
		next.Items = append(next.Items, Item{
			ID: root.ItemID, WorkID: s.Work.ID, Goal: root.Goal, AuthorID: source.AuthorID,
			LeadID: source.LeadID, AssigneeID: source.AssigneeID, AddressedTo: source.AddressedTo,
			SourceMessageID: source.SourceMessageID, Role: source.Role, State: ItemWaiting,
			WaitReason: WaitAssistantBinding, Revision: 1, AcceptedSeq: event.Seq,
		})
	}
	return next, []Event{event}, nil, nil
}

// ResolveAssistantRoot releases or closes one root once its assignment binding resolves.
func (s State) ResolveAssistantRoot(ref, itemID, outcome string) (State, []Event, []Outgoing, error) {
	if err := s.begin(ref, threadcore.OriginSystem); err != nil {
		return s, nil, nil, err
	}
	index := s.itemIndex(itemID)
	if index < 0 {
		return s, nil, nil, ErrNotFound
	}
	item := s.Items[index]
	if s.Stopped() || item.State == ItemStopped {
		if outcome == "binding_rejected" || outcome == "cancelled" {
			return s, nil, nil, nil
		}
		return s, nil, nil, ErrInvalidTransition
	}
	if item.State != ItemWaiting || item.WaitReason != WaitAssistantBinding {
		return s, nil, nil, ErrInvalidTransition
	}
	next := s.clone()
	updated := &next.Items[index]
	updated.Revision++
	updated.WaitReason = ""
	kind := EventWaitSatisfied
	switch outcome {
	case "bound":
		updated.State = ItemReady
	case "binding_rejected", "cancelled":
		updated.State = ItemStopped
		updated.WaitDetail = outcome
		kind = EventItemStopped
	default:
		return s, nil, nil, ErrInvalid
	}
	return next, []Event{newEvent(&next, kind, itemID, ref, threadcore.OriginSystem)}, nil, nil
}

// AcceptAssistantWake readies a bound item for a machine wake without creating a human message.
func (s State) AcceptAssistantWake(ref, itemID string) (State, []Event, []Outgoing, error) {
	if err := s.begin(ref, threadcore.OriginSystem); err != nil {
		return s, nil, nil, err
	}
	if err := s.refuseStopped("assignment wake"); err != nil {
		return s, nil, nil, err
	}
	index := s.itemIndex(itemID)
	if index < 0 {
		return s, nil, nil, ErrNotFound
	}
	item := s.Items[index]
	if !isHumanRoot(item) || item.AssigneeID != s.Work.RepresentativeID {
		return s, nil, nil, ErrForbidden
	}
	switch item.State {
	case ItemReady:
		return s, nil, nil, nil
	case ItemWaiting:
		if item.WaitReason != WaitCondition {
			return s, nil, nil, ErrInvalidTransition
		}
	case ItemDone:
	default:
		return s, nil, nil, ErrInvalidTransition
	}
	next := s.clone()
	if item.State == ItemDone {
		next.Items[index].Attempts = 0
	}
	ev := endWait(&next, index, EventWaitSatisfied, ref, threadcore.OriginSystem)
	return next, []Event{ev}, nil, nil
}
