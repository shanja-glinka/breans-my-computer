package conversation

import (
	"strconv"
	"time"
)

// NativeScheduleMode selects the trigger of the native agent's commission.
type NativeScheduleMode string

// These modes select a single time, an interval, or an owner signal.
const (
	NativeScheduleOnce   NativeScheduleMode = "once"
	NativeScheduleRepeat NativeScheduleMode = "repeat"
	NativeScheduleEvent  NativeScheduleMode = "event"
)

// NativePlanRead authorizes a fresh read of a single signed commission slot.
type NativePlanRead struct {
	GrantID    string
	ValidUntil int64
	Signature  []byte
}

// SigningBytes binds the exact receiving grant and proof expiry.
func (r NativePlanRead) SigningBytes() []byte {
	return []byte("breans:conversation-agent-plan-status:v1\n" + r.GrantID + "\n" + strconv.FormatInt(r.ValidUntil, 10) + "\n")
}

// NativePlanCommand changes a grant's exact commission version.
type NativePlanCommand struct {
	GrantID         string
	RequestID       string
	ExpectedVersion int64
	Action          string
	Mode            NativeScheduleMode
	SourceTaskID    string
	DueAt           time.Time
	IntervalMinutes int
	EventKey        string
	ValidUntil      int64
	Signature       []byte
}

// ReceiptBytes identifies the command independently of proof renewal.
func (r NativePlanCommand) ReceiptBytes() []byte {
	var due int64
	if !r.DueAt.IsZero() {
		due = r.DueAt.UnixMicro()
	}
	return []byte("breans:conversation-agent-plan-control:v1\n" + r.GrantID + "\n" + r.RequestID + "\n" +
		strconv.FormatInt(r.ExpectedVersion, 10) + "\n" + r.Action + "\n" + string(r.Mode) + "\n" + r.SourceTaskID + "\n" +
		strconv.FormatInt(due, 10) + "\n" + strconv.Itoa(r.IntervalMinutes) + "\n" + r.EventKey + "\n")
}

// SigningBytes binds the command to a short-lived proof.
func (r NativePlanCommand) SigningBytes() []byte {
	return append(r.ReceiptBytes(), []byte(strconv.FormatInt(r.ValidUntil, 10)+"\n")...)
}

// NativePlanState is the versioned state visible to a commission's exact grant.
type NativePlanState struct {
	PlanID             string
	Version            int64
	OwnerState         CommissionState
	Paused             bool
	Mode               NativeScheduleMode
	NextDueAt          *time.Time
	IntervalMinutes    int
	MinIntervalMinutes int
	MaxRunsPerDay      int
	RepeatAllowed      bool
	EventKey           string
	ArmID              string
}

// NativePlanControlReceipt returns the state that this exact command produced.
type NativePlanControlReceipt struct {
	GrantID   string
	RequestID string
	Digest    []byte
	Plan      NativePlanState
	Replayed  bool
}
