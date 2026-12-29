package loopv1

import (
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// CapabilityPath reads whether the current personal executor can accept Assignment input.
const CapabilityPath = wire.MachinePathPrefix + "loops:capability"

// CapabilityAssignment is the executor's ability to serve the frozen Assignment tool catalogue.
const CapabilityAssignment = "assistant_loop_f3_v1"

// CapabilityComputerJob is the executor's ability to run and resume long jobs on the owner's computer.
const CapabilityComputerJob = "assistant_computer_job_v1"

// CapabilityGroupThoughts allows the optional remember tool in a group text catalogue.
const CapabilityGroupThoughts = "group_thoughts_v1"

// CapabilityFeature reports whether a question about a host may name the feature. An unnamed one fails the whole question, and the assistant then
// behaves as if no computer had it.
func CapabilityFeature(feature string) bool {
	return slices.Contains([]string{"", Capability, CapabilityInitiativeReturn, CapabilityHands, CapabilityVariables, CapabilityComputerJob, CapabilityBreans, CapabilityTranscribe, CapabilityAudioInput, CapabilityGroupThoughts}, feature)
}

// OwnComputerFeature reports a feature only the owner's own computer has: a shared host never does, whatever it announces.
func OwnComputerFeature(feature string) bool {
	return feature == CapabilityHands || feature == CapabilityVariables || feature == CapabilityComputerJob
}

// ComputerJobHostConcurrency bounds concurrent server-assigned turns on a personal computer that supports jobs.
const ComputerJobHostConcurrency = 3

// CommandInputAssignment delivers an input admitted to the Assignment mode.
const CommandInputAssignment = "loop_input_f3_v1"

const (
	// KindChoice is the owner's accepted answer to an agent's question.
	KindChoice = "choice"
	// KindInitiative is an initiative slot with eligible evidence.
	KindInitiative = "initiative"
	// KindWatch is a run of an Assignment assignment, including retries for pending notices.
	KindWatch = "watch"
)

// ReasonHostCapability is the visible refusal for an input requiring Assignment.
const ReasonHostCapability = "host_capability"

// OutcomeRejected closes an accepted Assignment input that could not be queued, with no Chat continuation.
const OutcomeRejected = "rejected"

// CapabilityRequest identifies the pair and executor resolved by Messenger.
type CapabilityRequest struct {
	wire.Header
	// HostID restricts the answer to this personal computer of the owner.
	HostID         string `json:"hostId,omitempty"`
	ConversationID string `json:"conversationId"`
	AgentID        string `json:"agentId"`
	OwnerID        string `json:"ownerId"`
	Executor       string `json:"executor"`
	// Feature asks whether the named computer or the text route of this pair announces the capability.
	Feature string `json:"feature,omitempty"`
}

// CapabilityResponse reports the support and freshness of the current personal host.
type CapabilityResponse struct {
	wire.Header
	Supported        bool      `json:"supported"`
	HostID           string    `json:"hostId,omitempty"`
	WorkerGeneration int64     `json:"workerGeneration,omitempty"`
	Executor         string    `json:"executor"`
	ValidUntil       time.Time `json:"validUntil,omitzero"`
	Reason           string    `json:"reason,omitempty"`
	// Feature echoes the probed capability, so an earlier Orchestrator that ignores the question reads as unsupported.
	Feature string `json:"feature,omitempty"`
}

// AssignmentAdmission freezes the personal executor that accepted the Assignment mode.
// Its presence selects Assignment for the lifetime of the input, even after a flag rollback.
type AssignmentAdmission struct {
	HostID           string `json:"hostId"`
	WorkerGeneration int64  `json:"workerGeneration"`
	Executor         string `json:"executor"`
}

// ProposalScope describes the scope presented to the owner for approval.
type ProposalScope struct {
	SourceKind     string `json:"sourceKind"`
	SourceID       string `json:"sourceId"`
	ConditionKey   string `json:"conditionKey"`
	EveryMinutes   int    `json:"everyMinutes"`
	BasisMessageID string `json:"basisMessageId"`
	BasisRevision  int64  `json:"basisRevision"`
}

// ChoiceInput records the decision and the question separately from the accepted answer.
type ChoiceInput struct {
	DecisionID       string         `json:"decisionId"`
	QuestionID       string         `json:"questionId"`
	QuestionRevision int64          `json:"questionRevision"`
	Scope            *ProposalScope `json:"scope,omitempty"`
}

// InitiativeInput records the effective behavior level and the bounded evidence for a slot.
type InitiativeInput struct {
	X05       int      `json:"x05"`
	SlotID    string   `json:"slotId"`
	SourceIDs []string `json:"sourceIds"`
	// Quiet asks the executor to report explicit silence with [ReasonInitiativeQuiet]; absent in earlier inputs.
	Quiet bool `json:"quiet,omitempty"`
}

// WatchInput binds a run to its assignment and an optional previously validated finding.
type WatchInput struct {
	AssignmentID  string                `json:"assignmentId"`
	RunSeq        int64                 `json:"runSeq"`
	Scope         *ProposalScope        `json:"scope,omitempty"`
	DecisionID    string                `json:"decisionId,omitempty"`
	PendingNotice *AssignmentNoticeArgs `json:"pendingNotice,omitempty"`
}

// ToolAssignmentNotice asks Messenger to publish or retain a finding for a watch.
const ToolAssignmentNotice = "assignment_notice"

// AssignmentNoticeArgs carry the finding for Messenger to check against the watch and observation.
type AssignmentNoticeArgs struct {
	AssignmentID string `json:"assignmentId"`
	SourceKey    string `json:"sourceKey"`
	EventID      string `json:"eventId"`
	Checkpoint   string `json:"checkpoint"`
	Text         string `json:"text"`
	Link         string `json:"link"`
}

// SayChoice is a visible button label and the full answer sent on selection.
type SayChoice struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// IsAssignmentBackground reports whether a kind needs its own turn for its task-scoped actions.
func IsAssignmentBackground(kind string) bool { return kind == KindInitiative || kind == KindWatch }

// UsesToolCatalogue reports whether a delivery kind requires a frozen tool catalogue.
func UsesToolCatalogue(kind string) bool {
	return kind == CommandInputTools || kind == CommandInputAssignment
}

// ReasonFocusQuiet is a completed focus turn with no attempted publication.
// A generic completion or history recovery cannot prove intentional silence.
const ReasonFocusQuiet = "focus_quiet"

// CapabilityInitiativeReturn is the executor's ability to report that an initiative turn ended without any publication
// attempt. A turn on a basis added by D-219 is handed only to an executor that announces it.
const CapabilityInitiativeReturn = "assistant_loop_initiative_v1"

// ReasonInitiativeQuiet is a completed initiative turn with no attempted publication, reported for an input that asked
// for the signal ([InitiativeInput.Quiet]).
const ReasonInitiativeQuiet = "initiative_quiet"

// NewBasis reports a basis added by D-219 or D-225: a follow-up, an unfinished conversation at level 3, or an event around the owner.
func (v *InitiativeInput) NewBasis() bool {
	return v != nil && slices.ContainsFunc(v.SourceIDs, func(id string) bool {
		return strings.HasPrefix(id, followUpSourcePrefix) || strings.HasPrefix(id, EventSourcePrefix) || v.X05 == 3 && strings.HasPrefix(id, "conversation:")
	})
}

// EventSourcePrefix marks an event around the owner; a turn may consider several.
const EventSourcePrefix = "event:"

// followUpSourcePrefix marks the basis of a follow-up, which is always the only basis of its turn.
const followUpSourcePrefix = "follow_up:"

// IsFocusReport identifies a text-only initiative about a single opted-in
// observation. It can narrow the exposed tools and never confers authority.
func (i Input) IsFocusReport() bool {
	v := i.Initiative
	return i.Kind == KindInitiative && v != nil && len(v.SourceIDs) == 1 && strings.HasPrefix(v.SourceIDs[0], "focus:")
}

func (i Input) checkAssignment(kind string, manifest Manifest) error {
	executor := manifest.Executor
	if kind == CommandInputAssignment && (i.Kind != KindChoice || i.Choice == nil || i.Choice.Scope != nil) &&
		slices.ContainsFunc(manifest.Tools, func(t ManifestTool) bool { return t.Name == ToolTeamWork }) {
		return ErrInvalid
	}
	// A text-only tick carries evidence but never an F3 placement, watch or decision (D-202).
	if kind == CommandInputTools && i.Kind == KindInitiative {
		if manifest.ToolProfile != ToolProfileText || (!wire.RuntimeExecutor(executor)) ||
			i.Assignment != nil || i.Choice != nil || i.Watch != nil || !assignmentID(i.SourceMessageID, 128) ||
			i.SourceRevision <= 0 || i.Position <= 0 || !i.Initiative.valid() {
			return ErrInvalid
		}
		return nil
	}
	contextual := i.Kind == KindChoice || IsAssignmentBackground(i.Kind)
	if kind != CommandInputAssignment {
		if contextual || i.Assignment != nil || i.Choice != nil || i.Initiative != nil || i.Watch != nil {
			return ErrInvalid
		}
		return nil
	}
	switch i.Kind {
	case KindMessage, KindReaction, KindAssignment, KindCommission, KindChoice, KindInitiative, KindWatch:
	default:
		return ErrInvalid
	}
	if !wire.RuntimeExecutor(executor) {
		return ErrInvalid
	}
	if i.Assignment == nil || !assignmentID(i.Assignment.HostID, 128) || i.Assignment.WorkerGeneration <= 0 || i.Assignment.Executor != executor ||
		(i.Kind == KindChoice) != (i.Choice != nil) || (i.Kind == KindInitiative) != (i.Initiative != nil) ||
		(i.Kind == KindWatch) != (i.Watch != nil) {
		return ErrInvalid
	}
	if c := i.Choice; c != nil && (!assignmentID(c.DecisionID, 128) || !assignmentID(c.QuestionID, 128) ||
		c.QuestionRevision <= 0 || !assignmentID(i.SourceMessageID, 128) || c.QuestionID == i.SourceMessageID ||
		i.SourceRevision <= 0 || i.Position <= 0 || c.Scope != nil && !c.Scope.complete()) {
		return ErrInvalid
	}
	if i.Initiative != nil && !i.Initiative.valid() {
		return ErrInvalid
	}
	if w := i.Watch; w != nil && (!assignmentID(w.AssignmentID, 128) || w.RunSeq <= 0 ||
		w.DecisionID != "" && (!assignmentID(w.DecisionID, 128) || w.Scope == nil) ||
		w.Scope != nil && !w.Scope.complete() ||
		w.PendingNotice != nil && !w.PendingNotice.completeFor(w.AssignmentID)) {
		return ErrInvalid
	}
	return nil
}

func (s ProposalScope) complete() bool {
	return assignmentPresent(s.SourceKind) && assignmentPresent(s.SourceID) && assignmentPresent(s.ConditionKey) &&
		s.EveryMinutes > 0 && assignmentID(s.BasisMessageID, 128) && s.BasisRevision > 0
}

func (n AssignmentNoticeArgs) completeFor(assignmentID string) bool {
	return n.AssignmentID == assignmentID && assignmentPresent(n.SourceKey) && assignmentPresent(n.EventID) &&
		assignmentPresent(n.Text) && assignmentPresent(n.Link)
}

func assignmentID(id string, maxBytes int) bool {
	return len(id) <= maxBytes && assignmentPresent(id)
}

func assignmentPresent(text string) bool {
	return strings.TrimSpace(text) != "" && !strings.ContainsRune(text, 0)
}

func (v *InitiativeInput) valid() bool {
	if v == nil || v.X05 < 2 || v.X05 > 5 || !assignmentID(v.SlotID, 256) || len(v.SourceIDs) == 0 || len(v.SourceIDs) > 8 {
		return false
	}
	for _, id := range v.SourceIDs {
		if !assignmentID(id, 256) || len(v.SourceIDs) > 1 && strings.HasPrefix(id, followUpSourcePrefix) {
			return false
		}
	}
	return true
}
