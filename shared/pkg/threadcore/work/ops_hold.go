package work

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// MaxHoldDetailBytes bounds the detail of a hold; it is MaxReasonBytes, the bound of every reason the work keeps.
const MaxHoldDetailBytes = MaxReasonBytes

// HoldAttempt records why the executor holds the open attempt that the execution request identifies without
// starting it, such as "capability_missing:<name>" when the computer lacks a capability the role needs (B4 item 14).
// The reason is kept as the WaitDetail of the item, which stays running: neither its state nor its WaitReason
// changes, so the owner reads the reason in the state and in the projection, and a restart of the local core loses
// nothing. A detail is lower-case letters, digits and the characters . _ - : of at most MaxHoldDetailBytes bytes, or the
// pause by the budget of the service runs with its moment (ServiceBudgetHold); it is a word of the platform, never text of
// an agent and never a path.
//
// An empty Detail releases the hold. Repeating the same detail, or releasing a hold that is not held, changes nothing
// and journals nothing; another detail replaces the first and is journaled again. The hold also ends, with the
// change of the item, when the attempt ends or the item stops (RecordResult, FailAttempt, Ask, DelegateParts,
// ReviewVerdict, Stop). A detail for an attempt that is not current is refused as an invalid transition; releasing
// such an attempt changes nothing.
func (s State) HoldAttempt(cmd HoldAttemptInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" {
		return s, nil, nil, fmt.Errorf("%w: a hold needs an attempt", ErrInvalid)
	}
	if err := checkHoldDetail(cmd.Detail); err != nil {
		return s, nil, nil, err
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	if s.disposition(ai) != threadcore.DispositionJudge {
		if cmd.Detail == "" {
			return s, nil, nil, nil
		}
		return s, nil, nil, fmt.Errorf("%w: attempt %q is not current", ErrInvalidTransition, cmd.ExecutionRequestID)
	}
	ii := s.itemIndex(s.Attempts[ai].ItemID)
	if s.Items[ii].WaitDetail == cmd.Detail {
		return s, nil, nil, nil
	}
	next := s.clone()
	x := &next.Items[ii]
	x.WaitDetail = cmd.Detail
	x.Revision++
	kind := EventAttemptHeld
	if cmd.Detail == "" {
		kind = EventAttemptReleased
	}
	return next, []Event{newEvent(&next, kind, x.ID, cmd.CommandRef, cmd.Origin)}, nil, nil
}

// Words of the detail of a hold of a turn of a service participant that Core paused by the daily budget of the service runs
// (OQ-33): the word, a colon and the UTC moment, in the canonical RFC 3339 form to the second, at which the budget has a
// free place again ("service_budget_work:2026-11-05T15:40:00Z"). They are the reasons Core answers such a request with
// (workservice.ReasonBudgetWork and ReasonBudgetOwner); the turn stays open and spends no attempt, and the independent
// participants of the work go on.
const (
	// HoldServiceBudgetWork starts the detail of a pause by the budget of the work.
	HoldServiceBudgetWork = "service_budget_work"
	// HoldServiceBudgetOwner starts the detail of a pause by the budget of all the works of the owner.
	HoldServiceBudgetOwner = "service_budget_owner"
)

// ServiceBudgetHold returns the moment of the detail of a pause by the budget of the service runs (HoldServiceBudgetWork or
// HoldServiceBudgetOwner, a colon and the moment in its canonical form), and false for any other string: a word of another
// shape, or a moment that is not a UTC time to the second, is no such detail.
func ServiceBudgetHold(detail string) (time.Time, bool) {
	word, at, ok := strings.Cut(detail, ":")
	if !ok || (word != HoldServiceBudgetWork && word != HoldServiceBudgetOwner) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil || t.UTC().Format("2006-01-02T15:04:05Z") != at {
		return time.Time{}, false
	}
	return t, true
}

// checkHoldDetail refuses a detail beyond the grammar and the length of a hold. The one detail with other characters is the
// pause by the budget of the service runs, whose moment is a canonical UTC time (ServiceBudgetHold).
func checkHoldDetail(detail string) error {
	if len(detail) > MaxHoldDetailBytes {
		return fmt.Errorf("%w: a hold detail is longer than %d bytes", ErrInvalid, MaxHoldDetailBytes)
	}
	if _, ok := ServiceBudgetHold(detail); ok {
		return nil
	}
	for i := 0; i < len(detail); i++ {
		c := detail[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' && c != ':' {
			return fmt.Errorf("%w: a hold detail has a character outside lower-case letters, digits and the marks . _ - and colon", ErrInvalid)
		}
	}
	return nil
}

// MaxWorkHoldMs bounds how far ahead a hold of the whole work reaches from the time of its command, seven days: a time of
// the queue beyond it is held to it, so a wrong time never holds a work for good.
const MaxWorkHoldMs int64 = 7 * 24 * 3_600_000

// HoldWork holds back the whole work until cmd.UntilMs (K125): the queue answered an execute request with
// limits_exhausted:<t>, the limit of the provider of the computer of the owner. While the hold stands Schedule starts no
// attempt, so no attempt is spent on the limit and Attempts does not grow; Tick lifts it at its time. The time is held
// in (NowMs, NowMs+MaxWorkHoldMs]: one not after NowMs is the deferral of the limits (Limits.ProviderDeferralMs). A hold
// that stands is extended to a later time and never shortened. The attempt the answer was for, when it is current, stays
// open and holds the detail WorkHoldLimits, as HoldAttempt keeps a detail; a stale one is left alone. The signal of the
// hold follows once per hold (Settle). It is apart from HoldAttempt, which holds one attempt and not the work.
func (s State) HoldWork(cmd HoldWorkInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.NowMs <= 0 || cmd.UntilMs < 0 {
		return s, nil, nil, fmt.Errorf("%w: a hold of the work needs the time of the command, and no time is negative", ErrInvalid)
	}
	deferral := s.Work.Limits.providerDeferral()
	if cmd.NowMs > math.MaxInt64-max(deferral, MaxWorkHoldMs) {
		return s, nil, nil, fmt.Errorf("%w: the time of the command is too large for a hold", ErrInvalid)
	}
	until := cmd.UntilMs
	if until <= cmd.NowMs {
		until = cmd.NowMs + deferral
	}
	until = min(until, cmd.NowMs+MaxWorkHoldMs)
	held := -1
	if cmd.ExecutionRequestID != "" {
		ai := s.attemptIndex(cmd.ExecutionRequestID)
		if ai < 0 {
			return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
		}
		if s.disposition(ai) == threadcore.DispositionJudge {
			if ii := s.itemIndex(s.Attempts[ai].ItemID); s.Items[ii].WaitDetail != WorkHoldLimits {
				held = ii
			}
		}
	}
	if (s.Hold != nil && s.Hold.UntilMs >= until) && held < 0 {
		return s, nil, nil, nil
	}
	next := s.clone()
	var evs []Event
	switch {
	case next.Hold == nil:
		ev := newEvent(&next, EventWorkHeld, "", cmd.CommandRef, cmd.Origin)
		next.Hold = &WorkHold{Reason: WorkHoldLimits, UntilMs: until, Seq: ev.Seq}
		evs = append(evs, ev)
	case until > next.Hold.UntilMs:
		next.Hold.UntilMs = until
		evs = append(evs, newEvent(&next, EventWorkHeld, "", cmd.CommandRef, cmd.Origin))
	}
	if held >= 0 {
		x := &next.Items[held]
		x.WaitDetail = WorkHoldLimits
		x.Revision++
		evs = append(evs, newEvent(&next, EventAttemptHeld, x.ID, cmd.CommandRef, cmd.Origin))
	}
	return next, evs, nil, nil
}

// WorkHoldProviderLimit is the reason of a WorkHold for the limit of the login of the owner that the provider CLI reported
// in the middle of a turn (OQ-34), apart from WorkHoldLimits, which the queue reports before a turn. It is also the start
// of the failure reason of the attempt the limit ended (ProviderLimitReason).
const WorkHoldProviderLimit = "provider_limit"

// OutcomeLimited is the outcome of an attempt that the provider CLI ended at the limit of the login and that could not
// change anything outside the work (OQ-34): it is no failure, Attempts does not grow and the item is ready for a new turn
// once the hold of the work ends. Like a failure it does not move the inbox cursor of the participant.
const OutcomeLimited AttemptOutcome = "limited"

// EventAttemptLimited records an attempt that ended as OutcomeLimited, which made its item ready again without counting
// the attempt.
const EventAttemptLimited EventKind = "attempt_limited"

// ProviderLimitReason reports whether reason is the reason of a provider limit: WorkHoldProviderLimit alone or followed
// by a colon and the time of the reset the CLI gave.
func ProviderLimitReason(reason string) bool {
	return reason == WorkHoldProviderLimit || strings.HasPrefix(reason, WorkHoldProviderLimit+":")
}

// LimitAttemptInput is the command that records that the provider CLI ended the attempt of ExecutionRequestID at the
// limit of the login (OQ-34). Reason is the reason of the report, ProviderLimitReason, kept by the attempt and its item.
// UntilMs is the time of the reset the CLI gave, zero when it gave none; NowMs is the time of the command and is required.
type LimitAttemptInput struct {
	CommandRef         string
	Origin             threadcore.Origin
	ExecutionRequestID string
	Reason             string
	UntilMs            int64
	NowMs              int64
}

// LimitAttempt records that the provider CLI ended an attempt at the limit of the login of the owner (OQ-34, D-117
// item 5): the limit is no failure of the attempt and spends none of the attempts of its item.
//
// In project mode the participant is held independently (D-212). For
// ordinary work the whole work is held (WorkHold with WorkHoldProviderLimit) until the reset, or for the deferral of the limits when the
// CLI gave no time or a time not after NowMs, and never beyond NowMs+MaxWorkHoldMs; a hold that stands is extended to a
// later time and never shortened. While it stands Schedule starts no attempt; Tick lifts it at its time, and the owner may
// lift it before (ResumeWork). The hold is kept in the state of the work, so it survives a restart of the local core.
//
// The current attempt ends by what it may have done:
//   - an attempt of a service participant (the cooperator or the ambient) has no tools and no folder, so it changed
//     nothing outside the work: it ends as OutcomeLimited, and its item is ready again without growing Attempts; the turn
//     starts anew, with the context of its time, after the hold;
//   - an attempt of any other participant may have changed the folder of the work or the world: it ends as an unknown
//     effect, not counted, and its item waits for the owner's reconciliation (Reconcile), which is never skipped: the turn
//     is never repeated by itself. A not_happened finding then returns the item to ready without counting the attempt.
//
// The attempt and its item keep Reason, so the owner reads why in the state and in the projection. An attempt that is not
// current (stale, superseded, or of a stopping item) is recorded as FailAttempt records it, which counts nothing; the work
// is held all the same, since the limit is a fact of the login. An attempt that already ended this way changes nothing,
// so a repeated delivery of the report counts nothing twice; one that ended otherwise is refused.
func (s State) LimitAttempt(cmd LimitAttemptInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ExecutionRequestID == "" || !ProviderLimitReason(cmd.Reason) {
		return s, nil, nil, fmt.Errorf("%w: a limit of the provider needs an attempt and a provider_limit reason", ErrInvalid)
	}
	if cmd.NowMs <= 0 || cmd.UntilMs < 0 {
		return s, nil, nil, fmt.Errorf("%w: a limit of the provider needs the time of the command, and no time is negative", ErrInvalid)
	}
	if cmd.NowMs > math.MaxInt64-max(s.Work.Limits.providerDeferral(), MaxWorkHoldMs) {
		return s, nil, nil, fmt.Errorf("%w: the time of the command is too large for a hold", ErrInvalid)
	}
	ai := s.attemptIndex(cmd.ExecutionRequestID)
	if ai < 0 {
		return s, nil, nil, fmt.Errorf("%w: attempt %q", ErrNotFound, cmd.ExecutionRequestID)
	}
	att := s.Attempts[ai]
	effect := s.mayHaveEffect(att)
	ended := OutcomeLimited
	if effect {
		ended = OutcomeUnknownEffect
	}
	if att.Outcome != OutcomeOpen {
		limitedBefore := (att.Outcome == OutcomeLimited || att.Outcome == OutcomeUnknownEffect) && att.FailureReason == boundReason(cmd.Reason)
		if att.Outcome == ended || limitedBefore {
			return s, nil, nil, nil
		}
		return s, nil, nil, fmt.Errorf("%w: attempt %q already ended as %q", ErrInvalidTransition, cmd.ExecutionRequestID, att.Outcome)
	}
	until := cmd.UntilMs
	if until <= cmd.NowMs {
		until = cmd.NowMs + s.Work.Limits.providerDeferral()
	}
	until = min(until, cmd.NowMs+MaxWorkHoldMs)
	if s.disposition(ai) != threadcore.DispositionJudge {
		// Not the current attempt: recorded as any failure of such an attempt, which counts nothing (a stopping item
		// keeps waiting for the executor on an unknown effect, see FailAttempt).
		outcome := OutcomeFailed
		if effect {
			outcome = OutcomeUnknownEffect
		}
		next, evs, outs, err := s.FailAttempt(FailAttemptInput{
			CommandRef: cmd.CommandRef, Origin: cmd.Origin, ExecutionRequestID: cmd.ExecutionRequestID, Outcome: outcome, Reason: cmd.Reason,
		})
		if err != nil {
			return s, nil, nil, err
		}
		evs = append(evs, holdForProvider(&next, att.ParticipantID, until, cmd.CommandRef, cmd.Origin)...)
		return next, evs, outs, nil
	}
	next := s.clone()
	na := &next.Attempts[ai]
	na.Outcome = ended
	x := &next.Items[next.itemIndex(att.ItemID)]
	x.Revision++
	x.WaitDetail = "" // the hold of a running attempt ends with it
	x.FailureReason = boundReason(cmd.Reason)
	na.FailureReason = x.FailureReason
	kind := EventAttemptLimited
	if effect {
		x.State = ItemWaiting
		x.WaitReason = WaitExecutor
		kind = EventAttemptUnknownEffect
	} else {
		x.State = ItemReady
		x.WaitReason = ""
	}
	evs := []Event{newEvent(&next, kind, x.ID, cmd.CommandRef, cmd.Origin)}
	evs = append(evs, holdForProvider(&next, att.ParticipantID, until, cmd.CommandRef, cmd.Origin)...)
	return next, evs, nil, nil
}

// mayHaveEffect reports whether the attempt may have changed something outside the work: every attempt but one of a
// service participant, which runs without tools and without a folder (D-117 item 3). A participant the work does not know
// is taken as one that may have.
func (s State) mayHaveEffect(att Attempt) bool {
	kind, ok := s.kindOf(att.ParticipantID)
	return !ok || !kind.Service()
}

// holdForProvider holds the whole work until until for the limit of the provider: it begins the hold, or moves the time of
// a hold that stands to a later one with the reason of the provider limit; an earlier time changes nothing. The signal of the
// hold follows once per hold (Settle).
func holdForProvider(next *State, participant string, until int64, ref string, origin threadcore.Origin) []Event {
	if next.Project != nil {
		next.Project.deferParticipant(participant, until)
		return nil
	}
	switch {
	case next.Hold == nil:
		ev := newEvent(next, EventWorkHeld, "", ref, origin)
		next.Hold = &WorkHold{Reason: WorkHoldProviderLimit, UntilMs: until, Seq: ev.Seq}
		return []Event{ev}
	case until > next.Hold.UntilMs:
		next.Hold.UntilMs = until
		next.Hold.Reason = WorkHoldProviderLimit
		return []Event{newEvent(next, EventWorkHeld, "", ref, origin)}
	}
	return nil
}

// ResumeWorkInput is the command of the owner that lifts the hold of the whole work before its time ("Continue now").
type ResumeWorkInput struct {
	CommandRef string
	Origin     threadcore.Origin
	ActorID    string
}

// ResumeWork lifts the hold of the whole work before its time: only the owner does it, never a participant of the work
// (the cooperator does not lift a hold). A work that is not held is refused with CodeNotHeld (ErrInvalidTransition): the
// command changes nothing, and the owner reads that there was nothing to lift instead of a command shown as applied. The attempts the queue held with
// the detail WorkHoldLimits are released by the next Tick, which the work then owes (Due). When the limit still stands,
// the next turn meets it again and the work is held again: a service turn spends no attempt, any other turn waits for the
// reconciliation again.
func (s State) ResumeWork(cmd ResumeWorkInput) (State, []Event, []Outgoing, error) {
	if err := s.begin(cmd.CommandRef, cmd.Origin); err != nil {
		return s, nil, nil, err
	}
	if cmd.ActorID == "" {
		return s, nil, nil, fmt.Errorf("%w: resuming a work needs an actor", ErrInvalid)
	}
	if cmd.ActorID != s.Work.OwnerID {
		return s, nil, nil, fmt.Errorf("%w: only the owner resumes a held work", ErrForbidden)
	}
	if s.Hold == nil && (s.Project == nil || len(s.Project.ProviderHolds) == 0) {
		return s, nil, nil, OwnerRefusal(CodeNotHeld)
	}
	next := s.clone()
	if next.Project != nil {
		next.Project.ProviderHolds = nil
		if next.Hold == nil {
			return next, []Event{newEvent(&next, EventProjectCapacityReleased, "", cmd.CommandRef, cmd.Origin)}, nil, nil
		}
	}
	next.Hold = nil
	return next, []Event{newEvent(&next, EventWorkReleased, "", cmd.CommandRef, cmd.Origin)}, nil, nil
}
