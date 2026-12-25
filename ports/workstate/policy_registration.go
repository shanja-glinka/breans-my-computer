package workstate

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ServicePolicyChange is an explicit owner request for a new immutable service-policy registration.
type ServicePolicyChange struct {
	PreviousRevision       string `json:"previousRevision"`
	PreviousPolicyDigest   string `json:"previousPolicyDigest"`
	CooperatorTurnsPerHour int    `json:"cooperatorTurnsPerHour"`
	// The other limits of the service policy (IMPL-069): zero leaves the value the previous policy holds. They are
	// omitted when zero, so a request stored before they existed keeps its encoding and its comparison.
	AmbientTurnsPerHour int   `json:"ambientTurnsPerHour,omitempty"`
	InboxTurnsPerHour   int   `json:"inboxTurnsPerHour,omitempty"`
	NoProgressTurns     int   `json:"noProgressTurns,omitempty"`
	ContinuesPerItem    int   `json:"continuesPerItem,omitempty"`
	AnswerWindowMs      int64 `json:"answerWindowMs,omitempty"`
	ProviderDeferralMs  int64 `json:"providerDeferralMs,omitempty"`
	ReconsiderMinMs     int64 `json:"reconsiderMinMs,omitempty"`
	ReconsiderMaxMs     int64 `json:"reconsiderMaxMs,omitempty"`
	// TurnTimeoutMs is the deadline of one turn of the work, ms (IMPL-071): positive sets it, zero leaves the value the previous
	// policy holds. ResetTurnTimeout takes the set value away, so the work uses Core's configured deadline again; it is never
	// named together with a positive TurnTimeoutMs. Both are omitted when empty, so a request stored before they existed keeps
	// its encoding and its comparison.
	TurnTimeoutMs    int64 `json:"turnTimeoutMs,omitempty"`
	ResetTurnTimeout bool  `json:"resetTurnTimeout,omitempty"`
	// SessionBudgetTokens and SessionPressurePercent are the budget of the session of a task, in tokens, and the share of it, in percent, at which
	// the cooperator is told (IMPL-072, D-148): positive sets the value, zero leaves the value the previous policy holds. Their bounds are the
	// domain's (work.CheckSessionLimits). Both are omitted when zero, so a request stored before they existed keeps its encoding and its comparison.
	SessionBudgetTokens    int64 `json:"sessionBudgetTokens,omitempty"`
	SessionPressurePercent int   `json:"sessionPressurePercent,omitempty"`
	// SessionParticipants are the settings of the session of a task for single participants (IMPL-072, D-148): a list that is not empty
	// replaces the one the previous policy holds, ResetSessionParticipants takes it away, neither leaves it. The entry is the wire's, so the
	// change converts to and from workbridgev1.ServicePolicyChange as it is; both are omitted when empty.
	SessionParticipants      []workbridgev1.SessionSetting `json:"sessionParticipants,omitempty"`
	ResetSessionParticipants bool                          `json:"resetSessionParticipants,omitempty"`
}

// Negative reports a requested limit below zero; zero keeps the previous value.
func (c ServicePolicyChange) Negative() bool {
	return c.CooperatorTurnsPerHour < 0 || c.AmbientTurnsPerHour < 0 || c.InboxTurnsPerHour < 0 || c.NoProgressTurns < 0 ||
		c.ContinuesPerItem < 0 || c.AnswerWindowMs < 0 || c.ProviderDeferralMs < 0 || c.ReconsiderMinMs < 0 || c.ReconsiderMaxMs < 0 ||
		c.TurnTimeoutMs < 0 || c.SessionBudgetTokens < 0 || c.SessionPressurePercent < 0
}

// Equal reports whether two policy changes ask for the same, the settings of the participants in order included; a change holds a list, so
// it is not comparable with ==.
func (c ServicePolicyChange) Equal(o ServicePolicyChange) bool {
	return workbridgev1.ServicePolicyChange(c).Equal(workbridgev1.ServicePolicyChange(o))
}

// SessionSettings returns the settings of the session of single participants the wire carries as the work core holds them (IMPL-072,
// D-148); nil for none.
func SessionSettings(list []workbridgev1.SessionSetting) []work.SessionSetting {
	if len(list) == 0 {
		return nil
	}
	out := make([]work.SessionSetting, 0, len(list))
	for _, s := range list {
		out = append(out, work.SessionSetting(s))
	}
	return out
}

// Apply returns l with the limits the change names: the cooperator cap always, every other limit when it is positive. The
// turn timeout is Core's to enforce and is no limit of the work core, so it is not applied here.
func (c ServicePolicyChange) Apply(l work.Limits) work.Limits {
	l.CooperatorTurnsPerHour = c.CooperatorTurnsPerHour
	if c.AmbientTurnsPerHour > 0 {
		l.AmbientTurnsPerHour = c.AmbientTurnsPerHour
	}
	if c.InboxTurnsPerHour > 0 {
		l.InboxTurnsPerHour = c.InboxTurnsPerHour
	}
	if c.NoProgressTurns > 0 {
		l.NoProgressTurns = c.NoProgressTurns
	}
	if c.ContinuesPerItem > 0 {
		l.ContinuesPerItem = c.ContinuesPerItem
	}
	if c.AnswerWindowMs > 0 {
		l.AnswerWindowMs = c.AnswerWindowMs
	}
	if c.ProviderDeferralMs > 0 {
		l.ProviderDeferralMs = c.ProviderDeferralMs
	}
	if c.ReconsiderMinMs > 0 {
		l.ReconsiderMinMs = c.ReconsiderMinMs
	}
	if c.ReconsiderMaxMs > 0 {
		l.ReconsiderMaxMs = c.ReconsiderMaxMs
	}
	if c.SessionBudgetTokens > 0 {
		l.SessionBudgetTokens = c.SessionBudgetTokens
	}
	if c.SessionPressurePercent > 0 {
		l.SessionPressurePercent = c.SessionPressurePercent
	}
	switch {
	case c.ResetSessionParticipants:
		l.SessionParticipants = nil
	case len(c.SessionParticipants) > 0:
		l.SessionParticipants = SessionSettings(c.SessionParticipants)
	}
	return l
}

// ServicePolicyAck confirms the policy Core stored for one configuration revision.
type ServicePolicyAck struct {
	ServicePolicyChange
	PolicyDigest string `json:"policyDigest"`
}

// ServicePolicyRegistration is the latest durable local request for one policy revision.
type ServicePolicyRegistration struct {
	Revision    string
	Change      ServicePolicyChange
	Digest      string
	RefusalCode string
}

// PolicyRegistrationRefusedError is a final Core refusal of a policy-only registration.
type PolicyRegistrationRefusedError struct {
	Reason string
}

// Error describes the terminal refusal by its Core code.
func (e *PolicyRegistrationRefusedError) Error() string {
	return "work policy registration refused by Core: " + e.Reason
}

// PolicyRegistrationCommandStore commits a policy request with its normal command receipt and outbox row.
type PolicyRegistrationCommandStore interface {
	ApplyPolicyRegistration(ctx context.Context, workID, commandID, fingerprint, expectedCurrentRevision, revision string, change ServicePolicyChange, fn Transition) (Receipt, work.State, error)
}

// PolicyRegistrationLookup reads the local request metadata of one revision.
type PolicyRegistrationLookup interface {
	PolicyRegistration(ctx context.Context, workID, revision string) (ServicePolicyRegistration, bool, error)
}

// PolicyRegistrationLatestLookup reads the most recent policy-only request, even after an assembly revision advances.
type PolicyRegistrationLatestLookup interface {
	LatestPolicyRegistration(ctx context.Context, workID string) (ServicePolicyRegistration, bool, error)
}

// PolicyRegistrationHistoryLookup reads terminal policy outcomes after later requests replace the current metadata.
type PolicyRegistrationHistoryLookup interface {
	PolicyRegistrationHistory(ctx context.Context, workID string) ([]ServicePolicyRegistration, error)
}

// WorkConfigRevisionHistory reads the persisted configuration revisions of one local Work in journal order.
type WorkConfigRevisionHistory interface {
	WorkConfigRevisions(ctx context.Context, workID string) ([]string, error)
}

// WorkRegistrationReplayReader reads a command receipt and persisted configuration limits used to reconstruct its
// full legacy registration fingerprint. An absent receipt has an empty fingerprint.
type WorkRegistrationReplayReader interface {
	RegistrationReplayLimits(ctx context.Context, workID, commandID string) (Receipt, []work.Limits, error)
}

// PolicyRevisionHistoryReader is the transaction-scoped history needed to reject activation of an assembly revision
// that predates the latest confirmed service-policy change.
type PolicyRevisionHistoryReader interface {
	PolicyRegistrationHistoryLookup
	WorkConfigRevisionHistory
}

// WorkRegistrationGuard runs inside the registration transaction with its policy history and pending-registration state.
type WorkRegistrationGuard func(ctx context.Context, history PolicyRevisionHistoryReader, registerQueued bool) error

// PolicyRegistrationRefuser durably records a final Core refusal before its outbox command is acknowledged.
type PolicyRegistrationRefuser interface {
	RefusePolicyRegistration(ctx context.Context, workID, revision, code string) error
}

// PolicyRegistrationScheduler reports whether the current policy request remains unresolved.
type PolicyRegistrationScheduler interface {
	PolicyRegistrationPending(ctx context.Context, workID, revision string) (bool, error)
}
