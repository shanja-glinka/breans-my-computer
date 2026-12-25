package work

import (
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// The resource of a work (IMPL-071, D-143): what the work cannot go on without. One kind is made: the box, the copy of the project
// of the owner on a branch of its own. The record lives in the state of the work, so it survives a restart and its changes are events
// of the journal that reach the site with the others.

// ResourceBox is the kind of the copy of a project (D-141).
const ResourceBox = "box"

// ResourceState is where the resource stands. A failed operation is not a state: it is the outcome of the last operation.
type ResourceState string

// States of a resource.
const (
	// ResourceActive is a copy that exists on the disk and may be used.
	ResourceActive ResourceState = "active"
	// ResourceReleasing is a copy being taken away: from its record on no move that needs the folder starts.
	ResourceReleasing ResourceState = "releasing"
	// ResourceOpening is a copy being made again from its branch.
	ResourceOpening ResourceState = "opening"
	// ResourceReleased is a work whose copy is gone and whose branch remains.
	ResourceReleased ResourceState = "released"
)

// Reasons a resource is blocked: the folder is not used until the owner acts (D-143, the folder gate).
const (
	// BlockForeignDirectory is a directory of the path that is not the one the record names.
	BlockForeignDirectory = "foreign_directory"
	// BlockIdentityUnknown is a record whose identity could not be proven.
	BlockIdentityUnknown = "identity_unknown"
	// BlockPathTaken is a path another directory holds when the copy is to be opened.
	BlockPathTaken = "path_taken"
	// BlockStaleRegistration is a registration of a worktree that git keeps for a directory that is gone and that is not proven this work's.
	BlockStaleRegistration = "stale_registration"
	// BlockHeadChanged is a copy whose head is no longer the branch of the record: the owner changed the branch by hand. The folder is not used
	// until the owner returns to the branch and checks the folder again, or binds the folder again.
	BlockHeadChanged = "head_changed"
)

// Kinds and outcomes of the last operation of a resource.
const (
	// ResourceOpRelease is the operation that takes the copy away.
	ResourceOpRelease = "release"
	// ResourceOpOpen is the operation that makes the copy again from its branch.
	ResourceOpOpen = "open"
	// ResourceOutcomePending is an operation not finished.
	ResourceOutcomePending = "pending"
	// ResourceOutcomeDone is an operation that did what it was for.
	ResourceOutcomeDone = "done"
	// ResourceOutcomeRefused is an operation that stopped without a change; its Reason says why.
	ResourceOutcomeRefused = "refused"
)

// Reasons a release is refused, besides the Block words and the words of the disk checks of the computer.
const (
	// ReleaseOpenTasks is a work with a task that is accepted, ready, running, waiting, submitted or stopping.
	ReleaseOpenTasks = "open_tasks"
	// ReleaseOpenTurns is a work with a move open.
	ReleaseOpenTurns = "open_turns"
	// ReleaseNeighbourWork is another active work bound to a folder of the same repository.
	ReleaseNeighbourWork = "neighbour_work"
	// ReleaseTreeNotClean is a copy with changes git sees.
	ReleaseTreeNotClean = "tree_not_clean"
	// ReleaseOtherBranch is a copy whose head is another branch.
	ReleaseOtherBranch = "other_branch"
	// ReleaseBranchMissing is a branch that is gone or has no commit.
	ReleaseBranchMissing = "branch_missing"
	// ReleaseTerminalOpen is a terminal of the work that lives or starts.
	ReleaseTerminalOpen = "terminal_open"
	// ReleaseTerminalUnknown is a terminal whose start has no known outcome.
	ReleaseTerminalUnknown = "terminal_unknown"
	// ReleaseNotActive is a resource that is not active.
	ReleaseNotActive = "not_active"
	// ReleaseBlocked is a resource the folder gate holds.
	ReleaseBlocked = "blocked"
	// ReleaseNeedsOwner is the reason of a release the cooperator asked for when the copy holds anything but the clean tracked tree: untracked
	// or ignored data goes with the copy, and only the owner, shown the list, may remove that.
	ReleaseNeedsOwner = "needs_owner"
	// ReleaseDirtyIgnored is a copy that holds data git does not track while the cooperator or the setting asks for the release: only the
	// owner, shown the list, may remove that.
	ReleaseDirtyIgnored = "ignored_data"
)

// BoxFacts are the facts of a copy on this computer. Path and GitDir never leave it; the identities are the device and the inode of the
// common git directory of the repository and of the directory of the copy, taken when the copy was made.
type BoxFacts struct {
	Path       string
	GitDir     string
	Branch     string
	BaseCommit string
	RepoDev    uint64
	RepoIno    uint64
	DirDev     uint64
	DirIno     uint64
}

// ResourceOperation is the last operation of a resource: its id, kind, outcome and, for a refusal or a block, the reason.
type ResourceOperation struct {
	ID      string
	Kind    string
	Outcome string
	Reason  string
}

// Resource is the record of the copy of a work.
type Resource struct {
	Kind       string
	Generation int64
	State      ResourceState
	Facts      BoxFacts
	// Blocked is empty or a Block word: while it is set the folder is not used by a move, a prepared request, an attachment or a shell.
	Blocked string
	Last    ResourceOperation
	// AutoRelease asks the core to take the copy away when the work is finished and the copy holds nothing but the clean tracked tree.
	AutoRelease bool
	// Result is what the copy holds for the owner, as git answered last (D-224 item 5).
	Result BoxResult
}

// AdmitsFolder reports whether a move that needs the folder may start: a work without a resource has no gate, and a resource admits the
// folder only when it is active and not blocked.
func (r *Resource) AdmitsFolder() bool {
	return r == nil || (r.State == ResourceActive && r.Blocked == "")
}

// ResourceInput is the command that records or changes the resource. Only the fields the operation names are read.
type ResourceInput struct {
	CommandRef string
	Origin     threadcore.Origin
	// OpID names the operation; a repeat with the id the resource already holds changes nothing.
	OpID string
	// Generation is the generation the operation was started under; a result of another generation is refused.
	Generation int64
	// Facts are the facts of a new record, or of a copy opened again.
	Facts BoxFacts
	// Reason is the reason of a refusal or a block word.
	Reason string
	// Done tells that a finishing operation did what it was for.
	Done bool
	// AutoRelease is the new value of the setting.
	AutoRelease bool
}

func (s State) resourceBegin(ref string, origin threadcore.Origin) error {
	if err := s.begin(ref, origin); err != nil {
		return err
	}
	if s.Resource == nil {
		return fmt.Errorf("%w: the work has no resource", ErrNotFound)
	}
	return nil
}

// RecordResource records the copy of the work, once: a record that stands is kept (the same call again changes nothing). A new generation
// of the same copy is made by the open and by UnblockResource.
func (s State) RecordResource(in ResourceInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(in.CommandRef, in.Origin); err != nil {
		return s, nil, nil, err
	}
	if in.Facts.Branch == "" || in.Facts.Path == "" {
		return s, nil, nil, fmt.Errorf("%w: a copy has a path and a branch", ErrInvalid)
	}
	if s.Resource != nil {
		return s, nil, nil, nil
	}
	next := s.clone()
	next.Resource = &Resource{Kind: ResourceBox, Generation: 1, State: ResourceActive, Facts: in.Facts}
	return next, []Event{newEvent(&next, EventResourceRecorded, "", in.CommandRef, in.Origin)}, nil, nil
}

// ReleaseRefusal returns the word of the first reason the work does not let its copy go, or "" when none stands in the state: a task
// that is accepted, ready, running, waiting, submitted or stopping (D-143: only done, stopped and failed leave the folder), an open
// attempt, a resource that is not active or is blocked. The neighbours, the terminal and the disk are the scenario's to check.
func (s State) ReleaseRefusal() string {
	switch {
	case s.Resource == nil:
		return ReleaseNotActive
	case s.Resource.Blocked != "":
		return ReleaseBlocked
	case s.Resource.State != ResourceActive:
		return ReleaseNotActive
	}
	if s.HasOpenTasks() {
		return ReleaseOpenTasks
	}
	for i := range s.Attempts {
		if s.Attempts[i].Outcome != OutcomeOpen {
			continue
		}
		// A turn of a service item (the cooperator's coordination, an inbox, an observation) needs no folder and is the very turn that may ask.
		if ii := s.itemIndex(s.Attempts[i].ItemID); ii >= 0 && s.Items[ii].kind().SelfClosing() {
			continue
		}
		return ReleaseOpenTurns
	}
	return ""
}

// HasOpenTasks reports whether the work has a task that is not done, stopped or failed: such a work is active. The items the platform
// opens for its own service (inbox, coordination, observation, review of the cooperator) are not tasks.
func (s State) HasOpenTasks() bool {
	for i := range s.Items {
		if s.Items[i].kind().SelfClosing() {
			continue
		}
		switch s.Items[i].State {
		case ItemDone, ItemStopped, ItemFailed, ItemSplitInto:
		default:
			return true
		}
	}
	return false
}

// BeginRelease records that the copy is being taken away. It is one transition with the check of the state: the work has no open task and
// no open attempt, so with this event no move that needs the folder starts. A refusal carries the word of ReleaseRefusal as its code.
func (s State) BeginRelease(in ResourceInput) (State, []Event, []Outgoing, error) {
	if err := s.resourceBegin(in.CommandRef, in.Origin); err != nil {
		return s, nil, nil, err
	}
	if in.OpID == "" {
		return s, nil, nil, fmt.Errorf("%w: an operation needs an id", ErrInvalid)
	}
	if s.Resource.Last.ID == in.OpID {
		return s, nil, nil, nil
	}
	if word := s.ReleaseRefusal(); word != "" {
		return s, nil, nil, coded(ErrInvalidTransition, word, "the copy is not released: %s", word)
	}
	next := s.clone()
	next.Resource.Generation++
	next.Resource.State = ResourceReleasing
	next.Resource.Last = ResourceOperation{ID: in.OpID, Kind: ResourceOpRelease, Outcome: ResourceOutcomePending}
	return next, []Event{newEvent(&next, EventResourceReleasing, "", in.CommandRef, in.Origin)}, nil, nil
}

// CoopOpPrefix starts the operation id of a release the cooperator asked for (AskRelease): the computer judges such a release by the stricter rule of
// the cooperator, also after a restart.
const CoopOpPrefix = "coop-"

// AskRelease is the transition of the action release_box of the cooperator: the same BeginRelease with the same conditions of the state, so no
// move that needs the folder starts from it on. The operation id must start with CoopOpPrefix. A refusal of the state is one code,
// CodeCopyNotReleased, which the next turn of the cooperator shows; the disk and the neighbours are the computer's to check next, and a copy that
// holds more than the clean tracked tree ends as refused with ReleaseNeedsOwner.
func (s State) AskRelease(in ResourceInput) (State, []Event, []Outgoing, error) {
	if s.Resource == nil {
		return s, nil, nil, coded(ErrInvalidTransition, CodeCopyNotReleased, "the work has no copy")
	}
	if !strings.HasPrefix(in.OpID, CoopOpPrefix) {
		return s, nil, nil, fmt.Errorf("%w: the operation of the cooperator needs an id of its own kind", ErrInvalid)
	}
	next, evs, outs, err := s.BeginRelease(in)
	if err != nil && IsRefusal(err) {
		return s, nil, nil, coded(ErrInvalidTransition, CodeCopyNotReleased, "the copy is not released: %s", RefusalCode(err))
	}
	return next, evs, outs, err
}

// BeginOpen records that the copy is being made again from its branch. A released resource is the only one that opens.
func (s State) BeginOpen(in ResourceInput) (State, []Event, []Outgoing, error) {
	if err := s.resourceBegin(in.CommandRef, in.Origin); err != nil {
		return s, nil, nil, err
	}
	if in.OpID == "" {
		return s, nil, nil, fmt.Errorf("%w: an operation needs an id", ErrInvalid)
	}
	if s.Resource.Last.ID == in.OpID {
		return s, nil, nil, nil
	}
	if s.Resource.State != ResourceReleased || s.Resource.Blocked != "" {
		return s, nil, nil, coded(ErrInvalidTransition, ReleaseNotActive, "the copy is not released, or the folder is blocked")
	}
	next := s.clone()
	next.Resource.Generation++
	next.Resource.State = ResourceOpening
	next.Resource.Last = ResourceOperation{ID: in.OpID, Kind: ResourceOpOpen, Outcome: ResourceOutcomePending}
	return next, []Event{newEvent(&next, EventResourceOpening, "", in.CommandRef, in.Origin)}, nil, nil
}

// FinishResource records the result of the operation the resource waits for. A result of another operation id or generation is
// refused (ErrInvalidTransition) and changes nothing; a repeat of a result that stands changes nothing. Releasing: done makes the
// resource released; not done returns it to active with the reason (the copy stays), and a Block word in Reason also blocks it.
// Opening: done records the new facts and makes it active; not done returns it to released, blocked when Reason is a Block word.
func (s State) FinishResource(in ResourceInput) (State, []Event, []Outgoing, error) {
	if err := s.resourceBegin(in.CommandRef, in.Origin); err != nil {
		return s, nil, nil, err
	}
	r := s.Resource
	if r.Last.ID == in.OpID && r.Last.Outcome != ResourceOutcomePending && r.Generation == in.Generation {
		return s, nil, nil, nil
	}
	pending := r.Last.ID == in.OpID && r.Last.Outcome == ResourceOutcomePending
	if !pending || r.Generation != in.Generation || (r.State != ResourceReleasing && r.State != ResourceOpening) {
		return s, nil, nil, fmt.Errorf("%w: the result is of an operation that is not the open one", ErrInvalidTransition)
	}
	next := s.clone()
	nr := next.Resource
	kind := EventResourceReverted
	switch {
	case r.State == ResourceReleasing && in.Done:
		nr.State, nr.Last.Outcome, kind = ResourceReleased, ResourceOutcomeDone, EventResourceReleased
	case r.State == ResourceReleasing:
		nr.State, nr.Last.Outcome, nr.Last.Reason = ResourceActive, ResourceOutcomeRefused, in.Reason
	case in.Done:
		nr.State, nr.Last.Outcome, kind = ResourceActive, ResourceOutcomeDone, EventResourceOpened
		nr.Facts = in.Facts
	default:
		nr.State, nr.Last.Outcome, nr.Last.Reason = ResourceReleased, ResourceOutcomeRefused, in.Reason
	}
	if !in.Done && IsBlockReason(in.Reason) {
		nr.Blocked = in.Reason
	}
	return next, []Event{newEvent(&next, kind, "", in.CommandRef, in.Origin)}, nil, nil
}

// IsBlockReason reports whether the word is a reason that blocks the folder.
func IsBlockReason(word string) bool {
	switch word {
	case BlockForeignDirectory, BlockIdentityUnknown, BlockPathTaken, BlockStaleRegistration, BlockHeadChanged:
		return true
	}
	return false
}

// BlockResource blocks the folder with the reason (a Block word). Blocking a blocked resource with the same reason changes nothing.
func (s State) BlockResource(in ResourceInput) (State, []Event, []Outgoing, error) {
	if err := s.resourceBegin(in.CommandRef, in.Origin); err != nil {
		return s, nil, nil, err
	}
	if !IsBlockReason(in.Reason) {
		return s, nil, nil, fmt.Errorf("%w: %q is not a reason of a block", ErrInvalid, in.Reason)
	}
	if s.Resource.Blocked == in.Reason {
		return s, nil, nil, nil
	}
	next := s.clone()
	next.Resource.Blocked = in.Reason
	return next, []Event{newEvent(&next, EventResourceBlocked, "", in.CommandRef, in.Origin)}, nil, nil
}

// UnblockResource lifts the block, the owner's act. With new facts (a folder bound again) the record takes them and the generation
// grows; without them the identity the record names was proven again.
func (s State) UnblockResource(in ResourceInput) (State, []Event, []Outgoing, error) {
	if err := s.resourceBegin(in.CommandRef, in.Origin); err != nil {
		return s, nil, nil, err
	}
	if s.Resource.Blocked == "" && in.Facts.Path == "" {
		return s, nil, nil, nil
	}
	next := s.clone()
	next.Resource.Blocked = ""
	if in.Facts.Path != "" {
		next.Resource.Facts = in.Facts
		next.Resource.Generation++
		next.Resource.State = ResourceActive
	}
	return next, []Event{newEvent(&next, EventResourceUnblocked, "", in.CommandRef, in.Origin)}, nil, nil
}

// SetAutoRelease records the setting of the work that takes the copy away when the work is finished.
func (s State) SetAutoRelease(in ResourceInput) (State, []Event, []Outgoing, error) {
	if err := s.resourceBegin(in.CommandRef, in.Origin); err != nil {
		return s, nil, nil, err
	}
	if s.Resource.AutoRelease == in.AutoRelease {
		return s, nil, nil, nil
	}
	next := s.clone()
	next.Resource.AutoRelease = in.AutoRelease
	return next, []Event{newEvent(&next, EventResourceSetting, "", in.CommandRef, in.Origin)}, nil, nil
}

// AttemptNeedsFolder reports whether the attempt of the execution request runs a member of the team, the one kind of turn that uses the folder of the
// work (the scheduler holds the same turns while the folder is not admitted). The cooperator and the ambient observer need no folder, and neither
// does a request the work does not know: for it the answer is false.
func (s State) AttemptNeedsFolder(executionRequestID string) bool {
	for i := range s.Attempts {
		if s.Attempts[i].ExecutionRequestID != executionRequestID {
			continue
		}
		p, ok := s.participant(s.Attempts[i].ParticipantID)
		return ok && p.kind() == ParticipantMember
	}
	return false
}

// WaitsForFolder reports whether a member of the team has a task that is ready or running and the folder does not admit it now: the
// reason the scenario opens a released copy again.
func (s State) WaitsForFolder() bool {
	if s.Resource == nil {
		return false
	}
	for i := range s.Items {
		if s.Items[i].State != ItemReady && s.Items[i].State != ItemRunning {
			continue
		}
		for _, p := range s.Work.Participants {
			if p.ID == s.Items[i].AssigneeID && p.kind() == ParticipantMember {
				return true
			}
		}
	}
	return false
}
