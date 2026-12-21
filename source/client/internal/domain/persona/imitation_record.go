package persona

import (
	"errors"
	"time"
)

// Errors of the imitation repositories (internal/app/imitation).
var (
	// ErrSourceNotFound means the imported dialogue does not exist or was revoked.
	ErrSourceNotFound = errors.New("persona source not found")
	// ErrProfileNotFound means the profile version does not exist.
	ErrProfileNotFound = errors.New("persona profile not found")
	// ErrProfileNotPreparing means the terminal transition
	// (preparing → accepted/conflict/failed) did not apply because the row
	// is no longer 'preparing' — a concurrent request already finished it,
	// or the id is unknown (AP-V03: the caller must re-read by id to tell
	// the two apart and must never redo the transition itself).
	ErrProfileNotPreparing = errors.New("persona profile is not preparing")
	// ErrAcceptanceStale requests a fresh agent read before acceptance: another
	// profile or owner edit changed its version. No profile result was written.
	ErrAcceptanceStale = errors.New("persona acceptance agent version changed")
	// ErrProfileSuperseded means a newer useful profile was already accepted;
	// a delayed older extraction must not replace that current package.
	ErrProfileSuperseded = errors.New("persona profile superseded by a newer accepted profile")
	// ErrProfileInUse means a profile version cannot be deleted: only a failed
	// or conflicting version that no behaviour version was built from may go
	// (AP-I04: that link and the behaviour history never move).
	ErrProfileInUse = errors.New("persona profile is in use")
)

// ProfileMode is the accepted way a profile's package was produced (block F:
// «сохранить и простой вариант… чтобы можно было сравнить»).
type ProfileMode string

// Profile modes.
const (
	// ProfileModeProfile is the prepared profile path (AP-A01–AP-A05): a
	// model extracts evidenced traits and manner from the dialogue.
	ProfileModeProfile ProfileMode = "profile"
	// ProfileModeDialogBaseline is the simple "dialogue in context +
	// instruction to imitate" path, accepted without a model call.
	ProfileModeDialogBaseline ProfileMode = "dialog-baseline"
)

// ParseProfileMode rejects any value but the two supported modes.
func ParseProfileMode(raw string) (ProfileMode, error) {
	switch m := ProfileMode(raw); m {
	case ProfileModeProfile, ProfileModeDialogBaseline:
		return m, nil
	default:
		return "", invalid("mode", "unknown value "+raw)
	}
}

// ProfileStatus is the lifecycle of one profile version (block F, run gate).
type ProfileStatus string

// Profile statuses.
const (
	// ProfileStatusPreparing means the prepare-profile run has not reached a
	// terminal state yet; the run gate refuses new turns of a behaviour
	// pinned to it (AP_PROFILE_MISSING).
	ProfileStatusPreparing ProfileStatus = "preparing"
	// ProfileStatusCandidate is reserved for a future manual-review step;
	// this slice never assigns it (preparation goes straight to accepted or
	// conflict), but the run gate treats it exactly like preparing.
	ProfileStatusCandidate ProfileStatus = "candidate"
	// ProfileStatusAccepted means the profile's package may be delivered:
	// the only status the run gate lets through.
	ProfileStatusAccepted ProfileStatus = "accepted"
	// ProfileStatusConflict means [Conflicts] found an unresolved
	// contradiction; the run gate reports AP_PROFILE_CONFLICT.
	ProfileStatusConflict ProfileStatus = "conflict"
	// ProfileStatusFailed means the preparation run itself failed, timed
	// out or was cancelled; the run gate reports AP_PROFILE_MISSING.
	ProfileStatusFailed ProfileStatus = "failed"
)

// IsTerminal reports whether the status will not change on its own; only
// [ProfileStatusPreparing] (and, reserved, [ProfileStatusCandidate]) still
// wait for a run to finish.
func (s ProfileStatus) IsTerminal() bool {
	return s == ProfileStatusAccepted || s == ProfileStatusConflict || s == ProfileStatusFailed
}

// GateFailureCode is the diagnostic the run gate stores on an execution it
// refused to submit (04-BOOTSTRAP.md §7): [ErrorProfileMissing] when there
// is no usable package yet, [ErrorProfileConflict] when one exists but has
// an unresolved conflict.
const (
	ErrorProfileMissing  = "AP_PROFILE_MISSING"
	ErrorProfileConflict = "AP_PROFILE_CONFLICT"
	// ErrorBootstrapFailed marks a run gate that could not positively
	// confirm either "no profile is linked" or "the linked profile is
	// accepted" — a storage failure during the check itself, not a known
	// profile state (04-BOOTSTRAP.md §7 AP_BOOTSTRAP_FAILED). The
	// application never treats an unconfirmed link as absent.
	ErrorBootstrapFailed = "AP_BOOTSTRAP_FAILED"
	// ErrorSourceForbidden marks a turn refused because the thread's right
	// to its pinned behaviour's imitation package could not be confirmed
	// (04-BOOTSTRAP.md §7 AP_SOURCE_FORBIDDEN, AP-I11 of IMPL-040): a thread
	// known not to have that right still runs the version, without the
	// package; only an unconfirmed right refuses the turn.
	ErrorSourceForbidden = "AP_SOURCE_FORBIDDEN"
)

// GateCode returns the run gate's diagnostic code for s, valid only when
// !s.IsTerminal() had already been handled by the caller as "no problem": a
// caller checks IsTerminal()/Status==Accepted first and calls GateCode only
// to explain a refusal.
func (s ProfileStatus) GateCode() string {
	if s == ProfileStatusConflict {
		return ErrorProfileConflict
	}
	return ErrorProfileMissing
}

// ImportedSource is one stored, parsed dialogue an agent's owner imported
// for imitation (AP-A01). RawText is never sent to the public agent DTO or
// to anyone but the owner and administrators (09-DATA-AND-NDA.md §1).
type ImportedSource struct {
	ID                string
	AgentID           string
	OwnerID           string
	Version           int
	RawText           string
	Participants      []DialogueParticipant
	TargetParticipant string
	CreatedAt         time.Time
	RevokedAt         *time.Time
}

// Dialogue re-parses the stored raw text; storage keeps the text, not the
// parsed structure, so a change to [ParseDialogue] never requires a
// migration.
func (s ImportedSource) Dialogue() (Dialogue, error) {
	return ParseDialogue(s.RawText)
}

// DeliveryPassport is the actual channel a prepare-profile run's
// instructions travelled through, as the runner reported it (block F: «Отдельно
// проверить фактический способ передачи инструкций»; 04-BOOTSTRAP.md
// AP_CHANNEL_UNVERIFIED). Channel is "" until a run has reported one.
type DeliveryPassport struct {
	Channel string `json:"channel,omitempty"`
}

// ProfileEvidence is the doctored output of a prepare-profile run kept for
// the profile's audit trail: what the extractor claimed and what
// [ValidateReferences] had to drop for lacking real evidence (block F:
// "утверждение без примера отбрасывается как недоказанное" is recorded, not
// silently swallowed). Zero value for a dialog-baseline profile, which never
// runs extraction.
type ProfileEvidence struct {
	Output  PreparationOutput `json:"output"`
	Dropped []DroppedClaim    `json:"dropped,omitempty"`
	// Material is absent for old compiler versions whose original delivered
	// source and genre assessment were not measured by this contract.
	Material *MaterialAssessment `json:"material,omitempty"`
}

// Profile is one version of an agent's imitation package (03-IMITATION.md
// §6, AP-I04): immutable once created, like a behaviour version. PackageText
// is the extra section a new behaviour's system prompt carries next to the
// axis-compiled character text of block G; DerivedTraits are handed to
// [Prepare] unchanged when the profile is applied to a new behaviour
// version.
type Profile struct {
	ID              string
	AgentID         string
	SourceID        string
	SourceVersion   int
	Version         int
	Mode            ProfileMode
	CompilerVersion string
	CatalogVersion  string
	Status          ProfileStatus
	RunID           string
	Evidence        ProfileEvidence
	DerivedTraits   Traits
	// Examples are the quoted lines chosen for the profile card, formatted
	// "[index] text" against the source dialogue (empty for dialog-baseline).
	Examples      []string
	PackageText   string
	PackageHash   string
	Conflicts     []Conflict
	Delivery      DeliveryPassport
	FailureReason string
	CreatedAt     time.Time
	AcceptedAt    *time.Time
	// AutoPrivated reports that accepting this profile just forced its
	// agent from public to private because the package carries raw
	// material (AP-I06, stage review issue 9). It is set only on the
	// response of the call that triggered it, never persisted or replayed
	// by a later read of the same profile.
	AutoPrivated bool
	// Author is the source dialogue's target participant (K1 of
	// IMPL-038): a read-model convenience carried from [ImportedSource.
	// TargetParticipant] by SourceID, never a column of persona_profiles
	// itself. It is filled in by the repository's list/detail reads
	// ([ports.PersonaProfileRepository.FindProfileByID]/ListProfiles); a
	// value that has not gone through one of those reads (fresh from
	// [Prepare] or a write path) carries the zero value here, like
	// [agent.Agent]'s own owner name/avatar fields.
	Author string
}
