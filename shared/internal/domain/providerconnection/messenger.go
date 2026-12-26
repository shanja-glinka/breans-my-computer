package providerconnection

import (
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// MessengerOriginPassport is Messenger's immutable, non-body origin decision.
// Only the authenticated Messenger boundary may submit it to Core. Core never
// interprets it as proof of current conversation ACL; Messenger checks that ACL
// under its conversation lock before calling Core's dedicated dispatch check.
type MessengerOriginPassport struct {
	TaskID, ConversationID, RequesterID, PayerID, AgentID string
	BehaviorVersion                                       int64
	Executor, Model, Effort                               string
	SourceMessageID                                       string
	SourceDigest                                          string
	SourceRevision, CutoffPosition, PolicyEpoch           int64
	Context                                               contextstate.Metadata
	PayloadDigest                                         string
	Deadline                                              time.Time
	DurationMS                                            int64
	// OwnerComputerOnly requires the run on the owner's computer and nowhere else (D-158 item 6, a scheduled commission run): the
	// route choice is the computer whatever the conversation's other choices are, so no platform or other connection is authorized,
	// and a computer that cannot take it ends the task without sending.
	// The key is absent for every other task, so the digest of an ordinary passport stays what it was before the field existed.
	OwnerComputerOnly bool `json:",omitempty"`
	// ComputerJob authorizes the longer CLI bound of a leg pinned to the owner's computer.
	ComputerJob bool `json:",omitempty"`
	// SystemOnly forces one reply on the platform.
	SystemOnly bool `json:",omitempty"`
	// PersonalChat applies the owner's personal conversation preference.
	PersonalChat bool `json:",omitempty"`
	// GroupChat applies the owner's group placement and funding rules.
	GroupChat bool `json:",omitempty"`
	// PlatformSchedule freezes the independent platform budget grant of an authorized commission.
	PlatformSchedule *PlatformSchedule `json:",omitempty"`
	// PersonalHostID and PersonalWorkerGeneration freeze a computer already authorized by Messenger for an Assignment input or its helper.
	PersonalHostID           string `json:",omitempty"`
	PersonalWorkerGeneration int64  `json:",omitempty"`
}

// PlatformSchedule identifies the exact owner-enabled commission revision.
type PlatformSchedule struct {
	CommissionID string
	GrantVersion int64
}

// Validate checks the marker shape; the authenticated origin still proves its current authority.
func (s PlatformSchedule) Validate() error {
	id, err := uuid.Parse(s.CommissionID)
	if err != nil || id == uuid.Nil || id.String() != s.CommissionID || s.GrantVersion < 1 {
		return ErrInvalid
	}
	return nil
}

// Validate checks a complete reconstruct-only task passport without accepting
// a native session, caller-supplied credential or a body in the Core boundary.
func (p MessengerOriginPassport) Validate() error {
	if p.TaskID == "" || p.ConversationID == "" || p.RequesterID == "" || p.PayerID == "" || p.AgentID == "" ||
		p.BehaviorVersion < 1 || p.BehaviorVersion > math.MaxInt32 || p.Executor == "" || p.Model == "" || p.SourceMessageID == "" || p.SourceRevision < 1 ||
		p.SourceDigest == "" || p.CutoffPosition < 1 || p.PolicyEpoch < 1 || p.Context.Mode != "reconstruct" || p.Context.RevisionID == "" ||
		p.Context.ManifestDigest == "" || p.Context.VisibilityEpoch != p.PolicyEpoch || p.Context.InputBytes <= 0 ||
		p.PayloadDigest == "" || p.Deadline.IsZero() || p.DurationMS <= 0 ||
		(p.Context.TokenEstimate != nil && *p.Context.TokenEstimate <= 0) ||
		(p.ComputerJob && !p.onPinnedOwnerComputer()) ||
		((p.SystemOnly || p.PersonalChat) && p.RequesterID != p.PayerID) ||
		(p.GroupChat && (p.PersonalChat || p.SystemOnly)) ||
		(p.SystemOnly && (p.OwnerComputerOnly || p.PersonalHostID != "" || p.PlatformSchedule != nil)) ||
		(p.PersonalHostID == "") != (p.PersonalWorkerGeneration == 0) ||
		(p.PersonalHostID != "" && (len(p.PersonalHostID) > 128 || strings.Trim(p.PersonalHostID, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" ||
			p.PersonalWorkerGeneration < 1 || p.RequesterID != p.PayerID || p.PlatformSchedule != nil)) ||
		(p.PlatformSchedule != nil && (p.OwnerComputerOnly || p.RequesterID != p.PayerID || p.PlatformSchedule.Validate() != nil)) {
		return ErrInvalid
	}
	return nil
}

// ExecutionBounds applies the duration bound of a pinned computer job to the selected plan.
func (p MessengerOriginPassport) ExecutionBounds(bounds Bounds) Bounds {
	if p.ComputerJob && p.onPinnedOwnerComputer() {
		bounds.DurationMS = orchv1.ComputerJobLegMax.Milliseconds()
	}
	return bounds
}

func (p MessengerOriginPassport) onPinnedOwnerComputer() bool {
	return p.OwnerComputerOnly && p.PersonalHostID != "" && p.PersonalWorkerGeneration > 0 &&
		p.RequesterID == p.PayerID && p.PlatformSchedule == nil
}

// MatchesPersonalComputer verifies the authority's computer when the passport freezes one.
func (p MessengerOriginPassport) MatchesPersonalComputer(a RouteRequest) bool {
	return p.PersonalHostID == "" || a.PersonalHostID == p.PersonalHostID && a.PersonalWorkerGeneration == p.PersonalWorkerGeneration
}
