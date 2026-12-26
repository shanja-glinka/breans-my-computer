package workbridgev1

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire"

// The audience of the exchange between works (IMPL-072 A8, D-148 item 9, the owner's decision of 16.11): an exchange passes only between personal
// works of one owner, whose conversations have no person but the owner (agents are allowed). The computer asks Core before it delivers an exchange,
// and after it registers a work; Core asks Messenger for the members of the conversation of each work now and answers for each work. Only the answer
// of Core turns the exchange of a work on, and its refusal turns it off.
const (
	// HostExchangeAudiencePathFormat is the path the host signs for the question; its verb is the host id.
	HostExchangeAudiencePathFormat = wire.MachinePathPrefix + "hosts/%s/work:exchange-audience"
	// ExchangeAudiencePath is the path Orchestrator forwards the question to Core on.
	ExchangeAudiencePath = wire.MachinePathPrefix + "work:exchange-audience"
	// MaxExchangeAudienceWorks bounds the works of one question: the two works of one exchange.
	MaxExchangeAudienceWorks = 2
)

// Outcomes of the audience of one work.
const (
	// ExchangeAudienceAllowed: the work is the owner's, bound to the computer that asks, and its conversation has no person but the owner now.
	ExchangeAudienceAllowed = "allowed"
	// ExchangeAudienceNotPersonal: the conversation of the work has another person now (a group work, or one a person joined).
	ExchangeAudienceNotPersonal = "work_not_personal"
	// ExchangeAudienceUnconfirmed: Core cannot confirm the audience: the work is not the owner's, is bound to another computer, has no conversation
	// Core knows, or Messenger did not answer. The computer treats it as a refusal.
	ExchangeAudienceUnconfirmed = "access_unconfirmed"
)

// TrialRef binds the decision requested by the computer to the exact trial creation.
type TrialRef struct {
	Draft   string `json:"draft"`
	Source  string `json:"source"`
	Attempt int32  `json:"attempt"`
}

const (
	// TrialKept permits a separate owner command to transfer the result.
	TrialKept = "kept"
	// TrialRetired releases a removed team's copy or a superseded attempt without transferring it.
	TrialRetired = "retired"
)

// ExchangeAudienceBody names the works whose audience the computer asks for: one or two distinct ids of works of the signing host's owner.
type ExchangeAudienceBody struct {
	Trial   *TrialRef `json:"trial,omitempty"`
	WorkIDs []string  `json:"workIds"`
}

// HostExchangeAudienceRequest is the host request of HostExchangeAudiencePathFormat.
type HostExchangeAudienceRequest struct {
	wire.Header
	ExchangeAudienceBody
}

// ExchangeAudienceRequest is the forwarded request of ExchangeAudiencePath.
type ExchangeAudienceRequest struct {
	wire.Header
	Authority Authority            `json:"authority"`
	Body      ExchangeAudienceBody `json:"body"`
}

// ExchangeAudience is the answer of Core for one work: its outcome and, for an allowed one, the version of the conversation whose members Messenger
// read (it grows with every change of the conversation, its members included), so a later answer can be told from an earlier one.
type ExchangeAudience struct {
	TrialDecision        string `json:"trialDecision,omitempty"`
	WorkID               string `json:"workId"`
	Outcome              string `json:"outcome"`
	Version              int64  `json:"version,omitempty"`
	PersonalConversation bool   `json:"personalConversation,omitempty"`
}

// ExchangeAudienceResponse answers every work of the question, in its order.
type ExchangeAudienceResponse struct {
	wire.Header
	Works []ExchangeAudience `json:"works"`
}

// ValidExchangeAudienceBody reports whether the body names one or two distinct non-empty work ids within MaxIDBytes.
func ValidExchangeAudienceBody(b ExchangeAudienceBody) bool {
	if len(b.WorkIDs) == 0 || len(b.WorkIDs) > MaxExchangeAudienceWorks {
		return false
	}
	if ref := b.Trial; ref != nil && (len(b.WorkIDs) != 1 || ref.Attempt < 1 || !ValidNoteWorkID(ref.Draft) || !ValidNoteWorkID(ref.Source)) {
		return false
	}
	for i, id := range b.WorkIDs {
		if id == "" || len(id) > MaxIDBytes || (i == 1 && id == b.WorkIDs[0]) {
			return false
		}
	}
	return true
}
