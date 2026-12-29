package orchv1

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// Personal-role routes use the existing Messenger/Orchestrator and host/Orchestrator machine peers.
const (
	PersonalRoleToolPath     = wire.MachinePathPrefix + "attempts:personal-role-tool"
	PersonalRoleCheckPath    = wire.MachinePathPrefix + "tasks:personal-role-tool-check"
	PersonalRoleRouteClass   = "personal-role-tools"
	PersonalRoleGrantVersion = 1
	// PersonalRoleToolsMax is the workrole.MaxTools bound for role and pinned-skill tools together.
	PersonalRoleToolsMax = 16
	// PersonalRoleSkillRefMax bounds the skill reference of a command a skill gives.
	PersonalRoleSkillRefMax = 64
	// PersonalRoleImageOutputVersionPNGBase64V1 names the strict PNG/base64 result envelope carried by one frozen tool.
	PersonalRoleImageOutputVersionPNGBase64V1 = 1
	PersonalRoleToolNameMax                   = workskillv1.MaxToolName
	PersonalRoleToolArgumentsMax              = workskillv1.MaxToolCallArguments
	// PersonalRoleToolTextMax and PersonalRoleToolCommandMax match workrole.MaxToolTextBytes and MaxToolCommandBytes.
	PersonalRoleToolTextMax    = 512
	PersonalRoleToolCommandMax = 1024
	// PersonalRoleToolArgumentDescriptionMax matches workrole.MaxToolArgumentTextBytes.
	PersonalRoleToolArgumentDescriptionMax = 256
	// PersonalRoleToolsBytesMax matches workrole.MaxToolsBytes for role and pinned-skill tools together.
	PersonalRoleToolsBytesMax = 32 << 10
	// CommandScopeProtected confines a protected task to the scoped role runner.
	CommandScopeProtected = "protected"
	// CommandScopeObserveOnly confines a protected task to independently verified observation.
	CommandScopeObserveOnly = "observe_only"
)

// ErrInvalidPersonalRoleGrant reports an invalid frozen role grant or tool call.
var ErrInvalidPersonalRoleGrant = errors.New("invalid personal role grant")

// PersonalRoleGrant is the frozen, per-task role permission. Owner, task, host, and worker generation remain in the existing
// ProviderAuthority; BindingGeneration is specifically the Messenger role-pin generation.
type PersonalRoleGrant struct {
	Version           int                `json:"version"`
	BindingGeneration int64              `json:"bindingGeneration"`
	RoleRevisionID    string             `json:"roleRevisionId"`
	RoleDigest        string             `json:"roleDigest"`
	Tools             []PersonalRoleTool `json:"tools"`
	// CommandScope is frozen from the task's trusted profile. An empty value preserves legacy behavior.
	CommandScope string `json:"commandScope,omitempty"`
}

// PersonalRoleTool is the exact frozen role command and its typed arguments.
type PersonalRoleTool struct {
	Name         string                     `json:"name"`
	Purpose      string                     `json:"purpose"`
	WhenToUse    string                     `json:"whenToUse"`
	Command      string                     `json:"command"`
	Arguments    []PersonalRoleToolArgument `json:"arguments"`
	ChangesState bool                       `json:"changesState"`
	ChecksResult bool                       `json:"checksResult,omitempty"`
	ChecksBatch  bool                       `json:"checksBatch,omitempty"`
	// Variables lists the registry names required by this command. Values never travel with a tool.
	Variables          []string `json:"variables,omitempty"`
	ImageOutputVersion int      `json:"imageOutputVersion,omitempty"`
	// SkillRef names the Breans skill a command of a computer task's helper comes from (IMPL-085, D-195 item 12); empty for a command
	// of a role. The computer runs such a command as Work runs a role command, in the helper's working folder; it is no part of the
	// fingerprint the owner allows or refuses.
	SkillRef string `json:"skillRef,omitempty"`
}

// PersonalRoleToolArgument describes one value accepted by a frozen role command.
type PersonalRoleToolArgument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

// Validate checks bounded transport shape only; Core owns role semantics and command validation.
func (g PersonalRoleGrant) Validate() error {
	if g.Version != PersonalRoleGrantVersion || g.BindingGeneration < 1 || g.RoleRevisionID == "" || g.RoleDigest == "" || len(g.Tools) > PersonalRoleToolsMax {
		return ErrInvalidPersonalRoleGrant
	}
	switch g.CommandScope {
	case "", CommandScopeProtected, CommandScopeObserveOnly:
	default:
		return ErrInvalidPersonalRoleGrant
	}
	seen := make(map[string]struct{}, len(g.Tools))
	for _, tool := range g.Tools {
		if tool.Name == "" || len(tool.Name) > workskillv1.MaxToolName || tool.Purpose == "" || len(tool.Purpose) > PersonalRoleToolTextMax ||
			tool.WhenToUse == "" || len(tool.WhenToUse) > PersonalRoleToolTextMax || tool.Command == "" || len(tool.Command) > PersonalRoleToolCommandMax ||
			len(tool.Arguments) > PersonalRoleToolArgumentsMax || tool.ImageOutputVersion < 0 || tool.ImageOutputVersion > PersonalRoleImageOutputVersionPNGBase64V1 ||
			(tool.ImageOutputVersion != 0 && (tool.ChecksResult || tool.ChecksBatch)) || len(tool.SkillRef) > PersonalRoleSkillRefMax {
			return ErrInvalidPersonalRoleGrant
		}
		if len(tool.Variables) > 0 && (!ws1.ValidVariableNames(tool.Variables) || tool.ChecksResult || tool.ChecksBatch || tool.ImageOutputVersion != 0) {
			return ErrInvalidPersonalRoleGrant
		}
		if _, ok := seen[tool.Name]; ok {
			return ErrInvalidPersonalRoleGrant
		}
		seen[tool.Name] = struct{}{}
		argumentNames := make(map[string]struct{}, len(tool.Arguments))
		for _, argument := range tool.Arguments {
			if argument.Name == "" || len(argument.Name) > workskillv1.MaxToolArgumentName || len(argument.Description) > PersonalRoleToolArgumentDescriptionMax {
				return ErrInvalidPersonalRoleGrant
			}
			if _, ok := argumentNames[argument.Name]; ok {
				return ErrInvalidPersonalRoleGrant
			}
			argumentNames[argument.Name] = struct{}{}
		}
	}
	raw, err := json.Marshal(g.Tools)
	if err != nil || len(raw) > PersonalRoleToolsBytesMax {
		return ErrInvalidPersonalRoleGrant
	}
	return nil
}

// ValidateArguments requires exactly the declared text arguments and enforces the runner's bounded values.
func (t PersonalRoleTool) ValidateArguments(values map[string]string) error {
	if len(values) > len(t.Arguments) {
		return ErrInvalidPersonalRoleGrant
	}
	declared := make(map[string]PersonalRoleToolArgument, len(t.Arguments))
	for _, argument := range t.Arguments {
		declared[argument.Name] = argument
	}
	for name, value := range values {
		if _, ok := declared[name]; !ok || len(value) > workskillv1.MaxToolArgumentValueBytes || strings.ContainsAny(value, "\x00\n\r") {
			return ErrInvalidPersonalRoleGrant
		}
	}
	for name, argument := range declared {
		if argument.Required {
			if _, ok := values[name]; !ok {
				return ErrInvalidPersonalRoleGrant
			}
		}
	}
	encoded, err := json.Marshal(values)
	if err != nil || len(encoded) > workskillv1.MaxCallArgsBytes {
		return ErrInvalidPersonalRoleGrant
	}
	return nil
}

// VariableRoleCall binds the owner's choice to one journaled command on the current computer.
type VariableRoleCall struct {
	ID        string            `json:"id"`
	Required  bool              `json:"required"`
	Arguments map[string]string `json:"arguments,omitempty"`
}

// A variable runner requires an explicit positive result even on an otherwise authorized role call.
const (
	VariableRolePending   = "variable_press_pending"
	VariableRoleConfirmed = "variable_press_confirmed"
	VariableRolePermit    = "variable_role_permit"
)

// PersonalRoleToolHostRequest identifies one tool call by the host's current attempt and fence.
type PersonalRoleToolHostRequest struct {
	VariableCallID string `json:"variableCallId,omitempty"`
	VariablePress  bool   `json:"variablePress,omitempty"`
	wire.Header
	AttemptID string            `json:"attemptId"`
	Fence     int64             `json:"fence"`
	ToolName  string            `json:"toolName"`
	Arguments map[string]string `json:"arguments,omitempty"`
}

// PersonalRoleToolCheckRequest asks Messenger to compare the frozen grant with the current task and member binding.
type PersonalRoleToolCheckRequest struct {
	VariableCall *VariableRoleCall `json:"variableCall,omitempty"`
	wire.Header
	TaskID            string `json:"taskId"`
	BindingGeneration int64  `json:"bindingGeneration"`
	RoleRevisionID    string `json:"roleRevisionId"`
	RoleDigest        string `json:"roleDigest"`
	ToolName          string `json:"toolName"`
}

// Validate checks the identity fields required for one per-call Messenger authorization.
func (r PersonalRoleToolCheckRequest) Validate() error {
	if r.TaskID == "" || r.BindingGeneration < 1 || r.RoleRevisionID == "" || r.RoleDigest == "" || r.ToolName == "" || len(r.ToolName) > workskillv1.MaxToolName {
		return ErrInvalidPersonalRoleGrant
	}
	return nil
}

// PersonalRoleToolCheckResponse is the current Messenger authorization result for one tool call.
type PersonalRoleToolCheckResponse struct {
	wire.Header
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
	// OwnerWords are the owner's own words behind a call that changes files (D-240). The computer changes a file at once only when they
	// name it; empty means the change waits for the owner's press. It is never logged.
	OwnerWords string `json:"ownerWords,omitempty"`
}

// PersonalRoleToolHostResponse reports the Orchestrator check to the host; the process always runs locally on the host.
type PersonalRoleToolHostResponse struct {
	wire.Header
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
	// OwnerWords are those of [PersonalRoleToolCheckResponse], passed through unchanged for an allowed call. It is never logged.
	OwnerWords string `json:"ownerWords,omitempty"`
}

// ValidateCall checks only bounded host-call transport data.
func (r PersonalRoleToolHostRequest) ValidateCall() error {
	if len(r.VariableCallID) > 128 || r.VariablePress && r.VariableCallID == "" || r.AttemptID == "" || r.Fence < 1 || r.ToolName == "" || len(r.ToolName) > workskillv1.MaxToolName || len(r.Arguments) > PersonalRoleToolArgumentsMax {
		return ErrInvalidPersonalRoleGrant
	}
	for name, value := range r.Arguments {
		if name == "" || len(name) > workskillv1.MaxToolArgumentName || len(value) > workskillv1.MaxToolArgumentValueBytes || strings.ContainsRune(name, 0) || strings.ContainsRune(value, 0) {
			return ErrInvalidPersonalRoleGrant
		}
	}
	encoded, err := json.Marshal(r.Arguments)
	if err != nil || len(encoded) > workskillv1.MaxCallArgsBytes {
		return ErrInvalidPersonalRoleGrant
	}
	return nil
}
