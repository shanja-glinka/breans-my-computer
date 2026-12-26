package workskillv1

import (
	"encoding/json"
	"slices"
	"time"
)

// The tool of a role an agent calls (IMPL-070 B5a, D-129). The catalog of version 2 is the catalog of version 1 and one more
// fixed tool, work_tool, which runs a tool the author wrote for the role of the attempt. Version 1 is not changed: a Core, a host
// and a run of before keep it, and admission selects version 2 only for a run on an owner's computer that announced
// work_role_tools_v1, so an old host never sees a name it does not know and an old Core never selects one.
const (
	// CatalogVersionV2 is the version of the catalog that has work_tool.
	CatalogVersionV2 = "work-participant-v2"
	// OperationTool is the name of the tool that runs a tool of the role of the attempt.
	OperationTool = "work_tool"
	// CatalogVersionV3 is the version of the catalog that has owner_skills as well (D-251). Admission selects it only for a role's run
	// in a personal Work on a computer that announced work_owner_skills_v1.
	CatalogVersionV3 = "work-participant-v3"
	// OperationOwnerSkills is the name of the tool that lists and reads the skills the owner keeps on the computer.
	OperationOwnerSkills = "owner_skills"

	// MaxToolName bounds the name of a tool a call names; it is the bound of a tool name of a role.
	MaxToolName = 48
	// MaxToolCallArguments bounds the arguments of one call; it is the bound of the arguments of a tool.
	MaxToolCallArguments = 16
	// MaxToolArgumentName bounds the name of an argument.
	MaxToolArgumentName = 32
	// MaxToolArgumentValueBytes bounds one value of an argument of a call.
	MaxToolArgumentValueBytes = 4 << 10
	// MaxToolOutputData bounds the encoded Data of the answer of a tool: the output the executor keeps, escaped, and the fields.
	MaxToolOutputData = 512 << 10
	// MaxToolImageBytes bounds a typed image result returned over the private local work-tool callback.
	MaxToolImageBytes = 5 << 20
	// MaxToolTurnDirBytes bounds the path of the area of the turn a call carries; a longer one is no area.
	MaxToolTurnDirBytes = 1 << 10
)

// FeatureToolTurnDirV1 is the feature a work core program names in its version answer when it takes the area of the turn with a
// call of work_tool (ToolCall.TurnDir, D-179 item 3). The host sends the field only to such a core: the socket decodes a call
// strictly, so an older core would refuse the whole call for the unknown field. It is a feature of the program, never a capability
// the computer announces to the Orchestrator.
const FeatureToolTurnDirV1 = "work_tool_turn_dir_v1"

// FeatureNativeImageV1 advertises the host callback for reserving and returning a native image.
const FeatureNativeImageV1 = "work_native_image_v1"

const (
	// NativeImageReserve asks the Work core to reserve the source before provider execution.
	NativeImageReserve = "reserve"
	// NativeImageComplete returns the provider image under the same Work attempt and source.
	NativeImageComplete = "complete"
)

// ToolRunTimeout is the time limit of one run of a tool; it is shorter than the time the CLI of the agent waits for a tool, and
// MaxToolRequestTimeout is how long the private socket of the work core serves one tool call: the run and a margin.
const (
	ToolRunTimeout        = 90 * time.Second
	MaxToolRequestTimeout = ToolRunTimeout + 30*time.Second
)

// SkillNamesV2 returns a fresh copy of the exact participant catalog of version 2: the names of version 1 and work_tool.
func SkillNamesV2() []string {
	return append(SkillNamesV1(), OperationTool)
}

// SkillNamesV3 returns a fresh copy of the exact participant catalog of version 3: the names of version 2 and owner_skills.
func SkillNamesV3() []string {
	return append(SkillNamesV2(), OperationOwnerSkills)
}

// IsCatalog reports whether names is the exact catalog of version 1, 2 or 3, and which version (empty when none).
func IsCatalog(names []string) (version string, ok bool) {
	switch {
	case slices.Equal(names, SkillNamesV1()):
		return CatalogVersionV1, true
	case slices.Equal(names, SkillNamesV2()):
		return CatalogVersionV2, true
	case slices.Equal(names, SkillNamesV3()):
		return CatalogVersionV3, true
	}
	return "", false
}

// ReportProgressTool is a native capability and does not execute a role command.
const ReportProgressTool = "report_progress"

// ToolCall is one call of work_tool: the name of a tool of the role of the attempt and the values of its arguments. It carries
// no work, role, owner, attempt or digest: the host binds the attempt and the work core finds the role.
type ToolCall struct {
	Name      string            `json:"name"`
	Arguments map[string]string `json:"arguments,omitempty"`
	// TurnDir is the absolute path of the area of the turn of the calling agent, the session folder the host made for the attempt
	// (the files a person attached lie in it). The host fills it, never the model, and only for a core that names
	// FeatureToolTurnDirV1; the work core checks it before it gives it to the tool and drops a path it cannot accept.
	TurnDir string `json:"turn_dir,omitempty"`
	// NativeImageStage is a host-only marker for a native image reserve or completion.
	NativeImageStage string `json:"native_image_stage,omitempty"`
	// GeneratedImage is the normalized provider JPEG on a native completion.
	GeneratedImage []byte `json:"generated_image,omitempty"`
}

// Codes of the answers of work_tool that are not a run.
const (
	// CodeToolRefused: the owner refused this exact command on the computer.
	CodeToolRefused = "tool_refused"
	// CodeToolUnknown: the role of the attempt has no tool of this name.
	CodeToolUnknown = "tool_unknown"
	// CodeToolArguments: the arguments do not fit the tool.
	CodeToolArguments = "tool_arguments"
	// CodeToolUnavailable: the tool could not be started, or it is not held for the owner of this work on this computer.
	CodeToolUnavailable = "tool_unavailable"
)

// ToolOutcome is the Data of the answer of a tool that ran: the exit code, the output the program wrote (bounded), and whether
// it was cut or stopped at its time limit. It reaches only the agent; the journal of the Work never holds it (D-129 item 6).
type ToolOutcome struct {
	ExitCode  int    `json:"exit_code"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated,omitempty"`
	TimedOut  bool   `json:"timed_out,omitempty"`
}

// ToolResponse is the transient answer of work_tool over the private local host callback. Image is carried only on this response;
// the durable participant receipt type [Response] has no image field.
type ToolResponse struct {
	// Status distinguishes a completed call from a refusal.
	Status CallStatus `json:"status"`
	// Effect reports whether the tool's effect is known.
	Effect Effect `json:"effect"`
	// Code is a bounded machine-readable result classification.
	Code string `json:"code,omitempty"`
	// Message is a bounded explanation without image bytes.
	Message string `json:"message,omitempty"`
	// Recovery gives bounded guidance after a refusal or unknown result.
	Recovery []string `json:"recovery,omitempty"`
	// Data is the typed metadata of the tool outcome, without its image bytes.
	Data json.RawMessage `json:"data,omitempty"`
	// Image carries a transient successful image result over the local Work callback.
	Image *ToolImage `json:"image,omitempty"`
	// NativeImageGranted is returned only to the host after it durably reserves the exact image request.
	NativeImageGranted bool `json:"native_image_granted,omitempty"`
}

// ToolImage is the bounded typed image returned by one successful work_tool call to the local host.
type ToolImage struct {
	// MIMEType is the validated content type of the image.
	MIMEType string `json:"mime_type"`
	// Data is the bounded image data, never a durable receipt or journal field.
	Data []byte `json:"data"`
}

// Encode returns the JSON of the outcome.
func (o ToolOutcome) Encode() json.RawMessage {
	raw, _ := json.Marshal(o) // a struct of an int, a string and bools always marshals
	return raw
}
