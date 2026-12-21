package workleasev1

import (
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// MaxSystemPromptBytes matches the live assistant's system prompt bound.
const MaxSystemPromptBytes = 96 << 10

// ManifestV1 fixes a Core-authorized role, personality and native execution
// profile. Work or conversation context is supplied separately as data.
type ManifestV1 struct {
	wire.Header
	Scope            WorkScope        `json:"scope"`
	Participant      ParticipantGrant `json:"participant"`
	ProtocolRevision string           `json:"protocolRevision"`
	ToolRevision     string           `json:"toolRevision"`
	BehaviorRevision string           `json:"behaviorRevision"`
	ProfileRevision  string           `json:"profileRevision"`
	RoleInstructions string           `json:"roleInstructions"`
	Character        string           `json:"character"`
	ToolNames        []string         `json:"toolNames"`
}

// ManifestDigest returns the digest excluding its own expected value.
func (m ManifestV1) ManifestDigest() (string, error) {
	m.Participant.ManifestDigest = ""
	return DigestOf(m)
}

// Validate checks the recorded manifest against its frozen identity and bounds.
func (m ManifestV1) Validate() error {
	if !m.Scope.Valid() || !m.Participant.valid() ||
		!ValidIDs(m.ProtocolRevision, m.ToolRevision, m.BehaviorRevision, m.ProfileRevision) ||
		m.RoleInstructions == "" || len(m.RoleInstructions)+len(m.Character) > MaxSystemPromptBytes ||
		!utf8.ValidString(m.RoleInstructions) || !utf8.ValidString(m.Character) ||
		m.ToolNames == nil || len(m.ToolNames) > MaxBatch || !ValidIDs(m.ToolNames...) {
		return ErrInvalid
	}
	digest, err := m.ManifestDigest()
	if err != nil || digest != m.Participant.ManifestDigest {
		return ErrInvalid
	}
	return nil
}
