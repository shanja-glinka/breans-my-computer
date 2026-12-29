package orchestration

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

// ErrPersonalWorkerDenied refuses enrollment, scope changes and new dispatch.
var ErrPersonalWorkerDenied = errors.New("personal worker authority denied")

// PersonalScope is an owner-approved machine boundary, independent of model grants.
// Principals name only credentials separately provisioned on this machine.
//
// A machine runs one executor (Executor) or, since IMPL-067 B7b (mixed providers in one Work), a set of them. A set is
// written in Executors, at least two, the first being Executor, with Principals parallel to it: Principals[i] is the one
// credential of Executors[i]. A scope of one executor leaves Executors empty, so a scope stored or sent before the field
// reads as the set of its one Executor and an enrollment of one executor keeps its old form.
type PersonalScope struct {
	OwnerID     string   `json:"ownerId"`
	ContainerID string   `json:"containerId"`
	Executor    string   `json:"executor"`
	Executors   []string `json:"executors,omitempty"`
	Principals  []string `json:"principals"`
	MaxActive   int32    `json:"maxActive"`
}

// MaxPersonalExecutors bounds the executors one machine scope may name; the value is the contract's (personalv1).
const MaxPersonalExecutors = personalv1.MaxPersonalExecutors

// CoreOnly reports whether the scope names no provider: the computer is connected with its program alone, and the owner
// adds the providers later (D-173). Such a scope has no Executor, no Executors and no Principals, and runs nothing until a
// provider is added.
func (s PersonalScope) CoreOnly() bool {
	return s.Executor == "" && len(s.Executors) == 0 && len(s.Principals) == 0
}

// Validate checks a bounded, explicit enrollment scope; it does not authorize it. A scope of no provider (CoreOnly) is
// valid for an owner's own computer (D-173); a scope that names a provider names its principals too.
func (s PersonalScope) Validate() error {
	if s.OwnerID == "" || len(s.OwnerID) > 200 || s.ContainerID == "" || len(s.ContainerID) > 200 || s.MaxActive < 1 || s.MaxActive > 16 {
		return ErrInvalid
	}
	if s.CoreOnly() {
		return nil
	}
	if s.Executor == "" || len(s.Executor) > 200 || len(s.Principals) == 0 || len(s.Principals) > 8 {
		return ErrInvalid
	}
	for i, p := range s.Principals {
		if p == "" || len(p) > 200 || slices.Contains(s.Principals[:i], p) {
			return ErrInvalid
		}
	}
	if len(s.Executors) == 0 {
		return nil
	}
	// A set has one canonical form: two or more distinct executors led by Executor, one principal each.
	if len(s.Executors) < 2 || len(s.Executors) > MaxPersonalExecutors || s.Executors[0] != s.Executor || len(s.Principals) != len(s.Executors) {
		return ErrInvalid
	}
	for i, e := range s.Executors {
		if e == "" || len(e) > 200 || slices.Contains(s.Executors[:i], e) {
			return ErrInvalid
		}
	}
	return nil
}

// ExecutorSet returns the executors the scope covers: Executors, or the one Executor of a scope without a set. A scope
// with neither covers none.
func (s PersonalScope) ExecutorSet() []string {
	if len(s.Executors) > 0 {
		return slices.Clone(s.Executors)
	}
	if s.Executor == "" {
		return nil
	}
	return []string{s.Executor}
}

// Runs reports whether the scope covers the executor.
func (s PersonalScope) Runs(executor string) bool {
	return executor != "" && slices.Contains(s.ExecutorSet(), executor)
}

// admitsPrincipal reports whether a run of the executor may use the principal. A scope of one executor admits any of its
// principals, as before sets; a scope of a set admits only the principal parallel to the executor, so a run of one
// provider never takes the credential of another.
func (s PersonalScope) admitsPrincipal(executor, principal string) bool {
	if len(s.Executors) == 0 {
		return executor != "" && executor == s.Executor && slices.Contains(s.Principals, principal)
	}
	i := slices.Index(s.Executors, executor)
	return i >= 0 && i < len(s.Principals) && principal != "" && s.Principals[i] == principal
}

// Allows checks the exact accepted origin and credential location without granting model use.
func (s PersonalScope) Allows(a *ProviderAuthority, executor, principal string) bool {
	return a != nil && a.RequesterID == s.OwnerID && s.Covers(a.ContainerID) && s.admitsPrincipal(executor, principal)
}

// Covers reports whether the scope admits a container. A scope whose container
// is its owner (IMPL-050, «my computer») admits every container of that owner's
// own runs; any other scope admits exactly its container.
func (s PersonalScope) Covers(container string) bool {
	return container == s.ContainerID || (s.ContainerID != "" && s.ContainerID == s.OwnerID)
}

// PersonalChallenge stores a one-use owner approval; TokenDigest never projects to a user.
type PersonalChallenge struct {
	ID          string
	HostID      string
	Scope       PersonalScope
	PublicKey   []byte
	TokenDigest []byte
	ExpiresAt   time.Time
	ConsumedAt  *time.Time
}

// PersonalWorker stores the proved public machine credential and immutable scope.
// Generation fences machine credentials; host inventory has a separate generation.
type PersonalWorker struct {
	// SupportsVariables reports support for the computer variable registry independently of terminals and executors.
	SupportsVariables bool `json:"-"`
	// WorkShell is the computer-wide terminal probe result, independent of installed CLIs.
	WorkShell  bool          `json:"workShell,omitempty"`
	HostID     string        `json:"hostId"`
	Scope      PersonalScope `json:"scope"`
	PublicKey  []byte        `json:"-"`
	Generation int64         `json:"generation"`
	State      string        `json:"state"`
	// OwnLoginConsented is the owner's «use my sign-in» for the machine (D-165 item 1): the answer of its enrollment, or the
	// owner's later confirmation in «My computer».
	OwnLoginConsented bool `json:"ownLoginConsented,omitempty"`
	// CLIVersion is the last registered version of the approved executor's
	// CLI; VerifiedVersion is the pinned version its adapter was checked on.
	CLIVersion      string `json:"cliVersion,omitempty"`
	VerifiedVersion string `json:"verifiedVersion,omitempty"`
	// HostState, LastSeenAt and Bindings are the machine's current host
	// registration (read model, not stored with the machine record).
	HostState  string            `json:"-"`
	LastSeenAt *time.Time        `json:"-"`
	Bindings   []PersonalBinding `json:"-"`
	// Program is the update status that the machine's host last reported
	// (read model, IMPL-059 B15d); nil when it never reported one.
	Program *PersonalProgram `json:"-"`
	// Capabilities are the capabilities the machine's host announced for its approved executor in its last registration
	// (read model, IMPL-067 B4); empty when none was announced or the announcement is malformed.
	Capabilities []string `json:"-"`
	// Announcements are what the host registered for each executor of the scope, in the order of the scope's set
	// (read model, IMPL-067 B7b); an executor the host did not announce is absent. CLIVersion, VerifiedVersion and
	// Capabilities above stay those of Executor.
	Announcements []PersonalAnnouncement `json:"-"`
	// Work is what the computer can do for a Work now, judged from the same registration (read model, IMPL-119).
	Work WorkReport `json:"-"`
}

// PersonalAnnouncement is what a personal machine's host registered for one executor of its scope (IMPL-067 B7b): the CLI
// version, the pinned version its adapter was checked on, and the validated capabilities, empty when none can be trusted.
type PersonalAnnouncement struct {
	Executor, CLIVersion, VerifiedVersion string
	Capabilities                          []string
}

// PersonalProgram is the update status of a personal machine's program as its host reported it (IMPL-059 B15d). Since is
// when the state began on the host; ObservedAt is when the Orchestrator accepted the report.
type PersonalProgram struct {
	// CLI reports the managed copy or a bounded PATH fallback reason for each executor (D-152).
	// Desktop reports the independently checked managed desktop capabilities (D-155).
	Desktop *clisupport.DesktopState `json:"desktop,omitempty"`
	CLI     []clisupport.CopyStatus  `json:"cli,omitempty"`
	// Providers are the reasons the host gave for executors it does not announce (IMPL-077 G11).
	Providers []clisupport.ProviderIssue `json:"providers,omitempty"`
	// Logins are the provider logins of the program (IMPL-084 D-192).
	Logins     wire.ProviderLogins
	State      string
	Reason     string
	Since      time.Time
	ObservedAt time.Time
}

// States of the personal program's update status, from the closed list that the host sends (IMPL-059 B15c). The panel
// words them; no other value is stored.
const (
	// ProgramCurrent means the running program is the newest admitted release.
	ProgramCurrent = "current"
	// ProgramPending means a newer release is staged and waits for its confirmation.
	ProgramPending = "pending"
	// ProgramDeferred means a staged release waits for a safe moment, for the reason given.
	ProgramDeferred = "deferred"
	// ProgramDisabled means automatic updates are off on the machine.
	ProgramDisabled = "disabled"
	// ProgramFailed means the last update attempt failed, for the reason given.
	ProgramFailed = "failed"
)

// Reasons of the update status, from the closed list that the host sends (IMPL-059 B15c). An empty reason explains nothing.
const (
	// ProgramReasonRunning means accepted work is still running on the machine.
	ProgramReasonRunning = "running"
	// ProgramReasonLiveSessions means a live work session may still be used and its ceiling has not passed.
	ProgramReasonLiveSessions = "live_sessions"
	// ProgramReasonSessionsUnknown means the runtime of the work sessions cannot be read, so nothing is switched.
	ProgramReasonSessionsUnknown = "sessions_unknown"
	// ProgramReasonSessionsUnscoped means live work sessions cannot be scoped, so a restart would end them.
	ProgramReasonSessionsUnscoped = "sessions_unscoped"
	// ProgramReasonSwitchFailed means the staged release could not be made current.
	ProgramReasonSwitchFailed = "switch_failed"
	// ProgramReasonNoKey means no release key is built into the program, so updates are off.
	ProgramReasonNoKey = "no_key"
	// ProgramReasonTrust means the release trust chain did not verify.
	ProgramReasonTrust = "trust"
	// ProgramReasonOrigin means the release feed origin was refused.
	ProgramReasonOrigin = "origin"
	// ProgramReasonPayload means a release payload failed its checks.
	ProgramReasonPayload = "payload"
)

// ValidProgram reports whether a reported update status is admissible: its state and reason come from the closed lists,
// the reason may be empty, and since is set. An inadmissible status is ignored, never stored.
func ValidProgram(state, reason string, since time.Time) bool {
	return !since.IsZero() && validProgramState(state) && (reason == "" || validProgramReason(reason))
}

// validProgramState reports whether state is one of the closed states of the update status.
func validProgramState(state string) bool {
	switch state {
	case ProgramCurrent, ProgramPending, ProgramDeferred, ProgramDisabled, ProgramFailed:
		return true
	}
	return false
}

// validProgramReason reports whether reason is one of the closed reasons of the update status.
func validProgramReason(reason string) bool {
	switch reason {
	case ProgramReasonRunning, ProgramReasonLiveSessions, ProgramReasonSessionsUnknown, ProgramReasonSessionsUnscoped, ProgramReasonSwitchFailed, ProgramReasonNoKey, ProgramReasonTrust, ProgramReasonOrigin, ProgramReasonPayload:
		return true
	}
	return false
}

// PersonalBinding is one registered scope principal of a personal machine.
type PersonalBinding struct {
	ID, Provider, AuthMode, CredentialVersion, State string
	// Executors are the executors the principal's allowance group serves, sorted; see personalv1.Binding.
	Executors []string
}

// PersonalEnrollment is the machine's signed response to one owner challenge.
type PersonalEnrollment struct {
	ChallengeID string `json:"challengeId"`
	Token       string `json:"token"`
	OwnerID     string `json:"ownerId"`
	HostID      string `json:"hostId"`
	PublicKey   []byte `json:"publicKey"`
	Signature   []byte `json:"signature"`
	// OwnLoginConsent is the owner's answer in the terminal to «use my sign-in in Claude/Codex» (D-165 item 1). It is signed
	// with the rest; omitted when false, so the signing bytes of a program that never asked are unchanged.
	OwnLoginConsent bool `json:"ownLoginConsent,omitempty"`
}

// SigningBytes binds proof to the exact challenge, owner, host and new credential.
func (e PersonalEnrollment) SigningBytes() []byte {
	e.Signature = nil
	raw, _ := json.Marshal(e) // only JSON-safe values
	return append([]byte("breans-personal-enrollment-v2:"), raw...)
}

// Proves checks key possession, including host identity; a host label is insufficient.
func (e PersonalEnrollment) Proves() bool {
	return e.ChallengeID != "" && e.Token != "" && e.OwnerID != "" && ValidPersonalHostID(e.HostID) && len(e.PublicKey) == ed25519.PublicKeySize && ed25519.Verify(e.PublicKey, e.SigningBytes(), e.Signature)
}

// ValidPersonalHostID admits the existing lower-case host identifier alphabet.
func ValidPersonalHostID(id string) bool { return ValidHostID(id) }
