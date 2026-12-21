package conversation

import (
	"regexp"
	"time"
)

var commissionEventKey = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

// ValidCommissionEventKey reports a known format for a stable, named event.
func ValidCommissionEventKey(key string) bool { return commissionEventKey.MatchString(key) }

// CommissionEventReceipt acknowledges the exact owner signal that moved one armed event to the run queue.
type CommissionEventReceipt struct {
	ConversationID, OwnerID, RequestID, EventKey string
	NativeArmID                                  string
	ExpectedVersion, ScheduledVersion            int64
	DueAt                                        time.Time
}

// ArmEvent occupies one future slot without a deadline until the owner signals the allowed key.
func (c Commission) ArmEvent(eventKey string, now time.Time) (Commission, CommissionChange) {
	switch {
	case !c.AgentMaySchedule || c.State != CommissionActive || c.EventKey == "" || c.EventKey != eventKey:
		return c, CommissionChange{Reason: CommissionRefusedScheduleNotGranted}
	case c.RunOnceAt != nil || c.NextDueAt != nil || c.EventArmed:
		return c, CommissionChange{Reason: CommissionRefusedSchedulePending}
	}
	c.EventArmed = true
	c.Version++
	c.UpdatedAt = now
	return c, CommissionChange{Applied: true, EventKey: eventKey}
}

// ClearPendingEvent removes event authority from a slot being stopped or consumed.
func (c *Commission) ClearPendingEvent() {
	c.EventArmed, c.EventReceiptID = false, ""
	c.EventSourceMessageID, c.EventSourceRevision = "", 0
}
