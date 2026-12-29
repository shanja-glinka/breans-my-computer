package workbridgev1

// CapabilityWorkRoleToolsV1 is announced by an owner's computer whose Work core can store and run role tools.
const CapabilityWorkRoleToolsV1 = "work_role_tools_v1"

// CapabilityWorkRoleToolConsentV1 identifies a computer that checks foreign commands at invocation.
const CapabilityWorkRoleToolConsentV1 = "work_role_tool_consent_v1"

// CapabilityWorkRoleImageOutputV1 is announced only when the selected executor exposes per-job MCP and the verified local Work core
// supports returning a typed image for a role tool.
const CapabilityWorkRoleImageOutputV1 = "work_role_image_output_v1"

// CapabilityWorkImageGenerationV1 is announced when a live personal Work core has an image provider and can attach its result.
const CapabilityWorkImageGenerationV1 = "work_image_generation_v1"

// CapabilityWorkStagesV2 is announced by an owner's computer whose work core knows the stages of IMPL-071 (D-138): a task of
// a role is taken over once by the role named in AssemblyRole.TakeoverBy when its review rounds are used up, a delegated part
// may follow an earlier task of the same item (afterItems), and one delegation holds up to sixteen parts. Core gives the
// cooperator prompt of version 5, the marks of the stages and TakeoverBy only to such a computer; any other computer gets
// what it got before.
const CapabilityWorkStagesV2 = "work_stages_v2"

// AssemblyRoleToolArgument is one argument of a tool of a role.
type AssemblyRoleToolArgument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

// AssemblyRoleTool is one tool a role author wrote for a role: what it is for, when to use it, the one program call it is and
// its arguments. The command has `{name}` placeholders for the arguments the agent supplies; it is never run through a shell.
type AssemblyRoleTool struct {
	Name         string                     `json:"name"`
	Purpose      string                     `json:"purpose"`
	WhenToUse    string                     `json:"whenToUse"`
	Command      string                     `json:"command"`
	Arguments    []AssemblyRoleToolArgument `json:"arguments"`
	ChangesState bool                       `json:"changesState"`
	// Variables names the optional folder and required key of the isolated Wordstat command. Values never travel here.
	Variables []string `json:"variables,omitempty"`
	// Foreign marks a command whose current consent the computer checks just before running it. Nil comes from a server that does not
	// classify commands, and is no word of trust.
	Foreign *bool `json:"foreign,omitempty"`
	// ChecksResult marks a check of the result of the role, which the computer runs itself at every hand-in (D-134).
	ChecksResult bool `json:"checksResult,omitempty"`
	// ChecksBatch marks an integration check of a batch, which the computer runs itself once on the fixed version of a batch of
	// parts (IMPL-072 A7). A computer that predates it never receives it from Core with the mark, and a Core that predates it
	// never sends it.
	ChecksBatch bool `json:"checksBatch,omitempty"`
	// ImageOutputVersion selects a bounded typed image result. It is sent only to a computer that announced CapabilityWorkRoleImageOutputV1.
	ImageOutputVersion int `json:"imageOutputVersion,omitempty"`
}
