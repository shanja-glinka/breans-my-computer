package providerkey

import (
	"errors"
	"strings"
	"time"

	pc "github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerconnection"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Supported providers of an own API key. Each is executed only by its own
// provider CLI; a key is never sent to another provider or endpoint.
const (
	ProviderOpenAI    = wire.KeyProviderOpenAI
	ProviderAnthropic = wire.KeyProviderAnthropic
	ProviderGemini    = wire.KeyProviderGemini
	ProviderDeepSeek  = wire.KeyProviderDeepSeek
)

// Key states. Unverified means the safe check did not complete (no network,
// disabled check); Rejected means the provider refused the key. Revoked keys
// have no ciphertext.
const (
	StateUnverified = "unverified"
	StateVerified   = "verified"
	StateRejected   = "rejected"
	StateRevoked    = "revoked"
)

// Safe reason codes; they never contain provider text or key material.
const (
	ReasonProviderRejected    = "provider_rejected"
	ReasonProviderUnreachable = "provider_unreachable"
	ReasonCheckDisabled       = "check_disabled"
	ReasonRemoved             = "removed"
)

// Resources a requester may choose for their own runs.
const (
	ResourcePlatform = "platform"
	ResourceOwnKey   = "own_key"
	// ResourcePersonalWorker routes the requester's runs only to their own
	// registered machine; it never falls back to the platform.
	ResourcePersonalWorker = "personal_worker"
)

// Choice origins: a Core thread, a Messenger conversation or a pool draft of
// the pool-setup cooperator (IMPL-067 slice 9).
const (
	OriginThread    = "thread"
	OriginMessenger = "messenger"
	OriginPoolDraft = "pool_draft"
)

// PolicyID is the route policy identity of an own key: the owner's self-use,
// recorded by the key row itself rather than an administrator approval.
const PolicyID = "own-key"

// MaxTokenLimit bounds a configured or chosen cumulative token limit.
const MaxTokenLimit int64 = 1_000_000_000_000

// Errors never identify another owner's key.
var (
	ErrNotFound    = errors.New("provider key not found")
	ErrInvalid     = errors.New("invalid provider key request")
	ErrConflict    = errors.New("provider key conflict")
	ErrUnavailable = errors.New("provider key storage unavailable")
	// ErrKeyMissing denies an own-key run without a usable key for its provider.
	// It is a route denial: the caller never falls back to the platform.
	ErrKeyMissing = pc.ErrOwnKeyMissing
	// ErrLimitExceeded denies an own-key run over the owner's cumulative limit.
	ErrLimitExceeded = pc.ErrOwnKeyLimit
	// ErrForbidden denies a «my computer» choice made by someone other than the
	// container owner; only the owner decides where the container's runs execute.
	ErrForbidden = errors.New("provider key choice forbidden")
)

// ValidProvider reports a supported key provider.
func ValidProvider(p string) bool {
	return p == ProviderOpenAI || p == ProviderAnthropic || wire.APIExecutor(p)
}

// ProviderForExecutor maps a CLI runtime to the provider whose key it uses;
// the mapping is owned by [wire.KeyProviderForExecutor].
func ProviderForExecutor(executor string) (string, bool) {
	return wire.KeyProviderForExecutor(executor)
}

// ValidResource reports a supported resource choice.
func ValidResource(r string) bool {
	return r == ResourcePlatform || r == ResourceOwnKey || r == ResourcePersonalWorker
}

const (
	// PersonalChatsComputer places personal agent conversations on an eligible computer.
	PersonalChatsComputer = "computer"
	// PersonalChatsServer places personal agent conversations on a server.
	PersonalChatsServer = "server"
)

// ValidPersonalChats accepts the two places and the inherited setting.
func ValidPersonalChats(place string) bool {
	return place == "" || place == PersonalChatsComputer || place == PersonalChatsServer
}

// ValidOrigin reports a supported choice origin.
func ValidOrigin(o string) bool {
	return o == OriginThread || o == OriginMessenger || o == OriginPoolDraft
}

// ResourcePreview is the answer to «where will a turn on this draft run»: Chosen is the payer's effective choice,
// Effective the resource the turn really uses, and FellBack says that they differ because the payer is not the owner of
// the draft (K64). DraftOwner tells whether the payer owns the draft.
type ResourcePreview struct {
	Chosen, Effective string
	FellBack          bool
	DraftOwner        bool
}

// PoolDraftResource is the resource a turn of the pool-setup cooperator really
// runs on, given the draft's owner and the paying person's effective choice (K64,
// D-116 item 5). Only the owner of a draft may use their own computer on it: any
// other person (an administrator working on someone else's draft) runs on the
// system or on their own key, so the choice «my computer» falls back to the
// system and fellBack says so. An unknown choice is the system.
func PoolDraftResource(isDraftOwner bool, chosen string) (effective string, fellBack bool) {
	switch chosen {
	case ResourceOwnKey:
		return ResourceOwnKey, false
	case ResourcePersonalWorker:
		if isDraftOwner {
			return ResourcePersonalWorker, false
		}
		return ResourcePlatform, true
	}
	return ResourcePlatform, false
}

// Secret is a plaintext API key. Its formatting forms are redacted and
// JSON encoding has no exported field; only [Secret.Reveal] returns the value, for the cipher, the safe
// provider check and the attempt-bound host delivery.
type Secret struct{ value string }

// NewSecret checks the provider's key shape without contacting it. The error
// never repeats the input.
func NewSecret(provider, raw string) (Secret, error) {
	v := strings.TrimSpace(raw)
	prefix := map[string]string{ProviderOpenAI: "sk-", ProviderAnthropic: "sk-ant-", ProviderDeepSeek: "sk-", ProviderGemini: "AIza"}[provider]
	if provider == ProviderGemini && strings.HasPrefix(v, "AQ.") {
		prefix = "AQ."
	}
	if prefix == "" || len(v) < 20 || len(v) > 512 || !strings.HasPrefix(v, prefix) {
		return Secret{}, ErrInvalid
	}
	for _, c := range v {
		if c <= ' ' || c > '~' {
			return Secret{}, ErrInvalid
		}
	}
	return Secret{value: v}, nil
}

// RestoreSecret wraps a value opened by the cipher; empty input is invalid.
func RestoreSecret(value string) (Secret, error) {
	if value == "" {
		return Secret{}, ErrInvalid
	}
	return Secret{value: value}, nil
}

// Reveal returns the plaintext for the cipher, check or attempt delivery.
func (s Secret) Reveal() string { return s.value }

// String implements fmt.Stringer without the key.
func (Secret) String() string { return "[redacted]" }

// GoString implements fmt.GoStringer without the key.
func (Secret) GoString() string { return "providerkey.Secret{[redacted]}" }

// Fingerprint is the safe display form: the last four characters only.
func (s Secret) Fingerprint() string {
	if len(s.value) < 4 {
		return "…"
	}
	return "…" + s.value[len(s.value)-4:]
}

// Sealed is the cipher output stored instead of the plaintext.
type Sealed struct {
	KeyID             string
	Nonce, Ciphertext []byte
}

// AAD binds a ciphertext to its key row, owner and provider so a copied
// ciphertext cannot be opened as another user's key.
func AAD(id, ownerID, provider string) []byte {
	return []byte("provider-user-key:v1\x00" + id + "\x00" + ownerID + "\x00" + provider)
}

// Key is the owner's safe projection; it never contains key material.
type Key struct {
	ID, OwnerID, Provider, State, Reason, Fingerprint string
	Generation                                        int64
	VerifiedAt                                        *time.Time
	CreatedAt, UpdatedAt                              time.Time
}

// Usable reports whether the key may fund a new run. A rejected or removed
// key never does; an unverified key may, since the check could not complete.
func (k Key) Usable() bool { return k.State == StateVerified || k.State == StateUnverified }

// Verification is the safe result of a check without inference.
type Verification struct{ State, Reason string }

// Validate accepts only the states a check may produce.
func (v Verification) Validate() error {
	switch {
	case v.State == StateVerified && v.Reason == "":
	case v.State == StateRejected && v.Reason == ReasonProviderRejected:
	case v.State == StateUnverified && (v.Reason == ReasonProviderUnreachable || v.Reason == ReasonCheckDisabled):
	default:
		return ErrInvalid
	}
	return nil
}

// LimitDefaults are the deployment's cumulative token limits per owner.
type LimitDefaults struct{ DayTokens, MonthTokens int64 }

// Validate requires positive bounded defaults with day not above month.
func (d LimitDefaults) Validate() error {
	if d.DayTokens < 1 || d.MonthTokens < 1 || d.DayTokens > MaxTokenLimit || d.MonthTokens > MaxTokenLimit || d.DayTokens > d.MonthTokens {
		return ErrInvalid
	}
	return nil
}

// Limits are the effective cumulative token limits of one owner over all own
// keys. Tokens are provider input plus output tokens; they are neither D-66
// credits nor money.
type Limits struct {
	DayTokens, MonthTokens   int64
	DayDefault, MonthDefault bool
}

// EffectiveLimits applies the owner's optional overrides to the defaults.
func EffectiveLimits(d LimitDefaults, day, month *int64) Limits {
	l := Limits{DayTokens: d.DayTokens, MonthTokens: d.MonthTokens, DayDefault: day == nil, MonthDefault: month == nil}
	if day != nil {
		l.DayTokens = *day
	}
	if month != nil {
		l.MonthTokens = *month
	}
	return l
}

// ValidateOverride checks one optional owner limit.
func ValidateOverride(v *int64) error {
	if v != nil && (*v < 1 || *v > MaxTokenLimit) {
		return ErrInvalid
	}
	return nil
}

// Usage is the owner's counted own-key tokens in the current windows:
// measured tokens of settled runs and the full bound of runs whose usage is
// not yet known, so an unknown outcome is never counted as zero.
type Usage struct{ DayTokens, MonthTokens int64 }

// Allows reports whether extra more tokens stay within both windows.
func (l Limits) Allows(u Usage, extra int64) bool {
	return extra >= 0 && u.DayTokens+extra <= l.DayTokens && u.MonthTokens+extra <= l.MonthTokens
}

// Windows returns the UTC day and month starts that contain now.
func Windows(now time.Time) (day, month time.Time) {
	now = now.UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC), time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Overview is the owner's own-key page: keys, limits, usage and default.
type Overview struct {
	Keys            []Key
	Limits          Limits
	Usage           Usage
	DefaultResource string
	PersonalChats   string
}

// Choice is the effective resource of the requester's runs in one thread or
// conversation; Inherited reports that no override exists for the container.
type Choice struct {
	Origin, ContainerID, Resource string
	HostID                        string
	Inherited                     bool
}

// Route rebinds one platform route to an own key: the platform principal
// still runs the provider CLI, while connection, grant and credential
// identities name the key and its generation. The result is only valid for
// a run requested by the key owner.
func Route(base pc.Route, k Key) pc.Route {
	r := base
	r.ConnectionID = wire.OwnKeyConnectionID(k.ID)
	r.ConnectionGeneration = k.Generation
	r.GrantID = k.ID
	r.GrantGeneration = k.Generation
	r.CredentialOwnerID = k.OwnerID
	r.CredentialGeneration = k.Generation
	r.PolicyID = PolicyID
	r.PolicyRevision = 1
	return r
}

// RouteKeyID reports the own key named by a route, if any.
func RouteKeyID(r pc.Route) (string, bool) { return wire.OwnKeyID(r.ConnectionID) }

// MatchesRoute checks that route r was produced by [Route] for the current
// key k and the run requested by a. A removed key, a newer generation,
// another owner or another provider runtime is refused.
func MatchesRoute(a pc.RouteRequest, r pc.Route, k Key) error {
	id, ok := RouteKeyID(r)
	provider, known := ProviderForExecutor(r.Executor)
	if !ok || id != k.ID || !known || provider != k.Provider || !k.Usable() || a.SubjectID != a.RequesterID || a.RequesterID != k.OwnerID ||
		r != Route(r, k) || r.Executor != a.Executor || r.Model != a.Model {
		return ErrKeyMissing
	}
	return nil
}

// RunTokens is the token bound a run reserves against the owner's limits.
func RunTokens(b pc.Bounds) int64 { return b.InputTokens + b.OutputTokens }
