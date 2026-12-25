package plannerv1

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// PageKey returns the canonical keyset cursor for an intent in the selected listing.
func PageKey(in Intent, handoff bool) string {
	if handoff {
		return in.Kind + "/" + in.PlanID
	}
	return in.PlanID
}

// MarshalJSON keeps empty pages encoded as an array, even when Items is nil.
func (r ListSchedulesResponse) MarshalJSON() ([]byte, error) {
	type response ListSchedulesResponse
	if r.Items == nil {
		r.Items = []Intent{}
	}
	return json.Marshal(response(r))
}

// Validate checks the page metadata, bounds and ordering and canonicalizes its intent times.
func (r ListSchedulesResponse) Validate(req ListSchedulesRequest) error {
	if err := wire.CheckVersion(r.V); err != nil {
		return err
	}
	if err := req.Validate(); err != nil {
		return err
	}
	if req.Limit < 1 || req.Limit > MaxPageSize || r.Items == nil || len(r.Items) > req.Limit || r.Epoch < 0 {
		return errors.New("invalid planner page bounds")
	}
	switch r.Mode {
	case ModePlanner:
		initial := req.Handoff && req.Epoch == 0 && req.After == ""
		if r.Epoch == 0 || r.LeaseUntil.IsZero() || (initial && !ValidID(r.LeaseToken, MaxIDBytes)) || (!initial && r.LeaseToken != "") {
			return errors.New("invalid planner page lease")
		}
	default:
		return errors.New("unknown planner mode")
	}
	last := req.After
	for i := range r.Items {
		in := &r.Items[i]
		if !req.Handoff && in.Kind != req.Kind {
			return errors.New("planner page contains another kind")
		}
		if err := in.Validate(); err != nil {
			return fmt.Errorf("invalid planner page intent: %w", err)
		}
		key := PageKey(*in, req.Handoff)
		if key <= last {
			return errors.New("planner page did not advance")
		}
		last = key
	}
	if r.Next != "" && (len(r.Items) != req.Limit || r.Next != last) {
		return errors.New("invalid next planner page cursor")
	}
	return nil
}

// Validate canonicalizes schedule times and checks identity, scope shape and kind-specific fields.
func (in *Intent) Validate() error {
	in.DueAt = canonicalTime(in.DueAt)
	in.EligibleAt = canonicalTime(in.EligibleAt)
	in.ExpiresAt = canonicalTime(in.ExpiresAt)
	in.AnchorAt = canonicalTime(in.AnchorAt)
	in.LastSlotAt = canonicalTime(in.LastSlotAt)
	keys, err := DecodePlanID(in.Kind, in.PlanID)
	if err != nil {
		return err
	}
	if in.Revision < 1 || !ValidID(in.ConversationID, MaxIDBytes) || !ValidID(in.OwnerID, MaxIDBytes) || !ValidID(in.AgentID, MaxIDBytes) {
		return errors.New("invalid schedule revision or scope")
	}
	if len(keys) == 2 && (keys[0] != in.ConversationID || keys[1] != in.AgentID) {
		return errors.New("schedule plan ID and scope disagree")
	}
	if !validTraceparent(in.Traceparent) {
		return errors.New("invalid schedule traceparent")
	}
	if in.Kind == KindInitiative {
		return in.validateInitiative()
	}
	if !ValidID(in.SlotID, MaxSlotIDBytes) || in.DueAt.IsZero() {
		return errors.New("schedule has no slot or nominal due time")
	}
	if (in.Kind == KindOwnerMessagePlan || !in.ExpiresAt.IsZero()) && !in.ExpiresAt.After(in.DueAt) {
		return errors.New("schedule grace must follow its nominal due time")
	}
	if in.Kind == KindOwnerMessagePlan && !in.ExpiresAt.Equal(in.DueAt.Add(ExactGrace)) {
		return errors.New("exact schedule grace must be five minutes")
	}
	return nil
}

func (in Intent) validateInitiative() error {
	due, enabled := InitiativeDue(in)
	if !enabled {
		if in.SlotID != "" || !in.DueAt.IsZero() {
			return errors.New("disabled initiative carries a slot")
		}
		return nil
	}
	_, slot, ok := InitiativeSlot(in)
	if !ok || in.FeedbackRevision < 0 || in.BackoffStep < 0 || in.BackoffStep > 2 ||
		(in.SlotID != "" && in.SlotID != slot) || (!in.DueAt.IsZero() && !in.DueAt.Equal(due)) ||
		(!in.ExpiresAt.IsZero() && !in.ExpiresAt.After(due)) {
		return errors.New("invalid initiative schedule")
	}
	return nil
}

func validTraceparent(s string) bool {
	if s == "" {
		return true
	}
	if len(s) != MaxTraceparentBytes || s[:3] != "00-" || s[35] != '-' || s[52] != '-' {
		return false
	}
	if s[3:35] == "00000000000000000000000000000000" || s[36:52] == "0000000000000000" {
		return false
	}
	return lowerHex(s[3:35]) && lowerHex(s[36:52]) && lowerHex(s[53:55])
}

func lowerHex(s string) bool {
	for i := range len(s) {
		b := s[i]
		switch {
		case b >= '0' && b <= '9', b >= 'a' && b <= 'f':
		default:
			return false
		}
	}
	return true
}

// ValidateFor checks the outcome of a wake of kind: only a reminder publishes its own message, so for any other kind delivered is
// an unknown outcome.
func (r WakeResponse) ValidateFor(kind string) error {
	if r.Status == StatusDelivered && kind != KindReminder {
		return errors.New("unknown planner wake outcome")
	}
	return r.Validate()
}

// Validate checks the outcome fields before Planner settles the wake.
func (r WakeResponse) Validate() error {
	if err := wire.CheckVersion(r.V); err != nil {
		return err
	}
	if r.Status != StatusAccepted && r.TaskID != "" ||
		r.Status != StatusDelivered && r.MessageID != "" ||
		r.Status != StatusRejected && r.Reason != "" ||
		r.Status != StatusRetryAt && !r.RetryAt.IsZero() ||
		r.Status != StatusObsolete && r.CurrentIntent != nil ||
		r.Replay && r.Status != StatusAccepted && r.Status != StatusQuiet && r.Status != StatusRejected && r.Status != StatusDelivered {
		return errors.New("unexpected fields for planner wake outcome")
	}
	switch r.Status {
	case StatusAccepted:
		if !ValidID(r.TaskID, MaxIDBytes) {
			return errors.New("accepted wake has no valid task ID")
		}
	case StatusDelivered:
		if !ValidID(r.MessageID, MaxIDBytes) {
			return errors.New("delivered wake has no valid message ID")
		}
	case StatusRejected:
		if !validReason(r.Reason) {
			return errors.New("rejected wake has no valid reason")
		}
	case StatusRetryAt:
		if r.RetryAt.IsZero() {
			return errors.New("retry wake has no retry time")
		}
	case StatusObsolete:
		if r.CurrentIntent != nil {
			return r.CurrentIntent.Validate()
		}
	case StatusQuiet, StatusInactiveEpoch, StatusReceiptMissing:
	default:
		return errors.New("unknown planner wake outcome")
	}
	return nil
}

func validReason(reason string) bool {
	if reason == "" || len(reason) > MaxReasonBytes || reason[0] < 'a' || reason[0] > 'z' {
		return false
	}
	for i := range len(reason) {
		c := reason[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_':
		default:
			return false
		}
	}
	return true
}

// Validate checks the request shape before Messenger reads a stable schedule page.
func (r ListSchedulesRequest) Validate() error {
	if err := wire.CheckVersion(r.V); err != nil {
		return err
	}
	if r.Limit < 1 || r.Limit > MaxPageSize || r.Epoch < 0 {
		return errors.New("invalid planner list bounds")
	}
	if r.Handoff {
		if r.Kind != "" || r.Epoch == 0 && r.After != "" {
			return errors.New("invalid handoff request")
		}
		if r.After != "" {
			kind, id, _ := strings.Cut(r.After, "/")
			_, err := DecodePlanID(kind, id)
			return err
		}
		return nil
	}
	if !KnownKind(r.Kind) {
		return errors.New("unknown schedule listing kind")
	}
	if r.After != "" {
		_, err := DecodePlanID(r.Kind, r.After)
		return err
	}
	return nil
}

// Validate canonicalizes DueAt and checks the wake identity before the receipt lookup.
func (r *WakeRequest) Validate() error {
	r.DueAt = canonicalTime(r.DueAt)
	if err := wire.CheckVersion(r.V); err != nil {
		return err
	}
	if _, err := DecodePlanID(r.Kind, r.PlanID); err != nil {
		return err
	}
	if r.Epoch < 1 || r.Revision < 1 || !ValidID(r.SlotID, MaxSlotIDBytes) || r.DueAt.IsZero() || !validTraceparent(r.Traceparent) {
		return errors.New("invalid planner wake")
	}
	return nil
}

// Validate checks renewal fields and the request deadline. Messenger calls it with database time under its fence.
func (r OwnershipRenewRequest) Validate(now time.Time) error {
	if err := wire.CheckVersion(r.V); err != nil {
		return err
	}
	if r.Epoch < 1 || !ValidID(r.LeaseToken, MaxIDBytes) || !r.HandoffComplete || !r.HoldUntil.After(now) {
		return errors.New("invalid planner renewal")
	}
	return nil
}
