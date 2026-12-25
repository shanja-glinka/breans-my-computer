package agent

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/persona"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/user"
)

// Executor names the CLI behind an agent (D-38). Gemini is not connected in
// this slice.
type Executor string

// Supported executors.
const (
	ExecutorCodex    Executor = "codex"
	ExecutorClaude   Executor = "claude"
	ExecutorGemini   Executor = "gemini"
	ExecutorDeepSeek Executor = "deepseek"
)

// ParseExecutor converts a stored or client-supplied string into an
// Executor and rejects unknown values with a validation error.
func ParseExecutor(raw string) (Executor, error) {
	switch e := Executor(raw); e {
	case ExecutorCodex, ExecutorClaude, ExecutorGemini, ExecutorDeepSeek:
		return e, nil
	default:
		return "", newValidationError("executor", fmt.Sprintf("unknown value %q", raw))
	}
}

// Visibility separates who may see an agent from [Agent.Enabled], which
// separately controls whether it may run (block E of IMPL-037, AGENTS.md
// «Private agents are available to the owner and administrators»). A private agent
// is invisible to anyone but its owner and administrators; a public one is
// visible, and connectable when enabled, to every approved user, but stays
// editable only by its owner or an administrator.
type Visibility string

// Supported visibilities.
const (
	VisibilityPrivate Visibility = "private"
	VisibilityPublic  Visibility = "public"
)

// ParseVisibility converts a stored or client-supplied string into a
// Visibility. An empty string defaults to [VisibilityPrivate], the safe
// default when a caller does not say otherwise; any other unknown value is
// a validation error.
func ParseVisibility(raw string) (Visibility, error) {
	switch v := Visibility(raw); v {
	case "":
		return VisibilityPrivate, nil
	case VisibilityPrivate, VisibilityPublic:
		return v, nil
	default:
		return "", newValidationError("visibility", fmt.Sprintf("unknown value %q", raw))
	}
}

// Limits on operator-supplied text.
const (
	// MaxNameLength bounds an agent or pool name in runes.
	MaxNameLength = 80

	// MaxRoleLength bounds the role of a behaviour in runes.
	MaxRoleLength = 200

	// MaxSystemPromptLength bounds the system prompt of a behaviour in runes.
	MaxSystemPromptLength = 20000
)

// Agent is a persistent participant identity created by an operator. Model
// is the executor-specific model name chosen by the operator, "" for the
// executor default (D-40). Effort is the reasoning level chosen for that
// model, "" for the executor default. CurrentBehaviorVersion names the latest
// [Behavior]; sessions keep the version they were started with. Version
// starts at 1 and grows by one on every stored change. CreatedBy is the
// person who created the agent and never changes; OwnerID is who may manage
// it today — equal to CreatedBy for every agent this slice can create,
// tracked separately because the two concepts differ (block E of
// IMPL-037). Visibility and Enabled are independent switches: a public
// agent may be disabled, a private one may be enabled.
type Agent struct {
	// SourceOwnerID is the author shown to readers. OwnerID is the execution
	// and billing principal for a private branch, never its original author.
	SourceAgentID   string
	SourceOwnerID   string
	SourceSuspended bool
	DetachedAt      time.Time
	// SystemRole identifies a lifecycle-owned agent; empty means an ordinary agent.
	SystemRole string
	// ComputerHostID pins a computer cooperator to its owner's personal host.
	ComputerHostID string
	// RuntimeChosenByOwner prevents discovery from replacing the owner's runtime.
	RuntimeChosenByOwner bool
	ID                   string
	Name                 string
	Executor             Executor
	Model                string
	Effort               string
	AvatarURL            string
	AvatarMediaID        string
	Enabled              bool
	Visibility           Visibility
	// Lifecycle is the archive and deletion state (D-149); the zero value is active.
	Lifecycle Lifecycle
	// ArchivedAt and DeletedAt record when the agent entered the archive and when it was deleted; zero when it never
	// did (a returned agent keeps no archive time).
	ArchivedAt             time.Time
	DeletedAt              time.Time
	CurrentBehaviorVersion int
	CreatedBy              string
	OwnerID                string
	CreatedAt              time.Time
	UpdatedAt              time.Time
	Version                int64
	// OwnerDisplayName and OwnerAvatarURL/OwnerAvatarMediaID name and picture
	// the owner today (K1 of IMPL-038), by the same join the repository
	// already keeps for a message author. They are a read-model
	// convenience: every place an [Agent] is read from storage joins them
	// in — the catalogue's own get/list/page reads and a thread's
	// composition (agent.Participant.Agent) alike, since openapi.yaml
	// declares Agent.owner required for both. A value built by [New] alone
	// (before it reaches storage), or returned straight from a write
	// query's own RETURNING without a follow-up read, carries the zero
	// value here, like every other server-assigned field.
	OwnerDisplayName   string
	OwnerAvatarURL     string
	OwnerAvatarMediaID string
}

// Behavior is one version of the start package of an agent: its executor,
// model, effort, role, system prompt and character traits (BACKEND.md §5,
// block G of IMPL-037). Versions are never edited in place: a new version
// never changes the traits of an earlier one. Model succession can replace runtime settings in place while preserving
// the pinned behavior digest (D-160). Traits are accepted by
// [persona.Prepare] (see [Behavior.WithTraits]); effort is an execution
// setting and never part of the character.
type Behavior struct {
	// SourceOpening is injected only by execution reads of a private branch.
	// It is never a field of an editor, profile, export or GraphQL response.
	SourceOpening    string `json:"-"`
	SourceInitiative int    `json:"-"`
	// RuntimeBeforeSuccession preserves the model and effort used by the pinned behavior's original digest.
	RuntimeBeforeSuccession *BehaviorRuntime `json:"-"`
	AgentID                 string
	Version                 int
	Executor                Executor
	Model                   string
	Effort                  string
	Role                    string
	SystemPrompt            string
	Traits                  persona.Traits
	CreatedAt               time.Time
	// PersonaProfileID names the accepted imitation profile (IMPL-037 block
	// F) this version was built from, or "" for an ordinary, hand-written
	// version. It is immutable once the version is stored, like every other
	// field here.
	PersonaProfileID string
	// PersonaPackageText is the profile's package (block F's "Manner
	// derived from the dialogue" section), kept apart from SystemPrompt so a
	// later acceptance replaces it wholesale instead of appending onto
	// whatever SystemPrompt already carries (stage review issue 2: the
	// operator's own base prompt is never mixed with a package here, and
	// [PromptBuilder]-equivalent assembly happens at prompt-build time, not
	// at accept time — see cycles.BuildPrompt). Empty for a version with no
	// linked profile.
	PersonaPackageText string
	// PersonaHasRawMaterial reports whether PersonaPackageText carries
	// verbatim quotes or a dialogue fragment of the imitated person (AP-I06,
	// stage review issue 9): a dialog-baseline package always does; a
	// profile-mode package does when it kept any quoted example. It gates
	// whether the agent may be public (see [ErrPersonaPrivateMaterial]).
	PersonaHasRawMaterial bool
	// ReleaseNote is the reason of the internal release that stored this
	// version (IMPL-058, [ReleaseVersions]), or "" for an ordinary version.
	// A release reason is stored once per agent: see [ErrReleaseAlreadyApplied].
	ReleaseNote string
	// CharacterCardText is the personality card (D-170) the prompt shows in place of the list of trait anchors, or "" for a version
	// without one. It is stored only with its CharacterCardDigest and the compiler revision 6 (see [Behavior.WithCharacterCard]); a
	// version that is not accepted with a card never renders one.
	CharacterCardText string
	// CharacterCardDigest is [persona.CardDigest] of the inputs the card was written from: the description (the system prompt) and
	// the trait lines of this version. It tells whether a new version can carry the card unchanged ([CarryCharacterCard]); "" when
	// there is no card.
	CharacterCardDigest string
}

// MaxPersonaPackageLength bounds [Behavior.PersonaPackageText] in runes,
// mirroring [MaxSystemPromptLength]: the package is a compact, evidenced
// package (03-IMITATION.md §5), not an open-ended transcript, and is capped
// independently of the operator's own system prompt so a long profile can
// never silently crowd out the operator's own instructions.
const MaxPersonaPackageLength = 20000

// WithTraits returns b carrying the accepted form of t pinned to the current character compiler. It returns a
// [user.ValidationError] for invalid traits and a *[persona.ConflictError]
// for unresolved conflicts; nothing is averaged or dropped silently.
func (b Behavior) WithTraits(t persona.Traits) (Behavior, error) {
	accepted, err := persona.Prepare(t)
	if err != nil {
		return Behavior{}, err
	}
	b.Traits = accepted.PinCurrentCompilerRevision()
	return b, nil
}

// WithPersonaPackage returns b carrying the accepted profile's link and
// package text (IMPL-037 block F, stage review issue 2): a fresh
// acceptance always calls this once, with the new profile's own id and
// text, so an old package is replaced rather than accumulated. It returns a
// [user.ValidationError] when text exceeds [MaxPersonaPackageLength].
func (b Behavior) WithPersonaPackage(profileID, text string, hasRawMaterial bool) (Behavior, error) {
	if utf8.RuneCountInString(text) > MaxPersonaPackageLength {
		return Behavior{}, newValidationError("personaPackageText", fmt.Sprintf("must be at most %d characters", MaxPersonaPackageLength))
	}
	b.PersonaProfileID, b.PersonaPackageText, b.PersonaHasRawMaterial = profileID, text, hasRawMaterial
	return b, nil
}

// WithoutPersonaPackage returns b as it runs in a thread that may not
// receive its imitation package ([Access.CanDeliverPackage], AP-I11 of
// IMPL-040): the same version, role, prompt and runtime, but no profile
// link, no package text and no character value derived from the profile
// ([persona.Traits.WithoutProfile]); the operator's own traits stay.
func (b Behavior) WithoutPersonaPackage() Behavior {
	b.PersonaProfileID, b.PersonaPackageText, b.PersonaHasRawMaterial = "", "", false
	// A card written from values the profile derived carries them in its words: it is not delivered where the package is not (AP-I11).
	// The card's inputs are read again without the profile; when they differ, the version runs on revision 5 without the card.
	hadCard := b.CharacterCardText != ""
	digest := b.CharacterCardDigest
	b.Traits = b.Traits.WithoutProfile()
	if hadCard && b.CardDigest() != digest {
		b = b.WithoutCharacterCard()
	}
	return b
}

// Detail is the read model of an agent together with its current behaviour.
type Detail struct {
	Agent
	Behavior Behavior
}

// NewInput carries what an operator supplies when creating an agent.
// Visibility is normalised by [ParseVisibility]: "" becomes
// [VisibilityPrivate], the safe default.
type NewInput struct {
	ID            string
	Name          string
	Executor      Executor
	Model         string
	Effort        string
	AvatarURL     string
	AvatarMediaID string
	Visibility    Visibility
	Role          string
	SystemPrompt  string
	Traits        persona.Traits
	CreatedBy     string
}

// New creates an enabled agent with behaviour version 1, owned by its
// creator (block E of IMPL-037: CreatedBy and OwnerID start equal). It
// returns a validation error for empty identifiers, a blank or overlong
// name, an unknown executor, an unknown visibility or an invalid behaviour
// (see [NewBehavior]), and a *[persona.ConflictError] for traits with
// unresolved conflicts (see [Behavior.WithTraits]).
func New(in NewInput, now time.Time) (Detail, error) {
	for field, value := range map[string]string{"id": in.ID, "createdBy": in.CreatedBy} {
		if strings.TrimSpace(value) == "" {
			return Detail{}, newValidationError(field, "must not be empty")
		}
	}
	name, err := normalizeName(in.Name)
	if err != nil {
		return Detail{}, err
	}
	executor, err := ParseExecutor(string(in.Executor))
	if err != nil {
		return Detail{}, err
	}
	visibility, err := ParseVisibility(string(in.Visibility))
	if err != nil {
		return Detail{}, err
	}
	model, effort := NormalizeRuntime(in.Model, in.Effort)
	behavior, err := NewBehavior(in.ID, 1, executor, model, effort, in.Role, in.SystemPrompt, now)
	if err != nil {
		return Detail{}, err
	}
	behavior, err = behavior.WithTraits(in.Traits)
	if err != nil {
		return Detail{}, err
	}
	return Detail{
		Agent: Agent{ //nolint:modernize // Go1.27.2 still requires the type in this embedded-field composite literal
			ID:                     in.ID,
			Name:                   name,
			Executor:               executor,
			Model:                  model,
			Effort:                 effort,
			AvatarURL:              strings.TrimSpace(in.AvatarURL),
			AvatarMediaID:          strings.TrimSpace(in.AvatarMediaID),
			Enabled:                true,
			Visibility:             visibility,
			CurrentBehaviorVersion: 1,
			CreatedBy:              in.CreatedBy,
			OwnerID:                in.CreatedBy,
			CreatedAt:              now,
			UpdatedAt:              now,
			Version:                1,
		},
		Behavior: behavior,
	}, nil
}

// NewBehavior validates a behaviour version: executor, model and effort
// describe the pinned execution profile, and effort may not rank above
// [MaxEffort] (D-74) on any path that writes a version; role and system
// prompt are trimmed and must be non-empty and within [MaxRoleLength] and
// [MaxSystemPromptLength]; version must be positive.
func NewBehavior(agentID string, version int, executor Executor, model, effort, role, systemPrompt string, now time.Time) (Behavior, error) {
	if strings.TrimSpace(agentID) == "" {
		return Behavior{}, newValidationError("agentId", "must not be empty")
	}
	if version < 1 {
		return Behavior{}, newValidationError("version", "must be positive")
	}
	executor, err := ParseExecutor(string(executor))
	if err != nil {
		return Behavior{}, err
	}
	model, effort = NormalizeRuntime(model, effort)
	if err := ValidateEffortPolicy(effort); err != nil {
		return Behavior{}, err
	}
	role = strings.TrimSpace(role)
	if role == "" {
		return Behavior{}, newValidationError("role", "must not be empty")
	}
	if utf8.RuneCountInString(role) > MaxRoleLength {
		return Behavior{}, newValidationError("role", fmt.Sprintf("must be at most %d characters", MaxRoleLength))
	}
	systemPrompt = strings.TrimSpace(systemPrompt)
	if systemPrompt == "" {
		return Behavior{}, newValidationError("systemPrompt", "must not be empty")
	}
	if utf8.RuneCountInString(systemPrompt) > MaxSystemPromptLength {
		return Behavior{}, newValidationError("systemPrompt", fmt.Sprintf("must be at most %d characters", MaxSystemPromptLength))
	}
	return Behavior{
		AgentID: agentID, Version: version, Executor: executor, Model: model, Effort: effort,
		Role: role, SystemPrompt: systemPrompt, CreatedAt: now,
	}, nil
}

// normalizeName trims a name and checks that it is non-empty, within
// [MaxNameLength] and free of "@" and line breaks, so that "@name" mentions
// in messages stay unambiguous.
func normalizeName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", newValidationError("name", "must not be empty")
	}
	if utf8.RuneCountInString(name) > MaxNameLength {
		return "", user.NewLimitError(user.LimitNameTooLong, "name", MaxNameLength, fmt.Sprintf("must be at most %d characters", MaxNameLength))
	}
	if strings.ContainsAny(name, "@\n\r") {
		return "", newValidationError("name", "must not contain '@' or line breaks")
	}
	return name, nil
}

// InitiativeLevel returns the unconditional X05. A private override precedes
// the frozen source policy, including an explicit opt-out or conditional axis.
func (b Behavior) InitiativeLevel() int {
	value, configured := b.CardTraits().Axes["X05"]
	if !configured {
		if b.SourceOpening != "" {
			return b.SourceInitiative
		}
		return 3 // D-202 applies at projection time, including pinned historical behaviors.
	}
	if value.State == persona.StateLevel && value.Level >= 1 && value.Level <= persona.Levels {
		return value.Level
	}
	return 0
}
