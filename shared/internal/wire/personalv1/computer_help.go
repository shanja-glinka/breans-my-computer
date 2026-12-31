package personalv1

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/permitv1"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// The computer help contract of D-155 (IMPL-072-2 B7, design G1–G21): an agent on the owner's computer signals the
// computer cooperator, the Orchestrator checks liveness and attaches the computer's state snapshot, the origin owner
// resolves the source, Messenger keeps the request. B7a2 produces HostState; B7a1 consumes it.
const (
	// ComputerStateTopic is the Orchestrator outbox topic that carries a changed HostState to Messenger (G12, G16).
	ComputerStateTopic = "messenger.computer.state"
	// VerifyLoginPath allows only Messenger to recheck a single previously reported success.
	VerifyLoginPath = wire.MachinePathPrefix + "computer-help:verify-login"
	// ComputerStatePath is the Orchestrator-only Messenger route that applies a HostState (newer Seq wins).
	ComputerStatePath = wire.MachinePathPrefix + "computer-help:state"
	// ComputerHelpRaisePath is the Orchestrator-only Messenger route that raises or extends a help request (G2).
	ComputerHelpRaisePath = wire.MachinePathPrefix + "computer-help:raise"
	// ComputerHelpEventsPath is the Core-only immutable cursor read for continuation consumers.
	ComputerHelpEventsPath = wire.MachinePathPrefix + "computer-help:events"
	// ComputerHelpRouteClass binds assertions to the computer help contract.
	ComputerHelpRouteClass = "computer_help"
)

// Help needs: the closed list of D-155 item 2 (design G5).
const (
	NeedDesktopTool       = "desktop_tool"
	NeedDesktopPermission = "desktop_permission"
	NeedGUISession        = "gui_session"
	NeedCLIMissing        = "cli_missing"
	NeedProviderLogin     = "provider_login"
	NeedOther             = "other"
	// NeedTask asks for a request to the agent of the computer (D-241): the owner sees its exact text and presses. It names no obstacle, wakes
	// nobody, and only what became of the request answers it.
	NeedTask = "task"
	// NeedRole suggests a missing role to the owner of the work.
	NeedRole = "role"
	// NeedSkill suggests a missing procedure to the owner of the work.
	NeedSkill = "skill"
)

// Desktop capability states (design G10): each is proved by a check, never by an installer or an open dialog.
const (
	CheckUnknown = "unknown"
	CheckOK      = "ok"
	CheckFailed  = "failed"
	// CheckLost is a capability whose check failed after an earlier success (G18).
	CheckLost = "lost"
)

// Desktop capabilities a need can require (G10).
const (
	CapabilityAccessibility   = "accessibility"
	CapabilityScreenRecording = "screen_recording"
)

// DesktopCheck is the result of one actual check of a capability, with the time the host made it.
type DesktopCheck struct {
	Result string    `json:"result"`
	At     time.Time `json:"at"`
}

// DesktopState is what the computer reports about the desktop tool (D-155 item 5, G8–G11, G17–G18).
type DesktopState struct {
	// PermissionsChangedAt invalidates earlier capability checks, including after a tool replacement.
	PermissionsChangedAt time.Time `json:"permissionsChangedAt,omitzero"`
	// Installed reports the managed copy of the pinned tool version and its integrity are in place.
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
	// GrantedBinary names the binary the operating system grants permissions to, when known (G8, G18).
	GrantedBinary string `json:"grantedBinary,omitempty"`
	// GUISession is present, absent or unknown (G9, G17).
	GUISession string `json:"guiSession"`
	// Checks holds the latest actual check per capability (accessibility, screen_recording).
	Checks map[string]DesktopCheck `json:"checks,omitempty"`
	// Limits are platform restrictions as short codes (e.g. "linux_no_system_dialog", "wayland_input_limited").
	Limits []string `json:"limits,omitempty"`
}

// HostState is the snapshot of a personal computer that help requests are judged against (G16). Seq grows
// monotonically per host; a receiver drops any snapshot whose Seq is not above the one it holds.
type HostState struct {
	HostID     string `json:"hostId"`
	OwnerID    string `json:"ownerId"`
	Generation int64  `json:"generation"`
	Seq        int64  `json:"seq"`
	Revoked    bool   `json:"revoked,omitempty"`
	// Desktop is nil while the computer reported nothing about the desktop tool.
	Desktop *DesktopState `json:"desktop,omitempty"`
	// CLIReady lists, per executor, whether the managed CLI copy is ready (from the program status of B2).
	CLIReady map[string]bool `json:"cliReady,omitempty"`
	// LoginReady requires a current binding and, on hosts with a login registry, a ready login.
	LoginReady map[string]bool `json:"loginReady,omitempty"`
	// LoginVerifiedAt is when an enabled, bound provider completed a real turn,
	// on the computer's own clock. Never re-date it on delivery or replay.
	LoginVerifiedAt map[string]time.Time `json:"loginVerifiedAt,omitempty"`
}

// HelpSource is the resolved origin of a signal (G2): never taken from the model's arguments.
type HelpSource struct {
	// SystemRole is origin-resolved; computer_cooperator can never raise help.
	SystemRole string `json:"systemRole,omitempty"`
	// RequestedAt is stamped by Messenger on admission; callers cannot backdate a permission request.
	RequestedAt time.Time `json:"requestedAt,omitzero"`
	// Executor selects the source's own CLI and accepted login, never another provider's readiness.
	Executor string `json:"executor"`
	// RequiredCapabilities is resolved from the origin's accepted role; CV includes screen_recording.
	RequiredCapabilities []string `json:"requiredCapabilities,omitempty"`
	ConversationID       string   `json:"conversationId,omitempty"`
	TaskID               string   `json:"taskId,omitempty"`
	AttemptID            string   `json:"attemptId,omitempty"`
	InputID              string   `json:"inputId,omitempty"`
	AgentID              string   `json:"agentId"`
	AgentName            string   `json:"agentName,omitempty"`
	RoleID               string   `json:"roleId,omitempty"`
	RoleVersion          string   `json:"roleVersion,omitempty"`
	// PersonalRoleGeneration is the binding generation of the personal role the source's task was frozen with (D-156); with it,
	// RoleID and RoleVersion name that role revision, and the source stays valid only while the same binding is current.
	PersonalRoleGeneration int64  `json:"personalRoleGeneration,omitempty"`
	RequesterID            string `json:"requesterId"`
	// WorkID, ParticipantID and Lead place a source of a Work: the work, the participant that signals and whether it leads the work now. A request to
	// the computer's agent ([NeedTask]) is taken from the lead alone, and what became of it goes back to that work.
	WorkID        string `json:"workId,omitempty"`
	ParticipantID string `json:"participantId,omitempty"`
	Lead          bool   `json:"lead,omitempty"`
	// Private reports the source conversation is the owner's own (personal with the agent): a readiness mark may go
	// there (G14).
	Private bool `json:"private,omitempty"`
}

// HelpRaiseRequest is the Orchestrator's raise of a help request to Messenger, after liveness and source resolution.
type HelpRaiseRequest struct {
	wire.Header
	OwnerID     string     `json:"ownerId"`
	HostID      string     `json:"hostId"`
	Generation  int64      `json:"generation"`
	Need        string     `json:"need"`
	Diagnosis   string     `json:"diagnosis"`
	Instruction string     `json:"instruction"`
	Source      HelpSource `json:"source"`
	State       HostState  `json:"state"`
}

// HelpRaiseResponse tells the agent's tool what happened, in words safe to show the model.
type HelpRaiseResponse struct {
	wire.Header
	// RequestID is the request; for [NeedTask] it is the handed-over request the answer will name.
	RequestID string `json:"requestId"`
	// Outcome is one of created, extended, resolved (already satisfied), limited, refused, and for [NeedTask] one of the HelpTask outcomes.
	Outcome string `json:"outcome"`
}

// Outcomes of a signal of [NeedTask]. Only the first one shows the owner anything; the tool words the others for the lead.
const (
	// HelpTaskOffered means that the owner sees the card and nothing is handed over yet.
	HelpTaskOffered = "offered"
	// HelpTaskLeadOnly means that the one who asks does not lead the work.
	HelpTaskLeadOnly = "lead_only"
	// HelpTaskNotHere means that other people read the conversation of the work, or it has none.
	HelpTaskNotHere = "not_here"
	// HelpTaskWaiting means that enough cards already wait for the owner.
	HelpTaskWaiting = "waiting"
	// HelpTaskOutdated means that the program of the computer still checks its CLIs, or has to update first.
	HelpTaskOutdated = "outdated"
	// HelpTaskText means that the title or the text is not acceptable.
	HelpTaskText = "text"
)

// ComputerStateRequest carries a changed HostState from the Orchestrator outbox to Messenger.
type ComputerStateRequest struct {
	wire.Header
	State HostState `json:"state"`
}

// HelpEventsRequest selects events strictly after Cursor, with a maximum page of 100.
type HelpEventsRequest struct {
	wire.Header
	Cursor int64 `json:"cursor"`
	Limit  int   `json:"limit"`
}

// HelpEventSource carries exact source identity and whether all its needs have been satisfied.
type HelpEventSource struct {
	HelpSource
	AllNeedsMet bool `json:"allNeedsMet"`
}

// HelpEvent is immutable continuation evidence, never authority to resume without fresh checks.
type HelpEvent struct {
	Cursor     int64             `json:"cursor"`
	RequestID  string            `json:"requestId"`
	Revision   int64             `json:"revision"`
	Kind       string            `json:"kind"`
	Generation int64             `json:"generation"`
	OwnerID    string            `json:"ownerId"`
	HostID     string            `json:"hostId"`
	Sources    []HelpEventSource `json:"sources"`
	// Result is what became of a request of [NeedTask]; nil for every other need.
	Result *HelpTaskResult `json:"result,omitempty"`
}

// HelpTaskResult is data for the internal continuation of the lead who asked (D-155 item 7). It is no word of the owner and gives no right of
// theirs. Answer is a short word of the computer's agent, present only when the owner let it out of the private chat.
type HelpTaskResult struct {
	HandoffID string `json:"handoffId"`
	// State is done, ended, failed, cancelled, dismissed or expired.
	State  string `json:"state"`
	Title  string `json:"title"`
	Answer string `json:"answer,omitempty"`
}

// HelpEventsResponse is an at-least-once cursor page. An empty page leaves the cursor unchanged.
type HelpEventsResponse struct {
	wire.Header
	Events []HelpEvent `json:"events"`
	Cursor int64       `json:"cursor"`
}

// HelpCall is the complete model-visible signal. Identity never comes from these arguments.
type HelpCall struct {
	Need        string `json:"need"`
	Diagnosis   string `json:"diagnosis"`
	Instruction string `json:"instruction"`
}

// HelpHostPath is the host-authenticated attempt/input signal route.
const HelpHostPath = wire.MachinePathPrefix + "computer-help:signal"

// HelpResolvePath resolves a live signal's identity only at its origin owner.
const HelpResolvePath = wire.MachinePathPrefix + "computer-help:resolve"

// HelpHostRequest binds a signal to host-held attempt or input identity.
type HelpHostRequest struct {
	wire.Header
	Call          HelpCall `json:"call"`
	AttemptID     string   `json:"attemptId,omitempty"`
	Fence         int64    `json:"fence,omitempty"`
	InputID       string   `json:"inputId,omitempty"`
	SessionID     string   `json:"sessionId,omitempty"`
	HostCommandID string   `json:"hostCommandId,omitempty"`
}

// HelpResolveRequest carries only persisted authority from Orchestrator, not model identity.
type HelpResolveRequest struct {
	wire.Header
	Permit         *permitv1.CheckDispatchRequest `json:"permit,omitempty"`
	InputID        string                         `json:"inputId,omitempty"`
	ConversationID string                         `json:"conversationId,omitempty"`
	AgentID        string                         `json:"agentId,omitempty"`
	RequesterID    string                         `json:"requesterId,omitempty"`
	Executor       string                         `json:"executor,omitempty"`
}

// HelpResolveResponse is the source owner's current identity and role snapshot.
type HelpResolveResponse struct {
	wire.Header
	Source HelpSource `json:"source"`
}

// HelpValidatePath lets Messenger check a Core-owned source without borrowing its authorization.
const HelpValidatePath = wire.MachinePathPrefix + "computer-help:validate-source"

// HelpValidateRequest asks whether a request's recorded role is still current; it carries no instruction text.
type (
	HelpValidateRequest struct {
		wire.Header
		OwnerID string     `json:"ownerId"`
		Source  HelpSource `json:"source"`
	}
	// HelpValidateResponse distinguishes confirmed invalidation from an unavailable source owner.
	HelpValidateResponse struct {
		wire.Header
		Valid bool `json:"valid"`
	}
)

// VerifyLoginRequest is a comparison with an existing observation. It cannot
// start a check, disclose a login or select a different owner or executor.
type VerifyLoginRequest struct {
	wire.Header
	HostID     string    `json:"hostId"`
	OwnerID    string    `json:"ownerId"`
	Generation int64     `json:"generation"`
	Seq        int64     `json:"seq"`
	Executor   string    `json:"executor"`
	VerifiedAt time.Time `json:"verifiedAt"`
}

// VerifyLoginResponse reports only whether this exact observation is still valid.
type VerifyLoginResponse struct {
	wire.Header
	Current bool `json:"current"`
}
