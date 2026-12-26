package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// WorkParticipantMCPName is the reserved, app-owned MCP server name of the participant catalog.
const WorkParticipantMCPName = "breans_work"

// ValidateWorkSkillTransport checks the host-issued per-turn transport before any CLI starts. An incomplete catalog never
// falls back to a final-text action, and the reserved loopback endpoint cannot be supplied as an external stdio server.
func ValidateWorkSkillTransport(t Turn) error {
	if t.WorkSkillMCPAddress == "" && t.WorkSkillMCPToken == "" && len(t.WorkSkillNames) == 0 {
		return nil
	}
	u, err := url.Parse(t.WorkSkillMCPAddress)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/mcp" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || t.WorkSkillMCPToken == "" || !validCatalog(t.WorkSkillNames) {
		return errors.New("native Work participant skills require the complete host-issued catalog and private loopback transport")
	}
	return nil
}

// validCatalog reports whether names is the exact catalog of version 1, of version 2 that adds the tool of a role, or of version 3 that adds the owner's skills.
func validCatalog(names []string) bool {
	_, ok := workskillv1.IsCatalog(names)
	return ok
}

// WorkParticipantBinding is host-held authority for one native participant call.
type WorkParticipantBinding struct {
	Ref            workskillv1.AttemptRef
	HostAttemptID  string
	HostFence      string
	HostGeneration int64
}

// WorkParticipantCall is one participant skill request with operation-specific exact JSON arguments.
type WorkParticipantCall struct {
	RequestID string
	Operation string
	Args      json.RawMessage
}

// WorkParticipantResponse is the durable result of one participant skill request.
type WorkParticipantResponse struct {
	RequestID string          `json:"request_id"`
	ReceiptID string          `json:"receipt_id,omitempty"`
	Status    string          `json:"status"`
	Effect    string          `json:"effect"`
	Code      string          `json:"code,omitempty"`
	Message   string          `json:"message,omitempty"`
	Field     string          `json:"field,omitempty"`
	TargetID  string          `json:"target_id,omitempty"`
	Recovery  []string        `json:"recovery,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	// Image is an image the answer carries beside its text: the tool server returns it as an MCP image block. It stays inside this process:
	// it is not part of the JSON of the response and never reaches the work core or a receipt.
	Image *WorkParticipantImage `json:"-"`
	// NativeImageGranted is internal to the trusted host callback; it is never returned to the model.
	NativeImageGranted bool `json:"-"`
}

// WorkParticipantImage is the bytes of an image given to the model in the answer of a tool (IMPL-071 P7: a late image of a turn that has no folder).
type WorkParticipantImage struct {
	// MIME is the type of the image, taken from its content.
	MIME string
	// Data is the image itself, at most 5 MiB.
	Data []byte
}

// WorkParticipantReceiptNotice is a bounded recovery hint from prior native calls of the same Work participant.
type WorkParticipantReceiptNotice struct {
	RequestID string   `json:"request_id"`
	ReceiptID string   `json:"receipt_id"`
	Status    string   `json:"status"`
	Effect    string   `json:"effect"`
	Code      string   `json:"code,omitempty"`
	Message   string   `json:"message,omitempty"`
	Field     string   `json:"field,omitempty"`
	TargetID  string   `json:"target_id,omitempty"`
	Recovery  []string `json:"recovery,omitempty"`
}

// WorkParticipantCaller invokes the narrow local Work participant use case with a host-held binding.
type WorkParticipantCaller interface {
	OpenParticipant(context.Context, WorkParticipantBinding, string, []string) ([]WorkParticipantReceiptNotice, error)
	ParticipantCall(context.Context, WorkParticipantBinding, WorkParticipantCall) (WorkParticipantResponse, error)
	CloseParticipant(context.Context, WorkParticipantBinding) error
	// CloseParticipantUnstarted proves through the trusted host path that no provider CLI was launched for this binding.
	CloseParticipantUnstarted(context.Context, WorkParticipantBinding) error
}

// WorkRoleToolCall is one call of work_tool: the name of a tool of the role of the attempt and the values of its arguments. It
// carries no identity; the host binds the attempt (IMPL-070 B5a, D-129).
type WorkRoleToolCall struct {
	Name      string
	Arguments map[string]string
	// NativeImageStage and GeneratedImage are populated by the host after access checks.
	NativeImageStage string
	GeneratedImage   []byte
}

// WorkRoleToolCaller runs a tool of a role at the local Work core with the host-held binding. A caller that does not implement it
// serves no work_tool.
type WorkRoleToolCaller interface {
	RoleToolCall(context.Context, WorkParticipantBinding, WorkRoleToolCall) (WorkParticipantResponse, error)
}

// WorkRoleToolServerFactory starts the fixed native Work tools of version 2: the seven of version 1 and work_tool, whose calls go to
// roleTool. Admission selects the version-2 catalog only for a run on an owner's computer that announced the capability.
type WorkRoleToolServerFactory interface {
	StartWithRoleTools(ctx context.Context, call func(context.Context, WorkParticipantCall) (WorkParticipantResponse, error), roleTool func(context.Context, WorkRoleToolCall) (WorkParticipantResponse, error)) (WorkParticipantToolSession, error)
}

// WorkFilesToolServerFactory starts the fixed native Work tools with work_prepare accepting the files an action attaches (IMPL-071 P7,
// stage 5); roleTool is nil for the catalog of version 1 and set for version 2. A factory that does not implement it offers no files.
type WorkFilesToolServerFactory interface {
	StartWithFiles(ctx context.Context, call func(context.Context, WorkParticipantCall) (WorkParticipantResponse, error), roleTool func(context.Context, WorkRoleToolCall) (WorkParticipantResponse, error)) (WorkParticipantToolSession, error)
}

// WorkToolOptions says what the work_prepare of a started catalog offers beyond the fixed actions: Files, the files an action attaches (IMPL-071 P7),
// and Decisions, the actions of the journal of decisions of the cooperator (IMPL-071, D-147), which only an attempt of the action schema coop3 has.
type WorkToolOptions struct {
	Files     bool
	Decisions bool
	// ImageGeneration advertises an image generator under the selected funding and provider route.
	ImageGeneration bool
	// OwnerQuestions enables forwarding and routing through the installed native Work tools.
	OwnerQuestions bool
	// Handoff is the property handoff of the prepared action, which only an attempt of the schemas v3 and coop4 has (IMPL-072, D-148).
	Handoff bool
	// OwnerSkills serves owner_skills, which only the catalog of version 3 has (D-251); nil offers no such tool.
	OwnerSkills WorkOwnerSkills
	// Lead offers return_part to the representative of the Work (D-246), and Engineer offers the cooperator the actions of the engineering
	// contract (D-244).
	Lead, Engineer bool
}

// WorkOwnerSkillsCall is one call of owner_skills: Action lists the skills the owner keeps on the computer, narrowed by Words, or reads
// the one whose key is Skill.
type WorkOwnerSkillsCall struct {
	RequestID string
	Action    string
	Words     string
	Skill     string
}

// WorkOwnerSkills serves owner_skills for one attempt on the host itself: the Work core never sees the call.
type WorkOwnerSkills interface {
	OwnerSkills(context.Context, WorkOwnerSkillsCall) WorkParticipantResponse
}

// WorkOptionsToolServerFactory starts the fixed native Work tools with the options of an attempt; roleTool is nil for the catalog of version 1 and set for
// version 2. A factory that does not implement it offers the journal to no attempt.
type WorkOptionsToolServerFactory interface {
	StartWithOptions(ctx context.Context, call func(context.Context, WorkParticipantCall) (WorkParticipantResponse, error), roleTool func(context.Context, WorkRoleToolCall) (WorkParticipantResponse, error), opts WorkToolOptions) (WorkParticipantToolSession, error)
}

// WorkParticipantOpened is what opening the binding of an attempt at the Work core answers: the notices of recent receipts and the action schema the
// attempt was frozen with (the empty kind for an answer that names none).
type WorkParticipantOpened struct {
	Notices    []WorkParticipantReceiptNotice
	SchemaKind string
	// RoleImageOutput is set when the role of the attempt holds a tool on this computer that returns a PNG to the model (ImageOutputVersion 1) and
	// that the owner has not refused (D-137).
	// The host gives the CLI of such an attempt its image allowance and keeps no session of it (D-156 point 6); a core that does not tell it is
	// taken to have none, and the host then drops any image of a role tool.
	RoleImageOutput bool
	// ProjectWorkspace means the CLI must use the workspace of this bound project attempt.
	ProjectWorkspace bool
	Trial            bool
	// Lead is set for the representative of the Work, Engineer while the Work has the engineering contract: what the tools of the attempt offer
	// follows them (WorkToolOptions).
	Lead, Engineer bool
}

// WorkParticipantSchemaCaller is a WorkParticipantCaller that also tells the schema of the attempt when it opens it. A caller that does not implement
// it tells none, and the attempt is offered no journal.
type WorkParticipantSchemaCaller interface {
	OpenParticipantSchema(context.Context, WorkParticipantBinding, string, []string) (WorkParticipantOpened, error)
}

// WorkParticipantToolSession is the private loopback MCP server of one active Work attempt.
type WorkParticipantToolSession interface {
	Address() string
	Token() string
	Close() error
}

// WorkParticipantToolServerFactory starts fixed native Work tools and never accepts an attempt binding from tool arguments.
type WorkParticipantToolServerFactory interface {
	Start(context.Context, func(context.Context, WorkParticipantCall) (WorkParticipantResponse, error)) (WorkParticipantToolSession, error)
}
