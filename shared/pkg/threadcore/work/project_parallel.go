package work

import "slices"

type projectPathLane struct {
	paths   []string
	started bool
}

// ProjectOccupiedPaths returns the write scopes already taken by this Work.
// A lane keeps the complete approved scope through review and composition.
// Findings accepted by its cooperator end that lane. A follow-up correction
// gets a new lane and competes for its new scope as a unit.
func (s State) ProjectOccupiedPaths() []string {
	lanes, _ := s.projectPathLanes()
	var occupied []string
	for _, lane := range lanes {
		if lane.started {
			occupied = append(occupied, lane.paths...)
		}
	}
	slices.Sort(occupied)
	return slices.Compact(occupied)
}

// ProjectAttemptPaths returns the write scope of an isolated Development lane
// in this state. The host freezes it when starting the attempt so its resource
// stays reserved through a configuration change and an unknown outcome.
func (s State) ProjectAttemptPaths(itemID string) []string {
	key, _ := s.ProjectBox(itemID)
	if key == "" {
		return nil
	}
	lanes, _ := s.projectPathLanes()
	paths := lanes[key].paths
	slices.Sort(paths)
	return slices.Compact(paths)
}

// ProjectWaitingPaths returns the current approved scope of a task held by a local repository conflict.
func (s State) ProjectWaitingPaths(itemID string) []string {
	if s.Project == nil || s.Project.Paused || s.Stopped() {
		return nil
	}
	i := s.itemIndex(itemID)
	if i < 0 || s.Items[i].State != ItemWaiting || s.Items[i].WaitReason != WaitProjectPaths || !s.Resource.AdmitsFolder() {
		return nil
	}
	return s.ProjectAttemptPaths(itemID)
}

// ProjectPathsOverlap reports whether a path or a directory in either approved Development scope intersects the other.
func ProjectPathsOverlap(a, b []string) bool {
	return overlappingFiles(a, b)
}

func (s State) projectPathLanes() (lanes map[string]projectPathLane, keys map[string]string) {
	flow, dev := s.development()
	if s.Project == nil || !s.Project.Boxes {
		return nil, nil
	}
	if !dev {
		flow = developmentFlow{}
	}
	groups := make(map[string]bool)
	for _, group := range s.Project.Groups {
		if group.Board != "" && !group.checkOnly() && group.VerifiedBy == "" &&
			(group.Blocker == "" || !s.safeProjectRetry(group.Board)) {
			groups[group.Board] = true
		}
	}
	if len(groups) == 0 {
		return nil, nil
	}
	stopped := s.Stopped()
	started, uncertain := make(map[string]bool), make(map[string]bool)
	for _, attempt := range s.Attempts {
		started[attempt.ItemID] = true
		if (stopped || s.Project.Paused) && (attempt.Outcome == OutcomeOpen || attempt.Outcome == OutcomeUnknownEffect) {
			key, _ := s.ProjectBox(attempt.ItemID)
			uncertain[key] = true
		}
	}
	closed := make(map[string]bool)
	for i, item := range s.Items {
		if dev && groups[item.ParentID] && item.Role == flow.verify && item.State == ItemDone {
			if result := s.standingResult(i); result != nil && len(result.Evidence) > 0 && result.Evidence[0] == "changes" {
				key, _ := s.ProjectBox(item.ID)
				closed[key] = true
			}
		}
	}
	lanes = make(map[string]projectPathLane)
	keys = make(map[string]string)
	for _, item := range s.Items {
		if !groups[item.ParentID] || !projectPathWriter(item, flow) {
			continue
		}
		key, _ := s.ProjectBox(item.ID)
		board, _ := s.Item(item.ParentID)
		if key == "" || closed[key] || (stopped || s.Project.Paused && board.State == ItemStopped) && !uncertain[key] {
			continue
		}
		// Revoking stale planning evidence stops new snapshots. A writer
		// already using that scope must still retain it until reconciliation.
		task, ok := s.projectBuildTask(item.ID, true)
		if !ok {
			continue
		}
		lane := lanes[key]
		lane.paths = append(lane.paths, task.Files...)
		lane.started = lane.started || started[item.ID]
		lanes[key] = lane
		keys[item.ID] = key
	}
	return lanes, keys
}

func (s *State) syncProjectPathWaits(cmd ScheduleInput) []Event {
	if s.Project == nil || !s.Project.Boxes || s.Project.Paused || !s.Resource.AdmitsFolder() {
		return nil
	}
	var lanes map[string]projectPathLane
	var keys map[string]string
	if len(cmd.ProjectPeerPaths) > 0 {
		lanes, keys = s.projectPathLanes()
	}
	var events []Event
	for i := range s.Items {
		item := &s.Items[i]
		waiting := item.State == ItemWaiting && (item.WaitReason == WaitProjectPaths || item.WaitReason == WaitProjectExchange)
		if waiting && item.WaitReason == WaitProjectExchange && s.projectHandoffPending(item.ID, cmd.NowMs) {
			continue
		}
		if !waiting && item.State != ItemReady && !item.queued() {
			continue
		}
		key := keys[item.ID]
		lane := lanes[key]
		// A lane already started before an overlapping legacy lane was known
		// stays executable in its own box. Waiting for each other would deadlock.
		unreserved := !lane.started && overlappingFiles(lane.paths, cmd.ProjectPeerPaths)
		if item.Merge != nil && item.MergeOf != "" && item.Generation == 0 {
			unreserved = unreserved || overlappingFiles(item.Merge.Files, cmd.ProjectPeerPaths)
		}
		blocked := key != "" && unreserved && s.depsDone(*item) && s.afterPassed(*item)
		if waiting == blocked && (!blocked || item.WaitReason == WaitProjectPaths) {
			continue
		}
		item.Revision++
		if blocked {
			item.State, item.WaitReason = ItemWaiting, WaitProjectPaths
			item.WaitDetail = "Another local Work holds overlapping paths. This task resumes when the paths are free."
			item.QueuedAtMs = 0
			events = append(events, newEvent(s, EventItemWaiting, item.ID, cmd.CommandRef, cmd.Origin))
			continue
		}
		item.State, item.WaitReason, item.WaitDetail = ItemReady, "", ""
		if item.QueueRole != "" {
			item.State = ItemAccepted
		} else if !s.depsDone(*item) || !s.afterPassed(*item) {
			item.State, item.WaitReason = ItemWaiting, WaitDependency
		}
		events = append(events, newEvent(s, EventWaitSatisfied, item.ID, cmd.CommandRef, cmd.Origin))
	}
	return events
}
