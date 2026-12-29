package loopv1

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
)

// ErrInvalid reports a value of this contract that breaks a bound or a format rule of it.
var ErrInvalid = errors.New("invalid assistant loop contract")

// Basis is the three generations an input was admitted at (IMPL-083 phase 1c §1). A new-format input and a new-format argument carry it
// with explicit zeros; a legacy input carries none and reads as nil.
type Basis struct {
	// MemoryGeneration is the erase generation of the conversation's memory when the input was admitted (D-157 item 3).
	MemoryGeneration int64 `json:"memoryGeneration"`
	// BindingGeneration is the role binding generation of the owner's member, taken even when no role is bound.
	BindingGeneration int64 `json:"bindingGeneration"`
	// PairGeneration is the generation of the agent's pair in the conversation (F7).
	PairGeneration int64 `json:"pairGeneration"`
}

// Validate reports ErrInvalid when a generation is negative.
func (b Basis) Validate() error {
	if b.MemoryGeneration < 0 || b.BindingGeneration < 0 || b.PairGeneration < 0 {
		return ErrInvalid
	}
	return nil
}

// UnmarshalJSON requires each generation to be an explicit integer, including zero.
func (b *Basis) UnmarshalJSON(raw []byte) error {
	var fields struct {
		MemoryGeneration  *int64 `json:"memoryGeneration"`
		BindingGeneration *int64 `json:"bindingGeneration"`
		PairGeneration    *int64 `json:"pairGeneration"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields.MemoryGeneration == nil || fields.BindingGeneration == nil || fields.PairGeneration == nil {
		return ErrInvalid
	}
	value := Basis{MemoryGeneration: *fields.MemoryGeneration, BindingGeneration: *fields.BindingGeneration, PairGeneration: *fields.PairGeneration}
	if err := value.Validate(); err != nil {
		return err
	}
	*b = value
	return nil
}

// ManifestTool is a restorable entry of the frozen live catalogue.
type ManifestTool struct {
	// Name is the tool name exposed to the CLI.
	Name string `json:"name"`
	// Description is the tool description exposed to the CLI.
	Description string `json:"description"`
	// SchemaVersion is the version of the argument schema.
	SchemaVersion string `json:"schemaVersion"`
	// InputSchema is the JSON Schema object sent to the CLI.
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ManifestSkill identifies an exact pinned skill revision from the Chat snapshot.
type ManifestSkill struct {
	// SkillID is the source skill's stable identity, independent of its display name.
	SkillID string `json:"skillId"`
	// Name is the pinned skill's name.
	Name string `json:"name"`
	// Revision is the pinned skill's revision number.
	Revision int64 `json:"revision"`
	// Digest identifies the contents of that skill revision.
	Digest string `json:"digest"`
}

// ManifestRole is the owner's pinned role of a chat as the session's manifest freezes it (IMPL-083 phase 1c §1): the revision and its
// digest, the binding generation the role was pinned at, its instructions and pinned skills, and the frozen grant of the same
// snapshot that the chat's own turns use.
type ManifestRole struct {
	// RevisionID names the role revision in the Chat snapshot.
	RevisionID string `json:"revisionId"`
	// Digest identifies the contents of that role revision.
	Digest string `json:"digest"`
	// BindingGeneration is the member's generation at which the role was bound.
	BindingGeneration int64 `json:"bindingGeneration"`
	// Instructions are the role instructions from the frozen snapshot.
	Instructions string `json:"instructions,omitempty"`
	// Skills is the ordered list of exact pinned skill revisions.
	Skills []ManifestSkill `json:"skills,omitempty"`
	// Grant is the frozen Chat authorization for the same role and binding.
	Grant *orchv1.PersonalRoleGrant `json:"grant,omitempty"`
}

// Validate checks that the role names one pinned revision and that its grant is the frozen grant of the same snapshot.
func (r ManifestRole) Validate() error {
	if r.RevisionID == "" || r.Digest == "" || r.BindingGeneration < 1 || r.Grant == nil || r.Grant.Validate() != nil ||
		r.Grant.RoleRevisionID != r.RevisionID || r.Grant.RoleDigest != r.Digest || r.Grant.BindingGeneration != r.BindingGeneration {
		return ErrInvalid
	}
	skills := make(map[string]bool, len(r.Skills))
	for _, skill := range r.Skills {
		if skill.SkillID == "" || skill.Name == "" || skill.Revision < 1 || skill.Digest == "" || skills[skill.SkillID] {
			return ErrInvalid
		}
		skills[skill.SkillID] = true
	}
	return nil
}

// Validate checks the manifest's generations, computer profile and role.
func (m Manifest) Validate() error {
	if m.BehaviorVersion < 0 || m.Generation < 0 || m.BindingGeneration < 0 {
		return ErrInvalid
	}
	if m.Hands && (!ComputerToolProfile(m.ToolProfile) || m.Catalog == "") {
		return ErrInvalid
	}
	if m.Role == nil {
		return nil
	}
	if m.Role.BindingGeneration != m.BindingGeneration {
		return ErrInvalid
	}
	return m.Role.Validate()
}

// CheckInput verifies the input against its explicit delivery kind (IMPL-083 phase 1c §1).
func CheckInput(kind string, m Manifest, basis *Basis) error {
	if !UsesToolCatalogue(kind) {
		return ErrInvalid
	}
	if basis == nil || basis.Validate() != nil || m.Validate() != nil || m.Generation != basis.PairGeneration ||
		m.BindingGeneration != basis.BindingGeneration || m.SystemPrompt == "" || len(m.SystemPrompt) > MaxSystemPromptBytes ||
		m.Executor == "" || m.Model == "" || m.BehaviorVersion < 1 || m.BehaviorDigest == "" {
		return ErrInvalid
	}
	if !m.completeCatalogue() || (kind == CommandInputAssignment) != assignmentToolProfile(m.ToolProfile) {
		return ErrInvalid
	}
	if digest, err := m.ComputeDigest(); err != nil || digest != m.Digest {
		return ErrInvalid
	}
	return nil
}

const (
	// ToolProfileText offers the ordinary assistant tools, rich_check and text reads.
	ToolProfileText = "text_v1"
	// ToolProfileComputer adds computer_task when the chosen Chat route can run a helper.
	ToolProfileComputer = "computer_v1"
	// ToolProfileAssignmentText adds choices, watch assignments and assignment_notice.
	ToolProfileAssignmentText = "f3_text_v1"
	// ToolProfileAssignmentComputer adds the computer helper to the Assignment tool catalogue.
	ToolProfileAssignmentComputer = "f3_computer_v1"
	// ToolProfileGroupText is the catalogue of a group turn: say, react, mood and the text reads. It supports optional thought recording and no assignments,
	// computer or assignment_notice tool (IMPL-083 phase 5 G3).
	ToolProfileGroupText = "group_text_v1"
)

// ThoughtSchemaVersion identifies a remember tool that accepts conclusions (D-256).
const ThoughtSchemaVersion = "2"

// RequiredTools returns every tool required by a supported frozen catalogue
// profile. An unknown profile returns nil.
func RequiredTools(profile string) []string {
	names := []string{ToolSay, ToolReact, ToolMood, ToolRemember, ToolAssignments, ToolRichCheck, ToolListResources, ToolReadMessage, ToolReadAttachment}
	switch profile {
	case ToolProfileText:
		return names
	case ToolProfileComputer:
		return append(append(names, ToolComputerTask), TelegramToolNames()...)
	case ToolProfileAssignmentText:
		return append(names, ToolAssignmentNotice)
	case ToolProfileAssignmentComputer:
		return append(append(names, ToolComputerTask, ToolAssignmentNotice), TelegramToolNames()...)
	case ToolProfileGroupText:
		return []string{ToolSay, ToolReact, ToolMood, ToolRichCheck, ToolListResources, ToolReadMessage, ToolReadAttachment}
	default:
		return nil
	}
}

// TelegramToolProfile reports whether a catalogue includes the Telegram tools: the profiles of the owner's personal assistant on the
// owner's computer, the same ones that carry computer_task. A group turn and a text-only catalogue never have them.
func TelegramToolProfile(profile string) bool { return ComputerToolProfile(profile) }

// ComputerToolProfile reports whether a catalogue includes computer_task and its frozen bounds.
func ComputerToolProfile(profile string) bool {
	return profile == ToolProfileComputer || profile == ToolProfileAssignmentComputer
}

func assignmentToolProfile(profile string) bool {
	return profile == ToolProfileAssignmentText || profile == ToolProfileAssignmentComputer
}

func (m Manifest) completeCatalogue() bool {
	want := RequiredTools(m.ToolProfile)
	computer := ComputerToolProfile(m.ToolProfile)
	if m.Catalog == "" || want == nil ||
		computer && m.HelperTextLimitRunes <= 0 || !computer && m.HelperTextLimitRunes != 0 {
		return false
	}
	names := make(map[string]bool, len(m.Tools))
	for _, tool := range m.Tools {
		// The summary and the skill tools are optional: an input frozen before them stays complete (IMPL-085).
		optional := tool.Name == ToolTranscribeAudio && slices.Contains(want, ToolReadAttachment) || tool.Name == ToolGitHub && (m.ToolProfile == ToolProfileText || m.ToolProfile == ToolProfileComputer || m.ToolProfile == ToolProfileGroupText) || tool.Name == ToolSummary && SummaryToolAllowed(m.ToolProfile) || IsSkillTool(tool.Name) && SkillToolProfile(m.ToolProfile)
		optional = optional || tool.Name == ToolGenerateImage && GenerationToolProfile(m.ToolProfile) || tool.Name == ToolTeamWork && TeamWorkToolProfile(m.ToolProfile)
		optional = optional || (tool.Name == ToolCalendar || tool.Name == ToolMail || tool.Name == ToolService) && CalendarToolProfile(m.ToolProfile)
		optional = optional || tool.Name == ToolSearchChat && SearchChatToolProfile(m.ToolProfile)
		optional = optional || tool.Name == ToolPersonCard && PersonCardToolProfile(m.ToolProfile)
		optional = optional || m.ToolProfile == ToolProfileGroupText && tool.Name == ToolRemember && tool.SchemaVersion == ThoughtSchemaVersion
		optional = optional || tool.Name == ToolVariables && computer
		optional = optional || tool.Name == ToolBreans && BreansToolProfile(m.ToolProfile)
		if (!optional && !slices.Contains(want, tool.Name)) || tool.Description == "" || tool.SchemaVersion == "" || len(tool.InputSchema) == 0 || names[tool.Name] {
			return false
		}
		names[tool.Name] = true
	}
	for _, name := range want {
		if !names[name] {
			return false
		}
	}
	return true
}

// BindHelperTextLimits freezes the limits of a computer_task call from its
// admitted input manifest. Arguments from the model supply neither limit.
func (a *ActRequest) BindHelperTextLimits(m Manifest) error {
	if a.Tool != ToolComputerTask || !ComputerToolProfile(m.ToolProfile) || m.HelperTextLimitRunes <= 0 {
		return ErrInvalid
	}
	a.HelperTextLimitRunes = m.HelperTextLimitRunes
	a.HelperTextLimitBytes = computerTextLimitBytes(m.HelperTextLimitRunes)
	return nil
}

func computerTextLimitBytes(maxRunes int) int {
	// Clamp before multiplication. A valid UTF-8 rune occupies at most UTFMax bytes.
	return min(maxRunes, ComputerResultMaxBytes/utf8.UTFMax) * utf8.UTFMax
}

// maxSteerTurnID bounds the provider turn id a group reaction names.
const maxSteerTurnID = 256

// steerTurnValid reports whether the frozen turn of an input is absent, or names a turn for a reaction (IMPL-083 phase 5 M03). A reaction
// of a group turn (group_text_v1) must name its frozen turn and the thread of that turn: without the turn a host would take the reaction
// for a new input and could start a turn (IMPL-083 phase 5 R2-ORCH-12), and a turn id alone does not prove the thread (R3-ORCH-10). Other
// reactions keep their bytes without one. The first input of the frozen turn is required for a group reaction too: without it a host could
// not tell a turn that began with another input from the frozen one (FIN-MSG-08). A group reaction without a frozen turn is the idle
// turn of a burst (D-200 item 5): the host gives it a turn of its own and never steers it into a running one.
func (i Input) steerTurnValid(m Manifest) bool {
	if i.SteerTurnID == "" {
		return i.SteerThreadID == "" && i.SteerFirstOfTurn == ""
	}
	group := m.ToolProfile == ToolProfileGroupText
	return i.Kind == KindReaction && steerIDValid(i.SteerTurnID, false) && steerIDValid(i.SteerThreadID, !group) &&
		steerIDValid(i.SteerFirstOfTurn, !group)
}

// steerIDValid reports whether one id of a frozen turn is bounded printable text; empty passes only when optional.
func steerIDValid(id string, optional bool) bool {
	if id == "" {
		return optional
	}
	return len(id) <= maxSteerTurnID && utf8.ValidString(id) && !strings.ContainsFunc(id, unicode.IsControl)
}

// ValidateFormat checks the accepted format at intake: a request names a frozen tool catalogue kind, and an empty kind is refused.
func (r InputRequest) ValidateFormat() error {
	kind := r.CommandKind
	if err := r.Input.checkAssignment(kind, r.Manifest); err != nil {
		return err
	}
	if !r.Input.steerTurnValid(r.Manifest) || !r.Input.imageValid(r.Manifest) ||
		r.Input.HandsOff != "" && r.Input.HandsOff != HandsNotAsked {
		return ErrInvalid
	}
	return CheckInput(kind, r.Manifest, r.Input.Basis)
}

// ValidateFormat checks the command arguments against their outer kind and both copies of the basis.
func (a InputArgs) ValidateFormat(kind string) error {
	if err := a.Input.checkAssignment(kind, a.Manifest); err != nil {
		return err
	}
	if !a.Input.steerTurnValid(a.Manifest) || !a.Input.imageValid(a.Manifest) ||
		a.Input.HandsOff != "" && a.Input.HandsOff != HandsNotAsked {
		return ErrInvalid
	}
	if err := CheckInput(kind, a.Manifest, a.Input.Basis); err != nil {
		return err
	}
	if a.Basis == nil || *a.Basis != *a.Input.Basis {
		return ErrInvalid
	}
	return nil
}

// ValidateClaim checks the protected claim identity in addition to the frozen
// format. A host uses the inbox ID for reports and keeps the input ID for write
// scope, even when both were assigned the same UUID.
func (a InputArgs) ValidateClaim(kind, hostCommandID string) error {
	if err := a.ValidateFormat(kind); err != nil {
		return err
	}
	if hostCommandID == "" || a.HostCommandID != hostCommandID || a.Fence < 1 || a.Input.CommandID == "" {
		return ErrInvalid
	}
	return nil
}

// LegacyDigest reproduces the digest a manifest carried before the basis (IMPL-083 phase 1c): sha256 over the system prompt, the
// executor, the model, the effort and the five legacy tools, joined with NUL bytes. A frozen legacy input keeps the digest it was
// written with, and this function only verifies it.
func LegacyDigest(systemPrompt, executor, model, effort string) string {
	fields := []string{systemPrompt, executor, model, effort, ToolSay, ToolReact, ToolMood, ToolRemember, ToolAssignments}
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ComputeDigest hashes the canonical JSON of a protected manifest with its Digest field
// empty. It preserves tool order, normalizes schema object key order and number spelling, and includes explicit
// zero generations even when no role is bound.
func (m Manifest) ComputeDigest() (string, error) {
	m.Digest = ""
	m.Tools = append([]ManifestTool(nil), m.Tools...)
	for i := range m.Tools {
		var schema map[string]any
		raw := m.Tools[i].InputSchema
		if !json.Valid(raw) {
			return "", ErrInvalid
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&schema); err != nil || schema == nil {
			return "", ErrInvalid
		}
		normalized, err := normalizeSchemaNumbers(schema)
		if err != nil {
			return "", err
		}
		canonical, err := json.Marshal(normalized)
		if err != nil {
			return "", err
		}
		m.Tools[i].InputSchema = canonical
	}
	raw, err := json.Marshal(struct {
		Manifest
		BindingGeneration int64 `json:"bindingGeneration"`
	}{Manifest: m, BindingGeneration: m.BindingGeneration})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Operations of computer_task (IMPL-083 phase 1c §3). The two are mutually exclusive: start carries a goal, status carries the helper
// task id that an earlier start returned.
const (
	// ComputerOpStart hands a goal to a helper run on the owner's computer.
	ComputerOpStart = "start"
	// ComputerOpStatus asks for the state of the helper run that an earlier start named.
	ComputerOpStatus = "status"
	// ComputerOpContinue starts another leg of an existing job with the owner's new goal.
	ComputerOpContinue = "continue"
	// ComputerOpStop asks to stop an existing job.
	ComputerOpStop = "stop"
)

// ComputerTaskArgs are the arguments of the [ToolComputerTask] tool: exactly one operation, with only its own fields.
type ComputerTaskArgs struct {
	// Op is one of [ComputerOpStart], [ComputerOpStatus], [ComputerOpContinue] or [ComputerOpStop].
	Op string `json:"op"`
	// Goal is the text that a start or continuation hands over.
	Goal string `json:"goal,omitempty"`
	// Title is the optional owner-facing title of a newly started job.
	Title string `json:"title,omitempty"`
	// Constraints are the bounds the owner set for the goal; empty for status.
	Constraints string `json:"constraints,omitempty"`
	// HelperTaskID names the helper or job that status, continue or stop acts on.
	HelperTaskID string `json:"helperTaskId,omitempty"`
	// Skills are the refs of the skills a start runs by, each one the turn read with skill_read in this session (D-195 item 12).
	Skills []string `json:"skills,omitempty"`
	// SkillReads prove each of Skills was read in this session: the computer adds them from its own record of the skill_read calls
	// of the thread, and refuses a model that writes them (IMPL-085).
	SkillReads []SkillReadProof `json:"skillReads,omitempty"`
}

// MaxComputerTaskSkills bounds the skills one computer task runs by.
const MaxComputerTaskSkills = 4

const (
	// ComputerJobTitleMaxRunes bounds an owner-facing title.
	ComputerJobTitleMaxRunes = 60
	// ComputerJobsActivePerHost bounds the jobs one owner may run on one computer.
	ComputerJobsActivePerHost = 2
	// ComputerJobLegsMax bounds the number of legs before the owner has to intervene.
	ComputerJobLegsMax = 12
	// ComputerJobRunBudget bounds the accumulated execution time between owner decisions.
	ComputerJobRunBudget = 4 * time.Hour
	// ComputerJobLegDeadline bounds the lifetime of an individual leg including time queued.
	ComputerJobLegDeadline = 24 * time.Hour
	// ComputerJobWaitMax bounds the wait for a provider limit or the computer.
	ComputerJobWaitMax = 8 * 24 * time.Hour
	// ComputerJobRetention bounds how long a job's folder can be continued after its last leg.
	ComputerJobRetention = 14 * 24 * time.Hour
	// ReasonJobOtherComputer reports that the operation was offered on another computer.
	ReasonJobOtherComputer = "job_other_computer"
	// ReasonJobRunning reports that a job already has an active leg.
	ReasonJobRunning = "job_running"
)

// HelperForeign treats missing evidence from an older computer or server as a foreign read.
func HelperForeign(mark *bool) bool {
	return mark == nil || *mark
}

// ComputerJobRunReport carries host evidence outside the model output of a helper run.
type ComputerJobRunReport struct {
	// ReadForeign is the host's evidence for one helper run. A missing mark never proves a clean run.
	ReadForeign *bool `json:"readForeign,omitempty"`
	// RanMS excludes time queued and spent delivering results. Nil means the runtime could not be measured.
	RanMS *int64 `json:"ranMs,omitempty"`
}

// JobTitle returns the explicit title or the first 60 characters of the goal.
func (a ComputerTaskArgs) JobTitle() string {
	title := strings.TrimSpace(a.Title)
	if title == "" {
		title = strings.TrimSpace(a.Goal)
	}
	runes := []rune(title)
	return string(runes[:min(len(runes), ComputerJobTitleMaxRunes)])
}

// The bounds of the files a helper with a working folder returns to the owner's chat (IMPL-085): the defaults of the files of an agent
// result (conversation.DefaultResultFiles and DefaultResultFileBytes). The computer keeps a file past them and the owner is told where.
const (
	// HelperFilesMax bounds the files one helper returns.
	HelperFilesMax = 4
	// HelperFileMaxBytes bounds the bytes of one file that goes inside the result.
	HelperFileMaxBytes = 256 << 10
	// HelperStreamFileMaxBytes bounds a file the computer streams to Core before the result (workfilesv1.MaxFileBytes, which a
	// test keeps equal); Core holds it to its own MEDIA_MAX_BYTES too. It is the limit of this route whatever MEDIA_MAX_BYTES is
	// raised to: the passport of a helper, the file stream and the proxy in front of it carry this bound.
	HelperStreamFileMaxBytes = 25 << 20
	// HelperFilesFolder is the folder of the working folder whose files go to the owner.
	HelperFilesFolder = "out"
	// HelperSkillsFolder is the folder of the working folder the skills of the owner's computer are copied into.
	HelperSkillsFolder = "skills"
)

// maxSkillReadInputs bounds the inputs one proof of a skill read names.
const maxSkillReadInputs = 64

// SkillReadProof names the skill_read call that read a skill in this session: the inputs of its turn and its action key. Messenger finds
// the read it kept under them; the computer never states what the read returned.
type SkillReadProof struct {
	// Ref is the skill that was read.
	Ref string `json:"ref"`
	// CommandIDs are the inputs of the turn of the read, as its read request named them.
	CommandIDs []string `json:"commandIds"`
	// ActionKey is the key of the read call.
	ActionKey string `json:"actionKey"`
	// Digest is, for a skill of the owner's computer, the "sha256:<hex>" of the text the computer read and handed over; the helper
	// runs only by a copy of that same text (IMPL-085). Empty for a skill of Breans, whose revision Messenger keeps itself.
	Digest string `json:"digest,omitempty"`
}

// ValidComputerSkillDigest reports whether d is the digest of a text a computer read: "sha256:" and 64 lowercase hex digits.
func ValidComputerSkillDigest(d string) bool {
	digits, ok := strings.CutPrefix(d, "sha256:")
	return ok && len(digits) == 64 && strings.Trim(digits, "0123456789abcdef") == ""
}

// UnmarshalJSON checks field presence before decoding a computer_task argument,
// so empty foreign fields and model-supplied receipt metadata are refused.
func (a *ComputerTaskArgs) UnmarshalJSON(raw []byte) error {
	if len(raw) > MaxArgumentsBytes {
		return ErrInvalid
	}
	type args ComputerTaskArgs
	var value args
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	for name, raw := range fields {
		if bytes.Equal(raw, []byte("null")) {
			return ErrInvalid
		}
		switch {
		case name == "op":
		case value.Op == ComputerOpStart && (name == "goal" || name == "title" || name == "constraints" || name == "skills" || name == "skillReads"):
		case value.Op == ComputerOpContinue && (name == "goal" || name == "helperTaskId"):
		case (value.Op == ComputerOpStatus || value.Op == ComputerOpStop) && name == "helperTaskId":
		default:
			return ErrInvalid
		}
	}
	if err := ComputerTaskArgs(value).Validate(); err != nil {
		return err
	}
	*a = ComputerTaskArgs(value)
	return nil
}

// Validate reports ErrInvalid unless the arguments carry exactly one operation with only its own fields.
func (a ComputerTaskArgs) Validate() error {
	if a.Op == ComputerOpStart {
		if a.Goal == "" || a.HelperTaskID != "" || utf8.RuneCountInString(a.Title) > ComputerJobTitleMaxRunes || a.validSkills() != nil {
			return ErrInvalid
		}
		return nil
	}
	if a.HelperTaskID == "" || a.Title != "" || a.Constraints != "" || len(a.Skills) != 0 || len(a.SkillReads) != 0 {
		return ErrInvalid
	}
	if (a.Op == ComputerOpContinue && a.Goal != "") || ((a.Op == ComputerOpStatus || a.Op == ComputerOpStop) && a.Goal == "") {
		return nil
	}
	return ErrInvalid
}

// validSkills checks the skills of a start: at most [MaxComputerTaskSkills] distinct well-formed refs, and at most one proof for each of
// them with a complete action key. A start without proofs is valid here; Messenger requires the proof of every skill.
func (a ComputerTaskArgs) validSkills() error {
	if len(a.Skills) > MaxComputerTaskSkills || len(a.SkillReads) > len(a.Skills) {
		return ErrInvalid
	}
	seen := make(map[string]bool, len(a.Skills))
	for _, ref := range a.Skills {
		if !skillcatalogv1.ValidRef(ref) || seen[ref] {
			return ErrInvalid
		}
		seen[ref] = true
	}
	proved := make(map[string]bool, len(a.SkillReads))
	for _, p := range a.SkillReads {
		thread, rest, ok := strings.Cut(p.ActionKey, ":")
		turn, call, complete := strings.Cut(rest, ":")
		if !seen[p.Ref] || proved[p.Ref] || !ok || !complete || thread == "" || turn == "" || call == "" ||
			len(p.CommandIDs) == 0 || len(p.CommandIDs) > maxSkillReadInputs || slices.Contains(p.CommandIDs, "") ||
			skillcatalogv1.IsComputerRef(p.Ref) != (p.Digest != "") || p.Digest != "" && !ValidComputerSkillDigest(p.Digest) {
			return ErrInvalid
		}
		proved[p.Ref] = true
	}
	return nil
}

// Statuses of a helper run as a receipt reports them (IMPL-083 phase 1c §3). A first receipt fixes the helper task id; its status may move
// from pending to a terminal one.
const (
	// HelperPending means the host's bounded wait ended before the helper run finished.
	HelperPending = "pending"
	// HelperUnknown means the external effect of the helper run may have happened, and its outcome is not known.
	HelperUnknown = "unknown"
	// HelperDelivering means the job finished computing and is still delivering its result.
	HelperDelivering = "delivering"
	// HelperCompleted means the helper run finished and its summary is attached.
	HelperCompleted = "completed"
	// HelperFailed means the helper run finished without a result; the receipt's reason says why.
	HelperFailed = "failed"
)

// Pilot limits of the helper runs (IMPL-083 phase 1c §3).
const (
	// ComputerTasksActivePerTurn is the concurrent limit. Another helper can start when its predecessor finishes.
	ComputerTasksActivePerTurn = 1
	// ComputerTaskRequestsMax is the accepted helper request limit across a parent turn, including steer inputs.
	// Status and exact replays consume no new slot.
	ComputerTaskRequestsMax = 4
	// ComputerResultMaxBytes bounds UTF-8 bytes of text delivered from a helper, subject also to the ordinary Chat limit.
	ComputerResultMaxBytes = 8 << 10
)

// HelperBarrierAwaitingHost means the owner acknowledged the unknown outcome and
// the originating computer still has to prove closure.
const HelperBarrierAwaitingHost = "awaiting_host_closure"

// HelperBarrierAwaitingCheck means the send barrier awaits proof of the outcome
// or the owner's acknowledgement together with proof of closure.
const HelperBarrierAwaitingCheck = "awaiting_effect_check"

// ValidateHelper bounds Text, the sole model-facing output, by the frozen Chat limit
// and the pilot cap. Completed receipts mirror it in Summary. Helper remarks are
// disallowed because the ordinary host action renderer would append them to Text.
func (r ActReceipt) ValidateHelper() error {
	if r.HelperTaskID == "" || r.Status != ActApplied || r.HelperTextLimitBytes < 1 || r.HelperTextLimitBytes > ComputerResultMaxBytes ||
		r.Text == "" || len(r.Text) > r.HelperTextLimitBytes || !utf8.ValidString(r.Text) ||
		len(r.Remarks) != 0 || slices.Contains(r.ReceiptIDs, "") {
		return ErrInvalid
	}
	switch r.HelperStatus {
	case HelperPending, HelperDelivering:
		if r.Summary == "" && r.Reason == "" && r.BarrierReason == "" {
			return nil
		}
	case HelperCompleted:
		if r.Summary == r.Text && r.Reason == "" && r.BarrierReason == "" {
			return nil
		}
	case HelperFailed:
		if r.Summary == "" && r.Reason != "" && r.BarrierReason == "" {
			return nil
		}
	case HelperUnknown:
		if r.Summary == "" && (r.BarrierReason == "" || r.BarrierReason == HelperBarrierAwaitingHost || r.BarrierReason == HelperBarrierAwaitingCheck) {
			return nil
		}
	}
	return ErrInvalid
}

// ValidateFor checks a computer_task reply against the original tool and its
// frozen output limit, including replies with no helper fields at all.
func (r ActReceipt) ValidateFor(in ActRequest) error {
	if in.Tool != ToolComputerTask {
		return nil
	}
	if in.HelperTextLimitRunes <= 0 || in.HelperTextLimitBytes != computerTextLimitBytes(in.HelperTextLimitRunes) ||
		r.Text == "" || len(r.Text) > in.HelperTextLimitBytes || !utf8.ValidString(r.Text) ||
		utf8.RuneCountInString(r.Text) > in.HelperTextLimitRunes || len(r.Remarks) != 0 {
		return ErrInvalid
	}
	if r.Status == ActRefused {
		return nil
	}
	if r.HelperTextLimitBytes != in.HelperTextLimitBytes {
		return ErrInvalid
	}
	return r.ValidateHelper()
}

// UnmarshalJSON validates helper output before either service or host can use
// it. Ordinary receipts retain their existing decoding and rendering.
func (r *ActReceipt) UnmarshalJSON(raw []byte) error {
	type receipt ActReceipt
	var value receipt
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	out := ActReceipt(value)
	if out.HelperStatus != "" || out.HelperTaskID != "" || out.Summary != "" ||
		out.HelperTextLimitBytes != 0 || len(out.ReceiptIDs) != 0 || out.Reason != "" || out.BarrierReason != "" {
		if err := out.ValidateHelper(); err != nil {
			return err
		}
	}
	*r = out
	return nil
}

// ToolSummary is the tool an asked turn hands its conversation summary over by (D-164 item 2). A catalogue offers it only to a turn whose
// frozen spec asks for the summary; it is never required, and it publishes nothing.
const ToolSummary = "summary"

// SummaryArgs are the arguments of [ToolSummary]: the summary in the handoff form of the context upkeep instructions.
type SummaryArgs struct {
	Text string `json:"text"`
}

// Validate reports whether the summary has text; the Messenger checks its form and size when it keeps it.
func (a SummaryArgs) Validate() error {
	if strings.TrimSpace(a.Text) == "" {
		return ErrInvalid
	}
	return nil
}

// SummaryToolAllowed reports whether a catalogue profile may carry the summary tool: the ordinary personal profiles only. A group turn
// and an assignment catalogue never get it (D-164 item 4).
func SummaryToolAllowed(profile string) bool {
	return profile == ToolProfileText || profile == ToolProfileComputer
}
