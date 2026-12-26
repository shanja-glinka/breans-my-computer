// Package quota defines fixed-point weighted token budgets and UTC accounting periods.
package quota

import (
	"errors"
	"time"
)

// Scale is the number of microcredits in one displayed credit.
const Scale int64 = 1000000

// Accounting errors distinguish policy rejection from dependency failures.
var (
	ErrDayLimit      = errors.New("day_limit")
	ErrWeekLimit     = errors.New("week_limit")
	ErrDisabled      = errors.New("agents_disabled")
	ErrNotConfigured = errors.New("not_configured")
	ErrUnavailable   = errors.New("accounting_unavailable")
	ErrConflict      = errors.New("quota version conflict")
	ErrInvalid       = errors.New("invalid quota policy")
)

// Config contains explicit deployment policy; nil limits mean unconfigured.
type Config struct {
	DefaultDayLimit         *int64
	DefaultWeekLimit        *int64
	ReservationMicrocredits int64
}

// Policy is an administrator's versioned choice; edits never erase spending.
type Policy struct {
	UserID        string
	Mode          string
	DayLimit      *int64
	WeekLimit     *int64
	Version       int64
	PolicyVersion string
}

// Change replaces a policy using optimistic concurrency.
type Change struct {
	Mode      string
	DayLimit  *int64
	WeekLimit *int64
	Version   int64
}

// Window contains actual spending and outstanding reservations in microcredits.
type Window struct {
	Used     int64
	Reserved int64
	Limit    *int64
	ResetAt  time.Time
}

// Refuses reports whether a new hold of amount does not fit under the limit; a window without a limit refuses nothing.
func (w Window) Refuses(amount int64) bool {
	return w.Limit != nil && (amount > *w.Limit || w.Used > *w.Limit-amount || w.Reserved > *w.Limit-amount-w.Used)
}

// Snapshot is visible only to its owner and administrators.
type Snapshot struct {
	Policy    Policy
	Day       Window
	Week      Window
	CanManage bool
}

// Periods returns UTC midnight and Monday midnight and their next boundaries.
func Periods(now time.Time) (day, week, nextDay, nextWeek time.Time) {
	n := now.UTC()
	day = time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
	week = day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	return day, week, day.AddDate(0, 0, 1), week.AddDate(0, 0, 7)
}

// Effective applies deployment defaults without silently making them unlimited.
func Effective(p Policy, c Config) (Policy, error) {
	switch p.Mode {
	case "disabled":
		return p, ErrDisabled
	case "unlimited":
		p.DayLimit = nil
		p.WeekLimit = nil
		if c.ReservationMicrocredits <= 0 {
			return p, ErrNotConfigured
		}
		return p, nil
	case "default":
		p.DayLimit = c.DefaultDayLimit
		p.WeekLimit = c.DefaultWeekLimit
	case "custom":
	default:
		return p, ErrInvalid
	}
	if p.DayLimit == nil || p.WeekLimit == nil || *p.DayLimit < 0 || *p.WeekLimit < 0 || c.ReservationMicrocredits <= 0 {
		return p, ErrNotConfigured
	}
	return p, nil
}

// Validate checks a policy update without resetting prior consumption.
func Validate(c Change) error {
	if c.Version < 1 {
		return ErrInvalid
	}
	switch c.Mode {
	case "default", "disabled", "unlimited":
	case "custom":
		if c.DayLimit == nil || c.WeekLimit == nil || *c.DayLimit < 0 || *c.WeekLimit < 0 {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

// HumanReservation names the atomic initial attempts to release if input is not persisted.
type HumanReservation struct{ Keys []string }

// MemberUsage is what one person spent of a thread owner's budget in that
// thread, against the limits the owner gave them (D-103).
type MemberUsage struct {
	UserID string
	Day    Window
	Week   Window
}

// InitiatorWindows is one initiator's settled spend and outstanding reservations in a thread.
type InitiatorWindows struct {
	InitiatorID string
	DaySpent    int64
	DayReserved int64
	WeekSpent   int64
	WeekReserve int64
}

// InitiatorUsage contains spending plus outstanding reservations against a thread grant.
type InitiatorUsage struct {
	DayUsed  int64
	WeekUsed int64
}
