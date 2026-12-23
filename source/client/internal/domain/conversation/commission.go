package conversation

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The standing commission of a personal conversation with an agent (D-158): the owner's instruction that the server wakes on a
// schedule. The limits below are the whole of what a message of the owner may change inside them (text and interval).
const (
	// MaxCommissionTextBytes bounds the instruction.
	MaxCommissionTextBytes = 2000
	// MinCommissionIntervalMinutes is the shortest interval: a run no more often than once in 15 minutes.
	MinCommissionIntervalMinutes = 15
	// MaxCommissionIntervalMinutes is the longest interval (30 days).
	MaxCommissionIntervalMinutes = 30 * 24 * 60
	// MaxCommissionRunsPerDay bounds the runs of one UTC day.
	MaxCommissionRunsPerDay = 96
)

// CommissionState is the state the owner gave the commission.
type CommissionState string

// Commission states: only an active commission is woken; a paused or stopped one never runs.
const (
	CommissionActive  CommissionState = "active"
	CommissionPaused  CommissionState = "paused"
	CommissionStopped CommissionState = "stopped"
)

// Valid reports a known state.
func (s CommissionState) Valid() bool {
	return s == CommissionActive || s == CommissionPaused || s == CommissionStopped
}

// Commission is the single standing commission of one personal conversation with an agent. It is changed only under the lock of the
// conversation, so one writer at a time moves RunSeq.
type Commission struct {
	// ID is the row's own id, new at every creation of a commission; the outbox key of its runs is built from it, so a commission
	// created again for the same conversation never meets the key of an earlier one.
	ID                               string
	ConversationID, OwnerID, AgentID string
	// Text is the owner's instruction: data for the agent, never a message of a person.
	Text            string
	IntervalMinutes int
	MaxRunsPerDay   int
	State           CommissionState
	// RunOnceAt is an owner's explicit one-time deadline. Nil keeps the recurring schedule.
	RunOnceAt *time.Time
	// AgentMaySchedule opts into an agent-chosen one-shot deadline. An active commission
	// in this mode may wait with no deadline until its agent schedules a turn.
	AgentMaySchedule bool
	// OwnerMessageEpoch changes only when the one-shot delegation changes.
	OwnerMessageEpoch int64
	// OwnerWatch is set only for a timed check the owner requested in a personal chat.
	OwnerWatch *CommissionOwnerWatch
	// PlatformFunded is the owner opt-in to a separately funded background route.
	PlatformFunded bool
	// NativeGrantID binds a scheduled commission to one exact native receiver.
	NativeGrantID         string
	NativeSourceMessageID string
	NativeSourceRevision  int64
	NativeMode            NativeScheduleMode
	NativeIntervalMinutes int
	NativePaused          bool
	NativeArmID           string
	// EventKey is the one named event the owner allows. EventArmed waits for a new owner signal while the slot is occupied.
	EventKey   string
	EventArmed bool
	// EventReceiptID identifies the owner signal after it schedules the run.
	EventReceiptID string
	// EventSourceMessageID and EventSourceRevision preserve the owner-message basis of an event-enabled slot.
	EventSourceMessageID string
	EventSourceRevision  int64
	// GroupAudience binds a group grant to the consenting owner's snapshot of the active memberships.
	GroupAudience string
	// GroupSourceMessageID and GroupSourceRevision identify the owner's addressed group message that authorized the pending run.
	GroupSourceMessageID string
	GroupSourceRevision  int64
	// StopAfterMatch keeps routine checks silent and stops after the first finding is saved in chat.
	StopAfterMatch bool
	// Version is the compare-and-swap token of owner edits.
	Version int64
	// NextDueAt is when the next run is due; nil outside an active scheduled plan.
	NextDueAt *time.Time
	// RunSeq is the number of the latest run started; a number is never issued twice.
	RunSeq     int64
	LastRunAt  *time.Time
	LastTaskID string
	// AbandonedTaskID is the task of a run the owner's pause or stop released from the gate while it was not terminal (its outcome
	// is unknown, so Orchestrator cannot cancel it): it is no longer a hold of the commission, and it stays a task for the
	// reconciliation of its spend and effects. The latest such task only; the rest are in the tasks of the conversation.
	AbandonedTaskID string
	// PendingReleaseTaskID is the task the owner's pause or stop asked to cancel while it still went: the owner's decision stays against
	// that task, so if its cancel loses the race and it ends with an unknown outcome, it is released from the gate (moved to
	// AbandonedTaskID) even when the owner has turned the commission on again meanwhile. A new run replaces it.
	PendingReleaseTaskID string
	// RunsToday counts the runs of the UTC day RunsDay.
	RunsToday            int
	RunsDay              time.Time
	CreatedAt, UpdatedAt time.Time
}

// Interval is the time between runs.
func (c Commission) Interval() time.Duration { return time.Duration(c.IntervalMinutes) * time.Minute }

// Due reports whether the commission is active and its time has come.
func (c Commission) Due(now time.Time) bool {
	return c.State == CommissionActive && c.NextDueAt != nil && !c.NextDueAt.After(now)
}

// UTCDay is the start of the UTC day of t, the bucket of the daily limit.
func UTCDay(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// Reasons a change of the commission is refused; the owner sees them next to the answer (message edits) or as the error (sheet).
const (
	CommissionRefusedUnavailable = "commission_unavailable"
	CommissionRefusedNone        = "commission_not_found"
	CommissionRefusedInvalid     = "commission_invalid"
	CommissionRefusedSource      = "source_not_owner_message"
	CommissionRefusedTextEmpty   = "text_empty"
	CommissionRefusedTextLong    = "text_too_long"
	CommissionRefusedTextInvalid = "text_invalid"
	CommissionRefusedInterval    = "interval_out_of_range"
	CommissionRefusedNoChange    = "nothing_to_change"
	// CommissionRefusedScheduleNotGranted means the owner did not enable self-scheduling for the turn.
	CommissionRefusedScheduleNotGranted = "commission_schedule_not_granted"
	// CommissionRefusedSchedulePending means a self-scheduled turn already occupies the plan.
	CommissionRefusedSchedulePending = "commission_schedule_pending"
	// CommissionRefusedScheduleTime means the requested time is past or earlier than the owner's interval permits.
	CommissionRefusedScheduleTime = "commission_schedule_time_invalid"
	// CommissionRefusedScheduleLimit reports that the owner has reached the separate one-shot admission limit.
	CommissionRefusedScheduleLimit = "commission_schedule_limit"
	// CommissionRefusedNotInTurn: the turn was frozen without a commission, so it has none to change.
	CommissionRefusedNotInTurn = "commission_not_in_turn"
	// CommissionRefusedStale: the commission changed after the turn was frozen.
	CommissionRefusedStale = "commission_stale"
)

// CleanCommissionText trims the instruction and reports the refusal reason, "" when it is acceptable: one to
// [MaxCommissionTextBytes] bytes of valid UTF-8; line breaks and tabs are allowed, other control characters are not.
func CleanCommissionText(s string) (clean, reason string) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", CommissionRefusedTextEmpty
	case !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r' }):
		return "", CommissionRefusedTextInvalid
	case len(s) > MaxCommissionTextBytes:
		return "", CommissionRefusedTextLong
	}
	return s, ""
}

// CommissionIntervalOK reports whether an interval is within the bounds.
func CommissionIntervalOK(minutes int) bool {
	return minutes >= MinCommissionIntervalMinutes && minutes <= MaxCommissionIntervalMinutes
}

// CommissionRunsOK reports whether a daily limit is within the bounds.
func CommissionRunsOK(runs int) bool { return runs >= 1 && runs <= MaxCommissionRunsPerDay }

// CommissionResultChange carries either a legacy text or interval edit, or an opt-in one-shot deadline.
// An agent result cannot change the commission's owner, run limit or recipients.
type CommissionResultChange struct {
	Text            *string `json:"text"`
	IntervalMinutes *int64  `json:"intervalMinutes"`
	RunOnceAt       *string `json:"runOnceAt"`
	EventKey        *string `json:"eventKey"`
}

// CommissionChange is the outcome of the change a result carried, shown with the answer.
type CommissionChange struct {
	Applied         bool       `json:"applied"`
	Text            string     `json:"text,omitempty"`
	IntervalMinutes int        `json:"intervalMinutes,omitempty"`
	RunOnceAt       *time.Time `json:"runOnceAt,omitempty"`
	EventKey        string     `json:"eventKey,omitempty"`
	Reason          string     `json:"reason,omitempty"`
}

// ApplyResultChange plans the change of a result on c: the new commission and the outcome. A refused change leaves c as it was.
// An interval change of an active commission with a last run moves the next run to that run plus the new interval.
func (c Commission) ApplyResultChange(in CommissionResultChange, now time.Time) (Commission, CommissionChange) {
	if in.Text == nil && in.IntervalMinutes == nil {
		return c, CommissionChange{Reason: CommissionRefusedNoChange}
	}
	out, note := c, CommissionChange{}
	if in.Text != nil {
		text, reason := CleanCommissionText(*in.Text)
		if reason != "" {
			return c, CommissionChange{Reason: reason}
		}
		out.Text, note.Text = text, text
	}
	if in.IntervalMinutes != nil {
		if c.RunOnceAt != nil {
			return c, CommissionChange{Reason: CommissionRefusedUnavailable}
		}
		if *in.IntervalMinutes < MinCommissionIntervalMinutes || *in.IntervalMinutes > MaxCommissionIntervalMinutes {
			return c, CommissionChange{Reason: CommissionRefusedInterval}
		}
		out.IntervalMinutes, note.IntervalMinutes = int(*in.IntervalMinutes), int(*in.IntervalMinutes)
		out = out.reschedule()
	}
	out.Version++
	out.UpdatedAt = now
	note.Applied = true
	return out, note
}

// ScheduleNext accepts one future deadline for an active agent-scheduled commission.
// Spacing and the daily limit remain under the owner's control.
func (c Commission) ScheduleNext(deadline, now time.Time) (Commission, CommissionChange) {
	deadline = deadline.UTC()
	switch {
	case !c.AgentMaySchedule || c.State != CommissionActive:
		return c, CommissionChange{Reason: CommissionRefusedScheduleNotGranted}
	case c.RunOnceAt != nil || c.NextDueAt != nil || c.EventArmed:
		return c, CommissionChange{Reason: CommissionRefusedSchedulePending}
	// The UTC timestamp is stored in the task's JSON receipt as RFC3339.
	case deadline.Year() < 0 || deadline.Year() > 9999 || !deadline.After(now) ||
		(c.LastRunAt != nil && deadline.Before(c.LastRunAt.Add(c.Interval()))):
		return c, CommissionChange{Reason: CommissionRefusedScheduleTime}
	}
	c.RunOnceAt, c.NextDueAt = &deadline, &deadline
	c.Version++
	c.UpdatedAt = now
	return c, CommissionChange{Applied: true, RunOnceAt: &deadline}
}

// ActivationDue is when a commission that is turned on is due: at once, but never sooner than one interval after its last run, so
// pausing and turning it on again does not shorten the interval (D-158 item 4).
func (c Commission) ActivationDue(now time.Time) time.Time {
	if c.RunOnceAt != nil {
		if c.RunOnceAt.After(now) {
			return *c.RunOnceAt
		}
		return now
	}
	if c.LastRunAt == nil {
		return now
	}
	if due := c.LastRunAt.Add(c.Interval()); due.After(now) {
		return due
	}
	return now
}

// OneShotStarted reports whether this deadline already produced its run.
func (c Commission) OneShotStarted() bool {
	return c.RunOnceAt != nil && c.LastRunAt != nil && !c.LastRunAt.Before(*c.RunOnceAt)
}

// reschedule recomputes the next run after the interval changed: from the last run when there is one, else unchanged.
func (c Commission) reschedule() Commission {
	if c.RunOnceAt == nil && c.State == CommissionActive && c.LastRunAt != nil {
		due := c.LastRunAt.Add(c.Interval())
		c.NextDueAt = &due
	}
	return c
}

// Reschedule is [Commission.reschedule] for the owner's sheet.
func (c Commission) Reschedule() Commission { return c.reschedule() }
