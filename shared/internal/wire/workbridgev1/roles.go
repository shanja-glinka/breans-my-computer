package workbridgev1

import (
	"encoding/json"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Roles, assemblies, agent actions and capabilities of IMPL-067 B4 (design rev 2 with N1–N7 in the task card).

// Assembly fetch: the local core reads the owner's assembly revision it registers a work with.
const (
	// HostAssemblyPathFormat is the path the host signs for the assembly fetch; its verb is the host id.
	HostAssemblyPathFormat = wire.MachinePathPrefix + "hosts/%s/work:assembly"
	// AssemblyPath is the path Orchestrator forwards the assembly fetch to Core on.
	AssemblyPath = wire.MachinePathPrefix + "work:assembly"
)

// Bounds of B4 bodies.
const (
	// MaxContextBytes bounds SubmitBody.Context, the data layer the local core assembles for one attempt.
	MaxContextBytes = 64 << 10
	// MaxRolesPerParticipant bounds the roles one participant holds in an assembly.
	MaxRolesPerParticipant = 8
	// MaxRoleKeyBytes bounds a role key.
	MaxRoleKeyBytes = 64
	// MaxCapabilities bounds the capabilities a host announces per executor and a run is granted.
	MaxCapabilities = 64
	// MaxCapabilityBytes bounds one capability name (grammar: workspace.read | workspace.write |
	// mcp:<server>:<tool>, lower-case letters, digits, '.', '_', '-').
	MaxCapabilityBytes = 128
)

// Workspace modes of a work on its computer (D-113).
const (
	// WorkspaceNone is the mode of a work with no folder: the run can neither read nor write one.
	WorkspaceNone = "none"
	// WorkspaceRead is the mode of a work whose folder the run may read and not write.
	WorkspaceRead = "read"
	// WorkspaceWrite is the mode of a work whose folder the run may read and write.
	WorkspaceWrite = "write"
)

// Capability names of the work folder; MCP capabilities are "mcp:<server>:<tool>".
const (
	// CapabilityWorkspaceRead is the capability a host announces when it can run with a folder read-only.
	CapabilityWorkspaceRead = "workspace.read"
	// CapabilityWorkspaceWrite is the capability a host announces when it can run with a folder it may write.
	CapabilityWorkspaceWrite = "workspace.write"
)

// StatusWaitingCapability means Core holds the attempt because the bound computer lacks a capability the item's role
// requires; Reason names it ("capability_missing:<name>"). The local core retries when the computer's capabilities
// change (B4 item 14). The same status carries the hold of an attempt whose provider the computer cannot run now
// ([ReasonProviderUnavailable], "provider_unavailable:<executor>").
const StatusWaitingCapability = "waiting_capability"

// AssemblyBody asks for one assembly revision of the signing host's owner.
type AssemblyBody struct {
	Revision string `json:"revision"`
	// WorkID is the work the computer registers or updates with this revision (IMPL-071, D-138). Core decides the take-over role of
	// the answer by the cooperator prompt that work froze, so a computer that asks for a work names it. Empty when it asks for no
	// work, and then the answer follows the computer's announcement as before. A host that predates the field sends none; a Core
	// that predates it refuses the field, so the computer and Core ship together.
	WorkID string `json:"workId,omitempty"`
}

// HostAssemblyRequest is the host request of HostAssemblyPathFormat.
type HostAssemblyRequest struct {
	wire.Header
	AssemblyBody
}

// AssemblyRequest is the forwarded request of AssemblyPath.
type AssemblyRequest struct {
	wire.Header
	Authority Authority    `json:"authority"`
	Body      AssemblyBody `json:"body"`
}

// AssemblyParticipant is one participant of an assembly revision: its agent and the role keys it holds.
type AssemblyParticipant struct {
	ParticipantID string   `json:"participantId"`
	AgentID       string   `json:"agentId"`
	Roles         []string `json:"roles"`
	DefaultRole   string   `json:"defaultRole"`
	// Name is the name of the agent, for the words of the team alone (D-224): every action names the participant by its id.
	Name string `json:"name,omitempty"`
	// RoleGrants are the effective rights of the participant per role it holds, present only for the team of a pool,
	// where the owner narrows a role by skills for each participant (IMPL-067 slice 6, K25). A host that predates the
	// field ignores it and reads AssemblyRole.Workspace, the widest of them.
	RoleGrants []AssemblyRoleGrant `json:"roleGrants,omitempty"`
}

// MaxParticipantNameBytes bounds AssemblyParticipant.Name; the computer drops a longer one.
const MaxParticipantNameBytes = 512

// AssemblyRoleGrant is what one participant is granted in one role of a team: the work folder mode it works with and
// the capabilities of its runs, the effective values after the skills the owner chose, never wider than the role.
type AssemblyRoleGrant struct {
	Key       string `json:"key"`
	Workspace string `json:"workspace"`
	// Capabilities are the capabilities of its runs, sorted: the chosen mcp tools and the one of the Workspace mode.
	Capabilities []string `json:"capabilities,omitempty"`
}

// AssemblyRole is the local view of one role of an assembly revision: what the local core needs to schedule
// (workspace mode, review) — never the instructions, which only Core puts into the system prompt.
type AssemblyRole struct {
	Key string `json:"key"`
	// Workspace is the work folder mode of the role; in a team, the widest effective mode among the participants that
	// hold the role (the per-participant values are AssemblyParticipant.RoleGrants).
	Workspace string `json:"workspace"`
	// ReviewBy is the role key that reviews this role's results, empty when none (B4 item 6).
	ReviewBy string `json:"reviewBy,omitempty"`
	// Duty marks the role that receives duty events (B4 N7).
	Duty bool `json:"duty,omitempty"`
	// TakeoverBy is the role key that takes a task of this role over once when its review rounds are used up, empty when none
	// (IMPL-071, D-138). It is sent only to a computer that announced CapabilityWorkStagesV2, so an answer for a computer
	// without the capability encodes as it did. A host that predates the field ignores it.
	TakeoverBy string `json:"takeoverBy,omitempty"`
	// DevelopmentStep identifies one of the three stages of the publisher's development team.
	// Older computers ignore this optional scheduling hint and keep their original pipeline.
	DevelopmentStep string `json:"developmentStep,omitempty"`
	// Tools are the tools the author wrote for the role (IMPL-070 B5a, D-129): present only for the owner's own computer that
	// announced CapabilityWorkRoleToolsV1, and only when the role has tools, so an answer for a role without tools, and for a
	// computer without the capability, encodes as it did. A host that predates the field ignores it.
	Tools []AssemblyRoleTool `json:"tools,omitempty"`
}

// AssemblyResponse is the owner's assembly revision as the local core registers a work with it.
type AssemblyResponse struct {
	wire.Header
	Revision         string                `json:"revision"`
	RepresentativeID string                `json:"representativeId"`
	Participants     []AssemblyParticipant `json:"participants"`
	Roles            []AssemblyRole        `json:"roles"`
	MaxReviewRounds  int                   `json:"maxReviewRounds"`
	// Service are the service participants Core would give a work registered now by the signing computer (IMPL-067
	// 10D-1, K87): the cooperator and the ambient, only when the cooperation is on, a model is configured for the
	// computer's executor and the computer announced CapabilityWorkCoop. They are no member of the revision; the local core
	// adds them to the composition it registers, and Core checks that composition against its policy. A Core that predates
	// the field sends none, and the host registers the team alone.
	Service []ServiceParticipant `json:"service,omitempty"`
	// ToolsClassified says that the commands of the roles are complete and each names whether another person wrote it: the computer announced that it
	// asks before it runs one ([CapabilityWorkRoleToolConsentV1]). Without it the commands of other people were left out (D-233 item 5).
	ToolsClassified bool `json:"toolsClassified,omitempty"`
}

// ServiceLimits are the limits of the policy of the service participants that Core froze with the first registration
// of a work (IMPL-067 10E-0, K89, K120); RegisterResponse carries them. Every field is omitted when zero, and zero means
// the default of the local core, so a Core that sends fewer limits than the host knows leaves the rest to the defaults of
// the domain.
type ServiceLimits struct {
	// InboxTurnsPerHour bounds the turns of the inbox assignment of one participant in an hour.
	InboxTurnsPerHour int `json:"inboxTurnsPerHour,omitempty"`
	// ReconsiderMinMs and ReconsiderMaxMs bound the time a wait may name for its next look.
	ReconsiderMinMs int64 `json:"reconsiderMinMs,omitempty"`
	ReconsiderMaxMs int64 `json:"reconsiderMaxMs,omitempty"`
	// ProviderDeferralMs is how long a work is held back after the provider refused for its limit.
	ProviderDeferralMs int64 `json:"providerDeferralMs,omitempty"`
	// CooperatorTurnsPerHour and AmbientTurnsPerHour bound the turns of the two participants in an hour.
	CooperatorTurnsPerHour int `json:"cooperatorTurnsPerHour,omitempty"`
	AmbientTurnsPerHour    int `json:"ambientTurnsPerHour,omitempty"`
	// NoProgressTurns is how many turns of the cooperator in a row may change nothing before it is stopped.
	NoProgressTurns int `json:"noProgressTurns,omitempty"`
	// ContinuesPerItem bounds how many times one assignment ends its turn with continue.
	ContinuesPerItem int `json:"continuesPerItem,omitempty"`
	// AnswerWindowMs is how long an internal question may wait for its answer before the cooperator is told.
	AnswerWindowMs int64 `json:"answerWindowMs,omitempty"`
	// TurnTimeoutMs is the deadline of one turn the owner set for the work, ms; zero when the work uses Core's configured one.
	// Only Core enforces it, so the host does not keep it.
	TurnTimeoutMs int64 `json:"turnTimeoutMs,omitempty"`
	// SessionBudgetTokens and SessionPressurePercent are the settings of the session of a task the owner set (IMPL-072, D-148); zero when the work
	// sets none, and the local core then uses its defaults.
	SessionBudgetTokens    int64 `json:"sessionBudgetTokens,omitempty"`
	SessionPressurePercent int   `json:"sessionPressurePercent,omitempty"`
	// SessionParticipants are the settings of the session of a task the owner set for single participants of the work (IMPL-072, D-148),
	// ordered by the participant id; empty when none is set.
	SessionParticipants []SessionSetting `json:"sessionParticipants,omitempty"`
}

// SessionSetting is the budget of the session of a task and the share of it at which the cooperator is told, set for one participant of a
// work (IMPL-072, D-148): zero is not set, and the value of the work applies. Its bounds are the domain's (work.CheckSessionParticipants).
type SessionSetting struct {
	ParticipantID   string `json:"participantId"`
	BudgetTokens    int64  `json:"budgetTokens,omitempty"`
	PressurePercent int    `json:"pressurePercent,omitempty"`
}

// validSessionParticipants reports whether the settings of participants a change names are well formed for the wire: never named together
// with their reset, every entry naming a participant and no value below zero. Their bounds and order are the domain's.
func validSessionParticipants(list []SessionSetting, reset bool) bool {
	if reset && len(list) > 0 {
		return false
	}
	for _, s := range list {
		if s.ParticipantID == "" || s.BudgetTokens < 0 || s.PressurePercent < 0 {
			return false
		}
	}
	return true
}

// ServiceParticipant is one service participant of a work: its id and its kind. The pseudo-agent that runs it is Core's
// own and is named in the composition the local core registers (the agent id system:cooperator or system:ambient-work).
type ServiceParticipant struct {
	ParticipantID string `json:"participantId"`
	// Kind is "cooperator" or "ambient".
	Kind string `json:"kind"`
	// AgentID is the pseudo-agent that runs the participant, the agent id of its entry in the registered composition.
	AgentID string `json:"agentId"`
}

// Agent action kinds of the structured run output (B4 items 5–6, N1).
const (
	// ActionSubmit is the action that hands in the result of the item.
	ActionSubmit = "submit"
	// ActionAsk is the action that asks one question, of a participant or of the representative.
	ActionAsk = "ask"
	// ActionRelayQuestion forwards a participant's exact question to the owner.
	ActionRelayQuestion = "relay_question"
	// ActionRouteOwnerMessage resolves the original owner message as an answer or new task.
	ActionRouteOwnerMessage = "route_owner_message"
	// ActionLeadProject turns project tracking on at the decision of the representative, when the message of the owner asks for it (D-224 item 8): Text is
	// the reason and ProjectMode how long. Native Work tools alone offer it.
	ActionLeadProject = "lead_project"
	// ActionDismissQuestion takes down a no-longer-relevant question without an answer.
	ActionDismissQuestion = "dismiss_question"
	// ActionDelegate is the action that splits the item into child items for other participants.
	ActionDelegate = "delegate"
	// ActionProposeHandover is the action that proposes to hand the item to another participant.
	ActionProposeHandover = "propose_handover"
	// ActionAcceptHandover is the action that accepts a proposed handover of an item.
	ActionAcceptHandover = "accept_handover"
	// ActionReviewVerdict is the action that gives the verdict of a review item.
	ActionReviewVerdict = "review_verdict"
	// ActionContinue is the action that ends the turn without a result: the item stays ready for the next attempt
	// (schema v2, IMPL-067 10B).
	ActionContinue = "continue"
	// ActionWait is the action that ends the turn with the item waiting for a condition, which the work looks at again
	// after a time (schema v2).
	ActionWait = "wait"
	// ActionAnswer is the action that answers an internal question addressed to the participant and ends the turn
	// (schema v2).
	ActionAnswer = "answer"
	// ActionAcceptRequest is the action that takes a request of a colleague as an obligation and ends the turn
	// (schema v2).
	ActionAcceptRequest = "accept_request"
	// ActionAcceptPart is the action that closes an internal part the participant delegated or asked for, once its
	// result is handed in (schemas v2 and coop1; D-118).
	ActionAcceptPart = "accept_part"
	// ActionStopPart stops the participant's own part and can post its replacement.
	ActionStopPart = "stop_part"
	// ActionReturnPart sends the shown result of the participant's own part back for correction.
	ActionReturnPart = "return_part"
	// ActionAssign is the action by which the cooperator names the executors of items of the work (schema coop1).
	ActionAssign = "assign"
	// ActionObstacle is the action by which the cooperator reports an obstacle it cannot clear (schema coop1).
	ActionObstacle = "obstacle"
	// ActionObserve is the action by which the cooperator asks the ambient of the work to observe (schema coop1, IMPL-067
	// 10F): Text is what to look at, ItemID the item it is about and SinceSeq where the range of events starts.
	ActionObserve = "observe"
	// ActionStatus is the action by which the cooperator publishes the status of the work (schema coop1, IMPL-067 10F, K92):
	// Text is the description and BasisSeq the event it rests on.
	ActionStatus = "status"
	// ActionRetask is the action by which the cooperator rewrites the goal of a task nobody has started (IMPL-070, D-126): ItemID
	// is the task and Text the new goal. It has no schema of its own: it is accepted for the cooperator of schema coop1, and
	// only the prompt of version 4 of the cooperator teaches it.
	ActionRetask = "retask"
	// ActionReleaseBox is the action by which the cooperator asks to take the copy of the project away (schema coop2, IMPL-071, D-143). It names
	// nothing: the work core applies the same transition and the same checks as for the owner's command, and refuses with needs_owner a copy
	// that holds anything but the clean tracked tree.
	ActionReleaseBox = "release_box"
	// ActionNoteDecision is the action by which the cooperator records one decision of the owner in the journal of the work (schema coop3, IMPL-071,
	// D-147): Text is the decision and Source the id of the message of the owner it rests on, when there is one.
	ActionNoteDecision = "note_decision"
	// ActionReviseDecisions is the action by which the cooperator changes the journal of the work at once (schema coop3, IMPL-071, D-147): Remove names the
	// entries to take out, then Add the entries to write.
	ActionReviseDecisions = "revise_decisions"
	// ActionMessageWork is the action by which the cooperator sends a note, a request or a result to another work of the owner on the same computer
	// (schema coop4, IMPL-072 A8): WorkID, ExchangeKind, Text, the task ItemID it comes from and the exchange ReplyToExchange it answers.
	ActionMessageWork = "message_work"
	// ActionAcceptExchange is the action by which the cooperator takes a request another work sent as a task of its work (schema coop4, IMPL-072
	// A8 step 4): ExchangeID names the request. Only this action makes a request work; its delivery and its display create nothing.
	ActionAcceptExchange = "accept_exchange"
	// ActionAcceptExchangeResult is the action by which the cooperator accepts a result another work sent (schema coop4, IMPL-072 A8 step 4):
	// ExchangeID names the result, or the request this work sent that it answers.
	ActionAcceptExchangeResult = "accept_exchange_result"
	// ActionRefuseExchange is the action by which the cooperator refuses a request or a result another work sent, with its reason in Text
	// (schema coop4, IMPL-072 A8 step 4).
	ActionRefuseExchange = "refuse_exchange"
	// ActionRenewSession is the action by which the cooperator makes the next turn of the task ItemID open a new session from the Work data and its
	// handoff (schema coop4, IMPL-072 A2, D-148 item 3), after the work told it that the session fills or reached its budget.
	ActionRenewSession = "renew_session"
	// ActionSessionPolicy is the action by which the cooperator chooses in advance what happens to a session of a task of a member that reaches its
	// budget (schema coop4, IMPL-072 A2 step 6): OnLimit is OnLimitRenew or OnLimitPause.
	ActionSessionPolicy = "session_policy"
)

// OwnerViaCoordinator is the native ask destination for forwarding through the representative.
const OwnerViaCoordinator = "work:owner-via-coordinator"

// The policies of session_policy (Action.OnLimit); they equal work.SessionOnLimitRenew and work.SessionOnLimitPause.
const (
	// OnLimitRenew opens a new session of the task from the Work data and its handoff at the budget.
	OnLimitRenew = "renew"
	// OnLimitPause holds the task at the budget until the cooperator decides.
	OnLimitPause = "pause"
)

// Versions of the action schema a run is sent with (SubmitBody.SchemaKind). The empty kind is V1.
const (
	// SchemaV1 is the action schema of before cooperation: the actions up to review_verdict and no messages.
	SchemaV1 = "v1"
	// SchemaV2 adds the actions continue, wait, answer and accept_request and the messages of the turn.
	SchemaV2 = "v2"
	// SchemaCoop1 is the action schema of the cooperator of a work, only for the participant svc:cooperator (IMPL-067
	// 10E, K121): the actions of v2 and assign, obstacle with the assignments of the turn.
	SchemaCoop1 = "coop1"
	// SchemaCoop2 is the schema of the cooperator of a work whose Core announced work_resources_v1 (IMPL-071, D-143): coop1 and the action
	// release_box. A Core that predates it refuses the kind, and the local core never sends it to such a Core.
	SchemaCoop2 = "coop2"
	// SchemaCoop3 is the schema of the cooperator of a work whose Core announced work_resources_v1 and work_decisions_v1 (IMPL-071, D-147): coop2 and the
	// actions note_decision and revise_decisions. coop2 stays as it was; a Core that predates coop3 refuses the kind, and the local core never sends it to
	// such a Core.
	SchemaCoop3 = "coop3"
	// SchemaV3 is v2 and the handoff of a turn (IMPL-072, D-148), for a member of a work whose Core announced work_handoff_v1: continue and wait leave
	// one, submit may. v2 stays as it was; a Core that predates v3 refuses the kind, and the local core never sends it to such a Core.
	SchemaV3 = "v3"
	// SchemaCoop4 is coop3 and the handoff of a turn (IMPL-072, D-148), for the cooperator of a work whose Core announced work_handoff_v1 besides the
	// resource and the journal: every action may leave one, continue and wait must. coop3 stays as it was.
	SchemaCoop4 = "coop4"
	// SchemaAmbient1 is the action schema of the ambient of a work, only for the participant svc:ambient (K121): the one
	// action submit.
	SchemaAmbient1 = "ambient1"
)

// Message kinds a turn may send to a colleague (Message.Kind).
const (
	// MessageNote is information the recipient reads at its next turn.
	MessageNote = "note"
	// MessageRequest asks the recipient to take a part of the work; only its accept_request makes it an obligation.
	MessageRequest = "request"
	// MessageAnswer answers an internal question of the recipient; QuestionID names it.
	MessageAnswer = "answer"
	// MessageCondition records a standing condition of the work (IMPL-067 10C): To names the root assignment it binds,
	// ReplyTo the message of the person it cites and Text the interpretation of the sender, which may be empty. Only the
	// representative records one, and it is not a message to a colleague.
	MessageCondition = "condition"
)

// Review verdicts.
const (
	// VerdictApproved is the verdict that accepts the reviewed result.
	VerdictApproved = "approved"
	// VerdictChangesRequested is the verdict that sends the result back to its author with remarks.
	VerdictChangesRequested = "changes_requested"
)

// Bounds of one action (N1).
const (
	// MaxDelegatedParts bounds the child items one delegate action creates. It is 16 (IMPL-071, D-130) and equals
	// work.MaxDelegatedParts.
	MaxDelegatedParts = 16
	// MaxDelegationDepth bounds how many levels deep items may be delegated.
	MaxDelegationDepth = 4
	// MaxMessagesPerTurn bounds the messages one v2 turn sends.
	MaxMessagesPerTurn = 8
	// MaxMessageBytes bounds the text of one message.
	MaxMessageBytes = 8 << 10
	// MaxAssignmentsPerTurn bounds the assignments one coop1 turn makes.
	MaxAssignmentsPerTurn = 8
	// MaxStatusBytes bounds the text of a status of the work; it equals work.MaxStatusBytes and is the bound Core keeps.
	MaxStatusBytes = 8 << 10
	// MaxObserveGoalBytes bounds what an observe action asks the ambient to look at; it equals work.MaxObserveGoalBytes.
	MaxObserveGoalBytes = 4 << 10
)

// Action is the structured output of a run that was sent with the action schema. The fields of Action's kind carry its
// meaning; a run may also fill the fields of other kinds (the strict schema requires every property), and the local
// core ignores them. It validates the bounds of all fields before it maps the action to a domain operation whose
// actor is the attempt's participant.
type Action struct {
	Action   string   `json:"action"`
	Text     string   `json:"text,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
	// Question is the question of ask, addressed to AddressedTo (a participant id, or empty for the representative).
	Question    string `json:"question,omitempty"`
	AddressedTo string `json:"addressedTo,omitempty"`
	// Options are the answers an ask for the person offers as buttons (D-131): at most work.MaxQuestionOptions, each a label
	// of at most work.MaxOptionLabelRunes characters and a value of at most work.MaxOptionValueBytes bytes. They are optional,
	// are offered only with a question for the person, and never bind the answer.
	Options []ActionOption `json:"options,omitempty"`
	// Sheet is the window an ask for the person opens (D-183, spec 09 `4.2): the specification as the agent wrote it, a JSON object. It
	// is optional, belongs to a question for the person only, comes instead of Options and never binds the answer. The runtime checks
	// it (domain/agentsheet) and keeps its canonical form; null and an absent field are the same.
	Sheet json.RawMessage `json:"sheet,omitempty"`
	// Parts are the child items of delegate.
	Parts []DelegatedPart `json:"parts,omitempty"`
	// Understanding supplies the representative's note on the first delegation.
	Understanding *ActionUnderstanding `json:"understanding,omitempty"`
	// Audience chooses where the representative's inbox result goes.
	Audience string `json:"audience,omitempty"`
	// HandoverTo is the participant of propose_handover.
	HandoverTo string `json:"handoverTo,omitempty"`
	// Verdict and Remarks are the review_verdict.
	Verdict string `json:"verdict,omitempty"`
	Remarks string `json:"remarks,omitempty"`
	// Reason is the correction requested by return_part.
	Reason string `json:"reason,omitempty"`
	// Criterion is the one-based Done when condition that a return addresses.
	Criterion int `json:"criterion,omitempty"`
	// OwnerQuote attributes a return to the owner's words in an accepted message.
	OwnerQuote *ActionOwnerQuote `json:"ownerQuote,omitempty"`
	// Messages are the messages to colleagues a v2 turn sends beside its action (at most MaxMessagesPerTurn); they
	// are kept and the action is applied in one step.
	Messages []Message `json:"messages,omitempty"`
	// Condition and ReconsiderAfterSeconds are the wait: what the item waits for and how many seconds ahead the work
	// looks at it again; the work holds the time within its limits, and none means the furthest.
	Condition              string `json:"condition,omitempty"`
	ReconsiderAfterSeconds int64  `json:"reconsiderAfterSeconds,omitempty"`
	// QuestionID names the internal question of an answer; the text of the answer is Text.
	QuestionID string `json:"questionId,omitempty"`
	// RequestMessageID names the request an accept_request takes.
	RequestMessageID string `json:"requestMessageId,omitempty"`
	// ItemID is the part an accept_part closes (v2 and coop1), the item an obstacle concerns (coop1; empty for the
	// work as a whole) or the item an observe is about (coop1). The text of an obstacle is Text.
	ItemID string `json:"itemId,omitempty"`
	// Accept names the shown parts accepted atomically before the action.
	Accept []string `json:"accept,omitempty"`
	// Decision records the engineering choices for a delegation to writing roles.
	Decision *ActionCooperatorDecision `json:"decision,omitempty"`
	// Assignments are the executors an assign names (coop1), at most MaxAssignmentsPerTurn, at least one for assign.
	Assignments []Assignment `json:"assignments,omitempty"`
	// SinceSeq is where the range of events of an observe starts: the events after it are observed, and none means from the
	// first (coop1, IMPL-067 10F). BasisSeq is the sequence of the last event a status rests on (coop1). Text is the
	// goal of an observe and the description of a status, ItemID the item an observe is about.
	SinceSeq int64 `json:"sinceSeq,omitempty"`
	BasisSeq int64 `json:"basisSeq,omitempty"`
	// Files are the files a submit or an ask attaches (IMPL-071 P7, stage 5), at most MaxActionFiles. The agent names a file by Path
	// or ID; the host of the computer replaces each entry with the host form (FileID and the facts it measured while it copied the
	// source into its store) before the work core sees the action, and the work core refuses an entry that still names a Path.
	// Only the native route carries them: the strict output schemas of the runs that return the action as JSON name none.
	Files []ActionFile `json:"files,omitempty"`
	// Source is the id of the message of the owner a note_decision rests on; Remove and Add are the ids to take out and the entries to write of a
	// revise_decisions (coop3, IMPL-071, D-147). The text of a note_decision is Text.
	Source string           `json:"source,omitempty"`
	Remove []string         `json:"remove,omitempty"`
	Add    []ActionDecision `json:"add,omitempty"`
	// Handoff is what the turn leaves for the next turn of its task (v3 and coop4, IMPL-072, D-148): required with continue and wait, optional otherwise.
	Handoff *ActionHandoff `json:"handoff,omitempty"`
	// WorkID, ExchangeKind and ReplyToExchange are the exchange of a message_work (coop4, IMPL-072 A8): the other work, note, request or result, and the
	// exchange received from that work it answers. The text is Text and the task it comes from is ItemID.
	WorkID          string `json:"workId,omitempty"`
	ExchangeKind    string `json:"exchangeKind,omitempty"`
	ReplyToExchange string `json:"replyToExchange,omitempty"`
	// ExchangeID names the exchange an accept_exchange, accept_exchange_result or refuse_exchange acts on (coop4, IMPL-072 A8); the reason of a
	// refuse_exchange is Text.
	ExchangeID string `json:"exchangeId,omitempty"`
	// OnLimit is the policy of a session_policy (coop4, IMPL-072 A2): OnLimitRenew or OnLimitPause.
	OnLimit string `json:"onLimit,omitempty"`
	// ProjectMode is how long a lead_project goes on: ProjectModeFinite or ProjectModeContinuous.
	ProjectMode string `json:"projectMode,omitempty"`
}

// ActionOwnerQuote is an exact passage from an owner message grounding a return.
type ActionOwnerQuote struct {
	MessageID string `json:"messageId"`
	Text      string `json:"text"`
}

// ActionCooperatorDecision carries the four answers for a delegation that changes the project.
type ActionCooperatorDecision struct {
	Breaks  string `json:"breaks"`
	Verify  string `json:"verify"`
	Simpler string `json:"simpler"`
	Undo    string `json:"undo"`
}

// ActionUnderstanding carries the fields of the representative's note as the model writes them.
type ActionUnderstanding struct {
	Summary     string   `json:"summary"`
	DoneWhen    []string `json:"doneWhen"`
	Decided     string   `json:"decided,omitempty"`
	FromProject []string `json:"fromProject,omitempty"`
	NotHere     []string `json:"notHere,omitempty"`
	Keep        []int    `json:"keep,omitempty"`
}

const (
	// AudienceOwner sends an inbox result from the representative to the Work conversation.
	AudienceOwner = "owner"
	// AudienceTeam keeps an inbox result inside the Work.
	AudienceTeam = "team"
)

// Modes of a lead_project.
const (
	ProjectModeFinite     = "finite"
	ProjectModeContinuous = "continuous"
)

// ActionHandoff is the handoff of a turn as a model writes it: what is done and how it was checked, what remains, the next step, what was tried and
// rejected, the external effects whose outcome is not confirmed, and the references the claims rest on. The work core judges its bounds.
type ActionHandoff struct {
	Done      string   `json:"done"`
	Remaining string   `json:"remaining,omitempty"`
	Next      string   `json:"next"`
	Rejected  string   `json:"rejected,omitempty"`
	Effects   string   `json:"effects,omitempty"`
	Sources   []string `json:"sources,omitempty"`
}

// ActionDecision is one entry a revise_decisions writes: its text and the id of the message of the owner it rests on, or none.
type ActionDecision struct {
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

// MaxActionDecisions bounds the ids and the entries of one revise_decisions; it equals work.MaxDecisions.
const MaxActionDecisions = 40

// MaxActionFiles bounds the files of one action; it is the bound of the files of a text (work.MaxMessageFiles).
const MaxActionFiles = 10

// ActionFile is one file an action attaches. The agent's form is Path (a file inside the folder of the work or the session of the
// turn) or ID (a file that already belongs to the work, attached again without its bytes) with an optional Name. The host form is
// FileID, the id the host derived for the request and the ordinal, with Name, ContentType, Bytes and SHA256 measured on the copy the
// host made, or with FileID and ID (the source) and no facts, which the work core takes from the source.
type ActionFile struct {
	Path        string `json:"path,omitempty"`
	ID          string `json:"id,omitempty"`
	Name        string `json:"name,omitempty"`
	FileID      string `json:"fileId,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	Bytes       int64  `json:"bytes,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

// ActionOption is one answer an ask offers the person: Label is the text of the button, Value the full answer that is sent
// when it is chosen.
type ActionOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Message is one message of a v2 turn to a participant of the work. For a condition To is the root assignment and
// ReplyTo the message of the person.
type Message struct {
	To   string `json:"to"`
	Kind string `json:"kind"`
	Text string `json:"text"`
	// ReplyTo is the message this one replies to, or empty.
	ReplyTo string `json:"replyTo,omitempty"`
	// QuestionID names the question an answer answers; only an answer has it.
	QuestionID string `json:"questionId,omitempty"`
}

// DelegatedPart is one child item of a delegate action.
type DelegatedPart struct {
	Goal       string `json:"goal"`
	AssigneeID string `json:"assigneeId"`
	Role       string `json:"role,omitempty"`
	// After lists the parts this part follows (IMPL-070, D-126, work.DelegatePart.After): their numbers in the Parts of the same
	// action, counted from zero, each less than the number of this part. It is for a part posted to a role (an empty
	// AssigneeID); the core hands such a part out once every part it follows has passed. Absent for a part that follows none,
	// so an action of a build before the pipeline encodes as it did.
	After []int `json:"after,omitempty"`
	// AfterItems lists existing tasks of the item this part follows too (IMPL-071, F8, work.DelegatePart.After): their ids, which
	// are child items of the same item that are not fixes, reviews, stopping, stopped or failed. It is for a part posted to a role,
	// and the numbers and the ids together are bounded by MaxAfter. Absent when it follows no existing task.
	AfterItems []string `json:"afterItems,omitempty"`
}

// Assignment is one executor the cooperator names in an assign action: the item, the participant that takes it and the
// role. The cooperator never changes the role of an item (K124): an empty Role keeps the role the item has, and a non-empty
// one must equal it; the assignee must hold that role, or the operation of the domain refuses the assignment.
type Assignment struct {
	ItemID     string `json:"itemId"`
	AssigneeID string `json:"assigneeId"`
	Role       string `json:"role,omitempty"`
}
