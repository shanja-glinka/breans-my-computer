package loopv1

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
)

// The skill tools of the owner's personal assistant (IMPL-085, D-195 item 9). They cross [ReadPath] like the text reads, with their
// selection in [ReadRequest.Skill]; the agent calls them only when it decides a skill is needed.
const (
	// ToolSkillsSearch finds the best skills for a task in the catalog: the Breans library, the owner's own skills, the community
	// and the skills installed on the owner's computer.
	ToolSkillsSearch = "skills_search"
	// ToolSkillRead returns the whole text of one skill; a skill of a computer is read from the computer's disk.
	ToolSkillRead = "skill_read"
)

// The operations of a skill selection.
const (
	// SkillOpSearch searches the catalog.
	SkillOpSearch = "search"
	// SkillOpRead reads one skill.
	SkillOpRead = "read"
)

// The bounds of a skill selection.
const (
	// MaxSkillQueryBytes bounds the words of a search.
	MaxSkillQueryBytes = 256
	// MinSkillResults is the fewest matches a search may ask for, so that the agent compares a few skills before choosing one.
	MinSkillResults = 5
	// MaxSkillResults bounds the matches of a search.
	MaxSkillResults = 10
	// MaxSkillRefBytes bounds a skill reference.
	MaxSkillRefBytes = 64
	// MaxSkillDigestBytes bounds the digest a computer holds in its cache.
	MaxSkillDigestBytes = 128
)

// SkillDataMIME is the type of the data a skill tool returns: one [SkillReply] in JSON.
const SkillDataMIME = "text/x-breans-skill+json"

// IsSkillTool reports whether name is one of the skill tools.
func IsSkillTool(name string) bool { return name == ToolSkillsSearch || name == ToolSkillRead }

// SkillToolProfile reports whether a catalogue may carry the skill tools: the personal profiles of the owner's conversation with one
// of their agents, with or without a role, in an ordinary turn and in an assignment run. A group turn never has them (D-195 item 14).
func SkillToolProfile(profile string) bool {
	switch profile {
	case ToolProfileText, ToolProfileComputer, ToolProfileAssignmentText, ToolProfileAssignmentComputer:
		return true
	}
	return false
}

// SkillSelection is the selection of one skill tool call. The host fills HaveDigest from its own cache; the model never sets it.
type SkillSelection struct {
	Op         string `json:"op"`
	Query      string `json:"query,omitempty"`
	Source     string `json:"source,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Ref        string `json:"ref,omitempty"`
	HaveDigest string `json:"haveDigest,omitempty"`
}

// Validate reports ErrInvalid unless the selection is the operation of tool with only its own bounded fields.
func (s SkillSelection) Validate(tool string) error {
	switch {
	case tool == ToolSkillsSearch && s.Op == SkillOpSearch:
		if strings.TrimSpace(s.Query) == "" || len(s.Query) > MaxSkillQueryBytes || !utf8.ValidString(s.Query) ||
			s.Limit != 0 && (s.Limit < MinSkillResults || s.Limit > MaxSkillResults) || len(s.Source) > 16 || s.Ref != "" || s.HaveDigest != "" {
			return ErrInvalid
		}
	case tool == ToolSkillRead && s.Op == SkillOpRead:
		if s.Ref == "" || len(s.Ref) > MaxSkillRefBytes || len(s.HaveDigest) > MaxSkillDigestBytes || s.Query != "" || s.Source != "" || s.Limit != 0 {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	return nil
}

// The statuses of a [SkillReply].
const (
	// SkillReplyOK carries the matches of a search or the skill read.
	SkillReplyOK = "ok"
	// SkillReplyUnchanged means the skill read has the digest the computer holds in its cache: the text is not sent again.
	SkillReplyUnchanged = "unchanged"
	// SkillReplyRefused means the turn may not use the skill tools or this skill; Reason says why and what to do.
	SkillReplyRefused = "refused"
	// SkillReplyUnavailable means the catalog did not answer; Reason says what to do.
	SkillReplyUnavailable = "unavailable"
)

// SkillReply is what Messenger answers a skill tool call with, in the data of the read response. It never holds the text of a skill
// of a computer: the host reads that from its disk.
type SkillReply struct {
	Status  string                       `json:"status"`
	Reason  string                       `json:"reason,omitempty"`
	Entries []skillcatalogv1.Entry       `json:"entries,omitempty"`
	Skill   *skillcatalogv1.ReadResponse `json:"skill,omitempty"`
}

// DecodeSkillReply reads the reply of a skill tool from the data of a read response.
func DecodeSkillReply(data []byte) (SkillReply, error) {
	var out SkillReply
	if err := json.Unmarshal(data, &out); err != nil {
		return SkillReply{}, err
	}
	switch out.Status {
	case SkillReplyOK, SkillReplyUnchanged:
		if out.Skill != nil && out.Skill.Entry.Source == "computer" && (out.Skill.Body != "" || len(out.Skill.Commands) != 0) {
			return SkillReply{}, ErrInvalid
		}
	case SkillReplyRefused, SkillReplyUnavailable:
		if out.Reason == "" {
			return SkillReply{}, ErrInvalid
		}
	default:
		return SkillReply{}, ErrInvalid
	}
	return out, nil
}
