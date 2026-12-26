package workrole

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/facts"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/mcpcatalog"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// MaxInstructionsBytes bounds the instructions of a role revision (IMPL-067 B4 rev 2, item 1).
const MaxInstructionsBytes = 16 << 10

// MaxRevision is the highest revision number of a role: the range of the integer column that stores it. A number
// beyond it is refused before it is stored, never narrowed to another one.
const MaxRevision = math.MaxInt32

// MaxNameBytes bounds the display name of a role.
const MaxNameBytes = 128

var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// ValidKey reports whether key is a role, slot or template key: lower-case letters, digits, '_' and '-', starting
// with a letter, at most [workbridgev1.MaxRoleKeyBytes] bytes.
func ValidKey(key string) bool {
	return len(key) >= 1 && len(key) <= workbridgev1.MaxRoleKeyBytes && keyPattern.MatchString(key)
}

// WorkspaceRank orders the work folder modes: none < read < write; an unknown mode ranks -1.
func WorkspaceRank(mode string) int {
	switch mode {
	case workbridgev1.WorkspaceNone:
		return 0
	case workbridgev1.WorkspaceRead:
		return 1
	case workbridgev1.WorkspaceWrite:
		return 2
	}
	return -1
}

// ValidWorkspace reports whether mode is none, read or write.
func ValidWorkspace(mode string) bool { return WorkspaceRank(mode) >= 0 }

// WorkspaceCapability is the capability name a work folder mode needs on the computer: "" for none.
func WorkspaceCapability(mode string) string {
	switch mode {
	case workbridgev1.WorkspaceRead:
		return workbridgev1.CapabilityWorkspaceRead
	case workbridgev1.WorkspaceWrite:
		return workbridgev1.CapabilityWorkspaceWrite
	}
	return ""
}

var segmentPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// MCPServerDevOps is the name of the DevOps MCP server in capability names.
const MCPServerDevOps = mcpcatalog.MCPServerDevOps

// The closed catalogue of the MCP tools a role may name, and the check that no action ever passes it, live in
// [mcpcatalog]: the host reads the same list, the host service may not import the Core domain (depguard
// service-orchestrator), and Core's domain may not import the orchestration domain (core-no-new-services). The
// functions below delegate, so a role validates against exactly what the host will announce.

// ActionTool reports whether the tool name marks an action (a change), which no role may be granted.
func ActionTool(tool string) bool { return mcpcatalog.ActionTool(tool) }

// MCPAllowed reports whether the tool of the server is in the closed catalogue and is not an action.
func MCPAllowed(server, tool string) bool { return mcpcatalog.MCPAllowed(server, tool) }

// MCPCapability is the capability name of one MCP tool: "mcp:<server>:<tool>".
func MCPCapability(server, tool string) string { return mcpcatalog.MCPCapability(server, tool) }

// SkillDescription returns the one-line description of a skill (a capability a role may name or a run may be granted) and
// whether the catalogue knows it. A skill it does not know is described as unknown ([mcpcatalog.UnknownDescription]), never
// from its name (D-122). The descriptions live in [mcpcatalog] beside the closed list of tools they describe.
func SkillDescription(name string) (string, bool) { return mcpcatalog.CapabilityDescription(name) }

// ValidCapabilityGrammar reports whether name has the form of a capability name, whatever the catalogue says:
// workspace.read, workspace.write or mcp:<server>:<tool> (lower-case letters, digits, '.', '_', '-'), at most
// [workbridgev1.MaxCapabilityBytes] bytes. A host-announced or a granted name is checked by this grammar.
func ValidCapabilityGrammar(name string) bool {
	if name == "" || len(name) > workbridgev1.MaxCapabilityBytes {
		return false
	}
	switch name {
	case workbridgev1.CapabilityWorkspaceRead, workbridgev1.CapabilityWorkspaceWrite:
		return true
	}
	parts := strings.Split(name, ":")
	return len(parts) == 3 && parts[0] == "mcp" && segmentPattern.MatchString(parts[1]) && segmentPattern.MatchString(parts[2])
}

// ValidCapability reports whether a role may name the capability: its grammar holds and, for an MCP tool, the
// catalogue allows it. The workspace capabilities are not named by a role (its workspace mode implies them).
func ValidCapability(name string) bool {
	if !ValidCapabilityGrammar(name) {
		return false
	}
	parts := strings.Split(name, ":")
	if len(parts) != 3 {
		return false
	}
	return MCPAllowed(parts[1], parts[2])
}

// ValidGranted reports whether the capabilities of a run are well formed: each by the grammar, without
// duplicates, at most [workbridgev1.MaxCapabilities], and the workspace capabilities consistent with the mode.
func ValidGranted(granted []string, mode string) bool {
	if len(granted) > workbridgev1.MaxCapabilities || (mode != "" && !ValidWorkspace(mode)) {
		return false
	}
	seen := map[string]bool{}
	for _, c := range granted {
		if !ValidCapabilityGrammar(c) || seen[c] {
			return false
		}
		seen[c] = true
	}
	// A workspace capability beyond the mode is never granted.
	if seen[workbridgev1.CapabilityWorkspaceWrite] && mode != workbridgev1.WorkspaceWrite {
		return false
	}
	if seen[workbridgev1.CapabilityWorkspaceRead] && WorkspaceRank(mode) < 1 {
		return false
	}
	return true
}

// Spec is what an administrator supplies for one role revision. Capabilities are the MCP tools the role needs; the
// work folder capability follows from Workspace.
type Spec struct {
	Key  string
	Name string
	// Description says what the role does, when to use it and how it works (IMPL-071, Z8). Like Name it belongs to the role, not to a
	// revision: it is not part of the digest, and an installation sets it in place. Empty is allowed (a built-in role without one yet);
	// a role is published with one ([ValidDescription]).
	Description  string
	Instructions string
	Workspace    string
	Capabilities []string
	// Tools are the tools the role author wrote for the role: data of the revision, checked for form and size by
	// [ValidateTools], never run by Core and never a grant.
	Tools []Tool
	// Checks are the situations that test the role, written by the role author: data like the tools.
	Checks []Check
	// Skills are the skills the revision pins, each with the content of the skill revision it pins ([Skill]); checked by
	// [ValidateSkills] beside the tools of the role.
	Skills []Skill
}

// Revision is one stored, immutable revision of a role. RoleID and Revision identify it within its role; ID is the
// revision id an assembly pins and a run freezes.
type Revision struct {
	// Facts belong to the displayed role only while its digest matches.
	Facts        []facts.Fact `json:"-"`
	ID           string
	RoleID       string
	Key          string
	Name         string
	Revision     int
	Instructions string
	Workspace    string
	Capabilities []string
	// Tools are the tools written for the role; empty for a role that has none.
	Tools []Tool
	// Checks are the situations that test the role; empty for a role that has none.
	Checks []Check
	// Skills are the skills the revision pins with their content; empty for a role that has none.
	Skills []Skill
	// Description is the description of the role as it stands now: it belongs to the role, like its name, and is no part of the
	// revision (it is neither in the digest nor pinned). The readers that join the role fill it; a revision a scenario builds
	// from a spec has it only where the scenario sets it.
	Description string
	Digest      string
	CreatedAt   time.Time
}

// Normalize validates the spec and returns it with sorted, de-duplicated capabilities. It returns a
// *[user.ValidationError] naming the field.
func (s Spec) Normalize() (Spec, error) {
	if !ValidKey(s.Key) {
		return Spec{}, invalid("key", "must be lower-case letters, digits, '_' or '-', starting with a letter, at most 64 bytes")
	}
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" || len(s.Name) > MaxNameBytes || !utf8.ValidString(s.Name) {
		return Spec{}, invalid("name", "must be 1 to 128 bytes of text")
	}
	if s.Description = strings.TrimSpace(s.Description); s.Description != "" {
		if _, err := ValidDescription(s.Description); err != nil {
			return Spec{}, err
		}
	}
	if strings.TrimSpace(s.Instructions) == "" || len(s.Instructions) > MaxInstructionsBytes || !utf8.ValidString(s.Instructions) || strings.ContainsRune(s.Instructions, 0) {
		return Spec{}, invalid("instructions", "must be 1 byte to 16 KiB of text")
	}
	if !ValidWorkspace(s.Workspace) {
		return Spec{}, invalid("workspace", "must be none, read or write")
	}
	caps := slices.Clone(s.Capabilities)
	slices.Sort(caps)
	caps = slices.Compact(caps)
	// A run is granted the role's own capabilities and the one its work folder mode implies ([Revision.Required]), and
	// the grant is bounded by MaxCapabilities, so a role with a folder keeps one name for it.
	limit := workbridgev1.MaxCapabilities
	if s.Workspace != workbridgev1.WorkspaceNone {
		limit--
	}
	if len(caps) > limit {
		return Spec{}, invalid("capabilities", "too many")
	}
	for _, c := range caps {
		if !ValidCapability(c) {
			return Spec{}, invalid("capabilities", "unknown or not allowed capability "+c)
		}
	}
	if caps == nil {
		caps = []string{}
	}
	s.Capabilities = caps
	tools, err := ValidateTools(s.Tools)
	if err != nil {
		return Spec{}, invalid("tools", err.Error())
	}
	s.Tools = tools
	checks, err := ValidateChecks(s.Checks)
	if err != nil {
		return Spec{}, invalid("checks", err.Error())
	}
	s.Checks = checks
	skills, err := ValidateSkills(s.Skills, s.Tools)
	if err != nil {
		return Spec{}, invalid("skills", err.Error())
	}
	s.Skills = skills
	return s, nil
}

// Digest is the content digest of a normalized spec: the same role content always has the same digest, so an
// installation repeated with it names the same revision.
func (s Spec) Digest() string {
	raw, _ := json.Marshal(struct {
		Key          string   `json:"key"`
		Instructions string   `json:"instructions"`
		Workspace    string   `json:"workspace"`
		Capabilities []string `json:"capabilities"`
		// The tools are part of the content only when there are some, so the digest of a role without tools is the one it
		// always had and an installation repeated with it still names the same revision.
		Tools  []Tool  `json:"tools,omitempty"`
		Checks []Check `json:"checks,omitempty"`
		// The skills are part of the content by their content digests, in the order they are pinned, and only when there are
		// some, for the same reason as the tools.
		Skills []string `json:"skills,omitempty"`
	}{s.Key, s.Instructions, s.Workspace, s.Capabilities, s.Tools, s.Checks, skillDigests(s.Skills)})
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Required returns the capabilities a run of the role needs on the computer: its own and the one its work folder
// mode implies, sorted. Granted equals Required once every one is available (a missing one holds the run).
func (r Revision) Required() []string {
	out := slices.Clone(r.Capabilities)
	if c := WorkspaceCapability(r.Workspace); c != "" {
		out = append(out, c)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Grant is what a participant of a team holds of a role: the work folder mode it works with and the capabilities of
// its runs, both narrowed by the skills the owner chose for the pair (participant, role).
type Grant struct {
	// Workspace is the work folder mode: the highest of the chosen workspace skills, never above the mode of the role.
	Workspace string
	// Granted are the chosen mcp skills and the folder capability of Workspace, sorted; it passes [ValidGranted].
	Granted []string
}

// Grantable is the single rule of the skills a participant may hold in this role and of what they grant (IMPL-067
// slice 6, K20). The skills a role permits are its Capabilities, workspace.read when its folder mode is at least read
// and workspace.write when it is write; a skill outside that set is a validation error naming it. The empty set is
// valid and means no skills at all: no folder and no tool. Write implies read, so the folder mode of the pair is the
// highest chosen workspace skill and Granted carries the one capability of that mode (workspace.write alone, never
// both). The bind, the save, the copy and the run all ask this function and never repeat the rule.
func (r Revision) Grantable(skills []string) (Grant, error) {
	permitted := r.permittedSkills()
	mode := workbridgev1.WorkspaceNone
	var granted []string
	for _, c := range skills {
		if !permitted[c] {
			return Grant{}, invalid("skills", "role "+r.Key+" does not grant the skill "+c)
		}
		switch c {
		case workbridgev1.CapabilityWorkspaceRead:
			if WorkspaceRank(mode) < WorkspaceRank(workbridgev1.WorkspaceRead) {
				mode = workbridgev1.WorkspaceRead
			}
		case workbridgev1.CapabilityWorkspaceWrite:
			mode = workbridgev1.WorkspaceWrite
		default:
			granted = append(granted, c)
		}
	}
	// The mode of the pair never exceeds the mode of the role, whatever the tools of the row say.
	if WorkspaceRank(mode) > WorkspaceRank(r.Workspace) {
		return Grant{}, invalid("skills", "the skills of role "+r.Key+" exceed its work folder mode")
	}
	if c := WorkspaceCapability(mode); c != "" {
		granted = append(granted, c)
	}
	slices.Sort(granted)
	granted = slices.Compact(granted)
	if granted == nil {
		granted = []string{}
	}
	if !ValidGranted(granted, mode) {
		return Grant{}, invalid("skills", "the skills of role "+r.Key+" are not grantable")
	}
	return Grant{Workspace: mode, Granted: granted}, nil
}

// permittedSkills is the set of skills the role permits: its tools, workspace.read when its folder mode is at least read
// and workspace.write when it is write.
func (r Revision) permittedSkills() map[string]bool {
	permitted := map[string]bool{}
	for _, c := range r.Capabilities {
		// A role names tools only; its folder access is its mode. A folder capability read back among the tools of a
		// damaged or foreign row never widens the mode (F1): the two switches below alone grant a folder skill.
		if c == workbridgev1.CapabilityWorkspaceRead || c == workbridgev1.CapabilityWorkspaceWrite {
			continue
		}
		permitted[c] = true
	}
	if WorkspaceRank(r.Workspace) >= WorkspaceRank(workbridgev1.WorkspaceRead) {
		permitted[workbridgev1.CapabilityWorkspaceRead] = true
	}
	if r.Workspace == workbridgev1.WorkspaceWrite {
		permitted[workbridgev1.CapabilityWorkspaceWrite] = true
	}
	return permitted
}

// GrantableSkills is the whole set of skills [Revision.Grantable] accepts for this role, sorted: what a person may be
// offered to choose from. Grantable itself asks the same set, so the offer and the check never differ. At most
// [workbridgev1.MaxCapabilities] tools plus the two folder skills.
func (r Revision) GrantableSkills() []string {
	permitted := r.permittedSkills()
	out := make([]string, 0, len(permitted))
	for c := range permitted {
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}

// ErrDamaged marks a stored role revision that [Spec.Normalize] would never have stored: a row that skipped the checks
// of the installer. It is never offered to a person to choose skills from.
var ErrDamaged = errors.New("work role: damaged revision")

// CheckOffered reports whether a revision read back from storage may be offered as it is: its key and folder mode are
// well formed, its tools are at most the bound [Spec.Normalize] keeps (one name less beside a folder) and each is a
// grammatical MCP tool, and the whole set of skills it permits is accepted by [Revision.Grantable] as one choice. A
// revision that fails is [ErrDamaged]. The database bounds a row more loosely than the installer does (64 tools whatever
// the folder mode, any text as a tool), so the bounds the offer declares are enforced here, at the read, and never
// assumed. Whether the catalogue of tools still allows a tool is not asked: a tool the catalogue dropped is not a damage.
func (r Revision) CheckOffered() error {
	if !ValidKey(r.Key) || !ValidWorkspace(r.Workspace) {
		return fmt.Errorf("%w: role %q: key or work folder mode", ErrDamaged, r.Key)
	}
	limit := workbridgev1.MaxCapabilities
	if r.Workspace != workbridgev1.WorkspaceNone {
		limit--
	}
	if len(r.Capabilities) > limit {
		return fmt.Errorf("%w: role %s: %d tools beside the %q folder mode, at most %d", ErrDamaged, r.Key, len(r.Capabilities), r.Workspace, limit)
	}
	seen := map[string]bool{}
	for _, c := range r.Capabilities {
		// A role names tools only: its folder access is its mode, and a name twice is one the installer compacts.
		if c == workbridgev1.CapabilityWorkspaceRead || c == workbridgev1.CapabilityWorkspaceWrite || !ValidCapabilityGrammar(c) || seen[c] {
			return fmt.Errorf("%w: role %s: capability %q", ErrDamaged, r.Key, c)
		}
		seen[c] = true
	}
	if _, err := r.Grantable(r.GrantableSkills()); err != nil {
		return fmt.Errorf("%w: role %s: %w", ErrDamaged, r.Key, err)
	}
	return nil
}

func invalid(field, reason string) error { return &user.ValidationError{Field: field, Reason: reason} }
