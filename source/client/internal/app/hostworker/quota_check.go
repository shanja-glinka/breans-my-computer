package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// The per-principal read of the login and limit check (IMPL-059 B12, D-92 item 9). It measures one
// registered principal at a time with two instruments: the isolated probe in the login folder for
// Codex, the host-held access token against the usage endpoint for Claude. It judges nothing: the
// outcome is raw, and the [PrincipalChecker] maps it to a status.

// quotaCheckTTL is how long one principal's reading is reused; it is the only cache of the limits.
const quotaCheckTTL = 5 * time.Minute

// Safe codes of a reading (a closed set; never the provider's text).
const (
	CodeAuthRefused      = "auth_refused"
	CodeInvalidGrant     = "invalid_grant"
	CodeProviderFailed   = "provider_unavailable"
	CodeLoginUnreadable  = "login_unreadable"
	CodeFolderFailed     = "login_folder_unavailable"
	CodeLoginChanged     = "login_changed"
	CodeTokenExpired     = "token_expired"
	CodeNotConfigured    = "not_configured"
	codeLoginStoreFailed = "login_store_unavailable"
)

// ReadOutcome is what one reading of a principal found.
type ReadOutcome int

// The outcomes of a reading.
const (
	// ReadOK is an answer of the provider: its windows, possibly none.
	ReadOK ReadOutcome = iota
	// ReadNoLogin is a principal without a login: no version, no login file, or a substituted file.
	ReadNoLogin
	// ReadAuthRefused is a provider that refused the login (HTTP 401 or 403, or the Codex CLI's refusal).
	ReadAuthRefused
	// ReadError is any other failure; Code names it.
	ReadError
	// ReadNotConfigured is a principal this host has no instrument to read.
	ReadNotConfigured
)

// CheckTarget is a registered principal of the host and its provider.
type CheckTarget struct {
	ID       string
	Provider string
}

// Reading is the raw outcome of reading one principal. Version is the login version it was read
// on ("" when the principal has none). Windows are all the windows the provider reported.
type Reading struct {
	Outcome ReadOutcome
	Code    string
	Version string
	Windows []orch.CheckWindow
	// ReadAt is when the reading was made.
	ReadAt time.Time
}

// ClaudeUsageFetcher asks the provider for the Claude windows with an access token and returns the
// HTTP status of its answer and the windows ([NewClaudeFetcher] builds it over a
// [ClaudeWindowReader]). A transport failure is an error.
type ClaudeUsageFetcher func(ctx context.Context, accessToken string) (status int, windows []orch.CheckWindow, err error)

// ClaudeWindowReader is one request to the Claude usage endpoint with an access token: the HTTP
// status of the answer and the windows it names as the JSON list of the panel's quota (the shape
// [QuotaProvider] carries; cmd/hostworker wires adapters/opsprobe.ReadClaudeUsage here, the one
// owner of that request). A transport failure is an error with status 0.
type ClaudeWindowReader func(ctx context.Context, accessToken string) (status int, windows json.RawMessage, err error)

// NewClaudeFetcher maps the windows of read to the raw windows of a check, the way the windows of
// the Codex probe are mapped. The adapter cannot do it: only the app layer knows the check.
func NewClaudeFetcher(read ClaudeWindowReader) ClaudeUsageFetcher {
	return func(ctx context.Context, accessToken string) (int, []orch.CheckWindow, error) {
		status, windows, err := read(ctx, accessToken)
		if err != nil {
			return 0, nil, fmt.Errorf("claude usage read: %w", err)
		}
		return status, parseProbeWindows(windows), nil
	}
}

// checkEntry is one principal's cached reading.
type checkEntry struct {
	version string
	reading Reading
}

// Read measures one principal. A reading of the same login version that is younger than maxAge is
// returned as it is (the cache holds one reading per principal for [quotaCheckTTL] at most); a new
// login version always reads again. Concurrent calls for one principal are not coalesced: the check
// schedule is the one steady caller.
func (q *Quota) Read(ctx context.Context, t CheckTarget, maxAge time.Duration) Reading {
	maxAge = min(maxAge, quotaCheckTTL)
	version, err := q.credentials.Version(ctx, t.ID)
	if err != nil {
		q.log.WarnContext(ctx, "quota credential unavailable", event(EventQuotaLoginVersionUnavailable), slog.String("principal", t.ID))
		return Reading{Outcome: ReadError, Code: codeLoginStoreFailed, ReadAt: q.now().UTC()}
	}
	q.mu.Lock()
	if e, ok := q.checks[t.ID]; ok && maxAge > 0 && e.version == version && q.now().Sub(e.reading.ReadAt) < maxAge {
		q.mu.Unlock()
		return e.reading
	}
	q.mu.Unlock()
	var r Reading
	switch t.Provider {
	case quotaCodexID:
		r = q.readCodexCheck(ctx, t.ID, version)
	case quotaClaudeID:
		r = q.readClaudeCheck(ctx, t.ID, version)
	default:
		r = Reading{Outcome: ReadNotConfigured, Code: CodeNotConfigured}
	}
	r.ReadAt = q.now().UTC()
	if r.Outcome != ReadNotConfigured {
		q.mu.Lock()
		if q.checks == nil {
			q.checks = map[string]checkEntry{}
		}
		q.checks[t.ID] = checkEntry{version: version, reading: r}
		q.mu.Unlock()
	}
	return r
}

// settle re-reads the version after a reading: an activation that replaced the login in the
// meantime makes the reading belong to neither version, and it is reported as such. A principal
// found without a login keeps the version it was read on.
func (q *Quota) settle(ctx context.Context, id, version string, r Reading) Reading {
	if r.Outcome == ReadNoLogin {
		return r
	}
	if after, err := q.credentials.Version(ctx, id); err != nil || after != version {
		return Reading{Outcome: ReadError, Code: CodeLoginChanged, Version: version}
	}
	return r
}

// readCodexCheck reads the Codex windows of one principal with the isolated probe, in its login folder.
func (q *Quota) readCodexCheck(ctx context.Context, id, version string) Reading {
	if q.launch == nil {
		return Reading{Outcome: ReadNotConfigured, Code: CodeNotConfigured}
	}
	g := q.locate(ctx, id)
	if g.home == "" {
		if g.reason == quotaLoginMissing {
			return Reading{Outcome: ReadNoLogin, Version: version}
		}
		return Reading{Outcome: ReadError, Code: CodeFolderFailed, Version: version}
	}
	p := q.probe(ctx, quotaCodexID, g, q.now().UTC())
	r := Reading{Version: version}
	switch {
	case p.Status == "available":
		r.Outcome, r.Windows = ReadOK, parseProbeWindows(p.Windows)
	case p.Reason == quotaAuthRequired:
		r.Outcome, r.Code = ReadAuthRefused, CodeAuthRefused
	default:
		r.Outcome, r.Code = ReadError, CodeProviderFailed
	}
	return q.settle(ctx, id, version, r)
}

// readClaudeCheck reads the Claude windows of one principal with the access token of its host-held login.
func (q *Quota) readClaudeCheck(ctx context.Context, id, version string) Reading {
	if q.claudeLogin == nil || q.claudeFetch == nil {
		return Reading{Outcome: ReadNotConfigured, Code: CodeNotConfigured}
	}
	if version == "" {
		return Reading{Outcome: ReadNoLogin}
	}
	raw, err := q.claudeLogin.ClaudeHostCredential(ctx, id)
	if errors.Is(err, fs.ErrNotExist) {
		return Reading{Outcome: ReadNoLogin, Version: version}
	}
	if err != nil {
		q.log.WarnContext(ctx, "quota login folder unavailable", event(EventQuotaLoginFolderUnavailable), slog.String("principal", id))
		return Reading{Outcome: ReadError, Code: CodeFolderFailed, Version: version}
	}
	// A setup token explicitly scoped to inference cannot read usage. Report unavailable
	// windows without sending it to that endpoint or treating its 403 as a refused login.
	login, _ := parseOAuth(raw)
	var scopes []string
	inferenceOnly := login.str("refreshToken") == "" && json.Unmarshal(login.oauth["scopes"], &scopes) == nil && len(scopes) == 1 && scopes[0] == "user:inference"
	token, expires, err := ClaudeAccessToken(raw)
	clear(raw)
	switch {
	case err != nil:
		return Reading{Outcome: ReadError, Code: CodeLoginUnreadable, Version: version}
	case !expires.IsZero() && !expires.After(q.now()):
		// The host refreshes the token ahead of its expiry; one that has run out is a refresh that
		// has not succeeded yet, not a refusal of the provider.
		return Reading{Outcome: ReadError, Code: CodeTokenExpired, Version: version}
	}
	runCtx, cancel := context.WithTimeout(ctx, quotaProbeTimeout)
	defer cancel()
	if inferenceOnly {
		return q.settle(ctx, id, version, Reading{Outcome: ReadError, Code: CodeNotConfigured, Version: version})
	}
	status, windows, err := q.claudeFetch(runCtx, token)
	r := Reading{Version: version}
	switch {
	case err != nil:
		r.Outcome, r.Code = ReadError, CodeProviderFailed
	case status == 200:
		r.Outcome, r.Windows = ReadOK, windows
	case status == 401 || status == 403:
		r.Outcome, r.Code = ReadAuthRefused, CodeAuthRefused
	default:
		r.Outcome, r.Code = ReadError, CodeProviderFailed
	}
	return q.settle(ctx, id, version, r)
}

// probeWindow is one window of the isolated probe's normalized answer.
type probeWindow struct {
	ID            string     `json:"id"`
	UsedPercent   float64    `json:"usedPercent"`
	ResetsAt      *time.Time `json:"resetsAt"`
	WindowMinutes *int       `json:"windowMinutes"`
}

// parseProbeWindows reads the windows of a probe's provider entry; an unreadable list is none.
func parseProbeWindows(raw json.RawMessage) []orch.CheckWindow {
	var in []probeWindow
	if json.Unmarshal(raw, &in) != nil {
		return nil
	}
	out := make([]orch.CheckWindow, 0, len(in))
	for _, w := range in {
		out = append(out, orch.CheckWindow{ID: w.ID, UsedPercent: w.UsedPercent, ResetsAt: w.ResetsAt, WindowMinutes: w.WindowMinutes})
	}
	return out
}
