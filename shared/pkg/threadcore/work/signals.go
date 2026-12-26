package work

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// SignalKind names what a signal of the work reports (K88). The kinds S1–S7 are the elementary signals the core counts
// without a model (AFD 08:91); the others are notices of the cooperation protocol.
type SignalKind string

// Kinds of signals.
const (
	// SignalRepeatedFailure (S1) reports two failed attempts of one item in a row with the same reason.
	SignalRepeatedFailure SignalKind = "repeated_failure"

	// SignalItemFailed (S2) reports an item whose attempts are used up.
	SignalItemFailed SignalKind = "item_failed"

	// SignalReviewExhausted (S3) reports an item whose review rounds are used up, so it waits for the owner.
	SignalReviewExhausted SignalKind = "review_exhausted"

	// SignalOverdue (S4) reports a wait whose time of reconsideration came (Detail "wait") or an internal question left
	// without an answer longer than Limits.AnswerWindowMs (Detail "question").
	SignalOverdue SignalKind = "overdue"

	// SignalNoExecutor (S5) reports an unfinished task that has no executor, or whose role, or the role that reviews it,
	// no participant holds (K06: no executor is not a silent wait). Detail says which.
	SignalNoExecutor SignalKind = "no_executor"

	// SignalStaleConditions (S6) reports a result submitted after a condition of its root that its attempt did not see.
	SignalStaleConditions SignalKind = "stale_conditions"

	// SignalContinueLimit (S7) reports an item that took the last continue action its limit allows (coop_limit).
	SignalContinueLimit SignalKind = "continue_limit"

	// SignalPartSubmitted tells the author of an internal part (a delegated part or an obligation) that the part is
	// submitted and may be accepted with accept_part (K119, D-118).
	SignalPartSubmitted SignalKind = "part_submitted"

	// SignalWorkHeld reports that the whole work is held back at the limit of the provider (K125), once per hold.
	SignalWorkHeld SignalKind = "work_held"

	// SignalNoProgress reports that the cooperator did not move the work on for Limits.NoProgressTurns turns in a row,
	// so the start of its coordination item is paused (K123). It is a notice for the owner only (K101).
	SignalNoProgress SignalKind = "no_progress"

	// SignalObservation delivers to the cooperator the observation the ambient submitted: the item it was asked on carries
	// the range of events it covers, and the text and evidence of the result are its record (W11, INV-12).
	SignalObservation SignalKind = "observation"

	// SignalCoopReviewed delivers to the cooperator the review of its repeated failures that a member with a reviewing role
	// submitted (IMPL-067 F-024, W07, K05): advice within the actions it is allowed, never an instruction of the person. It
	// ends the pause of the coordination item, so the correction needs no word of the owner.
	SignalCoopReviewed SignalKind = "coop_reviewed"

	// SignalUnclaimed reports a task posted to a role that waited for a free holder of the role longer than
	// Limits.ClaimWaitMs without anybody taking it, so the cooperator names a participant (IMPL-070, D-126). Detail is the
	// role. It is raised once for one wait, and the work has no model turn spent before it.
	SignalUnclaimed SignalKind = "unclaimed"

	// SignalProjectPathWait tells the cooperator once that an unstarted local task is waiting for its approved paths.
	SignalProjectPathWait SignalKind = "project_paths"

	// SignalCoopReviewNeeded tells the representative (the owner, when the representative reads nothing) that the repeated
	// failures of the cooperator go to the person (IMPL-067 F-024): Detail says why, from a closed set, and the record names
	// the options. The coordination item is paused until a message of a person; the rest of the team goes on.
	SignalCoopReviewNeeded SignalKind = "coop_review_needed"

	// SignalDecisionsPressure tells the cooperator that its journal of decisions became nearly full (IMPL-072 A5 step 4, D-148): the
	// maintenance is an obligation with a turn of its own, not something left for a turn that happens to come. It is addressed to the
	// cooperator although the journal is its own, because it is the care of its own memory and not a judgement of its errors (A2 step 5;
	// the review of its failures stays with an independent participant, D-120). Detail is the usage of the two bounds. It is raised once
	// for each rise into the nearly full zone, in a work that announced the handoff (the protocol of version 8) only.
	SignalDecisionsPressure SignalKind = "decisions_pressure"

	// SignalContextPressure tells the cooperator in advance that the session of a task holds the share of its budget the work sets (Limits.SessionPressure) (IMPL-072 A2, D-148
	// item 3), once for the session: whether the task goes on in it or starts anew (renew_session) is its decision. For a task of the cooperator itself
	// it is the care of its own memory and goes to it as well (A2 step 5); the limit of such a task is a fact for the owner (signalTo). Detail names the session and its participant and says the size against the
	// budget, measured by the CLI or estimated by the core, and the settings in force (the budget and the share of the warning).
	SignalContextPressure SignalKind = "context_pressure"

	// SignalContextLimit tells the cooperator that the session of a task reached its budget (IMPL-072 A2 step 6, D-148 item 3): Detail begins with
	// SignalDetailContextPaused when the task is held until it decides, or with SignalDetailContextRenewed when the next turn began anew from the
	// Work data and the handoff (its policy renew); the facts of context_pressure follow. A task of the cooperator itself that waits at the budget
	// has no addressee: it is a fact for the owner (signalTo).
	SignalContextLimit SignalKind = "context_limit"

	// SignalWorkExchange delivers to the cooperator an exchange another work of the owner sent (IMPL-072 A8): the record shows its origin and its
	// text framed; Detail is the id of the exchange.
	SignalWorkExchange SignalKind = "work_exchange"

	// SignalWorkExchangeChanged tells the cooperator that an exchange its work shares with another work reached a step it waits for (IMPL-072 A8
	// step 6): its delivery was refused (by the other work, or by Core for the audience of the works), or the other work refused, accepted or took the
	// result of it. Detail is the id of the exchange, a space and the new state; a state moves only forward, so one step wakes it once, and a
	// delivered, shown or repeated step wakes no one.
	SignalWorkExchangeChanged SignalKind = "work_exchange_changed"

	// SignalPersonAnswered tells the cooperator that a person answered the question a participant asked in an item it does not run
	// itself (IMPL-072 A5 step 1, D-148: a message of the owner reaches the cooperator as a kept record; live check of 17 November,
	// defect 2). The core says only which question of which item was answered; the question and the answer are in the Work data, and
	// what they mean is the cooperator's to judge. Detail is the id of the question. It is raised once for each answer, in a work that
	// announced the handoff (the protocol of version 8) only.
	SignalPersonAnswered SignalKind = "person_answered"

	// SignalPersonMessage delivers to the cooperator a new message a person wrote in the conversation of the work without answering a
	// question (IMPL-072 A5 step 1, D-148: a message of the owner reaches the cooperator as a kept record and the core makes sure it is
	// delivered; P9 of 17 November: the owner's word in the chat made a new root for the representative and the cooperator waiting a day
	// for the owner never heard of it). The record shows the author and the text framed; ItemID is the item the message made and Detail
	// the id of the message. A message of the owner can end eligible waits of the cooperator's own tasks on a condition of its own (not on an
	// obligation), so its turn may open at once. It is raised once for each message, in a work that announced the handoff (the protocol of
	// version 8) only; a message that gave an item to the cooperator itself is in that item and raises nothing.
	SignalPersonMessage SignalKind = "person_message"
)

// Details of the signals that have more than one cause.
const (
	// SignalDetailContextPaused begins the Detail of SignalContextLimit for a task held at the budget of its session.
	SignalDetailContextPaused = "paused"
	// SignalDetailContextRenewed begins the Detail of SignalContextLimit for a task whose next turn opened a new session at the budget.
	SignalDetailContextRenewed = "renewed"

	// SignalDetailWait is the Detail of SignalOverdue for a wait whose time came.
	SignalDetailWait = "wait"
	// SignalDetailQuestion is the Detail of SignalOverdue for an internal question without an answer.
	SignalDetailQuestion = "question"
	// SignalDetailStalled starts the Detail of SignalOverdue for a wait on a condition in a work where nothing else can move
	// (IMPL-071, liveness): no task runs, is ready or waits for a free executor, so nothing will ever make the condition true
	// by itself. The condition the executor named follows after ": ". It is raised at once, without waiting for the time of
	// reconsideration of the wait.
	SignalDetailStalled = "stalled"
	// SignalDetailNoExecutor is the Detail of SignalNoExecutor for a task without an executor.
	SignalDetailNoExecutor = "no_executor"
	// SignalDetailNoRoleHolder is the Detail of SignalNoExecutor for a task whose role no participant holds.
	SignalDetailNoRoleHolder = "no_role_holder"
	// SignalDetailNoReviewer is the Detail of SignalNoExecutor for a task whose role is reviewed by a role that no
	// participant other than its executor holds, so its result would go without the review its role asks for.
	SignalDetailNoReviewer = "no_reviewer"
	// SignalDetailNextPart is the Detail of SignalPartSubmitted raised again after a turn of the author that read only some
	// pages of the part's acceptance packet, so the author gets a turn for the next page (IMPL-067 B1).
	SignalDetailNextPart = "next_part"
	// SignalDetailNoReviewParticipant is the Detail of SignalCoopReviewNeeded when no member of the team holds a reviewing
	// role (a role some role of the work names to review it).
	SignalDetailNoReviewParticipant = "coop_review_no_reviewer"
	// SignalDetailReviewFailed is the Detail of SignalCoopReviewNeeded when the review failed or was stopped.
	SignalDetailReviewFailed = "coop_review_failed"
	// SignalDetailReviewNotHelped is the Detail of SignalCoopReviewNeeded when the cooperator failed again after the review of
	// the same episode.
	SignalDetailReviewNotHelped = "coop_review_not_helped"
)

// Signal is one signal of the work: a fact the core derived from a transition, kept with the item it concerns, the
// sequence of the event it is based on and the participant it is delivered to (K88, K122). To is the cooperator, or the
// author of a part for SignalPartSubmitted; an empty To is a fact for the owner only, as every signal is in a work without
// a cooperator, and so is a signal about an item of the cooperator itself (K103). Detail is a word of the core or a
// bounded failure reason. Seq is the sequence of the event that recorded the signal, one event for all the signals of a
// command, and the ID is derived from it and the position of the signal in the command: "sig:<seq>.<n>".
type Signal struct {
	ID       string
	Kind     SignalKind
	ItemID   string `json:",omitempty"`
	BasisSeq int64
	To       string `json:",omitempty"`
	Detail   string `json:",omitempty"`
	Seq      int64
}

// MaxSignalsPerCommand bounds the signals one command records, so the entities of one event stay within the bounds of
// the journal (K122). A signal that depends on the state, such as an overdue question, is raised by a later command; a
// signal of an event beyond the bound is not raised.
const MaxSignalsPerCommand = 32

// signalIDPrefix starts the identifier of a signal, which is derived from the sequence of the event that records it.
const signalIDPrefix = "sig:"

// coordinationIDPrefix and inboxIDPrefix start the identifier of a coordination or inbox item the core opens itself for a
// signal; the sequence of the opening event follows.
const (
	coordinationIDPrefix = "coord:"
	inboxIDPrefix        = "inbox:"
)

// maxSignalEntryBytes bounds the line of one signal in the data layer, so the MaxSignalsPerCommand signals of one command,
// which the layer shows as one unit, fit in contextRecordCap as one record does.
const maxSignalEntryBytes = contextRecordCap/MaxSignalsPerCommand - 1

// contextFailureReason bounds the reason in the line of a failed task, so what the cooperator is to do about it is never cut off.
const contextFailureReason = 60

// entry renders the signal as a record of the data layer: one line the core writes, with every value of the store
// passed through frameToken and a reason on one line, at most maxSignalEntryBytes long.
func (g Signal) entry() string {
	line := g.line()
	if shown, cut := clipText(line, maxSignalEntryBytes-len("…")); cut {
		return shown + "…"
	}
	return line
}

// stalled reports whether the signal tells a stalled wait ([SignalDetailStalled]).
func (g Signal) stalled() bool {
	return g.Kind == SignalOverdue && strings.HasPrefix(g.Detail, SignalDetailStalled)
}

// stalledWait returns the position of the stalled signal raised for the wait the item at position i stands in now, or -1:
// the signal names the item and the revision the item took when it began this wait, so a later wait of the same item is
// another wait.
func (s State) stalledWait(i int) int {
	x := s.Items[i]
	return slices.IndexFunc(s.Signals, func(g Signal) bool {
		return g.stalled() && g.ItemID == x.ID && g.BasisSeq == x.Revision
	})
}

// line renders the signal on one line without a bound.
func (g Signal) line() string {
	line := fmt.Sprintf("signal %s (id %s", frameToken(string(g.Kind)), frameToken(g.ID))
	if g.ItemID != "" {
		line += ", item [" + frameToken(g.ItemID) + "]"
	}
	if !g.stalled() {
		line += ", based on event " + strconv.FormatInt(g.BasisSeq, 10)
	}
	// The basis of a stalled wait is the revision of the waiting item, not an event: it names none.
	line += ")"
	if g.Kind == signalQuestionDismissed {
		return line + ": question " + frameToken(g.Detail) + " was taken down without an answer; do not ask it again. Go on with what you already know, try another approach, or report the concrete blocker"
	}
	if g.Kind == SignalPartSubmitted {
		if g.Detail == SignalDetailNextPart {
			return line + ": the next page of its acceptance packet is under Parts waiting for your acceptance"
		}
		line += ": the part is submitted; its acceptance packet is under Parts waiting for your acceptance, accept_part once you read every page"
	}
	if g.Kind == SignalItemFailed && g.To != "" {
		// The person sees the failure from the system, with its reason and a button (RetryItem): the cooperator never hands that button to the person.
		return line + ": attempts used up (" + oneLine(g.Detail, contextFailureReason) + "). The system shows the person this with a button that repeats the task: ask nobody to press, resume or repeat anything. " +
			"If the cause can pass or be fixed, repeat it once yourself: assign with this itemId. Otherwise post a new, changed or smaller part"
	}
	if g.Kind == SignalContextPressure {
		return line + ": the session of this task is filling (" + oneLine(g.Detail, contextAssignLine) + "). Decide now: renew_session with its itemId makes its next turn start anew from the Work data and its handoff; " +
			"or let it go on. At the budget the task is held until you decide, unless your session_policy is renew; when it repeats for one task, split the task"
	}
	if g.Kind == SignalContextLimit {
		if strings.HasPrefix(g.Detail, SignalDetailContextPaused) {
			if g.To == "" {
				// A task of the cooperator itself (signalTo): it is not for the cooperator to decide, and no policy renew was chosen.
				return line + ": the session of this task of the cooperator reached its budget and the task is held (" + oneLine(g.Detail, contextAssignLine) + "); a message of the owner to this work in the conversation lets the coordination go on in a new session started from the Work data and its handoff"
			}
			return line + ": the session of this task reached its budget and the task is held (" + oneLine(g.Detail, contextAssignLine) + "); take renew_session with its itemId to go on from the Work data and its handoff, or split or stop the task"
		}
		return line + ": the session of this task reached its budget (" + oneLine(g.Detail, contextAssignLine) + "); its next turn began anew from the Work data and its handoff"
	}
	if g.Kind == SignalDecisionsPressure {
		return line + ": the journal of decisions is nearly full (" + oneLine(g.Detail, contextAssignLine) + "); in this turn merge the entries that say one thing and remove the ones that no longer apply with one revise_decisions, never dropping a decision that still holds"
	}
	if g.Kind == SignalBatchChecked {
		return line + ": the computer ran the checks of the batch of parts this item delegated in one step, once, on the version it fixed (" + oneLine(g.Detail, contextAssignLine) +
			"); a check that failed, did not finish, did not run or was refused leaves the batch not ready for acceptance, and an outcome marked stale belongs to a version that has changed. Decide whether to return a part to its executor or to open a diagnostic task"
	}
	if g.Kind == SignalPersonMessage {
		return line + ": the person wrote message " + frameToken(g.Detail) + "; it is the goal of this item"
	}
	if g.Kind == SignalPersonAnswered {
		return line + ": the person answered question " + frameToken(g.Detail) + " of this item; the question and the answer are in the Work data under " + titlePersonAnswers
	}
	if g.Kind == SignalUnclaimed {
		return line + ": nobody took the task posted to role " + frameToken(g.Detail) + "; assign it to a participant that holds the role, a free one if there is one"
	}
	if g.Kind == SignalProjectPathWait {
		return line + ": overlapping paths are held by another local Work. If the task needs the other Work's result, use work_read operation=project_path_peers with this item_id and send one message_work request with this itemId to a returned address. That task waits for your decision on the result, refusal, or up to 30 minutes. Use retask when the result changes the goal, accept_exchange_result when the goal remains valid, or refuse_exchange with a reason. Keep unrelated tasks moving."
	}
	if g.Detail != "" {
		line += ": " + oneLine(g.Detail, contextAssignLine)
	}
	return line
}

// Settle derives what follows a transition of the work, at one point and from the events of that transition (K122): the
// signals S1–S7 and the notices of the cooperation, the coordination item of the cooperator or the inbox item of the
// author that takes them, and the progress of the cooperator. prev is the state before the transition, s the state it
// returned and evs its events; cmd is the envelope of the command and its time. It returns the state with the new
// events only, or s unchanged and no events when nothing follows. The caller runs it once on the result of every command
// of a work, inside the same transaction, after all the operations of the command.
//
// Settle reads no clock and generates no identifier of its own beyond the ones it derives from sequences, so the same
// transition gives the same signals with the same ids. It is idempotent: a signal is raised once for one kind, item and
// event of basis, a turn of the cooperator is counted once, and a coordination item is opened only when none is open, so
// running it again on its own result changes nothing. The signals of a transition are chosen from prev and the events
// alone, in one order, and the bound MaxSignalsPerCommand counts the ones already recorded as well, so a second run never
// raises the ones the first left out. A work whose Core did not announce the cooperation protocol (Work.Coop is false) has
// no signals at all (K106, K117); the only thing Settle does there is to
// release the held reviews of a batch that has no checks any more.
func (s State) Settle(prev State, evs []Event, cmd SettleInput) (State, []Event) {
	if !s.registered() || checkCommand(cmd.CommandRef, cmd.Origin) != nil {
		return s, nil
	}
	// The holds of reviews on checks of a batch that is no more checked are let go first, in a work with the cooperation protocol
	// and in one without it: a batch loses its checks when the part that carried them is stopped or fails, at no command of its own.
	base, freed := s.releaseUnrequiredHolds(cmd.CommandRef, cmd.Origin)
	next, more := base.settleCoop(prev, evs, cmd)
	if next.Project != nil {
		next.Project = next.Project.clone()
		next.settleProject(prev, cmd.NowMs, evs)
		if cmd.NowMs > 0 && (prev.Project == nil || prev.Project.Version != next.Project.Version) {
			next.Project.LastChangeMs = cmd.NowMs
		}
	}
	return next, append(freed, more...)
}

// settleCoop is the part of [State.Settle] that raises the signals and the notices of the cooperation; it changes nothing in a
// work without the cooperation protocol.
func (s State) settleCoop(prev State, evs []Event, cmd SettleInput) (State, []Event) {
	if !s.Work.Coop || s.Stopped() {
		// A stopped work (StopWork) raises no signal and opens no coordination item: nobody would run them.
		return s, nil
	}
	next := s.clone()
	r := raiser{next: &next, ref: cmd.CommandRef, origin: cmd.Origin, directRepresentativeItemID: cmd.DirectRepresentativeItemID}
	r.countTurn(prev, evs, cmd.AcceptanceCoverage)
	for _, ev := range evs {
		r.fromEvent(prev, ev)
	}
	r.coopReview(evs)
	r.readingParts(prev, evs, cmd.AcceptanceCoverage)
	r.resumeOnPersonMessage(evs)
	r.resumeHeldCoordination(evs)
	if cmd.NowMs > 0 {
		r.overdueQuestions(prev, cmd.NowMs)
		r.raiseUnclaimed(prev, cmd.NowMs)
	}
	r.wakeBoards(max(0, MaxWakesPerTick-tickSignalReserve-len(evs)))
	r.stalledWaits()
	r.openServing()
	if !r.changed {
		return s, nil
	}
	return next, r.evs
}

// raiser collects what Settle derives from one transition.
type raiser struct {
	directRepresentativeItemID string
	next                       *State
	ref                        string
	origin                     threadcore.Origin
	evs                        []Event
	raised                     int   // the signals this run recorded
	considered                 int   // the signals of the transition, recorded now or by an earlier run, in the order they are derived
	signalSeq                  int64 // the sequence of the event that records the signals of the command
	changed                    bool
	notified                   []string // participants that received a record, in the order of their first record
	// failuresJudged are the items whose failures this run judged for S1 already.
	failuresJudged []string
	// triggers are the repeated failures of the cooperator this run saw, in the order they came (IMPL-067 F-024).
	triggers []reviewTrigger
}

// raise records the signal of the kind about itemID on the event basis, delivered to to (empty: a fact for the owner),
// unless the same kind, item and basis is already recorded or the command reached MaxSignalsPerCommand.
func (r *raiser) raise(kind SignalKind, itemID string, basis int64, to, detail string) {
	r.considered++
	if r.considered > MaxSignalsPerCommand {
		return
	}
	// A stalled wait and a wait whose time came are two causes of one kind with bases of two meanings (the revision of the
	// waiting item and the sequence of an event), so they are told apart and never suppress each other.
	for _, g := range r.next.Signals {
		if g.Kind == kind && g.ItemID == itemID && g.BasisSeq == basis && g.stalled() == (kind == SignalOverdue && strings.HasPrefix(detail, SignalDetailStalled)) {
			return
		}
	}
	if r.raised == 0 {
		// All the signals of one command are recorded by one event, so a command that raises many adds one event to the
		// journal and not one per signal: every event of a command carries every entity it changed (MaxWakesPerTick).
		ev := newEvent(r.next, EventSignalRaised, "", r.ref, r.origin)
		r.signalSeq = ev.Seq
		r.evs = append(r.evs, ev)
	}
	r.next.Signals = append(r.next.Signals, Signal{
		ID:   signalIDPrefix + strconv.FormatInt(r.signalSeq, 10) + "." + strconv.Itoa(r.raised),
		Kind: kind, ItemID: itemID, BasisSeq: basis, To: to, Detail: boundReason(detail), Seq: r.signalSeq,
	})
	r.raised++
	r.changed = true
	if to == "" {
		return
	}
	if !slices.Contains(r.notified, to) {
		r.notified = append(r.notified, to)
	}
	if to == r.next.cooperator() {
		r.delivered(kind)
	}
}

// signalTo returns the recipient of a signal about the item: the cooperator, or nobody (a fact for the owner) in a work
// without one and for an item the cooperator runs itself, so its own failures never come back to its coordination
// item (K103).
func (s State) signalTo(itemID string) string {
	coop := s.cooperator()
	if coop == "" {
		return ""
	}
	if ii := s.itemIndex(itemID); ii >= 0 && (s.Items[ii].AssigneeID == coop || s.reviewItemOf(ii)) {
		// The review of the cooperator and the facts prepared for it are not the cooperator's to judge (IMPL-067 F-024).
		return ""
	}
	return coop
}

// fromEvent derives the signals of one event of the transition.
func (r *raiser) fromEvent(prev State, ev Event) {
	n := r.next
	ii := n.itemIndex(ev.ItemID)
	switch ev.Kind {
	case EventAttemptFailed, EventItemFailed, EventAttemptReconciled:
		// A failure the owner confirmed by reconciliation counts as any other failure (S1). One transition judges the
		// failures of an item once, on its first such event: a reconciliation that fails the item journals
		// attempt_reconciled and item_failed over the same attempts.
		if ii >= 0 && !slices.Contains(r.failuresJudged, ev.ItemID) {
			r.failuresJudged = append(r.failuresJudged, ev.ItemID)
			if reason, ok := n.repeatedFailure(ii); ok {
				r.raise(SignalRepeatedFailure, ev.ItemID, ev.Seq, n.signalTo(ev.ItemID), reason)
				r.noteCoopFailure(SignalRepeatedFailure, ev.ItemID, ev.Seq, reason)
			}
		}
		if ev.Kind == EventItemFailed {
			detail := ""
			if ii >= 0 {
				detail = n.Items[ii].FailureReason
			}
			r.raise(SignalItemFailed, ev.ItemID, ev.Seq, n.signalTo(ev.ItemID), detail)
			r.noteCoopFailure(SignalItemFailed, ev.ItemID, ev.Seq, n.lastFailure(ii))
		}
	case EventReviewExhausted:
		r.raise(SignalReviewExhausted, ev.ItemID, ev.Seq, n.signalTo(ev.ItemID), "")
	case EventWaitReconsidered:
		if ev.Origin != threadcore.OriginHuman && !n.waitsAgain(ev.ItemID, ev.Seq) {
			r.raise(SignalOverdue, ev.ItemID, ev.Seq, n.signalTo(ev.ItemID), SignalDetailWait)
		}
	case EventResultStaleConditions:
		r.raise(SignalStaleConditions, ev.ItemID, ev.Seq, n.signalTo(ev.ItemID), "")
	case EventItemContinued:
		if ii >= 0 && n.Items[ii].Continues >= n.Work.Limits.continues() {
			r.raise(SignalContinueLimit, ev.ItemID, ev.Seq, n.signalTo(ev.ItemID), "")
		}
		r.contextPressure(ev)
	case EventItemDelegated, EventQuestionAsked:
		if ii >= 0 && n.ownCooperatorTask(n.Items[ii]) {
			r.contextPressure(ev)
		}
	case EventResultSubmitted, EventReviewApproved, EventFixApproved:
		if ii >= 0 {
			r.partSubmitted(ii, ev.Seq)
			if ev.Kind == EventResultSubmitted {
				r.observationSubmitted(ii, ev.Seq)
			}
		}
	case EventItemAccepted, EventItemAssigned, EventItemRetried, EventRequestAccepted, EventExchangeAccepted:
		if ii >= 0 {
			r.noExecutor(ii, ev.Seq)
		}
	case EventWorkReconfigured:
		for i := range n.Items {
			r.noExecutor(i, ev.Seq)
		}
		r.newReviewEpisode()
	case EventWorkHeld:
		if prev.Hold == nil && n.Hold != nil {
			r.raise(SignalWorkHeld, "", n.Hold.Seq, "", n.Hold.Reason)
		}
	case EventDecisionNoted, EventDecisionsRevised, EventContinuationAttached:
		r.decisionsPressure(prev, ev.Seq)
	case EventItemStarted:
		r.contextLimit(ev)
		r.contextPressure(ev)
	case EventItemWaiting:
		r.contextLimit(ev)
		r.contextPressure(ev)
		if ii >= 0 && n.Items[ii].WaitReason == WaitProjectPaths {
			// A single record per task also covers a wait that later recurs.
			if coop := n.cooperator(); coop != "" && !slices.ContainsFunc(n.Signals, func(g Signal) bool {
				return g.Kind == SignalProjectPathWait && g.ItemID == ev.ItemID
			}) {
				r.raise(SignalProjectPathWait, ev.ItemID, ev.Seq, coop, "")
			}
		}
	case EventSessionUsageNoted:
		r.contextPressure(ev)
	case EventExchangeReceived:
		// Only the confirmation of the audience delivers an exchange (ConfirmExchange): a pending one is told to nobody.
		if coop := n.cooperator(); coop != "" {
			for _, x := range n.Exchanges {
				if before, ok := prev.Exchange(x.ID); x.Out || x.State != ExchangeReceived || (ok && before.State != ExchangePending) ||
					slices.ContainsFunc(n.Signals, func(g Signal) bool { return g.Kind == SignalWorkExchange && g.Detail == x.ID }) {
					// Told once: an exchange is delivered once, so one signal names it.
					continue
				}
				r.raise(SignalWorkExchange, "", ev.Seq, coop, x.ID)
			}
		}
	case EventExchangeSettled, EventExchangeReceipt:
		r.exchangeChanged(prev, ev)
	case EventQuestionAnswered:
		r.personAnswered(prev, ev)
	case EventMessageAccepted, EventMessageClarified:
		r.personMessage(prev, ev)
	}
}

// personMessage delivers to the cooperator the new message of a person that ev accepted or clarified into a new item (SignalPersonMessage), in a
// work of the protocol of version 8, and for a message of the owner tries to end the eligible waits of the cooperator's own tasks
// (wakeCooperatorWaits). An answer to a question continues its item and is told by personAnswered; a message kept unclear has no item yet and is
// told when the owner clarifies it into a new item; a message that is no word of a person, or an item an earlier transition made, raises nothing.
// The event is the basis, so a repeated Settle of the same transition records nothing more, and the waits it ended are gone.
func (r *raiser) personMessage(prev State, ev Event) {
	n := r.next
	if !n.Work.Handoff || ev.Origin != threadcore.OriginHuman {
		return
	}
	ii := n.itemIndex(ev.ItemID)
	if ii < 0 || prev.itemIndex(ev.ItemID) >= 0 {
		return
	}
	mi := n.messageIndex(n.Items[ii].SourceMessageID)
	if mi < 0 || n.Messages[mi].ItemID != ev.ItemID {
		return
	}
	direct := ev.ItemID == r.directRepresentativeItemID && n.Messages[mi].AuthorID == n.Work.OwnerID &&
		n.Items[ii].AssigneeID == n.Work.RepresentativeID && n.Items[ii].ParentID == ""
	if to := n.signalTo(ev.ItemID); to != "" && !direct {
		r.raise(SignalPersonMessage, ev.ItemID, ev.Seq, to, n.Messages[mi].ID)
	}
	if n.Messages[mi].AuthorID == n.Work.OwnerID {
		r.wakeCooperatorWaits(prev, ev.ItemID)
	}
}

// wakeCooperatorWaits reopens the cooperator's own waiting tasks for reconsideration, without asserting their conditions are satisfied (D-148
// A5 step 1): a wait for the word of the owner, or for anything the owner may change, is reconsidered now and not a day later. A wait for an
// obligation ends by the obligation alone (K119), the item skip is the one the message made, and the pause of the owner ends by the word of the
// owner alone (ResumeCooperator), so a cooperator the owner paused stays as it is. The waits it ends are chosen in prev, the state before the
// transition of the message: the first MaxObligationWakes waits of that state in the order of the items, so the command stays within the
// bounds of the journal, and a wait among them that already ended is passed over. A repeated Settle of the same transition therefore chooses
// the same waits and ends none of them again, and never reaches past the bound to a wait the first Settle left; such a wait ends at its own
// time of reconsideration.
func (r *raiser) wakeCooperatorWaits(prev State, skip string) {
	n := r.next
	coop := n.cooperator()
	if coop == "" || (n.Progress != nil && n.Progress.OwnerPaused) {
		return
	}
	chosen := 0
	for _, x := range prev.Items {
		if chosen == MaxObligationWakes {
			return
		}
		if !ownWaitOf(x, coop) || x.ID == skip {
			continue
		}
		chosen++
		if i := n.itemIndex(x.ID); i >= 0 && ownWaitOf(n.Items[i], coop) {
			r.evs = append(r.evs, endWait(n, i, EventWaitReconsidered, r.ref, r.origin))
			r.changed = true
		}
	}
}

// ownWaitOf reports whether x is a task of the cooperator coop that waits on a condition it named itself, not on an obligation: the wait a
// message of the owner ends (wakeCooperatorWaits).
func ownWaitOf(x Item, coop string) bool {
	if x.AssigneeID != coop || x.State != ItemWaiting || x.WaitReason != WaitCondition {
		return false
	}
	_, obligation := ObligationOf(x.Condition)
	return !obligation
}

// maxPersonMessageEntryBytes bounds a complete person_message entry, leaving room in contextInboxCap for the newline and the largest possible
// entries of all other signals in the same command. A longer message text is cut and marked; it stays whole as the goal of its item.
const maxPersonMessageEntryBytes = contextInboxCap - 1 - (MaxSignalsPerCommand-1)*(maxSignalEntryBytes+1)

// personMessageEntry renders the record of SignalPersonMessage for the cooperator: who wrote it (the owner, or another person whose words are no
// decision of the owner), the item it made and who handles it, then the text in a frame the core creates (K100).
func (s State) personMessageEntry(g Signal) string {
	mi := s.messageIndex(g.Detail)
	if mi < 0 {
		return g.entry()
	}
	m := s.Messages[mi]
	who := "a person the owner allowed to assign work, not the owner: the words are theirs and no decision of the owner"
	if m.AuthorID == s.Work.OwnerID {
		who = "the owner"
	}
	assignee := ""
	if ii := s.itemIndex(g.ItemID); ii >= 0 {
		assignee = s.Items[ii].AssigneeID
	}
	head := fmt.Sprintf("message of a person in the conversation of the work (signal %s, message %s, from %s, %s; it made item [%s] for %s; based on event %d): "+
		"it reaches you as a record of the work; judge what it changes for the work. A reopened wait requires your reconsideration, not an assumption that its condition has been met",
		frameToken(g.ID), frameToken(m.ID), frameToken(m.AuthorID), who, frameToken(g.ItemID), frameToken(assignee), g.BasisSeq)
	text := m.Text
	if text == "" && len(s.FilesOf(m.ID)) > 0 {
		text = "(the message has no text; it carries files)"
	}
	entryAt := func(limit int) string {
		framed, _ := frame(m.ID, framePersonMessage, m.AuthorID, sourceHuman, text, limit)
		return head + ":\n" + framed
	}
	limit := len(text)
	entry := entryAt(limit)
	for len(entry) > maxPersonMessageEntryBytes && limit > 0 {
		next := max(0, limit-(len(entry)-maxPersonMessageEntryBytes)-8)
		if next >= limit {
			next = limit - 1
		}
		limit = next
		entry = entryAt(limit)
	}
	if len(entry) > maxPersonMessageEntryBytes {
		// Valid message, participant and item identifiers fit this fixed frame. If an older corrupt record exceeds the bound anyway, keep the
		// inbox unit deliverable with its already bounded signal line.
		return g.entry()
	}
	return entry
}

// personAnswered raises SignalPersonAnswered for the cooperator on every question of the item of ev that a person answered in this
// transition (A5 step 1), in a work of the protocol of version 8. A question for a participant, an answer that is no message of a
// person, a question the cooperator asked itself (signalTo) and an answer an earlier transition linked raise nothing; the event is
// the basis, so a repeated Settle of the same transition records nothing more.
func (r *raiser) personAnswered(prev State, ev Event) {
	n := r.next
	if !n.Work.Handoff {
		return
	}
	to := n.signalTo(ev.ItemID)
	if to == "" {
		return
	}
	for _, q := range n.Questions {
		if q.ItemID != ev.ItemID || q.internal() || q.AnswerMessageID == "" || n.messageIndex(q.AnswerMessageID) < 0 {
			continue
		}
		if pi := prev.questionIndex(q.ID); pi >= 0 && prev.Questions[pi].AnswerMessageID != "" {
			continue
		}
		r.raise(SignalPersonAnswered, ev.ItemID, ev.Seq, to, q.ID)
	}
}

// exchangeChanged wakes the cooperator for every exchange the event moved to a step it waits for (A8 step 6): refused, accepted or result_accepted.
// Only the delivery outcome (EventExchangeSettled) and a receipt of the other work (EventExchangeReceipt) call it, so a step the cooperator took
// itself wakes nobody; a state moves only forward, so the same step is raised once, and the detail names the exchange and the step.
func (r *raiser) exchangeChanged(prev State, ev Event) {
	coop := r.next.cooperator()
	if coop == "" {
		return
	}
	for _, x := range r.next.Exchanges {
		if x.State != ExchangeRefused && x.State != ExchangeAccepted && x.State != ExchangeResultAccepted {
			continue
		}
		if before, ok := prev.Exchange(x.ID); ok && before.State == x.State {
			continue
		}
		r.raise(SignalWorkExchangeChanged, "", ev.Seq, coop, x.ID+" "+x.State)
	}
}

// newestAttemptOf returns the position of the newest attempt of the item, or -1.
func (s State) newestAttemptOf(itemID string) int {
	for i, a := range slices.Backward(s.Attempts) {
		if a.ItemID == itemID {
			return i
		}
	}
	return -1
}

// sessionSignalTo returns the recipient of a signal about the session of a task of the participant: the cooperator, also for its own task, since the
// care of its own memory is its own (A2 step 5; the review of its failures stays with an independent participant, D-120).
func (s State) sessionSignalTo(itemID, participantID string) string {
	if coop := s.cooperator(); coop != "" && participantID == coop {
		return coop
	}
	return s.signalTo(itemID)
}

// sessionDelivered reports whether the session key has nothing more to do: its newest attempt ended by submitting a result (one under review or
// waiting for its fix included), or is the last one of an item whose result is submitted or accepted.
func (s State) sessionDelivered(key string) bool {
	for i, a := range slices.Backward(s.Attempts) {
		if a.Snapshot.SessionKey != key {
			continue
		}
		if a.Outcome == OutcomeSubmitted {
			return true
		}
		it, ok := s.Item(a.ItemID)
		return ok && (it.State == ItemSubmitted || it.State == ItemDone) && s.newestAttemptOf(a.ItemID) == i
	}
	return false
}

// sessionMark is the beginning of the detail of every signal about the session key (sessionUsage.detail), by which the signal names its session.
func sessionMark(key string) string {
	return "session " + key + " "
}

// deliveredPressure reports whether g is the pressure of a session whose result is handed in, which leaves nothing to decide. The session is the
// one the signal names, not the one its item runs in now: a session never goes on after its result (sessionFor), so a task that runs again has a
// new session and a signal of its own.
func (s State) deliveredPressure(g Signal) bool {
	if g.Kind != SignalContextPressure {
		return false
	}
	i := slices.IndexFunc(s.Attempts, func(a Attempt) bool {
		return a.Snapshot.SessionKey != "" && strings.HasPrefix(g.Detail, sessionMark(a.Snapshot.SessionKey))
	})
	return i >= 0 && s.sessionDelivered(s.Attempts[i].Snapshot.SessionKey)
}

// contextPressure raises SignalContextPressure in advance (A2 steps 2, 3; D-148 items 1, 3): when the session of the newest attempt of the item the
// event is about holds at least the share of its budget the work sets (Limits.SessionPressure), measured or estimated, the cooperator is told once for that session, before
// the budget is reached, so that it decides whether the task goes on in it or starts anew (renew_session). A later rise of the same session raises
// nothing more; a new session is a new episode. A task held at the budget is told by context_limit instead. Only a work with sessions of tasks and
// a cooperator has it. A session whose result is delivered is told to nobody (sessionDelivered): there is nothing to decide about it, and a task
// that runs again raises the signal when its next turn starts.
func (r *raiser) contextPressure(ev Event) {
	n := r.next
	if n.cooperator() == "" || !n.Work.TaskSession {
		return
	}
	ai := n.newestAttemptOf(ev.ItemID)
	if ai < 0 {
		return
	}
	ii := n.itemIndex(ev.ItemID)
	if ii < 0 || n.Items[ii].State == ItemWaiting && n.Items[ii].WaitReason == WaitContextLimit {
		return
	}
	a := n.Attempts[ai]
	key := a.Snapshot.SessionKey
	if key == "" || n.sessionDelivered(key) {
		return
	}
	u := n.sessionUsage(key, 0)
	if !u.pressed() {
		return
	}
	if it := &n.Items[ii]; n.ownCooperatorTask(*it) {
		if !it.RenewSession && a.ParticipantID == it.AssigneeID && (a.Outcome == OutcomeContinued || a.Outcome == OutcomeSuspended) {
			it.RenewSession = true
			it.Revision++
			r.evs = append(r.evs, newEvent(n, EventSessionRenewRequested, it.ID, r.ref, r.origin))
			r.changed = true
		}
		return
	}
	mark := sessionMark(key)
	// A signal of this episode raised by an earlier transition ends it here; one of this very transition goes through raise, which counts it
	// against MaxSignalsPerCommand and skips it, so a second Settle of the same transition chooses the same signals (review of 16 November).
	if slices.ContainsFunc(n.Signals, func(g Signal) bool {
		return g.Kind == SignalContextPressure && strings.HasPrefix(g.Detail, mark) && g.BasisSeq != ev.Seq
	}) {
		return
	}
	r.raise(SignalContextPressure, ev.ItemID, ev.Seq, n.sessionSignalTo(ev.ItemID, a.ParticipantID), u.detail(key, a.ParticipantID))
}

// contextLimit raises SignalContextLimit when a session of a task reached its budget (A2 step 6, D-148 item 3): at the start of an attempt that opened
// a new session for that reason (the policy renew, or a task of the cooperator itself), Detail beginning with SignalDetailContextRenewed; at the
// event that held the task (WaitContextLimit), Detail beginning with SignalDetailContextPaused. The basis is the event, so each is raised once.
func (r *raiser) contextLimit(ev Event) {
	n := r.next
	if n.cooperator() == "" || !n.Work.TaskSession {
		return
	}
	ai := n.newestAttemptOf(ev.ItemID)
	if ai < 0 {
		return
	}
	a := n.Attempts[ai]
	switch ev.Kind {
	case EventItemStarted:
		if a.Snapshot.SessionRenewed != SessionRenewedLimit {
			return
		}
		// The session that reached the budget is the one of the attempt of the item before this one.
		for _, p := range slices.Backward(n.Attempts[:ai]) {
			if p.ItemID == a.ItemID && p.Snapshot.SessionKey != "" {
				r.raise(SignalContextLimit, ev.ItemID, ev.Seq, n.sessionSignalTo(ev.ItemID, a.ParticipantID),
					SignalDetailContextRenewed+": "+n.sessionUsage(p.Snapshot.SessionKey, 0).detail(p.Snapshot.SessionKey, a.ParticipantID))
				return
			}
		}
	case EventItemWaiting:
		ii := n.itemIndex(ev.ItemID)
		if ii < 0 || n.Items[ii].State != ItemWaiting || n.Items[ii].WaitReason != WaitContextLimit || a.Snapshot.SessionKey == "" {
			return
		}
		// A task held at the budget is a fact for the owner when the cooperator runs it itself (signalTo): its own held task is not for it to decide.
		r.raise(SignalContextLimit, ev.ItemID, ev.Seq, n.signalTo(ev.ItemID),
			SignalDetailContextPaused+": "+n.sessionUsage(a.Snapshot.SessionKey, 0).detail(a.Snapshot.SessionKey, a.ParticipantID))
	}
}

// decisionsPressure raises SignalDecisionsPressure for the cooperator when the transition left the journal of decisions nearly full and the
// cooperator was not told of it yet (A5 step 4): it took the journal from below the mark to it, by an entry, a revision or the decisions a
// continued note carries (a new work may begin with a journal that is nearly full), or it found the journal nearly full with no signal
// recorded at all (the work began to announce the handoff after the journal filled). A journal that stays nearly full raises nothing more,
// so a revision that frees too little does not call the cooperator again and again; one that brings it below the mark and a later entry that
// brings it back raise a new signal: a rise into the zone is always seen as a transition from below, so the record of an earlier signal
// stands for the whole stay in the zone. The state before the transition and the events alone choose it, so Settle run again on its own
// result raises it once. Only a work of the protocol of version 8 (Work.Handoff) has it, so an older work keeps what it was told.
func (r *raiser) decisionsPressure(prev State, basis int64) {
	n := r.next
	coop := n.cooperator()
	if coop == "" || !n.Work.Handoff || !n.Work.Decisions {
		return
	}
	before, beforeBytes := DecisionsUsage(prev.Decisions)
	count, bytes := DecisionsUsage(n.Decisions)
	if !DecisionsNearlyFull(count, bytes) {
		return
	}
	if DecisionsNearlyFull(before, beforeBytes) && slices.ContainsFunc(prev.Signals, func(g Signal) bool { return g.Kind == SignalDecisionsPressure }) {
		return
	}
	r.raise(SignalDecisionsPressure, "", basis, coop, fmt.Sprintf("%d of %d entries, %d of %d bytes", count, MaxDecisions, bytes, MaxDecisionsBytes))
}

// repeatedFailure reports whether the item at position ii failed its last two ended attempts with the same reason, and
// not a third time before them, so a run of failures is reported once (S1). An attempt the work moved past (cancelled
// or superseded) is not a failure and does not break the run (K102); an attempt that ended in any other way does. The attempts
// of an earlier series of a task that was started again (Item.RetriedGeneration) were reported and are left out.
func (s State) repeatedFailure(ii int) (string, bool) {
	id := s.Items[ii].ID
	var ended []Attempt
	for _, a := range s.Attempts {
		if a.ItemID != id || s.Items[ii].earlierSeries(a) {
			continue
		}
		switch a.Outcome {
		case OutcomeOpen, OutcomeCancelled, OutcomeSuperseded:
			continue
		}
		ended = append(ended, a)
	}
	n := len(ended)
	if n < 2 {
		return "", false
	}
	last, before := ended[n-1], ended[n-2]
	if last.Outcome != OutcomeFailed || before.Outcome != OutcomeFailed || last.FailureReason == "" || last.FailureReason != before.FailureReason {
		return "", false
	}
	if n >= 3 && ended[n-3].Outcome == OutcomeFailed && ended[n-3].FailureReason == last.FailureReason {
		return "", false
	}
	return last.FailureReason, true
}

// partSubmitted tells the author of the internal part at position ii that it may accept it (K119): the part is submitted
// and its review does not stand in the way. The record goes to the coordination item of the cooperator or to the inbox of
// a member; an author that is not a participant (the owner) or that has no data layer gets none.
func (r *raiser) partSubmitted(ii int, basis int64) {
	n := r.next
	it := n.Items[ii]
	if !it.internalPart() || it.State != ItemSubmitted || !n.reviewClear(ii) {
		return
	}
	p, ok := n.participant(it.AuthorID)
	if !ok || !p.reads() || p.kind() == ParticipantAmbient {
		return
	}
	to := p.ID
	if res := n.standingResult(ii); res != nil && res.SubmittedBy == p.ID {
		// The author made the result itself and never accepts it (K124): the owner learns of it as a fact.
		to = ""
	} else if n.boardTakesNotice(ii) {
		return
	}
	r.raise(SignalPartSubmitted, it.ID, basis, to, "")
}

// boardTakesNotice leaves ordinary sibling submissions to the board that already waits for them.
func (s State) boardTakesNotice(ii int) bool {
	part := s.Items[ii]
	pi := s.itemIndex(part.ParentID)
	if pi < 0 {
		return false
	}
	board := s.Items[pi]
	if board.kind() != ItemKindTask || board.State != ItemWaiting || board.WaitReason != WaitDependency ||
		board.AssigneeID != part.AuthorID || !slices.Contains(board.DependsOn, part.ID) {
		return false
	}
	for _, id := range board.DependsOn {
		i := s.itemIndex(id)
		if i < 0 {
			return false
		}
		dep := s.Items[i]
		if dep.State != ItemDone && (!openItem(dep) || dep.ParentID != board.ID || dep.AuthorID != board.AssigneeID || s.partNeedsNotice(i)) {
			return false
		}
	}
	return true
}

// wakeBoards releases the ready boards up to the command's wake budget. Further boards remain due.
func (r *raiser) wakeBoards(budget int) {
	n := r.next
	for i := range n.Items {
		if budget == 0 {
			return
		}
		it := &n.Items[i]
		if !n.boardWakeReady(*it) {
			continue
		}
		it.State, it.WaitReason, it.WaitDetail = ItemReady, "", ""
		it.Revision++
		r.evs = append(r.evs, newEvent(n, EventDependencyReleased, it.ID, r.ref, r.origin))
		r.changed = true
		budget--
	}
}

// readingParts raises SignalPartSubmitted again, with SignalDetailNextPart, for every part waiting for the acceptance of a
// participant whose turn on its coordination or inbox item ended in this transition as a turn (submitted, suspended or
// continued) while any pending acceptance packet still has unread pages (IMPL-067 B1). Accepting one part can consume the
// serving item's notices for other parts in the same turn, so every other acceptance still pending for that participant
// gets a signal as well; this includes packets that did not fit in the snapshot at all. A fully shown packet uses the
// ordinary submitted detail only when another part was accepted. Such an item closes once nothing is left to provide
// (W02), so without the record an omitted packet would wait for an unrelated signal. The signal is based on the newest
// event of the transition about that item, so it is raised once per turn. Packet-page continuations end when the last
// page is shown, and fully shown packets are raised only when another part was accepted, so signal records stay bounded
// by finite packet pages, accepted work and Limits.NoProgressTurns.
func (r *raiser) readingParts(prev State, evs []Event, nativeCoverage AcceptancePageCoverage) {
	n := r.next
	for _, a := range n.Attempts {
		switch a.Outcome {
		case OutcomeSubmitted, OutcomeSuspended, OutcomeContinued:
		default:
			continue
		}
		if pi := prev.attemptIndexByID(a.ID); pi < 0 || prev.Attempts[pi].Outcome != OutcomeOpen {
			continue
		}
		if ii := n.itemIndex(a.ItemID); ii < 0 || !n.Items[ii].serving() {
			continue
		}
		var basis int64
		for _, ev := range evs {
			if ev.ItemID == a.ItemID {
				basis = max(basis, ev.Seq)
			}
		}
		if basis == 0 {
			continue
		}
		acceptedPart := slices.ContainsFunc(evs, func(ev Event) bool {
			if ev.Kind != EventPartAccepted {
				return false
			}
			pi := n.itemIndex(ev.ItemID)
			return pi >= 0 && n.Items[pi].AuthorID == a.ParticipantID
		})
		seen := n.seenLayers(a.ParticipantID)
		for _, pi := range n.awaitingAcceptance(a.ParticipantID) {
			if n.boardTakesNotice(pi) {
				continue
			}
			entry, version := n.acceptancePacket(pi)
			missing, _ := unseenParts(seen, entry, contextAcceptResultCap)
			coverage := acceptanceCoverageForParticipant(nativeCoverage, a.ParticipantID)
			missing = slices.DeleteFunc(missing, func(page int) bool {
				ref := AcceptancePageRef{ItemID: n.Items[pi].ID, PacketVersion: version, PageNumber: page}
				return acceptancePageCovered(coverage.Current, ref) || acceptancePageCovered(coverage.Prior, ref)
			})
			detail := SignalDetailNextPart
			if len(missing) == 0 {
				if !acceptedPart {
					continue
				}
				detail = ""
			}
			r.raise(SignalPartSubmitted, n.Items[pi].ID, basis, a.ParticipantID, detail)
		}
	}
}

// noExecutor raises S5 for the item at position ii when it is an unfinished task that no participant can run as it
// stands: it has no executor, its role is held by nobody, or the role that reviews it is held by nobody but its executor.
func (r *raiser) noExecutor(ii int, basis int64) {
	n := r.next
	it := n.Items[ii]
	if it.kind() != ItemKindTask || it.ReviewOf != "" || !openItem(it) {
		return
	}
	detail := ""
	switch {
	case it.queued():
		// A task in the queue of a role has no executor yet by design (IMPL-070, D-126): it is a signal only when no
		// member holds its role any more, so nobody could ever take it.
		if len(n.roleHolders(it.QueueRole)) > 0 {
			return
		}
		detail = SignalDetailNoRoleHolder
	case it.AssigneeID == "" || !n.isParticipant(it.AssigneeID):
		detail = SignalDetailNoExecutor
	case it.Role != "" && !slices.ContainsFunc(n.Work.Participants, func(p Participant) bool { return slices.Contains(p.Roles, it.Role) }):
		detail = SignalDetailNoRoleHolder
	case n.reviewBy(it.Role) != "" && n.reviewerFor(it.AssigneeID, n.reviewBy(it.Role)) == "":
		detail = SignalDetailNoReviewer
	default:
		return
	}
	r.raise(SignalNoExecutor, it.ID, basis, n.signalTo(it.ID), detail)
}

// stalledWaits raises S4 with [SignalDetailStalled] for a task of the team that waits on a condition while nothing in the work
// can move: no item runs, is ready or is being stopped, and no accepted task can be taken now (a task queued behind tasks
// that are not done does not count). Such a wait would otherwise sit
// until its time of reconsideration (up to an hour) with the whole team idle; the cooperator is told at once, with the
// condition, and ends the wait with a message to the waiting participant ([State.SendMessages]) or goes to the owner.
//
// It is not a stall, and nothing is raised, while the work is held by the limits of the provider (Hold) or the cooperator is
// paused, because then the work stands on purpose and the cooperator may not run. Only a wait the cooperator can be told about
// counts: the wait of the cooperator's own item, of a review of the cooperator, or of the representative (who waits for the
// owner, not for the team) is left out, and so is a wait for an obligation ([ObligationOf]), which is an item of its own. One
// signal is raised for the first such wait in the order of the items, once per wait: its basis is the revision the item took
// when it began the wait, which every new wait of the item changes, and [raiser.raise] keeps it apart from the basis of the
// overdue signal of a wait whose time came. The basis stays a positive number, as the projection of Core requires.
func (r *raiser) stalledWaits() {
	n := r.next
	waits := n.stalledItems()
	if len(waits) == 0 {
		return
	}
	// One signal says the work stands: the first wait in the order of the items, and how many more wait beside it. The next
	// one is told when this wait is gone and the work still stands, so a pile of waits never floods the cooperator.
	x := n.Items[waits[0]]
	detail := SignalDetailStalled + ": " + x.Condition
	if more := len(waits) - 1; more > 0 {
		detail = SignalDetailStalled + " (+" + strconv.Itoa(more) + " more waits): " + x.Condition
	}
	r.raise(SignalOverdue, x.ID, x.Revision, n.signalTo(x.ID), detail)
}

// stalledItems returns the positions of the waits that make the work stand, in the order of the items, or none when the
// work moves, is held or its cooperator is paused; see [raiser.stalledWaits] for the rule.
func (s State) stalledItems() []int {
	if s.Hold != nil || (s.Progress != nil && (s.Progress.Paused || s.Progress.OwnerPaused)) {
		return nil
	}
	var waits []int
	for i := range s.Items {
		x := &s.Items[i]
		switch x.State {
		case ItemRunning, ItemReady, ItemStopping:
			return nil
		case ItemAccepted:
			// An accepted task moves the work only when somebody can take it now. A task queued behind tasks that are not
			// done (the acceptance that follows the subtasks) waits for them and is no movement of its own.
			if !x.queued() || s.awaitsHolder(*x) {
				return nil
			}
		case ItemWaiting:
			if x.WaitReason != WaitCondition || x.ReconsiderAtMs <= 0 {
				continue
			}
			if _, obligation := ObligationOf(x.Condition); obligation {
				continue
			}
			if s.signalTo(x.ID) == "" || x.AssigneeID == s.Work.RepresentativeID {
				continue
			}
			waits = append(waits, i)
		}
	}
	return waits
}

// waitsAgain reports whether the item keeps a watch the cooperator was told about before the event before: its last two turns only
// looked and waited again. A participant that checks an outside matter by the clock (a meeting that goes on, IMPL-117) takes itself
// back to work at each time of reconsideration, so telling the cooperator every time gives it turns with nothing to do, and three of
// them pause it (K123). Any other end of a turn of the item starts the count again. A work that stands is another matter: its signal
// ([raiser.stalledWaits]) comes with every wait, so a condition nothing can fulfil reaches the owner.
func (s State) waitsAgain(itemID string, before int64) bool {
	suspended := 0
	for i := len(s.Attempts) - 1; i >= 0 && suspended < 2; i-- {
		a := &s.Attempts[i]
		if a.ItemID != itemID || a.Outcome == OutcomeOpen {
			continue
		}
		if a.Outcome != OutcomeSuspended {
			return false
		}
		suspended++
	}
	return suspended == 2 && slices.ContainsFunc(s.Signals, func(g Signal) bool {
		return g.Kind == SignalOverdue && g.ItemID == itemID && g.Detail != SignalDetailQuestion && g.Seq < before
	})
}

// stallUntold reports whether the work stands on a wait for which no stalled signal was raised yet: the next settle would
// raise one. [State.Due] asks it, so a work that stands is ticked and the cooperator is told without waiting for a command.
func (s State) stallUntold() bool {
	waits := s.stalledItems()
	return len(waits) > 0 && s.stalledWait(waits[0]) < 0
}

// overdueQuestions raises S4 for every internal question that has waited for its answer longer than the answer window at
// nowMs. A question asked without the time of its command is never overdue. The signal is based on the event of the
// question, so it is raised once per question. The questions are chosen from the state before the transition (prev), so a
// second run of the same transition chooses the same ones; a question the transition answered is left out.
func (r *raiser) overdueQuestions(prev State, nowMs int64) {
	n := r.next
	for _, q := range prev.overdueQuestions(nowMs) {
		if qi := n.questionIndex(q.ID); qi < 0 || n.Questions[qi].AnswerMessageID != "" {
			continue
		}
		to := n.signalTo(q.ItemID)
		if q.AddressedTo == n.cooperator() {
			to = "" // the question waits for the cooperator itself: a fact for the owner (K103)
		}
		r.raise(SignalOverdue, q.ItemID, q.Seq, to, SignalDetailQuestion)
	}
}

// overdueQuestions returns the open internal questions that have waited for their answer longer than the answer window
// at nowMs and have no overdue signal yet.
func (s State) overdueQuestions(nowMs int64) []Question {
	var out []Question
	window := s.Work.Limits.answerWindow()
	for _, q := range s.Questions {
		if !q.internal() || q.AnswerMessageID != "" || q.AskedAtMs <= 0 || nowMs-q.AskedAtMs < window {
			continue
		}
		if slices.ContainsFunc(s.Signals, func(g Signal) bool {
			return g.Kind == SignalOverdue && g.ItemID == q.ItemID && g.BasisSeq == q.Seq
		}) {
			continue
		}
		out = append(out, q)
	}
	return out
}

// servingWakeDue reports whether a participant has a serving item (its inbox, or the coordination item of the cooperator)
// that waits on a condition of its own while a record for the participant is not provided (IMPL-071, finding N29). A
// serving item exists to give its participant the records addressed to it, so such a wait is due at once, before its time of
// reconsideration: Due says so and Tick ends it. Without it the item of the representative, waiting a day for "the team
// reports", kept the signal that the team had finished unread, and the accepted work never reached the owner. A wait for an
// obligation ends by the obligation alone (K119) and is not counted. A serving item that waits for its parts is due as well when a
// part awaits the acceptance of its own participant and the notice of it is unread (acceptanceWait, IMPL-077).
func (s State) servingWakeDue() bool {
	for _, p := range s.Work.Participants {
		if s.servingWait(p.ID) >= 0 {
			return true
		}
	}
	return false
}

// servingWait returns the position of the serving item of the participant that waits while a record it needs is not
// provided, or -1: a wait on a condition of its own while any record is unread, or a wait for its parts while the notice that
// one of them awaits the acceptance of this very participant is unread (acceptanceWait).
func (s State) servingWait(participantID string) int {
	ii := s.openInbox(participantID)
	if ii < 0 || s.Items[ii].State != ItemWaiting {
		return -1
	}
	if s.Items[ii].WaitReason == WaitDependency {
		return s.acceptanceWait(ii, participantID)
	}
	if s.Items[ii].WaitReason != WaitCondition {
		return -1
	}
	if _, obligation := ObligationOf(s.Items[ii].Condition); obligation {
		return -1
	}
	if _, pending := s.unprovided(participantID); pending == 0 {
		return -1
	}
	return ii
}

// acceptanceWait returns ii when the serving item at position ii of the participant waits for its parts and one of the parts
// it depends on awaits the acceptance of this participant itself while the notice of it (SignalPartSubmitted) is unread, or
// -1 (IMPL-077). A part is done only when its author accepts it (K119), and the author of a part the serving item delegated is
// the participant of that very item: the item waits for the done of what only its own turn can finish, and the notice finds
// the item open, so no other item opens for it (inboxPlan) and nothing ever reads the notice. The wake gives the item the turn
// that reads it; the context shows the part under the parts waiting for acceptance, and the turn accepts it or returns it.
//
// The notice stays unread until a turn of the participant ends as submitted, suspended or continued (advanceCursor), so
// the wake happens once for one submission: a turn that goes back to wait without accepting is not woken again, and the next
// wake needs a new notice (the part submitted again after a return, or another part submitted). One of the parts is enough:
// a part may be waiting for another part of the same item (After), so waiting until every part is ready to be accepted
// would wait forever for the one that cannot start before the first is accepted. The rule reads the notice and the state
// alone, so a work that stood with such a wait before a restart is woken by the first tick. Only a wait for dependencies is
// touched: the dependencies of an ordinary task still wait for done, and nothing here accepts a part for its author.
func (s State) acceptanceWait(ii int, participantID string) int {
	it := s.Items[ii]
	if !it.serving() || len(it.DependsOn) == 0 {
		return -1
	}
	p, ok := s.participant(participantID)
	if !ok {
		return -1
	}
	awaiting := s.awaitingAcceptance(participantID)
	for _, g := range s.Signals {
		if g.Kind != SignalPartSubmitted || g.To != participantID || g.Seq <= p.InboxCursor || !slices.Contains(it.DependsOn, g.ItemID) {
			continue
		}
		if pi := s.itemIndex(g.ItemID); pi >= 0 && slices.Contains(awaiting, pi) {
			return ii
		}
	}
	return -1
}

// openServing opens the coordination item of the cooperator, or the inbox item of a member, for every participant that
// received a record in this command and has no open one. The identifier is derived from the sequence of the opening event.
func (r *raiser) openServing() {
	for _, to := range r.notified {
		if r.next.openInbox(to) >= 0 {
			continue
		}
		prefix := inboxIDPrefix
		if r.next.servingKind(to) == ItemKindCoordination {
			prefix = coordinationIDPrefix
		}
		id := r.next.derivedItemID(prefix)
		r.evs = append(r.evs, openInboxFor(r.next, to, to, id, r.ref, r.origin)...)
		r.changed = true
	}
}

// derivedItemID returns an item identifier made of prefix and the sequence the next event receives. In the unlikely case
// that a caller already used it, a suffix of the same sequence is added until it is free, so the result stays
// deterministic.
func (s State) derivedItemID(prefix string) string {
	id := prefix + strconv.FormatInt(s.NextSeq, 10)
	for s.itemIndex(id) >= 0 {
		id += "." + strconv.FormatInt(s.NextSeq, 10)
	}
	return id
}
