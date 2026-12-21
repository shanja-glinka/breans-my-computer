package hostworker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
)

// The host as the single refresher of Claude's login (IMPL-059 B2b-2, D-92 п. 9, redaction 5).
// The full login, with its refresh token, lives in the principal's host folder and never enters
// a unit. The host refreshes it with a direct request to the provider's token endpoint and gives
// every session a copy without the refresh token ([ClaudeSessionCopy]), rewritten after each
// refresh ([ClaudeCopies]).

const (
	// ClaudeClientID is the CLI's own OAuth client id, used when the stored login names none.
	ClaudeClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	// ClaudeRefreshLead is how long before the access token expires the host refreshes it.
	ClaudeRefreshLead = 60 * time.Minute
	// ClaudeSelfRefreshWindow is the last stretch of the access token's life in which the CLI
	// would try to refresh by itself; a copy must outlive its run by at least this much.
	ClaudeSelfRefreshWindow = 5 * time.Minute
)

// ClaudeTokenPoster posts a refresh request body (JSON) to the provider's token endpoint and
// returns the HTTP status and the (bounded) answer body. A transport failure or timeout is an
// error: the refresh is retried later.
type ClaudeTokenPoster interface {
	PostToken(ctx context.Context, body []byte) (status int, response []byte, err error)
}

var (
	// ErrClaudeInvalidGrant reports that the provider refused the refresh token: the principal has
	// no login until an admin signs in again. The login file is kept as it is.
	ErrClaudeInvalidGrant = errors.New("claude refresh token refused")
	// ErrClaudeRefreshRetry reports a refresh that may be tried again: a timeout, a transport error
	// or a 5xx answer. The token may have been spent by a request whose answer was lost.
	ErrClaudeRefreshRetry = errors.New("claude token refresh failed, retry later")
	// ErrClaudeTokenShort refuses a launch whose access token would not outlive the run.
	ErrClaudeTokenShort = errors.New("claude access token too short for the run")
	// ErrClaudeLoginChanging refuses the start of a session while a new login of its principal is
	// being activated: the copy would be taken from a login that is being replaced. A start made a
	// moment later reads the new login.
	ErrClaudeLoginChanging = errors.New("claude login is being replaced")
)

// noLoginError is returned from the refresh callback so that the store records «нет входа».
type noLoginRefused struct{}

func (noLoginRefused) Error() string { return ErrClaudeInvalidGrant.Error() }
func (noLoginRefused) NoLogin() bool { return true }
func (noLoginRefused) Unwrap() error { return ErrClaudeInvalidGrant }

// ClaudeHostLogin is the login store's side of the host-held Claude login.
type ClaudeHostLogin interface {
	// ClaudeHostCredential returns the file of principal's full login under the shared lock.
	ClaudeHostCredential(ctx context.Context, principal string) ([]byte, error)
	// RefreshClaude holds the exclusive lock across fn and writes its result before returning.
	RefreshClaude(ctx context.Context, principal string, fn func(ctx context.Context, current []byte) (next []byte, err error)) (changed bool, err error)
}

// ClaudeRefresher refreshes the host-held Claude logins. It is the only writer of them.
type ClaudeRefresher struct {
	// Login is the host login store.
	Login ClaudeHostLogin
	// Poster sends the refresh request to the provider's token endpoint (adapters/claudeoauth);
	// tests inject a fake, so no test touches the network.
	Poster ClaudeTokenPoster
	// Lead is how long before expiry the token is refreshed; zero means [ClaudeRefreshLead].
	Lead time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Copies is told of every refreshed login so that live copies follow; nil tells nothing.
	Copies *ClaudeCopies
	// OnInvalidGrant is told of the principal whose refresh token the provider refused, and of the
	// version of the login that was refused ("" when the store does not name it), so that its
	// principal check reads «expired» under that version; nil tells nothing.
	OnInvalidGrant func(principal, version string)
	Log            *slog.Logger
}

// oauthFields is the claudeAiOauth object of the login file, field by field: a field this code
// does not know is kept as it is.
type oauthFile struct {
	top   map[string]json.RawMessage
	oauth map[string]json.RawMessage
}

func parseOAuth(raw []byte) (oauthFile, error) {
	f := oauthFile{top: map[string]json.RawMessage{}, oauth: map[string]json.RawMessage{}}
	if json.Unmarshal(raw, &f.top) != nil || json.Unmarshal(f.top["claudeAiOauth"], &f.oauth) != nil || len(f.oauth) == 0 {
		return oauthFile{}, errors.New("claude login file is unreadable")
	}
	return f, nil
}

func (f oauthFile) str(key string) string {
	var v string
	_ = json.Unmarshal(f.oauth[key], &v)
	return v
}

// ExpiresAt is the access token's expiry (milliseconds since the epoch in the file), zero if absent.
func (f oauthFile) expiresAt() time.Time {
	var ms int64
	if json.Unmarshal(f.oauth["expiresAt"], &ms) != nil || ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

func (f oauthFile) marshal() ([]byte, error) {
	oauth, err := json.Marshal(f.oauth)
	if err != nil {
		return nil, err
	}
	f.top["claudeAiOauth"] = oauth
	return json.Marshal(f.top)
}

// ClaudeSessionCopy is the content of a session's .credentials.json oauth object: every field of
// the login except refreshToken and refreshTokenExpiresAt, whose keys are absent altogether — the
// CLI takes an empty string for a dead login. The result is {"claudeAiOauth": {...}}.
func ClaudeSessionCopy(raw []byte) ([]byte, error) {
	f, err := parseOAuth(raw)
	if err != nil {
		return nil, err
	}
	copied := make(map[string]json.RawMessage, len(f.oauth))
	for k, v := range f.oauth {
		if k != "refreshToken" && k != "refreshTokenExpiresAt" {
			copied[k] = v
		}
	}
	return json.Marshal(map[string]any{"claudeAiOauth": copied})
}

// ClaudeAccessToken returns the access token and its expiry from a login file, for the quota read.
func ClaudeAccessToken(raw []byte) (token string, expires time.Time, err error) {
	f, err := parseOAuth(raw)
	if err != nil || f.str("accessToken") == "" {
		return "", time.Time{}, errors.New("claude login file is unreadable")
	}
	return f.str("accessToken"), f.expiresAt(), nil
}

func (r *ClaudeRefresher) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Refresh refreshes principal's login when its access token expires within the lead time. The
// principal's exclusive lock is held across the request. An answer without a refresh token keeps
// the old one; invalid_grant records «нет входа» and keeps the file; a timeout, a transport error
// or a 5xx is [ErrClaudeRefreshRetry] and leaves the file unchanged. After a write the live copies
// are rewritten.
func (r *ClaudeRefresher) Refresh(ctx context.Context, principal string) error {
	changed, err := r.Login.RefreshClaude(ctx, principal, func(ctx context.Context, current []byte) ([]byte, error) {
		f, err := parseOAuth(current)
		if err != nil {
			return nil, err
		}
		lead := r.Lead
		if lead <= 0 {
			lead = ClaudeRefreshLead
		}
		if exp := f.expiresAt(); !exp.IsZero() && exp.Sub(r.now()) > lead {
			return nil, nil
		}
		return r.exchange(ctx, f)
	})
	if err != nil {
		if errors.Is(err, ErrClaudeInvalidGrant) && r.OnInvalidGrant != nil {
			version := ""
			if named, ok := errors.AsType[interface {
				error
				RefusedVersion() string
			}](err); ok {
				version = named.RefusedVersion()
			}
			r.OnInvalidGrant(principal, version)
		}
		return err
	}
	if changed && r.Copies != nil {
		r.Copies.Rewrite(ctx, principal)
	}
	return nil
}

// exchange posts the refresh request and returns the next file content.
func (r *ClaudeRefresher) exchange(ctx context.Context, f oauthFile) ([]byte, error) {
	refresh := f.str("refreshToken")
	if refresh == "" {
		return nil, noLoginRefused{}
	}
	client := f.str("clientId")
	if client == "" {
		client = ClaudeClientID
	}
	var scopes []string
	_ = json.Unmarshal(f.oauth["scopes"], &scopes)
	body, err := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": refresh, "client_id": client, "scope": strings.Join(scopes, " ")})
	if err != nil {
		return nil, err
	}
	if r.Poster == nil {
		return nil, errors.New("claude token endpoint is not configured")
	}
	status, raw, err := r.Poster.PostToken(ctx, body)
	if err != nil {
		return nil, r.retry(ctx)
	}
	// The answer fields are those of the CLI's refresh as checked on 2.1.293 (not re-checked
	// on 2.1.325 or 2.1.326): success is HTTP 200 only.
	var answer struct {
		Error        json.RawMessage `json:"error"`
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		ExpiresIn    int64           `json:"expires_in"`
		Scope        string          `json:"scope"`
		RefreshIn    int64           `json:"refresh_token_expires_in"`
	}
	_ = json.Unmarshal(raw, &answer)
	switch {
	case status >= 500:
		return nil, r.retry(ctx)
	case (status == 400 || status == 401) && oauthErrorCode(answer.Error) == "invalid_grant":
		r.logger().WarnContext(ctx, "claude refresh token refused: the principal has no login", event(EventClaudeInvalidGrant))
		return nil, noLoginRefused{}
	case status != 200 || answer.AccessToken == "" || answer.ExpiresIn <= 0:
		r.logger().WarnContext(ctx, "claude token refresh answered unexpectedly", event(EventClaudeRefreshRejected), slog.Int("status", status))
		return nil, ErrClaudeRefreshRetry
	}
	set := func(key string, v any) {
		b, _ := json.Marshal(v)
		f.oauth[key] = b
	}
	set("accessToken", answer.AccessToken)
	set("expiresAt", r.now().Add(time.Duration(answer.ExpiresIn)*time.Second).UnixMilli())
	if answer.RefreshToken != "" {
		set("refreshToken", answer.RefreshToken)
	}
	if answer.Scope != "" {
		set("scopes", strings.Fields(answer.Scope))
	}
	if answer.RefreshIn > 0 {
		set("refreshTokenExpiresAt", r.now().Add(time.Duration(answer.RefreshIn)*time.Second).UnixMilli())
	}
	return f.marshal()
}

// oauthErrorCode reads the OAuth error code from an answer's error member: a string, or an object
// with a type or code.
func oauthErrorCode(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var o struct {
		Type string `json:"type"`
		Code string `json:"code"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return cmp.Or(o.Type, o.Code)
	}
	return ""
}

// retry logs the residual risk of a lost answer and returns [ErrClaudeRefreshRetry].
func (r *ClaudeRefresher) retry(ctx context.Context) error {
	r.logger().WarnContext(ctx, "claude token refresh did not complete: the refresh token may have been spent", event(EventClaudeRefreshRetry))
	return ErrClaudeRefreshRetry
}

func (r *ClaudeRefresher) logger() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.New(slog.DiscardHandler)
}

// Run refreshes every principal each tick, with a pause that doubles (up to an hour) after a
// retryable failure of that principal, until ctx ends. The live copies are reconciled on every
// tick, whatever the refresh did or whether it is paused: the host's current login is written into
// every live folder, so a copy the last tick could not write (a busy lock) or that the session
// changed is repaired, and a refresh that failed or waits out its pause never keeps the current
// token away from a session.
func (r *ClaudeRefresher) Run(ctx context.Context, principals []string, tick time.Duration) {
	backoff := map[string]time.Duration{}
	next := map[string]time.Time{}
	timer := time.NewTicker(tick)
	defer timer.Stop()
	for {
		for _, p := range principals {
			if !r.now().Before(next[p]) {
				err := r.Refresh(ctx, p)
				if errors.Is(err, ErrClaudeRefreshRetry) {
					backoff[p] = min(max(backoff[p]*2, tick), time.Hour)
					next[p] = r.now().Add(backoff[p])
				} else {
					delete(backoff, p)
					delete(next, p)
				}
			}
			if r.Copies != nil {
				r.Copies.Rewrite(ctx, p)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}
