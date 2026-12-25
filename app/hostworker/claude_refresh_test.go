package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// memLogin is an in-memory host login store: it holds a flag while the callback runs, so a test
// can see that the lock is held across the HTTP call.
type memLogin struct {
	mu      sync.Mutex
	file    []byte
	locked  bool
	noLogin bool
	writes  int
	// version is the login version the store names when it records "not signed in"; "" names none.
	version string
}

// refusedAt is the error a store returns for a refusal it recorded: it names the login version.
type refusedAt struct {
	version string
	err     error
}

func (e refusedAt) Error() string          { return e.err.Error() }
func (e refusedAt) Unwrap() error          { return e.err }
func (e refusedAt) RefusedVersion() string { return e.version }

func (m *memLogin) ClaudeHostCredential(context.Context, string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.file...), nil
}

func (m *memLogin) RefreshClaude(ctx context.Context, _ string, fn func(context.Context, []byte) ([]byte, error)) (bool, error) {
	m.mu.Lock()
	m.locked = true
	cur := append([]byte(nil), m.file...)
	m.mu.Unlock()
	next, err := fn(ctx, cur)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.locked = false
	if err != nil {
		var gone interface{ NoLogin() bool }
		if errors.As(err, &gone) && gone.NoLogin() {
			m.noLogin = true
			if m.version != "" {
				err = refusedAt{version: m.version, err: err}
			}
		}
		return false, err
	}
	if next == nil {
		return false, nil
	}
	m.file, m.writes = next, m.writes+1
	return true, nil
}

func (m *memLogin) isLocked() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.locked
}

const clock = 1_800_000_000_000 // milliseconds

func loginFile(t *testing.T, expiresInMin int) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"claudeAiOauth": map[string]any{"accessToken": "acc-old", "refreshToken": "ref-old", "expiresAt": clock + int64(expiresInMin)*60_000, "scopes": []string{"user:inference", "user:profile"}, "subscriptionType": "max"},
		"mcpOAuth":      map[string]any{"srv": "x"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// fakePoster stands in for the token endpoint: no test touches the network.
type fakePoster struct {
	fn    func(body []byte) (int, string, error)
	calls int
}

func (f *fakePoster) PostToken(_ context.Context, body []byte) (status int, response []byte, err error) {
	f.calls++
	status, answer, err := f.fn(body)
	return status, []byte(answer), err
}

func answering(status int, body string) *fakePoster {
	return &fakePoster{fn: func([]byte) (int, string, error) { return status, body, nil }}
}

func newRefresher(login *memLogin, p ClaudeTokenPoster) *ClaudeRefresher {
	return &ClaudeRefresher{Login: login, Poster: p, Now: func() time.Time { return time.UnixMilli(clock) }}
}

func oauthOf(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	f, err := parseOAuth(raw)
	if err != nil {
		t.Fatal(err)
	}
	return f.oauth
}

// The login is refreshed only inside the lead time.
func TestClaudeRefreshOnlyInsideTheLead(t *testing.T) {
	post := answering(200, `{"access_token":"acc-new","refresh_token":"ref-new","expires_in":28800}`)
	login := &memLogin{file: loginFile(t, 61)}
	if err := newRefresher(login, post).Refresh(context.Background(), "p"); err != nil || post.calls != 0 || login.writes != 0 {
		t.Fatalf("61 minutes left: calls=%d writes=%d err=%v", post.calls, login.writes, err)
	}
	login.file = loginFile(t, 59)
	if err := newRefresher(login, post).Refresh(context.Background(), "p"); err != nil || post.calls != 1 || login.writes != 1 {
		t.Fatalf("59 minutes left: calls=%d writes=%d err=%v", post.calls, login.writes, err)
	}
	o := oauthOf(t, login.file)
	if string(o["accessToken"]) != `"acc-new"` || string(o["refreshToken"]) != `"ref-new"` || string(o["subscriptionType"]) != `"max"` {
		t.Fatalf("fields: %s", login.file)
	}
}

// An answer without refresh_token keeps the old one; the request carries the stored client and
// scopes under the lock; the refresh token expiry is stored when given; other fields stay.
func TestClaudeRefreshKeepsOldRefreshTokenAndHoldsTheLock(t *testing.T) {
	login := &memLogin{file: loginFile(t, 10)}
	var body map[string]string
	locked := false
	post := &fakePoster{fn: func(raw []byte) (int, string, error) {
		locked = login.isLocked()
		_ = json.Unmarshal(raw, &body)
		return 200, `{"access_token":"acc-new","expires_in":3600,"refresh_token_expires_in":86400}`, nil
	}}
	if err := newRefresher(login, post).Refresh(context.Background(), "p"); err != nil {
		t.Fatal(err)
	}
	if !locked {
		t.Fatal("the principal's lock must be held across the HTTP request")
	}
	if body["grant_type"] != "refresh_token" || body["refresh_token"] != "ref-old" || body["client_id"] != ClaudeClientID || body["scope"] != "user:inference user:profile" {
		t.Fatalf("request: %v", body)
	}
	o := oauthOf(t, login.file)
	if string(o["refreshToken"]) != `"ref-old"` || string(o["refreshTokenExpiresAt"]) != "1800086400000" || string(o["expiresAt"]) != "1800003600000" {
		t.Fatalf("stored: %s", login.file)
	}
	var top map[string]json.RawMessage
	_ = json.Unmarshal(login.file, &top)
	if string(top["mcpOAuth"]) != `{"srv":"x"}` {
		t.Fatalf("top-level fields must stay: %s", login.file)
	}
}

// invalid_grant records "not signed in" and leaves the file as it was.
func TestClaudeRefreshInvalidGrantKeepsTheFile(t *testing.T) {
	login := &memLogin{file: loginFile(t, 5)}
	before := string(login.file)
	err := newRefresher(login, answering(400, `{"error":"invalid_grant"}`)).Refresh(context.Background(), "p")
	if !errors.Is(err, ErrClaudeInvalidGrant) || !login.noLogin || string(login.file) != before || login.writes != 0 {
		t.Fatalf("err=%v noLogin=%v writes=%d", err, login.noLogin, login.writes)
	}
}

// invalid_grant means "not signed in" only on 400/401; the error may be a string or an object; on any
// other status the refresh is retried, and only HTTP 200 with a token is a success.
func TestClaudeRefreshReadsTheAnswerLikeThePinnedCLI(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		noLog  bool
		retry  bool
	}{
		{"401 string", 401, `{"error":"invalid_grant"}`, true, false},
		{"400 object", 400, `{"error":{"type":"invalid_grant","message":"x"}}`, true, false},
		{"403 invalid_grant", 403, `{"error":"invalid_grant"}`, false, true},
		{"500 invalid_grant", 500, `{"error":"invalid_grant"}`, false, true},
		{"400 other", 400, `{"error":"invalid_request"}`, false, true},
		{"201 token", 201, `{"access_token":"a","expires_in":10}`, false, true},
		{"200 empty", 200, `{}`, false, true},
	} {
		login := &memLogin{file: loginFile(t, 5)}
		before := string(login.file)
		err := newRefresher(login, answering(tc.status, tc.body)).Refresh(context.Background(), "p")
		if login.noLogin != tc.noLog || errors.Is(err, ErrClaudeRefreshRetry) != tc.retry || string(login.file) != before {
			t.Errorf("%s: err=%v noLogin=%v", tc.name, err, login.noLogin)
		}
	}
	login := &memLogin{file: loginFile(t, 5)}
	post := answering(200, `{"access_token":"n","expires_in":60,"scope":"user:inference user:file_upload"}`)
	if err := newRefresher(login, post).Refresh(context.Background(), "p"); err != nil {
		t.Fatal(err)
	}
	if o := oauthOf(t, login.file); string(o["scopes"]) != `["user:inference","user:file_upload"]` || string(o["expiresAt"]) != "1800000060000" {
		t.Fatalf("stored: %s", login.file)
	}
}

// A 5xx or a lost connection is a retry and changes nothing; Run backs the principal off.
func TestClaudeRefreshServerErrorRetries(t *testing.T) {
	status, lost := 502, false
	post := &fakePoster{fn: func([]byte) (int, string, error) {
		if lost {
			return 0, "", errors.New("connection reset")
		}
		if status != 200 {
			return status, "", nil
		}
		return 200, `{"access_token":"acc-new","expires_in":3600}`, nil
	}}
	login := &memLogin{file: loginFile(t, 5)}
	r := newRefresher(login, post)
	if err := r.Refresh(context.Background(), "p"); !errors.Is(err, ErrClaudeRefreshRetry) || login.writes != 0 || login.noLogin {
		t.Fatalf("5xx: err=%v writes=%d noLogin=%v", err, login.writes, login.noLogin)
	}
	status = 200
	if err := r.Refresh(context.Background(), "p"); err != nil || login.writes != 1 {
		t.Fatalf("after recovery: %v writes=%d", err, login.writes)
	}
	lost = true
	login.file = loginFile(t, 5)
	if err := r.Refresh(context.Background(), "p"); !errors.Is(err, ErrClaudeRefreshRetry) {
		t.Fatalf("transport error: %v", err)
	}
}

// The session copy has no refreshToken and no refreshTokenExpiresAt key at all, and keeps the rest.
func TestClaudeSessionCopyHasNoRefreshKeys(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": "a", "refreshToken": "r", "refreshTokenExpiresAt": 5, "expiresAt": 9, "scopes": []string{"s"}, "subscriptionType": "pro"}, "mcpOAuth": 1})
	copied, err := ClaudeSessionCopy(raw)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]map[string]json.RawMessage
	if err := json.Unmarshal(copied, &top); err != nil || len(top) != 1 {
		t.Fatalf("shape: %s %v", copied, err)
	}
	o := top["claudeAiOauth"]
	for _, key := range []string{"refreshToken", "refreshTokenExpiresAt"} {
		if _, ok := o[key]; ok {
			t.Fatalf("%s must be absent, not empty: %s", key, copied)
		}
	}
	if string(o["accessToken"]) != `"a"` || string(o["expiresAt"]) != "9" || string(o["subscriptionType"]) != `"pro"` {
		t.Fatalf("fields: %s", copied)
	}
}

type fakeSync struct {
	mu    sync.Mutex
	busy  bool
	calls []string
}

type busyErr struct{}

func (busyErr) Error() string { return "busy" }
func (busyErr) Busy() bool    { return true }

func (f *fakeSync) CredentialSync(_ context.Context, root, cli, principal string, oauth []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.busy {
		return busyErr{}
	}
	f.calls = append(f.calls, root+"|"+cli+"|"+principal+"|"+string(oauth))
	return nil
}

// A launch whose access token cannot outlive the turn plus the CLI's own window is refused; the
// registry rewrites a live copy after a refresh and retries a busy lock on the next reconcile.
func TestClaudeCopiesSeedMarginAndRewrite(t *testing.T) {
	login := &memLogin{file: loginFile(t, 20)}
	syncer := &fakeSync{}
	copies := &ClaudeCopies{Sync: syncer, Login: login, Now: func() time.Time { return time.UnixMilli(clock) }}
	if _, err := copies.Seed(context.Background(), "p", "/s/r", "/s/r/home/.claude", 30*time.Minute, true); !errors.Is(err, ErrClaudeTokenShort) {
		t.Fatalf("20 minutes left for a 30 minute turn: %v", err)
	}
	if len(syncer.calls) != 0 {
		t.Fatal("a refused launch writes nothing")
	}
	if _, err := copies.Seed(context.Background(), "p", "/s/r", "/s/r/home/.claude", 10*time.Minute, true); err != nil || len(syncer.calls) != 1 || copies.Live("p") != 1 {
		t.Fatalf("seed: %v calls=%d live=%d", err, len(syncer.calls), copies.Live("p"))
	}
	r := newRefresher(login, answering(200, `{"access_token":"acc-new","expires_in":28800}`))
	r.Copies = copies
	syncer.busy = true
	if err := r.Refresh(context.Background(), "p"); err != nil || len(syncer.calls) != 1 {
		t.Fatalf("busy lock: %v calls=%d", err, len(syncer.calls))
	}
	syncer.busy = false
	copies.Rewrite(context.Background(), "p")
	if len(syncer.calls) != 2 {
		t.Fatalf("reconcile after a busy lock: %d", len(syncer.calls))
	}
	if want := "/s/r|/s/r/home/.claude|p|"; syncer.calls[1][:len(want)] != want || json.Valid([]byte(syncer.calls[1][len(want):])) == false {
		t.Fatalf("rewrite: %s", syncer.calls[1])
	}
	// The reconcile is authoritative (B2b-2 fix 5): a copy that looks current is written again, so
	// a session that deleted or changed claudeAiOauth is repaired by the next tick.
	copies.Rewrite(context.Background(), "p")
	if len(syncer.calls) != 3 || syncer.calls[2] != syncer.calls[1] {
		t.Fatalf("every reconcile writes the host's current login: %d", len(syncer.calls))
	}
}

// A new login replaces the old one for good (B2b-2, item 4): the folders of the runs that live
// at that moment are marked once and logged with the principal and their number, and the
// refresher no longer rewrites them, while a run seeded after the activation, or of another
// principal, keeps following the host's login.
func TestClaudeCopiesRetireStopsRewritingTheOldLoginsFolders(t *testing.T) {
	login := &memLogin{file: loginFile(t, 600)}
	syncer := &fakeSync{}
	var logged bytes.Buffer
	copies := &ClaudeCopies{Sync: syncer, Login: login, Now: func() time.Time { return time.UnixMilli(clock) }, Log: slog.New(slog.NewTextHandler(&logged, nil))}
	ctx := context.Background()
	for _, root := range []string{"/s/a", "/s/b"} {
		if _, err := copies.Seed(ctx, "p", root, root+"/home/.claude", 10*time.Minute, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := copies.Seed(ctx, "other", "/s/o", "/s/o/home/.claude", 10*time.Minute, true); err != nil {
		t.Fatal(err)
	}
	if n := copies.Retire(ctx, "p"); n != 2 {
		t.Fatalf("marked %d folders, want 2", n)
	}
	if out := logged.String(); !strings.Contains(out, "event=claude_sessions_restart") || !strings.Contains(out, "principal=p") || !strings.Contains(out, "count=2") {
		t.Fatalf("the restart mark is logged with the principal and the count: %s", out)
	}
	if n := copies.Retire(ctx, "p"); n != 0 {
		t.Fatalf("a folder is marked once: %d", n)
	}
	if n := copies.Retire(ctx, "nobody"); n != 0 {
		t.Fatalf("a principal without folders marks none: %d", n)
	}
	seeded := len(syncer.calls)
	// The refresher writes the new login's refresh: the retired folders stay as they are.
	r := newRefresher(login, answering(200, `{"access_token":"acc-new","expires_in":28800}`))
	r.Copies = copies
	r.Lead = 24 * time.Hour
	if err := r.Refresh(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	copies.Rewrite(ctx, "p")
	if len(syncer.calls) != seeded {
		t.Fatalf("a retired folder was rewritten: %v", syncer.calls[seeded:])
	}
	// A run that starts after the activation is current and follows the next refresh.
	if _, err := copies.Seed(ctx, "p", "/s/c", "/s/c/home/.claude", 10*time.Minute, true); err != nil {
		t.Fatal(err)
	}
	r = newRefresher(login, answering(200, `{"access_token":"acc-newer","expires_in":28800}`))
	r.Copies, r.Lead = copies, 24*time.Hour
	if err := r.Refresh(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	copies.Rewrite(ctx, "p")
	if len(syncer.calls) < seeded+2 {
		t.Fatalf("the run seeded after the activation follows the refresh: %v", syncer.calls[seeded:])
	}
	for _, call := range syncer.calls[seeded+1:] {
		if !strings.HasPrefix(call, "/s/c|") {
			t.Fatalf("only the new run follows the host's login: %v", syncer.calls[seeded:])
		}
	}
}

// The check schedule is told of a principal whose refresh token the provider refused, so that its
// missing login reads as expired; a refresh that is only retried, or that succeeds, tells nothing.
func TestClaudeRefreshTellsTheCheckOfAnInvalidGrant(t *testing.T) {
	var told []string
	refresher := func(login *memLogin, p ClaudeTokenPoster) *ClaudeRefresher {
		r := newRefresher(login, p)
		r.OnInvalidGrant = func(principal, version string) { told = append(told, principal+"@"+version) }
		return r
	}
	ctx := context.Background()
	_ = refresher(&memLogin{file: loginFile(t, 5)}, answering(500, `{}`)).Refresh(ctx, "p-retry")
	_ = refresher(&memLogin{file: loginFile(t, 5)}, answering(200, `{"access_token":"a","expires_in":3600}`)).Refresh(ctx, "p-ok")
	_ = refresher(&memLogin{file: loginFile(t, 500)}, answering(400, `{"error":"invalid_grant"}`)).Refresh(ctx, "p-not-due")
	if len(told) != 0 {
		t.Fatalf("told without a refusal: %v", told)
	}
	err := refresher(&memLogin{file: loginFile(t, 5)}, answering(400, `{"error":"invalid_grant"}`)).Refresh(ctx, "p-refused")
	if !errors.Is(err, ErrClaudeInvalidGrant) || len(told) != 1 || told[0] != "p-refused@" {
		t.Fatalf("err=%v told=%v", err, told)
	}
	// A store that names the refused login (the real one does) passes its version on.
	told = nil
	err = refresher(&memLogin{file: loginFile(t, 5), version: "v2"}, answering(400, `{"error":"invalid_grant"}`)).Refresh(ctx, "p-named")
	if !errors.Is(err, ErrClaudeInvalidGrant) || len(told) != 1 || told[0] != "p-named@v2" {
		t.Fatalf("err=%v told=%v", err, told)
	}
}
