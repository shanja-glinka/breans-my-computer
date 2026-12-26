package work

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// A review is an opportunity to reconsider the course. Unchanged work has no
// busy polling turn. A substantive checkpoint can bring a review forward.
const (
	projectDayMs    = int64(24 * time.Hour / time.Millisecond)
	projectDigestMs = int64(time.Hour / time.Millisecond)
	// Each failed automatic review has already exhausted the per-item
	// attempt limit. Allow two delayed recoveries across all notice kinds.
	projectNoticeLimit = 3
)

func (s State) checkProjectDelegate(i int, parts []DelegatePart) error {
	if s.Project == nil || i < 0 {
		return nil
	}
	it := s.Items[i]
	if s.projectPhase(i) == projectAdvisor {
		return projectError("a temporary intake analyst returns findings, without delegating further")
	}
	if s.projectPhase(i) == projectRecheck {
		if len(parts) != 1 || s.Project.group(it.ID) < 0 || it.AssigneeID != CooperatorID || len(it.DependsOn) != 0 ||
			parts[0].TargetID != "" || len(parts[0].After) != 0 {
			return projectError("recheck delegates one independent verification, never another implementation")
		}
		if pin, ok := s.ProjectFollowupCheckout(it.ID); ok &&
			(s.Resource == nil || !pin.Matches(s.Project.ObservedRevision, s.Resource.Generation)) {
			return projectError("the checkout of the independent delivery follow-up changed; report blocked")
		}
		flow, dev := s.development()
		if dev && parts[0].Role != flow.verify || !dev && !s.projectAnalyst(parts[0].Role) {
			return projectError("recheck requires the verification role or a read-only analyst on a custom team")
		}
		return nil
	}
	if _, dev := s.development(); !dev && s.Project.Boxes && s.Project.group(it.ID) >= 0 {
		if len(parts) < 2 || len(it.DependsOn) != 0 {
			return projectError("a custom isolated board requires authors and a separate verifier in one delegation")
		}
		verifier := parts[len(parts)-1]
		if verifier.TargetID != "" || len(verifier.After) != len(parts)-1 {
			return projectError("post the verifier role after every implementation")
		}
		for _, part := range parts[:len(parts)-1] {
			if part.TargetID != "" || len(part.After) > 0 || !slices.Contains(verifier.After, part.ChildItemID) || part.Role == verifier.Role {
				return projectError("post independent implementation roles followed by a distinct verification role")
			}
		}
	}
	if s.Project.review(it.ID) >= 0 {
		return projectError("a strategy review reports a decision; the cooperator organizes its execution")
	}
	if j := s.Project.page(it.ID); j >= 0 {
		page := s.Project.Pages[j]
		if it.AssigneeID == s.Work.RepresentativeID {
			if page.Organizer != "" || len(parts) != 1 || parts[0].TargetID != CooperatorID {
				return projectError("hand a planning page to the cooperator once")
			}
			return nil
		}
		if page.Organizer != it.ID || page.Planned || len(it.DependsOn)+len(parts) > projectMaxGroup {
			return projectError("this planning page cannot start more analysis")
		}
		for _, part := range parts {
			if !s.projectAnalyst(part.Role) || part.TargetID != "" {
				return projectError("temporary analysis is posted to a read-only analysis role without an assignee")
			}
		}
	}
	return nil
}

func (s State) projectAnalyst(role string) bool {
	if flow, dev := s.development(); dev {
		return role == flow.plan
	}
	holders := s.roleHolders(role)
	if len(holders) == 0 {
		return false
	}
	for _, holder := range holders {
		p, _ := s.participant(holder)
		if !slices.ContainsFunc(p.RoleGrants, func(g RoleGrant) bool {
			return g.Key == role && (g.Workspace == "read" || g.Workspace == "none") && len(g.Capabilities) == 0
		}) {
			return false
		}
	}
	return true
}

func (s State) projectAnalysisRequired(page ProjectPage) bool {
	if len(page.Numbers) <= projectMaxGroup {
		return false
	}
	return slices.ContainsFunc(s.Work.Roles, func(role RoleSpec) bool { return s.projectAnalyst(role.Key) })
}

func (s State) projectHeld(i int) bool {
	if s.Project == nil {
		return false
	}
	it := s.Items[i]
	if s.Project.Paused {
		root := s.Items[s.assignmentRoot(i)].ID
		if j := s.Project.review(root); j >= 0 {
			return s.Project.Reviews[j].Cause != "owner:stop" && s.Project.Reviews[j].Cause != "owner:status"
		}
		return it.serving() || s.Project.group(root) >= 0 || s.Project.page(root) >= 0 || s.Items[s.assignmentRoot(i)].AuthorID == ComputerAuthorID
	}
	if !s.Project.Boxes {
		return false
	}
	if pin, ok := s.ProjectFollowupCheckout(it.ID); ok && it.ParentID != "" &&
		(s.Resource == nil || !pin.Matches(s.Project.ObservedRevision, s.Resource.Generation)) {
		return true
	}
	if s.projectPathHeld(it) {
		return true
	}
	lane, compose := s.ProjectBox(it.ID)
	if lane == "" {
		return false
	}
	for j, other := range s.Items {
		if j == i {
			continue
		}
		if other.State == ItemRunning || other.State == ItemStopping {
			occupied, integrating := s.ProjectBox(other.ID)
			if occupied == lane || compose && integrating {
				return true
			}
		}
		// Once a verifier handed in its observation the integrated revision
		// stays stable until its board is accepted or requests a correction.
		if !compose || it.ReviewOf != "" || it.ParentID == other.ParentID || other.State != ItemSubmitted && other.State != ItemDone {
			continue
		}
		if g := s.Project.group(other.ParentID); g >= 0 && s.Project.Groups[g].VerifiedBy == "" && s.Project.Groups[g].Blocker == "" {
			if _, integrated := s.ProjectBox(other.ID); integrated {
				if result := s.standingResult(j); result != nil && len(result.Evidence) > 0 && result.Evidence[0] == "verified" {
					return true
				}
			}
		}
	}
	return false
}

func (s State) projectReviewOpen() bool {
	for i := range slices.Backward(s.Project.Reviews) {
		review := s.Project.Reviews[i]
		if review.CompletedMs > 0 || review.Unconfirmed {
			continue
		}
		if j := s.itemIndex(review.ItemID); j >= 0 && openItem(s.Items[j]) && s.Items[j].State != ItemSubmitted {
			return true
		}
	}
	return false
}

func (p *Project) pendingGroups() (eligible, active, blocked int) {
	eligible = -1
	for i, g := range p.Groups {
		switch {
		case g.VerifiedBy != "":
			continue
		case g.Blocker != "":
			blocked++
			continue
		case g.Board != "":
			active++
			continue
		}
		waiting := false
		for _, dep := range g.After {
			if p.Groups[dep-1].VerifiedBy == "" {
				waiting = true
				break
			}
		}
		if waiting {
			continue
		}
		if eligible < 0 || g.Priority > p.Groups[eligible].Priority {
			eligible = i
		}
	}
	return eligible, active, blocked
}

// projectDue chooses just one effect, which Tick records with its assignment
// or cancellation. Even a very large import is journalled in bounded steps.
func (s State) projectDue(now int64) (kind string, index int) {
	p := s.Project
	if p == nil || s.Stopped() || now <= 0 {
		return "", 0
	}
	if slices.ContainsFunc(p.ProviderHolds, func(h ProjectProviderHold) bool { return h.UntilMs <= now }) {
		return "capacity", 0
	}
	if p.Paused {
		if s.projectStopLeft() {
			return "cancel", 0
		}
		return "", 0
	}
	if i := s.staleDeliveryReview(now); i >= 0 {
		return "retire_delivery_review", i
	}
	if p.Finalized || p.Remainder || s.Hold != nil || s.cooperator() != CooperatorID {
		return "", 0
	}
	if i := s.staleDeliveryFollowup(); i >= 0 {
		return "block_stale_delivery_followup", i
	}
	if failed := s.abandonedProjectItems(); len(failed) > 0 {
		return "retire", 0
	}
	if p.Continuous && !p.CompositionPending && p.deliveryFailed() && !p.DeliveryWatch.Addressed && p.DeliveryWatch.InvalidatedReceipt == "" &&
		p.DeliveryWatch.Latest.Proof.Fresh(now) && !s.projectReviewOpen() && !p.noticeHeld() &&
		(p.NoticeRetryMs <= now || p.DeliveryWatch.AlertVersion > p.NoticeVersion) {
		return projectDeliveryFailure, 0
	}
	first, pending, blocked, planning := -1, 0, 0, 0
	for i, page := range p.Pages {
		if page.Planned {
			continue
		}
		switch {
		case page.Blocker != "":
			blocked++
		case page.Root != "":
			pending++
			if !s.projectWaiting(page.Root) {
				planning++
			}
		case first < 0:
			first = i
		}
	}
	group, active, stalled := p.pendingGroups()
	blocked += stalled
	// Keep at most one page of advance planning. Available implementation slots
	// take precedence over further analysis, including after a large import.
	occupied := active
	if group >= 0 && active >= s.projectWidth() {
		for _, g := range p.Groups {
			if g.Board != "" && g.VerifiedBy == "" && g.Blocker == "" && s.projectWaiting(g.Board) {
				occupied--
			}
		}
	}
	if group >= 0 && occupied < s.projectWidth() {
		return "board", group
	}
	if first >= 0 && planning == 0 {
		return "plan", first
	}
	if s.projectReviewOpen() {
		return "", 0
	}
	// Back off a failed report only. An independent board, owner request or
	// a newly detected blocker must not wait behind it.
	if p.noticeHeld() || p.NoticeRetryMs > now && p.AlertVersion <= p.NoticeVersion && p.IntakeVersion <= p.NoticeVersion {
		return "", 0
	}
	remaining := first < 0 && !p.Continuous && (active > 0 || pending > 0) && s.onlyExternalProjectWaits()
	if (remaining || group < 0 && active == 0 && pending == 0 && first < 0 && !p.Continuous && (blocked > 0 || p.deliveryFailed())) && !s.blockedProjectRunning() {
		if p.NotifiedVersion < p.Version || p.NextReviewMs > 0 && now >= p.NextReviewMs {
			return "remainder", 0
		}
		return "", 0
	}
	if group < 0 && active == 0 && pending == 0 && first < 0 && !p.Continuous && blocked == 0 {
		if len(p.Needs) != 0 && (p.NotifiedVersion < p.Version || p.NextReviewMs > 0 && now >= p.NextReviewMs) {
			return "final", 0
		}
		return "", 0
	}
	if p.NotifiedVersion < p.AlertVersion {
		return "blocker", 0
	}
	if !p.Quiet && p.NotifiedVersion < p.IntakeVersion {
		return "direct", 0
	}
	if p.NoticeRetryMs > 0 && p.NoticeRetryMs <= now && p.NoticeFailure == "stalled" && (active > 0 || pending > 0) {
		return "stalled", 0
	}
	if (active > 0 || pending > 0) && p.LastChangeMs > 0 && p.LastStallMs < p.LastChangeMs && now >= p.LastChangeMs+projectDigestMs {
		return "stalled", 0
	}
	if !p.Quiet && p.NotifiedVersion < p.Version && (!p.deliveryFailed() || p.Version > p.DeliveryWatch.AlertVersion) &&
		len(p.Groups) > 0 && (group < 0 && active == 0 && pending == 0 && first < 0 || now >= p.LastReportMs+projectDigestMs) {
		return "progress", 0
	}
	if (p.NextReviewMs > 0 && now >= p.NextReviewMs || p.NoticeFailure == "periodic" && p.NoticeRetryMs <= now) && (p.Continuous || pending > 0 || active > 0) {
		return "periodic", 0
	}
	return "", 0
}

func (s State) blockedProjectRunning() bool {
	for i, it := range s.Items {
		if it.State != ItemRunning && it.State != ItemStopping {
			continue
		}
		id := s.Items[s.assignmentRoot(i)].ID
		p := s.Project
		page, group := p.page(id), p.group(id)
		if page >= 0 && p.Pages[page].Blocker != "" || group >= 0 && p.Groups[group].Blocker != "" {
			return true
		}
	}
	return false
}

// A finite run can end with unresolved owner decisions or unconfirmed
// effects. A scheduled wake, a team question, a runnable sibling or pending
// acceptance is still work. Leave the actual questions and attempts intact.
func (s State) onlyExternalProjectWaits() bool {
	waits := s.portfolioWaiting()
	roots := make(map[string]bool)
	for _, page := range s.Project.Pages {
		if !page.Planned && page.Blocker == "" && page.Root != "" {
			roots[page.Root] = true
		}
	}
	for _, g := range s.Project.Groups {
		if g.VerifiedBy == "" && g.Blocker == "" && g.Board != "" {
			roots[g.Board] = true
		}
	}
	for id := range roots {
		wait := waits[id]
		if wait&(portfolioOwner|portfolioEffect|portfolioContext) == 0 || wait&(portfolioTeamAnswer|portfolioCondition|portfolioProjectPaths|portfolioProjectExchange) != 0 {
			return false
		}
	}
	for i, item := range s.Items {
		if !roots[s.Items[s.assignmentRoot(i)].ID] {
			continue
		}
		switch item.State {
		case ItemRunning, ItemStopping:
			return false
		case ItemReady, ItemAccepted:
			if s.afterPassed(item) {
				return false
			}
		case ItemSubmitted:
			if item.internalPart() && s.reviewClear(i) {
				return false
			}
		}
	}
	return len(roots) > 0
}

// A waiting decision must not occupy the last planning or delivery slot.
// Shared, already edited development folders remain reserved until safe.
func (s State) projectWaiting(root string) bool {
	waits := false
	flow, dev := s.development()
	for i, it := range s.Items {
		if s.Items[s.assignmentRoot(i)].ID != root {
			continue
		}
		if dev && !s.Project.Boxes && it.Role == flow.build && it.Generation > 0 {
			return false
		}
		if it.State == ItemRunning || it.State == ItemReady || it.State == ItemStopping {
			return false
		}
		if it.State == ItemWaiting && it.WaitReason != WaitDependency {
			waits = true
		}
	}
	return waits
}

func (s State) projectWidth() int {
	// With one writable folder keep different boards serial. A board can still
	// fan out non-overlapping tasks under the existing development rules.
	if flow, dev := s.development(); dev {
		if !s.Project.Boxes {
			return 1
		}
		return max(1, len(s.roleHolders(flow.build))*s.Work.Limits.MaxParallelPerParticipant)
	}
	return max(1, len(s.Work.Participants)-2)
}

func (s *State) projectRoot(target, goal, source, report, ref string, origin threadcore.Origin) (string, []Event) {
	role, err := s.roleFor(target, "", "")
	if err != nil {
		return "", nil
	}
	id := s.derivedItemID("project-")
	accepted := newEvent(s, EventItemAccepted, id, ref, origin)
	s.Items = append(s.Items, Item{
		ID: id, WorkID: s.Work.ID, AuthorID: CooperatorID, LeadID: target, AddressedTo: target,
		SourceMessageID: source, Goal: goal, State: ItemAccepted, Revision: 1, AcceptedSeq: accepted.Seq, ReportOf: report,
	})
	return id, []Event{accepted, assignTo(s, len(s.Items)-1, target, role, ref, origin)}
}

func (s *State) advanceProject(cmd TickInput) ([]Event, []Outgoing) {
	kind, i := s.projectDue(cmd.NowMs)
	p := s.Project
	switch kind {
	case "":
		return nil, nil
	case "capacity":
		p.ProviderHolds = slices.DeleteFunc(p.ProviderHolds, func(h ProjectProviderHold) bool { return h.UntilMs <= cmd.NowMs })
		return []Event{newEvent(s, EventProjectCapacityReleased, "", cmd.CommandRef, cmd.Origin)}, nil
	case "cancel":
		return s.stopProject(cmd.CommandRef, cmd.Origin, MaxStopsPerStep)
	case "retire_delivery_review":
		return []Event{s.retireDeliveryReview(i, cmd.CommandRef, cmd.Origin, cmd.NowMs)}, nil
	case "block_stale_delivery_followup":
		p.blockStaleDeliveryFollowup(i)
		return []Event{newEvent(s, EventProjectDeliveryFollowupBlocked, p.Groups[i].Board, cmd.CommandRef, cmd.Origin)}, nil
	case "retire":
		var evs []Event
		for _, j := range s.abandonedProjectItems() {
			if len(evs) >= MaxStopsPerStep {
				break
			}
			e, _ := stopOne(s, j, cmd.CommandRef, cmd.Origin)
			evs = append(evs, e)
		}
		return evs, nil
	case "plan":
		page := &p.Pages[i]
		id, evs := s.projectRoot(CooperatorID, p.pageGoal(*page), p.Source, "", cmd.CommandRef, cmd.Origin)
		page.Root = id
		page.Organizer = id
		return evs, nil
	case "board":
		g := &p.Groups[i]
		id, evs := s.projectRoot(CooperatorID, p.groupGoal(i+1), p.Source, "", cmd.CommandRef, cmd.Origin)
		g.Board = id
		return evs, nil
	default:
		k := s.messageIndex(p.Source)
		if k < 0 {
			return nil, nil
		}
		root := s.Messages[k].ItemID
		goal := fmt.Sprintf("Пересмотр проекта координатором (%s). Сверить состояние с целью владельца, обосновать решение и сообщить существенное.", kind)
		id, evs := s.projectRoot(s.Work.RepresentativeID, goal, p.Source, root, cmd.CommandRef, cmd.Origin)
		review := ProjectReview{ItemID: id, Cause: kind, Version: p.Version, OpenedMs: cmd.NowMs, RecoveryOf: p.LostNotice}
		if kind == projectDeliveryFailure {
			review.DeliveryFailure = p.DeliveryWatch.Failure.Proof.ReceiptDigest
		}
		p.Reviews = append(p.Reviews, review)
		p.NextReviewMs = cmd.NowMs + projectDayMs
		return evs, nil
	}
}

// A stale status answer is internal. Give the representative one separate
// read-only turn to explain the failed observation, even on a paused project.
// The engine never rewrites an agent's answer or reuses its earlier proof.
func (s *State) refreshProjectStatus(i int, cmd RecordResultInput) []Event {
	item, p := s.Items[i], s.Project
	j := p.review(item.ID)
	if j < 0 || p.Reviews[j].Cause != "owner:status" || p.Reviews[j].StatusChanged {
		return nil
	}
	id, events := s.projectRoot(s.Work.RepresentativeID, "Сообщить о смене состояния при проверке статуса.", item.SourceMessageID, item.ID, cmd.CommandRef, cmd.Origin)
	if id != "" {
		p.Reviews = append(p.Reviews, ProjectReview{ItemID: id, Cause: "owner:status", Number: p.Reviews[j].Number, Version: p.Version, StatusChanged: true})
	}
	return events
}

func (s State) projectStopCandidate(i int) bool {
	it := s.Items[i]
	// Keep an unknown external effect reconcilable by its original attempt.
	// It has no runnable continuation while the project is stopped.
	if it.State == ItemWaiting && it.WaitReason == WaitExecutor {
		return false
	}
	if !openItem(it) || it.State == ItemSubmitted {
		return false
	}
	root := s.Items[s.assignmentRoot(i)].ID
	if j := s.Project.review(root); j >= 0 {
		return s.Project.Reviews[j].Cause != "owner:stop" && s.Project.Reviews[j].Cause != "owner:status"
	}
	return s.Project.group(root) >= 0 || s.Project.page(root) >= 0 || it.serving()
}

// Once all attempts of a part have failed, its parent and downstream
// dependencies would wait forever. Retire only that failed tree and retain
// its evidence. Never cancel a sibling already running or guess an unknown
// effect. A replacement needs the coordinator's explicit, bounded replan.
func (s State) abandonedProjectItems() []int {
	var failed map[int]bool
	for _, g := range s.Project.Groups {
		if g.DeliveryFollowup == nil || g.Blocker != staleDeliveryFollowupBlocker {
			continue
		}
		if root := s.itemIndex(g.Board); root >= 0 {
			if failed == nil {
				failed = map[int]bool{}
			}
			failed[root] = true
		}
	}
	for i, it := range s.Items {
		if it.State != ItemFailed {
			continue
		}
		root := s.assignmentRoot(i)
		id := s.Items[root].ID
		page, group := s.Project.page(id), s.Project.group(id)
		if page >= 0 && s.Project.Pages[page].Blocker != "" || group >= 0 && s.Project.Groups[group].Blocker != "" {
			if failed == nil {
				failed = map[int]bool{}
			}
			failed[root] = true
		}
	}
	if len(failed) == 0 {
		return nil
	}
	var retired []int
	for i, it := range s.Items {
		if !openItem(it) || it.State == ItemRunning || it.State == ItemStopping || it.WaitReason == WaitExecutor || it.State == ItemSubmitted && it.ParentID == "" {
			continue
		}
		if failed[s.assignmentRoot(i)] {
			retired = append(retired, i)
		}
	}
	return retired
}

func (s State) projectStopLeft() bool {
	for i := range s.Items {
		if s.projectStopCandidate(i) {
			return true
		}
	}
	return false
}

func (s *State) stopProject(ref string, origin threadcore.Origin, limit int) ([]Event, []Outgoing) {
	var evs []Event
	var out []Outgoing
	for _, running := range []bool{true, false} {
		for i, it := range s.Items {
			if len(evs) >= limit {
				return evs, out
			}
			if (it.State == ItemRunning) != running || !s.projectStopCandidate(i) {
				continue
			}
			ev, cancel := stopOne(s, i, ref, origin)
			evs = append(evs, ev)
			if cancel != nil {
				out = append(out, *cancel)
			}
		}
	}
	return evs, out
}

func (p Project) noticeHeld() bool {
	return p.NoticeFailures >= projectNoticeLimit
}

func (p *Project) resetNotice() {
	p.NoticeRetryMs, p.NoticeVersion, p.NoticeFailures, p.NoticeFailure = 0, 0, 0, ""
}

// Automatic retries are bounded across changing goals and new blockers.
// A successful owner turn proves the coordinator is available again, but
// does not itself acknowledge the outstanding automatic report.
func (s State) settleProjectNotice(item Item, review ProjectReview, now int64, event Event) {
	p := s.Project
	if now <= 0 {
		return
	}
	if review.Cause == projectDeliveryFailure && review.CompletedMs > 0 && item.State == ItemStopped {
		return
	}
	manual := strings.HasPrefix(review.Cause, "owner:")
	if event.Kind == EventResultSubmitted {
		result := s.lastResult(item.ID)
		if result == nil {
			return
		}
		if manual || review.Version >= p.NoticeVersion && (result.ServiceAction == "" || review.Cause == "periodic" && p.NoticeFailure == "periodic") {
			p.resetNotice()
		}
		if !manual && result.ServiceAction == "" {
			if p.LostNotice == review.RecoveryOf {
				p.LostNotice = ""
			}
			p.NotifiedVersion = max(p.NotifiedVersion, review.Version)
			p.LastReportMs = max(p.LastReportMs, now)
			if review.Cause == "stalled" {
				p.LastStallMs = max(p.LastStallMs, review.OpenedMs)
			}
		}
		return
	}
	// A historical reply confirmed after an unknown outcome is not a
	// delivered report. Keep the same bounded recovery budget as a failure.
	if review.Unconfirmed {
		return // late reconciliation cannot charge the recovery budget twice
	}
	lost := event.Kind == EventAttemptUnknownEffect && item.State == ItemWaiting && item.WaitReason == WaitExecutor
	if lost {
		p.Reviews[p.review(item.ID)].Unconfirmed = true
		if !manual {
			p.LostNotice = item.ID
		}
	}
	undelivered := lost || item.State == ItemFailed || item.State == ItemStopped && event.Kind == EventItemStopped && review.Version == p.Version
	if manual || !undelivered || p.Paused || s.Stopped() || p.noticeHeld() || p.NoticeRetryMs > now && p.NoticeVersion == review.Version {
		return
	}
	p.deferProjectNotice(review, now)
}

func (p *Project) deferProjectNotice(review ProjectReview, now int64) {
	if p.noticeHeld() {
		return
	}
	p.NoticeFailures++
	p.NoticeFailure, p.NoticeVersion = review.Cause, review.Version
	p.NoticeRetryMs = 0
	if !p.noticeHeld() {
		p.NoticeRetryMs = now + projectDigestMs<<(p.NoticeFailures-1)
	}
}

// Compare the actual transition instead of keeping a list of owner commands.
// For example, another review round can wake the parent through a new fix,
// and renewal of a session can wake several tasks in one policy change.
func (s State) settleProjectWaits(prev State) {
	p := s.Project
	for i, it := range s.Items {
		var before Item
		if i < len(prev.Items) {
			before = prev.Items[i]
			if before.ID != it.ID {
				before, _ = prev.Item(it.ID)
			}
		}
		if before.State == it.State && before.WaitReason == it.WaitReason {
			continue
		}
		const external = portfolioOwner | portfolioEffect | portfolioContext | portfolioProjectPaths
		oldWait := portfolioItemBlocker(before, true) & external
		newWait := portfolioItemBlocker(it, true) & external
		if oldWait == newWait {
			continue
		}
		root := s.Items[s.assignmentRoot(i)].ID
		if p.group(root) < 0 && p.page(root) < 0 {
			continue
		}
		p.Version++
		p.Remainder = false
		if newWait != 0 {
			p.AlertVersion = p.Version
		}
	}
}

func (s *State) settleProject(prev State, now int64, events []Event) {
	p := s.Project
	if p == nil {
		return
	}
	s.settleProjectWaits(prev)
	if now > 0 && p.NextReviewMs == 0 && !p.Paused {
		p.NextReviewMs = now + projectDayMs
		p.LastChangeMs = now
		p.LastReportMs = now
	}
	for _, e := range events {
		if e.Kind == EventWorkReconfigured {
			p.clearFailedHolders()
			if p.noticeHeld() {
				p.resetNotice()
			}
		}
		if e.ItemID == "" {
			continue
		}
		i := s.itemIndex(e.ItemID)
		if i < 0 {
			continue
		}
		it := s.Items[i]
		if j := p.review(it.ID); j >= 0 {
			s.settleProjectNotice(it, p.Reviews[j], now, e)
		}
		if e.Kind == EventAttemptLimited && it.AssigneeID == CooperatorID {
			p.Version++
			p.AlertVersion = p.Version
		}
		if e.Kind == EventItemAccepted && now > 0 {
			if j := p.review(it.ID); j >= 0 && p.Reviews[j].OpenedMs == 0 {
				p.Reviews[j].OpenedMs = now
			}
		}
		if e.Kind == EventResultSubmitted && now > 0 {
			if j := p.review(it.ID); j >= 0 && p.Reviews[j].CompletedMs == 0 {
				p.Reviews[j].CompletedMs = now
				p.LastReviewMs = max(p.LastReviewMs, now)
			}
		}
		switch it.State {
		case ItemFailed, ItemStopped, ItemStopping:
			// A later round replaces the previous fix in the same transition.
			if it.State == ItemStopped && it.FixOf != "" && slices.ContainsFunc(s.Items, func(other Item) bool {
				return other.FixOf == it.ID && other.ParentID == it.ParentID
			}) {
				continue
			}
			// Accepting a result retires superseded reviews and fixes.
			// This is an owner decision, not a new block on the parent.
			part := i
			if it.ReviewOf != "" {
				part = s.itemIndex(it.ReviewOf)
			}
			if part >= 0 && s.Items[s.rootIndex(part)].State == ItemDone {
				continue
			}
			reason := projectFailure(it)
			root := s.Items[s.assignmentRoot(i)].ID
			if j := p.page(root); j >= 0 && !p.Pages[j].Planned && p.Pages[j].Blocker == "" {
				p.Pages[j].Blocker = reason
				p.Version++
				p.AlertVersion = p.Version
			}
			if j := p.group(root); j >= 0 && p.Groups[j].VerifiedBy == "" && p.Groups[j].Blocker == "" {
				p.Groups[j].Blocker = reason
				p.Version++
				p.AlertVersion = p.Version
			}
		case ItemDone:
			if e.Kind == EventPartAccepted && now > 0 {
				p.LastChangeMs = now
			}
		}
	}
}
