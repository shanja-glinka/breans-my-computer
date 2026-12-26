package work

import (
	"fmt"
	"math"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// Assign reassigns the current executor of an item that has not started. Items are
// assigned at acceptance, so Assign serves the reassignment and the claim of a
// delegated part. The owner assigns any item; the cooperator assigns an item below an item of
// its own and, while it has an obstacle, a direct root of the owner (coopRootObstacle). The expected revision is checked
// first: a mismatch returns a StaleRevisionError with the item as it is now, and the
// caller that lost the race starts nothing. The item becomes ready when its
// dependencies are done and waits for them otherwise. An assignment by the cooperator of a failed task below an item of its
// own starts the task again with a new series of attempts, once for one task (retryTo, IMPL-119); the owner does that with RetryItem.
func (s State) Assign(cmd AssignInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ItemID == "" || cmd.AssigneeID == "" || cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: an assignment needs an item, an assignee and an actor", ErrInvalid)
	}
	if cmd.ActorID == AmbientID || s.isAmbient(cmd.ActorID) {
		return s, nil, nil, coded(ErrForbidden, CodeAmbientOnlyObserves, "the ambient assigns nothing: it only submits an observation")
	}
	ii := s.itemIndex(cmd.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, cmd.ItemID)
	}
	byCooperator := false
	switch {
	case cmd.ActorID == s.Work.OwnerID:
	case s.canCooperatorAssign(cmd, ii):
		// Besides what is below its own items, the cooperator reassigns a direct root of the owner only while that root
		// has an obstacle: its executor is unavailable or keeps failing it (coopRootObstacle). It never takes a healthy
		// assignment, and a started one stays with its executor: assignable below refuses it, and stopping is the owner's.
		byCooperator = true
	default:
		return s, nil, nil, fmt.Errorf("%w: %q assigns neither as the owner nor as the cooperator below its own item or on an obstructed root of the owner", ErrForbidden, cmd.ActorID)
	}
	if err := s.refuseAmbient(cmd.AssigneeID, "an assignment"); err != nil {
		return s, nil, nil, err
	}
	if k := s.Items[ii].kind(); k.SelfClosing() && cmd.AssigneeID != s.Items[ii].AssigneeID {
		// The inbox of a participant holds the records addressed to it; moving it would leave them unhandled.
		return s, nil, nil, fmt.Errorf("%w: a %s item stays with its participant", ErrInvalid, k)
	}
	if !s.isParticipant(cmd.AssigneeID) {
		return s, nil, nil, fmt.Errorf("%w: participant %q", ErrNotFound, cmd.AssigneeID)
	}
	it := s.Items[ii]
	if it.Revision != cmd.ExpectedRevision {
		return s, nil, nil, StaleRevisionError{Current: cloneItem(it)}
	}
	retrying := byCooperator && it.State == ItemFailed
	switch {
	case retrying && it.CooperatorRetried:
		return s, nil, nil, coded(ErrForbidden, CodeRetryUsed, "the cooperator already started item %q again once", it.ID)
	case retrying:
		if err := s.retryRefusal(ii); err != nil {
			return s, nil, nil, err
		}
	case !assignable(it):
		return s, nil, nil, fmt.Errorf("%w: item %q is %s and cannot be assigned", ErrInvalidTransition, it.ID, it.State)
	}
	if s.replacementHeld(it) {
		return s, nil, nil, fmt.Errorf("%w: replaced item %q has not stopped", ErrInvalidTransition, it.Replaces)
	}
	role, err := s.roleFor(cmd.AssigneeID, cmd.Role, it.Role)
	if err != nil {
		return s, nil, nil, err
	}
	if !byCooperator && slices.Contains(s.developmentReturnAuthors(it), cmd.AssigneeID) {
		return s, nil, nil, coded(ErrInvalidTransition, CodeDevelopmentPacket, "a writer cannot independently verify the returned board")
	}
	if byCooperator {
		if failed := s.Project.failedHolders(it.ParentID); failed != nil && slices.Contains(*failed, cmd.AssigneeID) {
			return s, nil, nil, projectError("this worker is unavailable for the current project block")
		}
		if slices.Contains(s.projectExcludedAuthors(it), cmd.AssigneeID) {
			return s, nil, nil, projectError("the verifier must be independent of all authors")
		}
		if _, enabled := s.development(); enabled && s.developmentPart(it) && !s.afterPassed(it) {
			return s, nil, nil, coded(ErrInvalidTransition, CodeDevelopmentPacket, "the preceding development tasks have not been accepted")
		}
		// The cooperator moves work between holders of the role of the item; it never changes the role nor widens who may
		// do it (K90, K124), and it never gives work to itself or to another service participant.
		if cmd.Role != "" && cmd.Role != it.Role {
			return s, nil, nil, fmt.Errorf("%w: the cooperator keeps role %q of item %q", ErrForbidden, it.Role, it.ID)
		}
		p, _ := s.participant(cmd.AssigneeID)
		if p.kind().Service() || p.ID == cmd.ActorID {
			return s, nil, nil, fmt.Errorf("%w: the cooperator assigns no item to itself or service participant %q", ErrForbidden, p.ID)
		}
		if it.Role != "" && !slices.Contains(p.Roles, it.Role) {
			return s, nil, nil, fmt.Errorf("%w: participant %q does not hold role %q", ErrForbidden, cmd.AssigneeID, it.Role)
		}
	}
	if xi := s.itemIndex(it.ReviewOf); xi >= 0 && s.Items[xi].AssigneeID == cmd.AssigneeID {
		return s, nil, nil, fmt.Errorf("%w: the author of a result does not review it", ErrForbidden)
	}
	if need := s.reviewRoleOf(it); need != "" {
		// A review item stays a review: only a participant that holds the reviewing role takes it, and in that role.
		if cmd.Role != "" && cmd.Role != need {
			return s, nil, nil, fmt.Errorf("%w: a review item runs in role %q", ErrInvalid, need)
		}
		if p, _ := s.participant(cmd.AssigneeID); !slices.Contains(p.Roles, need) {
			return s, nil, nil, fmt.Errorf("%w: participant %q does not hold the reviewing role %q", ErrForbidden, cmd.AssigneeID, need)
		}
		role = need
	}
	if byCooperator && role != it.Role {
		// The role the assignment resolves, the default role of the assignee included, stays the role of the item, an
		// empty one too (K124).
		return s, nil, nil, fmt.Errorf("%w: the cooperator keeps role %q of item %q, the assignment gives %q", ErrForbidden, it.Role, it.ID, role)
	}
	next := s.clone()
	if retrying {
		evs := retryTo(&next, ii, cmd.AssigneeID, role, cmd.CommandRef, cmd.Origin)
		next.Items[ii].CooperatorRetried = true
		return next, evs, nil, nil
	}
	ev := assignTo(&next, ii, cmd.AssigneeID, role, cmd.CommandRef, cmd.Origin)
	return next, []Event{ev}, nil, nil
}

// canCooperatorAssign retains the ordinary Work assignment bounds for either
// cooperator. A local cooperator can arrive only through the authenticated agent path.
func (s State) canCooperatorAssign(cmd AssignInput, ii int) bool {
	return cmd.ActorID == s.cooperator() &&
		(cmd.ActorID == CooperatorID || (cmd.Origin == threadcore.OriginAgent && cmd.ActorID == s.Work.LocalCooperatorID)) &&
		(s.inCooperatorSubtree(ii) || s.coopRootObstacle(ii))
}

// assignTo names assignee as the executor of the item at position ii in the given role, bumps the
// revision and moves the item to ready, or to waiting on its dependencies when some
// of them are not done. It journals the assignment and returns its event. The role is
// fixed here: the caller resolved it from the roles of the assignee.
func assignTo(next *State, ii int, assignee, role, ref string, origin threadcore.Origin) Event {
	x := &next.Items[ii]
	x.AssigneeID = assignee
	x.Role = role
	x.QueueRole, x.QueuedAtMs = "", 0 // an executor takes the item out of the queue of its role (IMPL-070, D-126)
	x.Revision++
	if next.depsDone(*x) {
		x.State = ItemReady
		x.WaitReason = ""
	} else {
		x.State = ItemWaiting
		x.WaitReason = WaitDependency
	}
	return newEvent(next, EventItemAssigned, x.ID, ref, origin)
}

// Schedule starts attempts for ready items. For each participant, in the order of
// the work, it takes the ready items assigned to that participant in first in, first
// out order of AcceptedSeq, and it stops at the parallel limit of the participant.
// Each started attempt takes the next reserved slot of cmd. The start records the
// attempt, the generation and the running state, and it returns an execute request
// in the same State. The attempt freezes what the executor will receive: the configuration
// revision, the role of the item, whether the run expects the structured action output (an
// item with a role does) and the data layer assembled from the state at this moment (B4 N3).
// Before that it hands the queued tasks of the roles to free holders (handOut). When the slots run out the call ends without
// an error.
func (s State) Schedule(cmd ScheduleInput) (State, []Event, []Outgoing, error) {
	return s.scheduleReady(cmd, "", false)
}

// ScheduleAssistantItem reserves one managed representative item for an authenticated local broker.
func (s State) ScheduleAssistantItem(cmd ScheduleInput, itemID string) (State, []Event, []Outgoing, error) {
	if itemID == "" || cmd.ParticipantID != s.Work.RepresentativeID || len(cmd.Attempts) != 1 {
		return s, nil, nil, ErrInvalid
	}
	return s.scheduleReady(cmd, itemID, false)
}

func (s State) scheduleReady(cmd ScheduleInput, onlyItem string, local bool) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.NowMs < 0 {
		return s, nil, nil, fmt.Errorf("%w: the time of a schedule cannot be negative", ErrInvalid)
	}
	if s.Work.LocalOnly && !local {
		// The executor loop must not deliver local-only Work to Core.
		return s, nil, nil, nil
	}
	if s.Stopped() {
		// The owner stopped the whole work (StopWork): no turn starts again.
		return s, nil, nil, nil
	}
	if cmd.ParticipantID != "" && !s.isParticipant(cmd.ParticipantID) {
		return s, nil, nil, fmt.Errorf("%w: participant %q", ErrNotFound, cmd.ParticipantID)
	}
	if s.Hold != nil && (cmd.NowMs == 0 || cmd.NowMs < s.Hold.UntilMs) {
		// The whole work is held back at the limit of the provider (K125): nothing starts, and a schedule without the time
		// cannot tell that the hold ended.
		return s, nil, nil, nil
	}
	next := s.clone()
	var evs []Event
	var outs []Outgoing
	evs = append(evs, resumeInterruptedRuns(&next, cmd)...)
	slots := cmd.Attempts
	// The tasks of the queues of the roles go to their free holders first, without a model turn, so a task handed out may
	// start below in the same call (IMPL-070, D-126). A held work returned above hands out nothing.
	if onlyItem == "" {
		evs = append(evs, next.syncProjectPathWaits(cmd)...)
		evs = append(evs, handOut(&next, cmd.ParticipantID, cmd.CommandRef, cmd.Origin, cmd.NowMs)...)
	}
	for _, p := range s.Work.Participants {
		if cmd.ParticipantID != "" && p.ID != cmd.ParticipantID {
			continue
		}
		// An inbox item with nothing left to provide closes without a call of the model (W02).
		evs = append(evs, closeEmptyInboxes(&next, p.ID, cmd.CommandRef, cmd.Origin)...)
		if next.Project.limited(p.ID, cmd.NowMs) {
			continue
		}
		if p.kind() == ParticipantMember && !s.Resource.AdmitsFolder() {
			// The copy of the project is being taken away, is gone, is being made again or is blocked (D-143): no move that needs the
			// folder starts. The cooperator and the ambient need none and go on.
			continue
		}
		capacity := s.Work.Limits.MaxParallelPerParticipant - next.activeCount(p.ID)
		kind := p.kind()
		if local && s.IsLocalCooperator(p.ID) {
			kind = ParticipantCooperator
		}
		turns := s.Work.Limits.serviceTurns(kind)
		if turns > 0 && kind == ParticipantCooperator && cmd.NowMs == 0 {
			// A service participant runs by the hour (K89, K120). Without the time of the schedule its hour cannot be
			// counted, and the cooperator is then not scheduled at all (K114); the ambient and the team are not held by time.
			continue
		}
		for _, ii := range next.readyFor(p.ID) {
			if capacity <= 0 || len(slots) == 0 {
				break
			}
			if turns > 0 && cmd.NowMs > 0 && next.serviceTurns(p.ID, cmd.NowMs) >= turns {
				// The hour is counted before every start, the attempts this command started included, so one schedule
				// with several ready items and slots never starts more turns than the hour has left.
				break
			}
			it := &next.Items[ii]
			if next.replacementHeld(*it) || next.projectHeld(ii) {
				continue
			}
			if j := next.Project.review(it.ID); j >= 0 && next.Project.Reviews[j].Cause == projectDeliveryFailure {
				review := next.Project.Reviews[j]
				if cmd.NowMs > 0 && !next.deliveryReviewRunnable(review, cmd.NowMs) {
					evs = append(evs, next.retireDeliveryReview(ii, cmd.CommandRef, cmd.Origin, cmd.NowMs))
					continue
				}
				if cmd.DeliveryReviewItem != it.ID || cmd.DeliveryReviewWatermark != next.Project.DeliveryReviewWatermark() {
					continue
				}
				if cmd.DeliveryReview == nil || !next.ProjectDeliveryReviewCurrent(*cmd.DeliveryReview, cmd.NowMs) {
					next.Project.invalidateDeliveryReview(review, cmd.DeliveryReviewWatermark)
					evs = append(evs, next.retireDeliveryReview(ii, cmd.CommandRef, cmd.Origin, cmd.NowMs))
					continue
				}
			}
			if onlyItem != "" && it.ID != onlyItem {
				continue
			}
			if onlyItem == "" && slices.Contains(cmd.Held, it.ID) {
				// The local assistant lane claimed this item for its own start (IMPL-083 phase 4 L4W).
				continue
			}
			if it.kind() == ItemKindCoordination && next.coordinationHeld() {
				// The cooperator did not move the work on, or its repeated failures are under review or with the person: its
				// coordination item waits (K123, IMPL-067 F-024); its own parts and the rest of the team still run.
				continue
			}
			if it.kind() == ItemKindInbox && cmd.NowMs > 0 && next.inboxTurns(p.ID, cmd.NowMs) >= s.Work.Limits.inboxTurns() &&
				!next.followupShown(p.ID, p.InboxCursor, math.MaxInt64) {
				// The hourly limit of inbox turns holds the item ready until the window moves on (K103, K114). It bounds the talk of the
				// participants among themselves; the owner who wrote is never kept waiting by it. The records before the words of the owner are
				// read on the way, in the order they came: they wait already, so the turns past the limit are as many as they fill.
				continue
			}
			if it.Attempts >= s.Work.Limits.MaxAttempts {
				// Transitions keep a ready item below the limit, so this is a broken
				// state: the item fails with a reason instead of waiting unseen.
				it.State = ItemFailed
				it.WaitReason = ""
				it.FailureReason = "attempt limit reached"
				it.Revision++
				evs = append(evs, newEvent(&next, EventItemFailed, it.ID, cmd.CommandRef, cmd.Origin))
				continue
			}
			slot := slots[0]
			if slot.AttemptID == "" || slot.ExecutionRequestID == "" {
				return s, nil, nil, fmt.Errorf("%w: an attempt slot needs an attempt id and an execution request id", ErrInvalid)
			}
			if next.attemptIndex(slot.ExecutionRequestID) >= 0 || next.attemptIndexByID(slot.AttemptID) >= 0 {
				return s, nil, nil, fmt.Errorf("%w: attempt slot %q is already used", ErrConflict, slot.AttemptID)
			}
			orig := cloneItem(*it) // what the item was, should the budget of its session hold it back
			it.Generation++
			it.State = ItemRunning
			it.WaitReason = ""
			it.Revision++
			if it.kind() == ItemKindObservation {
				// Besides the events of the range it was asked about (IMPL-067 F-024), the ambient is shown the state of the
				// work as it is at this start: the observation is versioned by the event of that state (F-008), so a change
				// after the request is never silent. The bound of the request stays readable as AcceptedSeq-1 (observedRange).
				it.ObserveUpToSeq = next.NextSeq - 1
			}
			team := cmd.Team
			team.ProjectConditions = cmd.ProjectConditions
			layer := next.assembleLayerWith(ii, cmd.Events, cmd.RepoDocs, cmd.RoleTools, team, cmd.Interrupted...)
			snap := Snapshot{
				Development: next.developmentAssignment(ii),
				ProjectRead: next.Work.Engineer && p.kind() == ParticipantCooperator && it.kind() == ItemKindTask &&
					cmd.Team.Folder != "" && next.Resource.AdmitsFolder(),
				ConfigRevision:  s.Work.ConfigRevision,
				SessionRevision: s.Work.SessionRevision,
				Role:            it.Role,
				Schema:          it.Role != "" || p.kind() != ParticipantMember,
				SchemaKind:      SchemaKindWithHandoff(s.Work.Coop, s.Work.Resources, s.Work.Decisions, s.Work.Handoff, it.Role != "" || p.kind() != ParticipantMember, p.kind()),
				Context:         layer.Text,
				InboxUpTo:       layer.InboxUpTo,
				PressureFrom:    layer.PressureFrom,
				ConditionsUpTo:  layer.ConditionsUpTo,
				EventsUpTo:      layer.EventsUpTo,
			}
			// The session of the task (IMPL-072 A1): the same task of the same participant goes on after its accepted turn.
			sess := next.sessionFor(ii, p.ID, slot.AttemptID, snap)
			if sess.hold {
				// The session of the task reached its budget and the cooperator chose no policy that renews it (A2 step 6, D-148 item 3): the turn does
				// not start, the slot stays free, and the task waits for the decision of the cooperator, who is told (Settle, context_limit).
				*it = orig
				it.State, it.WaitReason = ItemWaiting, WaitContextLimit
				it.Revision++
				evs = append(evs, newEvent(&next, EventItemWaiting, it.ID, cmd.CommandRef, cmd.Origin))
				evs = append(evs, openForOwner(&next, cmd.CommandRef, cmd.Origin)...) // the owner does not wait for the decision about a session
				continue
			}
			slots = slots[1:]
			snap.SessionKey, snap.ResumeAfter, snap.SessionDelta, snap.SessionRenewed = sess.key, sess.resumeAfter, sess.delta, sess.renewed
			it.RenewSession = false
			next.Attempts = append(next.Attempts, Attempt{
				ID:                 slot.AttemptID,
				ItemID:             it.ID,
				Generation:         it.Generation,
				ExecutionRequestID: slot.ExecutionRequestID,
				ParticipantID:      p.ID,
				Outcome:            OutcomeOpen,
				StartedAtMs:        cmd.NowMs,
				Snapshot:           snap,
			})
			evs = append(evs, newEvent(&next, EventItemStarted, it.ID, cmd.CommandRef, cmd.Origin))
			next.beginProjectComposition(*it)
			outs = append(outs, Outgoing{
				Kind:               OutgoingExecute,
				WorkID:             s.Work.ID,
				ExecutionRequestID: slot.ExecutionRequestID,
				ItemID:             it.ID,
				Generation:         it.Generation,
				ParticipantID:      p.ID,
			})
			capacity--
		}
	}
	next.stampQueue(cmd.NowMs) // the tasks still queued begin to wait now when no earlier command carried a time
	return next, evs, outs, nil
}

// ResultDisposition tells how a result reported for the attempt of executionRequestID
// is handled: Judge for the current attempt, Ignore for an attempt that already has a
// result, has ended, or belongs to a stopping or stopped item, and Supersede for an
// attempt the work moved past. An unknown attempt is ignored.
func (s State) ResultDisposition(executionRequestID string) threadcore.Disposition {
	ai := s.attemptIndex(executionRequestID)
	if ai < 0 || s.Project != nil && s.ExecutionStopped(s.Attempts[ai].ItemID) {
		return threadcore.DispositionIgnore
	}
	return s.disposition(ai)
}

// RecordResult records the result of the attempt that the execution request
// identifies. A current attempt submits its item. Any other result is kept on its
// attempt as history and changes no item. A repeated result for the same attempt
// changes nothing, and a different text for it is a conflict. When the role of the item has
// a reviewer, the submitted result also creates the review item cmd.ReviewItemID for a
// participant other than the author (B4 item 6).
func (s State) RecordResult(cmd RecordResultInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || cmd.Text == "" {
		return s, nil, nil, fmt.Errorf("%w: a result needs an execution request and a text", ErrInvalid)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if err := s.checkSubmit(ai, cmd); err != nil {
		return s, nil, nil, err
	}
	if prev := s.Attempts[ai].Result; prev != nil {
		if prev.Text == cmd.Text && prev.ToPerson == cmd.ToPerson && slices.Equal(prev.Evidence, cmd.Evidence) && sameProjectDelivery(prev.Delivery, cmd.Delivery) {
			return s, nil, nil, nil
		}
		return s, nil, nil, fmt.Errorf("%w: attempt %q already has another result", ErrConflict, cmd.ExecutionRequestID)
	}
	if cmd.ToPerson {
		if err := s.checkOwnerResult(ai, cmd); err != nil {
			return s, nil, nil, err
		}
	}
	disp := s.disposition(ai)
	reviewer := ""
	if disp == threadcore.DispositionJudge && s.Items[s.itemIndex(s.Attempts[ai].ItemID)].MergeOf == "" {
		var err error
		if reviewer, err = s.reviewerOf(s.Attempts[ai], cmd.ReviewItemID); err != nil {
			return s, nil, nil, err
		}
	}
	next := s.clone()
	att := &next.Attempts[ai]
	att.Result = &Result{
		ItemID:        att.ItemID,
		AttemptID:     att.ID,
		SubmittedBy:   att.ParticipantID,
		Text:          cmd.Text,
		Evidence:      slices.Clone(cmd.Evidence),
		ServiceAction: cmd.ServiceAction,
		ToPerson:      cmd.ToPerson,
		Delivery:      cmd.Delivery.clone(),
	}
	if disp == threadcore.DispositionJudge {
		att.Outcome = OutcomeSubmitted
		advanceCursor(&next, ai)
		xi := next.itemIndex(att.ItemID)
		x := &next.Items[xi]
		var evs []Event
		if check := cmd.ProjectVersion; check != nil && check.Delivery != nil {
			// A signed failure seen during publication is a delivery fact, not
			// a checkout change. Keep the older verifier's proof as history.
			tick := TickInput{CommandRef: cmd.CommandRef, Origin: threadcore.OriginSystem, NowMs: check.DeliveryObservedMs, Delivery: check.Delivery}
			if next.projectDeliveryObservationAllowed(tick) {
				evs = append(evs, next.observeProjectDelivery(tick))
			}
		}
		if changed, err := next.recheckProjectBeforeReport(xi, cmd); err != nil {
			return s, nil, nil, err
		} else if changed {
			// Keep the outdated text as an internal receipt only. The new
			// independent check will prompt a fresh coordinator report.
			att.Result.ServiceAction = "project_stale"
		} else if err := next.projectSubmit(xi, cmd); err != nil {
			return s, nil, nil, err
		} else if next.Project.review(x.ID) >= 0 && len(cmd.Evidence) == 4 && cmd.Evidence[0] == "replan" && next.Work.OwnerID != "" {
			evs = append(evs, noteLeadProgress(&next, x.ID, "replan:"+x.ID, "## План работы изменён\n\n"+cmd.Evidence[3], cmd.CommandRef, cmd.Origin))
		}
		if j := next.Project.review(x.ID); j >= 0 {
			periodic := next.Project.Reviews[j].Cause == "periodic"
			if att.Result.ServiceAction == "" && (len(cmd.Evidence) > 0 && cmd.Evidence[0] == "quiet" || periodic && next.Project.Quiet && next.Project.Reviews[j].RecoveryOf == "" && (len(cmd.Evidence) == 0 || cmd.Evidence[0] == "report")) {
				att.Result.ServiceAction = "project_quiet"
			}
		}
		x.State = ItemSubmitted
		x.WaitReason = ""
		x.WaitDetail = "" // the hold of a running attempt ends with it
		x.Revision++
		evs = append(evs, newEvent(&next, EventResultSubmitted, x.ID, cmd.CommandRef, cmd.Origin))
		evs = append(evs, markStaleConditions(&next, ai, *att, xi, cmd.CommandRef, cmd.Origin)...)
		switch {
		case reviewer != "" && next.batchHoldsReview(xi):
			// The review of a part of a batch with checks waits for the checks of the batch on its version (IMPL-072 A7.1).
			next.Items[xi].ReviewHeld = cmd.ReviewItemID
		case reviewer != "":
			evs = append(evs, requestReview(&next, xi, reviewer, cmd.ReviewItemID, cmd.CommandRef, cmd.Origin)...)
		case x.FixOf != "" && next.reviewBy(x.Role) == "":
			evs = append(evs, approveFix(&next, xi, cmd.CommandRef, cmd.Origin)...)
		}
		if x.MergeOf != "" {
			x.State = ItemDone
			evs = append(evs, newEvent(&next, EventItemSelfClosed, x.ID, cmd.CommandRef, cmd.Origin))
			evs = append(evs, releaseDependents(&next, x.ID, cmd.CommandRef, cmd.Origin)...)
		} else {
			evs = append(evs, settleSubmitted(&next, xi, cmd.CommandRef, cmd.Origin)...)
		}
		if att.Result.ServiceAction == "project_stale" {
			evs = append(evs, next.refreshProjectStatus(xi, cmd)...)
		}
		evs = append(evs, takeLeftFollowups(&next, ai, cmd.CommandRef, cmd.Origin)...)
		return next, evs, nil, nil
	}
	// Historical coordinator text must not become a visible Work reply on
	// first insertion, replay or rebind. A later finding may only confirm
	// this immutable history. The kernel schedules a fresh report if due.
	if next.Project.review(att.ItemID) >= 0 {
		att.Result.ServiceAction = "project_stale"
	}
	if disp == threadcore.DispositionSupersede && att.Outcome == OutcomeOpen {
		att.Outcome = OutcomeCancelled
	}
	return next, []Event{newEvent(&next, EventResultSuperseded, att.ItemID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// checkSubmit applies the rules of a submit action to the attempt at position ai before anything is matched
// against the state (B4 N1). The bounds of the text and of the evidence hold for a run that was sent with the
// action schema; plain text is a submit only for a run that was sent without it; and a review item ends with a
// verdict, never with a submit.
func (s State) checkSubmit(ai int, cmd RecordResultInput) error {
	att := s.Attempts[ai]
	if err := s.checkObservation(ai, cmd.Text, cmd.Evidence); err != nil {
		return err
	}
	if err := s.checkCoopReview(ai, cmd.Text, cmd.Evidence); err != nil {
		return err
	}
	if att.Snapshot.Schema {
		if cmd.PlainText {
			return fmt.Errorf("%w: attempt %q expects a structured action, a plain text is not a submit", ErrInvalid, cmd.ExecutionRequestID)
		}
		if err := checkResultBounds(cmd.Text, cmd.Evidence); err != nil {
			return err
		}
	}
	if s.disposition(ai) == threadcore.DispositionJudge {
		// Service receipts finish an action in the inbox. Any other unresolved
		// question remains pending there and gets another turn.
		if cmd.ServiceAction == "" {
			if err := s.refuseOpenLeadQuestion(att); err != nil {
				return err
			}
		}
		ii := s.itemIndex(att.ItemID)
		if ii >= 0 {
			if err := s.projectPartCheck(ii, cmd); err != nil {
				return err
			}
		}
		if err := s.checkDevelopmentSubmit(ii, cmd); err != nil {
			return err
		}
		if ii >= 0 && s.Items[ii].ReviewOf != "" {
			return fmt.Errorf("%w: item %q is a review item and ends with a verdict, not a submit", ErrInvalidTransition, att.ItemID)
		}
	}
	return nil
}

func (s State) refuseOpenLeadQuestion(att Attempt) error {
	if att.ParticipantID != s.Work.RepresentativeID || s.Work.RepresentativeID == "" {
		return nil
	}
	for i, q := range s.Questions {
		if q.AskedBy == att.ParticipantID || q.Seq > att.Snapshot.InboxUpTo || q.Seq <= 0 ||
			q.AddressedTo != att.ParticipantID || !q.internal() || !s.questionWaiting(i) {
			continue
		}
		return coded(ErrInvalidTransition, CodeQuestionOpen, "question %s is open: answer it, relay it to the owner, or dismiss it", frameToken(q.ID))
	}
	return nil
}

// checkResultBounds refuses a result text or evidence beyond the bounds of an action.
func checkResultBounds(text string, evidence []string) error {
	if len(text) > MaxTextBytes {
		return fmt.Errorf("%w: a result is longer than %d bytes", ErrInvalid, MaxTextBytes)
	}
	if len(evidence) > MaxEvidenceItems {
		return fmt.Errorf("%w: a result has %d evidence values, more than %d", ErrInvalid, len(evidence), MaxEvidenceItems)
	}
	for _, e := range evidence {
		if len(e) > MaxEvidenceBytes {
			return fmt.Errorf("%w: an evidence value is longer than %d bytes", ErrInvalid, MaxEvidenceBytes)
		}
	}
	return nil
}

// keepRaw keeps the raw output of an invalid action on the attempt at position ai, cut to MaxRawOutputBytes.
func keepRaw(next *State, ai int, raw string) {
	if raw == "" {
		return
	}
	text, cut := clipText(raw, MaxRawOutputBytes)
	if cut {
		text += "…"
	}
	next.Attempts[ai].RawOutput = text
}

// FailAttempt records that an attempt ended without a result. A known failure counts
// as one failed attempt: it returns the item to ready while MaxAttempts is not used up
// and fails the item with its reason otherwise. An unknown effect is not counted and
// makes the item wait for reconciliation. The computer's facts decide the outcome of an interruption
// of the current attempt. A stale report is kept as history.
func (s State) FailAttempt(cmd FailAttemptInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || (cmd.Outcome != OutcomeFailed && cmd.Outcome != OutcomeUnknownEffect) {
		return s, nil, nil, fmt.Errorf("%w: a failure needs an attempt and a failed or unknown_effect outcome", ErrInvalid)
	}
	if cmd.RefusalCode != "" && (cmd.Outcome != OutcomeFailed || cmd.Reason != ReasonInvalidActionOutput || !KnownRefusalCode(cmd.RefusalCode)) {
		return s, nil, nil, fmt.Errorf("%w: a refusal code goes only with a failed invalid action and is a code of the work", ErrInvalid)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	att := s.Attempts[ai]
	if att.Outcome != OutcomeOpen {
		if att.Outcome == cmd.Outcome {
			return s, nil, nil, nil
		}
		return s, nil, nil, fmt.Errorf("%w: attempt %q already ended as %q", ErrInvalidTransition, cmd.ExecutionRequestID, att.Outcome)
	}
	if ii := s.itemIndex(att.ItemID); ii >= 0 && cmd.Outcome == OutcomeUnknownEffect && att.Outcome == OutcomeOpen &&
		s.Items[ii].State == ItemStopping && s.Items[ii].Generation == att.Generation {
		// An unknown effect of a stopping attempt is no proof that it stopped: the
		// item keeps stopping and waits for the executor until a confirmed cancel
		// (ConfirmStopped) or the owner's reconciliation ends it.
		next := s.clone()
		next.Attempts[ai].Outcome = OutcomeUnknownEffect
		keepRaw(&next, ai, cmd.Raw)
		x := &next.Items[ii]
		x.Revision++
		x.WaitReason = WaitExecutor
		if cmd.Reason != "" {
			x.FailureReason = boundReason(cmd.Reason)
			next.Attempts[ai].FailureReason = x.FailureReason
		}
		return next, []Event{newEvent(&next, EventAttemptUnknownEffect, x.ID, cmd.CommandRef, cmd.Origin)}, nil, nil
	}
	disp := s.disposition(ai)
	if disp != threadcore.DispositionJudge {
		next := s.clone()
		if disp == threadcore.DispositionSupersede {
			next.Attempts[ai].Outcome = OutcomeCancelled
		}
		keepRaw(&next, ai, cmd.Raw)
		return next, []Event{newEvent(&next, EventAttemptSuperseded, att.ItemID, cmd.CommandRef, cmd.Origin)}, nil, nil
	}
	if cmd.Reason == "" {
		return s, nil, nil, fmt.Errorf("%w: a current failure needs a reason the item keeps", ErrInvalid)
	}
	next := s.clone()
	next.Attempts[ai].Outcome = cmd.Outcome
	keepRaw(&next, ai, cmd.Raw)
	xi := next.itemIndex(att.ItemID)
	x := &next.Items[xi]
	x.Revision++
	x.WaitDetail = "" // the hold of a running attempt ends with it
	x.FailureReason = boundReason(cmd.Reason)
	next.Attempts[ai].FailureReason = x.FailureReason
	next.Attempts[ai].RefusalCode = cmd.RefusalCode
	if next.projectHolderLost(*x, cmd) {
		if !next.projectHasAlternative(*x) {
			x.State, x.WaitReason = ItemFailed, ""
			x.Attempts++
			return next, []Event{newEvent(&next, EventItemFailed, x.ID, cmd.CommandRef, cmd.Origin)}, nil, nil
		}
		x.QueueRole, x.AssigneeID, x.QueuedAtMs = x.Role, "", 0
		x.State, x.WaitReason = ItemAccepted, ""
		return next, []Event{
			newEvent(&next, EventAttemptFailed, x.ID, cmd.CommandRef, cmd.Origin),
			newEvent(&next, EventItemQueued, x.ID, cmd.CommandRef, cmd.Origin),
		}, nil, nil
	}
	outcome, reason := s.interruptionOutcome(att, cmd.Outcome, cmd.Reason, false, false, cmd.Evidence)
	evs := recordInterruptedOutcome(&next, ai, xi, outcome, reason, cmd.CommandRef, cmd.Origin)
	evs = append(evs, askInterruptedAction(&next, xi, cmd.Evidence, cmd.CommandRef, cmd.Origin)...)
	return next, evs, nil, nil
}

// ConfirmStopped completes a stop once the executor confirms that the attempt was
// cancelled. A project's unknown effect still requires reconciliation, since
// the stopped process may already have changed a shared resource. Repeating
// a confirmed stop changes nothing.
func (s State) ConfirmStopped(cmd ConfirmStoppedInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" {
		return s, nil, nil, fmt.Errorf("%w: a confirmation needs an execution request", ErrInvalid)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	att := s.Attempts[ai]
	ii := s.itemIndex(att.ItemID)
	if ii < 0 {
		return s, nil, nil, fmt.Errorf("%w: item %q", ErrNotFound, att.ItemID)
	}
	it := s.Items[ii]
	if it.State == ItemStopped && att.Outcome == OutcomeCancelled {
		return s, nil, nil, nil
	}
	if it.State != ItemStopping || att.Generation != it.Generation || (att.Outcome != OutcomeOpen && att.Outcome != OutcomeCancelled && att.Outcome != OutcomeUnknownEffect) {
		return s, nil, nil, fmt.Errorf("%w: item %q is not stopping on attempt %q", ErrInvalidTransition, it.ID, cmd.ExecutionRequestID)
	}
	if s.Project != nil && att.Outcome == OutcomeUnknownEffect && s.projectTreeMembers()[it.ID] {
		return s, nil, nil, nil
	}
	next := s.clone()
	next.Attempts[ai].Outcome = OutcomeCancelled
	x := &next.Items[ii]
	x.State = ItemStopped
	x.WaitReason = ""
	x.Revision++
	return next, []Event{newEvent(&next, EventItemStopped, x.ID, cmd.CommandRef, cmd.Origin)}, nil, nil
}
