package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Reasons of a probe's provider entry: a refused login (the isolated probe's own word,
// operations.ProviderAuthRequired) and a provider whose probe did not answer.
const (
	quotaAuthRequired = "auth_required"
	// quotaLoginMissing is the host's own reason for a principal without a login, with a login
	// file that is gone, or with a substituted one (IMPL-059 B12, H4); the principal check tells it
	// from a provider's refusal.
	quotaLoginMissing   = "login_missing"
	quotaProviderFailed = "provider_unavailable"
	quotaSource         = "isolated-usage"
	quotaCodexID        = "codex"
	quotaClaudeID       = "claude"
	quotaProbeTimeout   = 15 * time.Second
	quotaNoWindows      = "[]"
)

// QuotaCredentials is the part of the credential store a quota read runs in: the
// active login version of each principal, its login folder, and the shared hold
// on that folder while the probe runs in it (IMPL-059, D-92 item 9). Credentials
// implements it; a probe runs in the same folder a turn of the principal uses.
type QuotaCredentials interface {
	Version(ctx context.Context, principalID string) (string, error)
	Home(ctx context.Context, principalID string) (string, error)
	Share(ctx context.Context, principalID string) (release func(), err error)
}

// QuotaProvider is one provider's entry of the isolated probe's answer. Windows
// stay exactly as the probe normalized them until a check maps them ([parseProbeWindows]).
type QuotaProvider struct {
	ID         string          `json:"id"`
	Status     string          `json:"status"`
	Source     string          `json:"source"`
	ObservedAt time.Time       `json:"observedAt"`
	Reason     string          `json:"reason"`
	Windows    json.RawMessage `json:"windows"`
}

// ClaudeLogin is the part of the host login store a Claude quota read needs: the file of the
// principal's full login, read under the shared lock of the principal.
type ClaudeLogin interface {
	ClaudeHostCredential(ctx context.Context, principal string) ([]byte, error)
}

// Quota reads the limits of one principal's login for the principal checks (IMPL-059 B12,
// D-92 item 9; the reading itself is in quota_check.go). The host worker runs the isolated usage
// probe for Codex in its own probe root, with the principal's one login file bound from its login
// folder (D-92 item 9, B2b), so the limits come from the login the worker actually uses. While a
// probe runs, its principal's folder is held shared, so an activation cannot replace the login
// under it. The Claude limits need no probe: the host reads them with the access token of its
// host-held login (IMPL-059 B2b-2). It keeps one reading per principal, reused for five minutes
// at most ([quotaCheckTTL]), and is the only cache of the limits.
type Quota struct {
	credentials QuotaCredentials
	// launch runs the isolated probe for one provider in its login folder and
	// returns only after the launcher's completion proof. Nil when no root
	// launcher is configured (fake or personal stands).
	launch func(ctx context.Context, principal, providerID, home string) ([]byte, error)
	// claudeLogin and claudeFetch read the Claude limits with the host-held login; nil leaves a
	// Claude principal not configured (fake and personal stands, or a layout without a host login).
	claudeLogin ClaudeLogin
	claudeFetch ClaudeUsageFetcher
	now         func() time.Time
	log         *slog.Logger
	mu          sync.Mutex // guards the field below
	// checks holds the latest reading of each principal.
	checks map[string]checkEntry
}

// NewQuota builds the reader of the limits of a host's principals. The launcher runs the Codex
// probe; the Claude read is added by [Quota.WithClaude].
func NewQuota(credentials QuotaCredentials, launch func(context.Context, string, string, string) ([]byte, error), log *slog.Logger) *Quota {
	return &Quota{credentials: credentials, launch: launch, now: time.Now, log: log}
}

// WithClaude lets the quota read Claude with the access token of the host-held login. login is
// the host login store; fetch asks the provider and keeps the status of its answer, because a
// refusal and a failure are different findings. It returns q for chaining.
func (q *Quota) WithClaude(login ClaudeLogin, fetch ClaudeUsageFetcher) *Quota {
	q.claudeLogin, q.claudeFetch = login, fetch
	return q
}

// grant is the login folder one provider's probe runs in, held shared until release.
type grant struct {
	principal string
	home      string
	version   string
	reason    string
	release   func()
}

// LoginVerifier is the substitution check a quota read makes of a principal's login. [Credentials]
// implements it.
type LoginVerifier interface {
	// VerifyLogin returns nil for a login that may be probed, [ErrLoginSubstituted] or
	// [ErrLoginMissing] for a principal that needs a sign-in, and another error while the login
	// cannot be judged. It takes and releases the principal's folder locks itself.
	VerifyLogin(ctx context.Context, principalID string) error
}

// locate finds the login folder of one principal and holds it shared for a probe. The login is
// verified first and the folder is held after, never the other way round: a confirmed
// substitution clears the login under the principal's exclusive lock, which waits for every
// shared holder, and the check takes the shared lock itself, so verifying inside the hold would
// deadlock with its own probe (or with an activation waiting for the exclusive lock). The
// version and the folder are read inside the hold, so an activation that clears the record cannot
// fall between the read and the hold (F6). A principal without an active login, or one whose
// login is substituted, needs a sign-in; a folder that cannot be opened or held, or one under a
// recovery hold, is a provider failure and runs no probe.
func (q *Quota) locate(ctx context.Context, principal string) grant {
	if gate, ok := q.credentials.(RecoveryGate); ok {
		if err := gate.Gate(ctx, principal); err != nil {
			q.log.WarnContext(ctx, "quota probe skipped: login folder held", slog.String("principal", principal))
			return grant{principal: principal, reason: quotaProviderFailed}
		}
	}
	if verifier, ok := q.credentials.(LoginVerifier); ok {
		if err := verifier.VerifyLogin(ctx, principal); err != nil {
			if errors.Is(err, ErrLoginSubstituted) || errors.Is(err, ErrLoginMissing) {
				return grant{principal: principal, reason: quotaLoginMissing}
			}
			q.log.WarnContext(ctx, "quota login not verified", slog.String("principal", principal))
			return grant{principal: principal, reason: quotaProviderFailed}
		}
	}
	release, err := q.credentials.Share(ctx, principal)
	if err != nil {
		q.log.WarnContext(ctx, "quota login folder not held", slog.String("principal", principal))
		return grant{principal: principal, reason: quotaProviderFailed}
	}
	version, err := q.credentials.Version(ctx, principal)
	if err != nil {
		release()
		q.log.WarnContext(ctx, "quota credential unavailable", slog.String("principal", principal))
		return grant{principal: principal, reason: quotaProviderFailed}
	}
	if version == "" {
		release()
		return grant{principal: principal, reason: quotaLoginMissing}
	}
	home, err := q.credentials.Home(ctx, principal)
	if err != nil || home == "" {
		release()
		q.log.WarnContext(ctx, "quota login folder unavailable", slog.String("principal", principal))
		return grant{principal: principal, reason: quotaProviderFailed}
	}
	return grant{principal: principal, home: home, version: version, release: release}
}

// probe runs the isolated probe for one provider in its login folder and releases
// the hold on it afterwards. The launcher returns after the completion proof; a
// refused proof (ports.ErrCredentialRecovery) makes the provider unavailable and puts the
// folder under a recovery hold, since the CLI may still be running in it.
func (q *Quota) probe(ctx context.Context, id string, g grant, now time.Time) QuotaProvider {
	defer g.release()
	runCtx, cancel := context.WithTimeout(ctx, quotaProbeTimeout)
	raw, err := q.launch(runCtx, g.principal, id, g.home)
	cancel()
	unproven := errors.Is(err, ports.ErrCredentialRecovery)
	provider := unavailableQuota(id, now, quotaProviderFailed)
	switch {
	case unproven:
		q.log.WarnContext(ctx, "quota probe completion not proven", slog.String("provider", id))
		if holder, ok := q.credentials.(RecoveryHolder); ok {
			holder.Unproven(ctx, g.principal, err)
		}
	case err != nil:
		q.log.WarnContext(ctx, "quota probe failed", slog.String("provider", id), slog.Any("error", err))
	default:
		if parsed := parseQuota(raw, id); parsed != nil {
			provider = *parsed
		}
	}
	return provider
}

// parseQuota accepts only the probe's two-provider answer in its fixed order and
// returns the entry of the provider that was probed, or nil.
func parseQuota(raw []byte, id string) *QuotaProvider {
	var providers []QuotaProvider
	if json.Unmarshal(raw, &providers) != nil || len(providers) != 2 || providers[0].ID != quotaCodexID || providers[1].ID != quotaClaudeID {
		return nil
	}
	for i := range providers {
		if providers[i].ID == id {
			return &providers[i]
		}
	}
	return nil
}

func unavailableQuota(id string, now time.Time, reason string) QuotaProvider {
	return QuotaProvider{ID: id, Status: "unavailable", Source: quotaSource, Reason: reason, ObservedAt: now, Windows: json.RawMessage(quotaNoWindows)}
}
