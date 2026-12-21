package workrole

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// The skills a role revision pins (IMPL-071, D-140). A skill is a procedure kept apart from a role: a name, a line that says
// when to use it, a text and, when it needs them, tools of the same form as the tools of a role. A role revision holds a
// SNAPSHOT of each skill it pins, so the revision stays immutable and whole: a later revision of the skill changes nothing
// under it, and whoever may use the role revision has its skills with it. This word is not the "skills" of [Revision.Grantable]
// (the capabilities an owner chose for a participant): those grant access, a pinned skill grants nothing, it is text and tools
// of the role.
const (
	// MaxSkills bounds the skills one role revision pins.
	MaxSkills = 8
	// SkillsCeiling is the skills one stored role revision pins, as a read holds them: the value of [MaxSkills] when it was
	// set (IMPL-076, F04). It only grows; a lowered MaxSkills never lowers it.
	SkillsCeiling = 8
	// MaxSkillNameBytes bounds the name of a skill.
	MaxSkillNameBytes = 128
	// MaxSkillDescriptionBytes bounds the line that says when to use a skill.
	MaxSkillDescriptionBytes = 2048
	// MaxSkillBodyBytes bounds the text of one skill.
	MaxSkillBodyBytes = 32 << 10
	// MaxSkillsBodyBytes bounds the texts of the skills of one role revision together: with the instructions of the role, the
	// work data and the persona they must fit the system prompt of a run.
	MaxSkillsBodyBytes = 48 << 10
)

// The codes of the rules the skills of a role break. They are machine names, never the text of a skill.
const (
	// CodeSkillsInvalid: a skill is not well formed (a blank name or text, a size above its bound, a missing identifier), or
	// one skill is pinned twice.
	CodeSkillsInvalid = "skills_invalid"
	// CodeSkillsTooMany: more skills than [MaxSkills].
	CodeSkillsTooMany = "skills_too_many"
	// CodeSkillsTooLarge: the texts of the skills together are above [MaxSkillsBodyBytes].
	CodeSkillsTooLarge = "skills_too_large"
	// CodeSkillToolClash: a tool of a skill has the name of a tool of the role or of another skill.
	CodeSkillToolClash = "skill_tool_clash"
	// CodeSkillToolsTooMany: the tools of the role and of its skills together are more than [MaxTools], or larger encoded than
	// [MaxToolsBytes].
	CodeSkillToolsTooMany = "skill_tools_too_many"
)

// Skill is a skill as a role revision pins it: the identifiers of the skill and of its revision, and the content of that
// revision. Digest is the content digest of the skill revision; the digest of the role covers it.
type Skill struct {
	SkillID     string `json:"skillId"`
	RevisionID  string `json:"revisionId"`
	Key         string `json:"key"`
	Revision    int    `json:"revision"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body"`
	Tools       []Tool `json:"tools,omitempty"`
	Digest      string `json:"digest"`
}

// ErrSkills reports skills that break the rules of a role; see [SkillsError] for the code of the rule.
var ErrSkills = errors.New("work role: skills are not valid")

// SkillsError is the first rule the skills of a role break: its code and a reason about the form. Name is the name of the
// tool a clash is about, empty for every other rule; it is a name the owner wrote, safe to show to that owner.
type SkillsError struct {
	Code   string
	Reason string
	Name   string
}

// Error implements error.
func (e *SkillsError) Error() string {
	return "work role: skills are not valid: " + e.Code + ": " + e.Reason
}

// Unwrap makes every skills error an [ErrSkills].
func (e *SkillsError) Unwrap() error { return ErrSkills }

// ValidSkillContent reports the first rule of form the content of one skill breaks, or nil: a name of 1 to
// [MaxSkillNameBytes] bytes on one line, a description of 1 to [MaxSkillDescriptionBytes] bytes, a text of 1 byte to
// [MaxSkillBodyBytes], all valid text without NUL, and tools that pass [ValidateTools]. It returns the tools normalized.
func ValidSkillContent(name, description, body string, tools []Tool) ([]Tool, error) {
	if !okText(name, 1, MaxSkillNameBytes) || strings.ContainsAny(name, "\r\n") {
		return nil, &SkillsError{Code: CodeSkillsInvalid, Reason: fmt.Sprintf("a skill needs a name of 1 to %d bytes on one line", MaxSkillNameBytes)}
	}
	if !okText(description, 1, MaxSkillDescriptionBytes) {
		return nil, &SkillsError{Code: CodeSkillsInvalid, Reason: fmt.Sprintf("a skill needs a line that says when to use it, at most %d bytes", MaxSkillDescriptionBytes)}
	}
	if !okText(body, 1, MaxSkillBodyBytes) {
		return nil, &SkillsError{Code: CodeSkillsInvalid, Reason: fmt.Sprintf("a skill needs a text of at most %d bytes", MaxSkillBodyBytes)}
	}
	checked, err := ValidateTools(tools)
	if err != nil {
		return nil, err
	}
	return checked, nil
}

// ValidateSkills checks the skills a role pins beside the tools of the role itself and returns them with their tools
// normalized: at most [MaxSkills]; each well formed ([ValidSkillContent]) with the identifiers of the skill and of its revision
// and a digest; no skill twice; the texts together at most [MaxSkillsBodyBytes]; the names of the tools unique across the role
// and its skills, and all of them together at most [MaxTools], the bound the owner's computer keeps for the tools of one role.
// The error is a *[SkillsError] or, for the form of a tool, a *[ToolsError].
func ValidateSkills(skills []Skill, roleTools []Tool) ([]Skill, error) {
	if len(skills) > MaxSkills {
		return nil, &SkillsError{Code: CodeSkillsTooMany, Reason: fmt.Sprintf("at most %d skills", MaxSkills)}
	}
	out := make([]Skill, 0, len(skills))
	seenSkill := map[string]bool{}
	seenTool := map[string]bool{}
	for _, t := range roleTools {
		seenTool[t.Name] = true
	}
	total, tools := 0, len(roleTools)
	for _, s := range skills {
		if s.SkillID == "" || s.RevisionID == "" || s.Digest == "" || s.Revision < 1 || !utf8.ValidString(s.Key) || len(s.Key) > MaxSkillNameBytes {
			return nil, &SkillsError{Code: CodeSkillsInvalid, Reason: "a pinned skill names its skill, its revision and its digest"}
		}
		if seenSkill[s.SkillID] {
			return nil, &SkillsError{Code: CodeSkillsInvalid, Reason: "a skill is pinned once"}
		}
		seenSkill[s.SkillID] = true
		checked, err := ValidSkillContent(s.Name, s.Description, s.Body, s.Tools)
		if err != nil {
			return nil, err
		}
		for _, t := range checked {
			if seenTool[t.Name] {
				return nil, &SkillsError{Code: CodeSkillToolClash, Reason: "a tool of a skill has the name of another tool of the role", Name: t.Name}
			}
			seenTool[t.Name] = true
		}
		tools += len(checked)
		total += len(s.Body)
		s.Tools = checked
		if len(checked) == 0 {
			s.Tools = nil
		}
		out = append(out, s)
	}
	if total > MaxSkillsBodyBytes {
		return nil, &SkillsError{Code: CodeSkillsTooLarge, Reason: fmt.Sprintf("the texts of the skills together are at most %d bytes", MaxSkillsBodyBytes)}
	}
	if tools > MaxTools {
		return nil, &SkillsError{Code: CodeSkillToolsTooMany, Reason: fmt.Sprintf("the tools of the role and of its skills together are at most %d", MaxTools)}
	}
	// The owner's computer stores the tools of a role as one set and checks that set by [ValidateTools]: a set it refuses is
	// dropped whole. So the set is checked here as the computer will check it, its encoded size included.
	merged := slices.Clone(roleTools)
	for _, s := range out {
		merged = append(merged, s.Tools...)
	}
	if _, err := ValidateTools(merged); err != nil {
		return nil, &SkillsError{Code: CodeSkillToolsTooMany, Reason: fmt.Sprintf("the tools of the role and of its skills together are at most %d and %d bytes encoded", MaxTools, MaxToolsBytes)}
	}
	return out, nil
}

// EffectiveTools returns the tools an agent of the role has: the tools written for the role, then the tools of its skills in
// the order the skills are pinned. It is what the owner's computer stores and runs for the role and what the result checks are
// taken from; the names are unique by [ValidateSkills].
func (r Revision) EffectiveTools() []Tool {
	out := slices.Clone(r.Tools)
	for _, s := range r.Skills {
		out = append(out, s.Tools...)
	}
	return out
}

// SkillsSection writes the skills of a role as the part of the system prompt that follows the instructions of the role: for
// each skill its name, when to use it and its text between the marks of that skill, so a heading inside a text never reads as
// a section of the prompt. It returns "" for a role without skills.
func SkillsSection(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Skills of this role (procedures of the role; they rank with its instructions)\n")
	b.WriteString("A skill says how this role does one kind of work. Read the \"when to use\" line of every skill at the start of an assignment and follow each skill whose line fits what you are doing; a step of a skill you skip is a step of the role you skipped. Where a skill and the role instructions above differ, the role instructions win.\n")
	for _, s := range skills {
		name := strings.Join(strings.Fields(s.Name), " ")
		fmt.Fprintf(&b, "\n<skill name=%q>\nWhen to use: %s\n\n%s\n</skill>\n", name, strings.TrimSpace(s.Description), strings.TrimSpace(s.Body))
	}
	return b.String()
}

// SkillsSummary writes one line per skill, its name and when to use it, for a reader that needs to know what a role can do and
// not how: the cooperator's knowledge of the team. It returns "" for a role without skills.
func SkillsSummary(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	for _, s := range skills {
		fmt.Fprintf(&b, "- skill %q: %s\n", strings.Join(strings.Fields(s.Name), " "), strings.Join(strings.Fields(s.Description), " "))
	}
	return b.String()
}

// skillDigests are the content digests of the skills in the order they are pinned: the part of the digest of a role that
// covers its skills.
func skillDigests(skills []Skill) []string {
	if len(skills) == 0 {
		return nil
	}
	out := make([]string, len(skills))
	for i, s := range skills {
		out[i] = s.Digest
	}
	return out
}
