package work

import (
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// RetryItemInput is the command of the owner that starts a failed task again (RetryItem), applied only when ExpectedRevision still
// matches the item. ActorID is who asks: only the owner of the work. The cooperator repeats a task with AssignInput.
type RetryItemInput struct {
	CommandRef       string
	Origin           threadcore.Origin
	ItemID           string
	ExpectedRevision int64
	ActorID          string `json:",omitempty"`
}

// RetryItem gives a failed task a new series of attempts at the word of the owner (IMPL-119, D-221 item 6), as often as the owner asks. The
// expected revision is checked as in Assign. The task goes back to the executor it had, in the state an assignment leaves it in: it is ready, or
// waits for its dependencies, and every hold of the work (the limit of the provider, the project paths, the hourly and daily limits) applies to
// it as to any other task. Its earlier attempts and their reasons stay. retryRefusal says which tasks have no way back.
func (s State) RetryItem(cmd RetryItemInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ItemID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: a retry needs an item and an actor", ErrInvalid)
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	if cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: %q does not retry a task as the owner", ErrForbidden, cmd.ActorID)
	}
	it := s.Items[ii]
	if it.Revision != cmd.ExpectedRevision {
		return s, nil, nil, StaleRevisionError{Current: cloneItem(it)}
	}
	if err := s.retryRefusal(ii); err != nil {
		return s, nil, nil, err
	}
	next := s.clone()
	if next.Project != nil {
		// The word of the owner lifts the mark of a lost holder, as resuming the project does: the owner knows the computer is back.
		if lost := next.Project.failedHolders(it.ParentID); lost != nil {
			*lost = slices.DeleteFunc(slices.Clone(*lost), func(id string) bool { return id == it.AssigneeID })
		}
	}
	evs := retryTo(&next, ii, it.AssigneeID, it.Role, cmd.CommandRef, cmd.Origin)
	x := &next.Items[ii]
	if p, ok := next.participant(x.AssigneeID); x.internalPart() && x.Role != "" && (!ok || !slices.Contains(p.Roles, x.Role)) && len(next.roleHolders(x.Role)) > 0 {
		// The executor left the team or the role since the failure: the part waits in the queue of its role, as a posted part does.
		x.QueueRole, x.AssigneeID = x.Role, ""
		x.State, x.WaitReason = ItemAccepted, ""
	}
	return next, evs, nil, nil
}

// Retryable reports whether RetryItem of the owner would start the item again at the revision it has now, and whether the item is a failed task
// at all. The projection of the computer carries the answer to Core, which shows it and never works it out itself.
func (s State) Retryable(itemID string) (retryable, failed bool) {
	ii := s.itemIndex(itemID)
	if ii < 0 || s.Items[ii].State != ItemFailed || s.Items[ii].kind() != ItemKindTask {
		return false, false
	}
	return s.retryRefusal(ii) == nil, true
}

// retryRefusal says why the item at position ii cannot start again, or nil when it can: only a failed task starts again, only when its last
// attempt is a confirmed failure and no attempt of it is without a confirmed outcome (an unknown one is for Reconcile alone; a task with no
// record of an attempt, or with an outcome this build does not know, proves nothing), and only while something still waits for its result.
func (s State) retryRefusal(ii int) error {
	it := s.Items[ii]
	if s.ExecutionStopped(it.ID) {
		return coded(ErrInvalidTransition, CodeWorkStopped, "the owner stopped the work; no task of it starts again")
	}
	if it.State != ItemFailed || it.kind() != ItemKindTask {
		return coded(ErrInvalidTransition, CodeItemNotFailed, "item %q is %s, not a failed task", it.ID, it.State)
	}
	last := s.newestAttemptOf(it.ID)
	if last < 0 || s.Attempts[last].Outcome != OutcomeFailed || slices.ContainsFunc(s.Attempts, func(a Attempt) bool {
		return a.ItemID == it.ID && (a.Outcome == OutcomeOpen || a.Outcome == OutcomeUnknownEffect)
	}) {
		return coded(ErrInvalidTransition, CodeOutcomeUnconfirmed, "the last attempt of item %q is not a confirmed failure, or an attempt of it has no confirmed outcome", it.ID)
	}
	if s.retryReplaced(ii) {
		return coded(ErrInvalidTransition, CodeItemReplaced, "nothing waits for the result of item %q any more", it.ID)
	}
	return nil
}

// retryReplaced reports whether the result of the failed task at position ii would go nowhere: a task above it, or the task it reviews or fixes, is
// done, stopped or divided; the reviewed result was sent back or has another review; or its project already took another course.
func (s State) retryReplaced(ii int) bool {
	it := s.Items[ii]
	cur := ii
	for range len(s.Items) {
		id := s.Items[cur].ParentID
		if id == "" {
			id = s.Items[cur].ReviewOf
		}
		if cur = s.itemIndex(id); id == "" || cur < 0 {
			break
		}
		switch s.Items[cur].State {
		case ItemDone, ItemStopping, ItemStopped, ItemSplitInto:
			return true
		}
	}
	if it.ReviewOf != "" {
		xi := s.itemIndex(it.ReviewOf)
		if xi < 0 || s.Items[xi].State != ItemSubmitted || s.reviewOpen(it.ReviewOf) {
			return true
		}
	}
	if it.FixOf != "" {
		ri := s.itemIndex(it.ParentID)
		if ri < 0 || s.Items[ri].State != ItemSubmitted && s.Items[ri].State != ItemWaiting || !slices.Contains(s.Items[ri].DependsOn, it.ID) && len(s.Items[ri].DependsOn) >= MaxDependsOn {
			return true
		}
	}
	return s.projectRetryReplaced(ii)
}

// projectRetryReplaced reports whether the project of the work took another course than the failed task at position ii: the review of the
// project repeats itself (settleProjectNotice), an earlier board or page of a group was replaced, and a group blocked by another failure,
// one that gave up its paths (retryRetakesPaths), or one whose tree the engine already began to retire (abandonedProjectItems), is planned anew by
// the coordinator.
func (s State) projectRetryReplaced(ii int) bool {
	p := s.Project
	if p == nil {
		return false
	}
	root := s.assignmentRoot(ii)
	id := s.Items[root].ID
	if p.review(id) >= 0 || slices.ContainsFunc(p.Groups, func(g ProjectGroup) bool { return slices.Contains(g.Previous, id) }) ||
		slices.ContainsFunc(p.Pages, func(g ProjectPage) bool { return slices.Contains(g.Previous, id) }) {
		return true
	}
	blocker := p.blockerOf(id)
	if blocker == nil || *blocker == "" {
		return false
	}
	if *blocker != projectFailure(s.Items[ii]) || s.retryRetakesPaths(ii) {
		return true
	}
	for i, it := range s.Items {
		if i == ii || s.assignmentRoot(i) != root {
			continue
		}
		if it.State == ItemFailed {
			return true
		}
		if pi := s.itemIndex(it.ParentID); it.State == ItemStopped && pi >= 0 && slices.Contains(s.Items[pi].DependsOn, it.ID) {
			// The engine retired this part under a parent that still waits for it, so the tree cannot finish as it is.
			return true
		}
	}
	return false
}

// retryRetakesPaths reports whether the project already gave up the paths of the group of the failed task at position ii (safeProjectRetry: its board
// ended with it) and the retry would take them back. While the board lives its paths stay reserved, and the retry goes on under them. Two things
// take them back. A started lane of the board asks nobody (syncProjectPathWaits), so another work of the same repository, or another board of this
// one, may hold its paths by now. And the board returns to the order of the groups at its old place, before every later one (projectPathHeld), so
// a board of this work that runs on any path of its plan would be held by it. The question is about this board alone: the paths of the whole
// work are the same before and after when another board holds all of them.
func (s State) retryRetakesPaths(ii int) bool {
	board := s.Items[s.assignmentRoot(ii)].ID
	if !s.Project.Boxes || s.Project.group(board) < 0 || !s.safeProjectRetry(board) {
		return false
	}
	lifted := s
	lifted.Project = s.Project.clone()
	*lifted.Project.blockerOf(board) = ""
	lanes, keys := lifted.projectPathLanes()
	var plan []string
	for _, it := range s.Items {
		if it.ParentID != board {
			continue
		}
		if lane := lanes[keys[it.ID]]; lane.started && len(lane.paths) > 0 {
			return true
		}
		plan = append(plan, s.ProjectBuildFiles(it.ID)...)
	}
	return overlappingFiles(plan, s.ProjectOccupiedPaths())
}

// blockerOf returns the obstacle of the group or the page whose current root is the item id, or nil when it is the root of neither.
func (p *Project) blockerOf(id string) *string {
	if j := p.group(id); j >= 0 {
		return &p.Groups[j].Blocker
	}
	if j := p.page(id); j >= 0 {
		return &p.Pages[j].Blocker
	}
	return nil
}

// projectFailure is the obstacle a failed or stopped task leaves on its group or page.
func projectFailure(it Item) string {
	return string(it.State) + " " + it.FailureReason
}

// retryTo starts a new series of attempts of the failed task at position ii with assignee in role: the counter of failed attempts begins
// anew and RetriedGeneration parts the earlier attempts from it, so an earlier failure is never counted or reported again. The caller checked
// retryRefusal. A fix returns to the task it fixes (retryFix), and the obstacle the failure put on its project goes with it.
func retryTo(next *State, ii int, assignee, role, ref string, origin threadcore.Origin) []Event {
	x := &next.Items[ii]
	if next.Project != nil {
		if b := next.Project.blockerOf(next.Items[next.assignmentRoot(ii)].ID); b != nil && *b != "" {
			*b = ""
			next.Project.Version++
		}
	}
	x.Attempts, x.RetriedGeneration = 0, x.Generation
	x.FailureReason, x.WaitDetail = "", ""
	assigned := assignTo(next, ii, assignee, role, ref, origin)
	assigned.Kind = EventItemRetried
	next.Items[ii].RetriedSeq = assigned.Seq
	evs := []Event{assigned}
	if next.Items[ii].FixOf != "" {
		evs = append(evs, retryFix(next, ii, ref, origin)...)
	}
	return evs
}

// retryFix puts the retried fix at position fi back in front of the task it fixes, which its failure released (releaseFix): the task waits for the
// fix again. While another fix of that task is open, the retried one takes nothing from it: it waits for its end as for any dependency.
func retryFix(next *State, fi int, ref string, origin threadcore.Origin) []Event {
	fix := &next.Items[fi]
	for _, other := range next.Items {
		if other.ID != fix.ID && other.FixOf != "" && other.ParentID == fix.ParentID && openItem(other) && !slices.Contains(fix.DependsOn, other.ID) {
			fix.DependsOn = append(slices.Clone(fix.DependsOn), other.ID)
			fix.State, fix.WaitReason = ItemWaiting, WaitDependency
		}
	}
	root := &next.Items[next.itemIndex(fix.ParentID)]
	if slices.Contains(root.DependsOn, fix.ID) {
		return nil
	}
	root.DependsOn = append(slices.Clone(root.DependsOn), fix.ID)
	root.State, root.WaitReason, root.WaitDetail = ItemWaiting, WaitDependency, ""
	root.Revision++
	return []Event{newEvent(next, EventFixRequested, root.ID, ref, origin)}
}

// earlierSeries reports whether the attempt of the item belongs to a series before its last retry (RetriedGeneration).
func (it Item) earlierSeries(a Attempt) bool {
	return it.RetriedGeneration > 0 && a.Generation <= it.RetriedGeneration
}

// followsSiblingFix reports whether the item is a retried fix put behind the fix of the same task (retryFix): it depends on its end, not on its
// result. The dependency stays in the record of an item that was stopped meanwhile, so whoever asks what still waits asks waitsForSiblingFix.
func (it Item) followsSiblingFix(fix Item) bool {
	return it.FixOf != "" && fix.FixOf != "" && it.ParentID == fix.ParentID && slices.Contains(it.DependsOn, fix.ID)
}

// waitsForSiblingFix reports whether the item is a fix that still waits for the end of the fix of the same task (followsSiblingFix). A stopped
// one waits for nothing: it neither holds the task they fix nor changes the end of its review.
func (it Item) waitsForSiblingFix(fix Item) bool {
	return openItem(it) && it.followsSiblingFix(fix)
}

// awaitedBySiblingFix reports whether other is a retried fix that waits for the end of the fix it.
func (it Item) awaitedBySiblingFix(other Item) bool {
	return other.waitsForSiblingFix(it)
}

// followRetriedFix lets a retried fix go on after the fix at position xi was rejected in the last review round of the task at position ri: the
// round is not the end yet, because the owner asked for one more try of the retried fix. The rejected fix stops, as before any other successor.
func followRetriedFix(next *State, xi, ri int, ref string, origin threadcore.Origin) []Event {
	rejected, root := &next.Items[xi], &next.Items[ri]
	rejected.State, rejected.FailureReason = ItemStopped, reasonSupersededByFix
	rejected.Revision++
	root.DependsOn = slices.DeleteFunc(slices.Clone(root.DependsOn), func(id string) bool { return id == rejected.ID })
	root.State, root.WaitReason, root.WaitDetail = ItemWaiting, WaitDependency, ""
	root.Revision++
	evs := []Event{newEvent(next, EventItemStopped, rejected.ID, ref, origin), newEvent(next, EventFixRequested, root.ID, ref, origin)}
	return append(evs, passSiblingFix(next, xi, "", ref, origin)...)
}

// passSiblingFix ends the wait of every retried fix for the fix at position fi, which ended however it ended: the wait passes to the fix
// successor that replaces it, or ends when there is none.
func passSiblingFix(next *State, fi int, successor, ref string, origin threadcore.Origin) []Event {
	var evs []Event
	ended := next.Items[fi]
	for i := range next.Items {
		y := &next.Items[i]
		if !y.waitsForSiblingFix(ended) {
			continue
		}
		deps := slices.Clone(y.DependsOn)
		if successor != "" {
			deps[slices.Index(deps, ended.ID)] = successor
		} else {
			deps = slices.DeleteFunc(deps, func(id string) bool { return id == ended.ID })
		}
		y.DependsOn = deps
		y.Revision++
		if successor != "" || y.State != ItemWaiting || y.WaitReason != WaitDependency || !next.depsDone(*y) {
			continue
		}
		y.State, y.WaitReason = ItemReady, ""
		evs = append(evs, newEvent(next, EventDependencyReleased, y.ID, ref, origin))
	}
	return evs
}
