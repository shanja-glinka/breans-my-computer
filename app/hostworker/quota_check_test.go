package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// claudeUsage stands in for the provider's usage endpoint: no test touches the network.
type claudeUsage struct {
	mu      sync.Mutex
	status  int
	windows []orch.CheckWindow
	err     error
	calls   int
	tokens  []string
	// onCall runs inside the read, to change the world while it is in flight.
	onCall func()
}

func (c *claudeUsage) fetch(_ context.Context, token string) (int, []orch.CheckWindow, error) {
	c.mu.Lock()
	c.calls++
	c.tokens = append(c.tokens, token)
	status, windows, err, onCall := c.status, c.windows, c.err, c.onCall
	c.mu.Unlock()
	if onCall != nil {
		onCall()
	}
	return status, windows, err
}

func newCheckFixture(t *testing.T, versions map[string]string) (*Quota, *fakeLogins, *fakeLauncher, *claudeUsage) {
	t.Helper()
	quota, logins, launcher := newQuotaFixture(t, versions)
	usage := &claudeUsage{status: 200, windows: []orch.CheckWindow{{ID: "five_hour", UsedPercent: 10}, {ID: "seven_day", UsedPercent: 20}}}
	quota.WithClaude(logins, usage.fetch)
	return quota, logins, launcher, usage
}

// versionFails is a login store whose version cannot be read.
type versionFails struct {
	*fakeLogins
	err error
}

func (v versionFails) Version(context.Context, string) (string, error) { return "", v.err }

var (
	codexTarget  = CheckTarget{ID: "viena-codex", Provider: "codex"}
	claudeTarget = CheckTarget{ID: "viena-claude", Provider: "claude"}
)

// The Claude read keeps the HTTP status of the provider's answer apart: a 200 is an answer (its
// windows may be absent), a 401 or 403 is a refusal of the login, anything else a failure; a login
// that is missing is told from all of them, and the token that is not usable is never sent.
func TestReadClaudeMapsTheAnswerOfTheProvider(t *testing.T) {
	for name, tc := range map[string]struct {
		version string
		file    []byte
		fileErr error
		status  int
		fetch   error
		outcome ReadOutcome
		code    string
		windows int
		sent    bool
	}{
		"200 with windows":       {version: "v2", status: 200, outcome: ReadOK, windows: 2, sent: true},
		"200 without windows":    {version: "v2", status: 200, outcome: ReadOK, sent: true},
		"401":                    {version: "v2", status: 401, outcome: ReadAuthRefused, code: CodeAuthRefused, sent: true},
		"403":                    {version: "v2", status: 403, outcome: ReadAuthRefused, code: CodeAuthRefused, sent: true},
		"500":                    {version: "v2", status: 500, outcome: ReadError, code: CodeProviderFailed, sent: true},
		"429":                    {version: "v2", status: 429, outcome: ReadError, code: CodeProviderFailed, sent: true},
		"transport error":        {version: "v2", fetch: errors.New("synthetic"), outcome: ReadError, code: CodeProviderFailed, sent: true},
		"no login version":       {version: "", outcome: ReadNoLogin},
		"login file missing":     {version: "v2", fileErr: fs.ErrNotExist, outcome: ReadNoLogin},
		"login folder failed":    {version: "v2", fileErr: errors.New("synthetic"), outcome: ReadError, code: CodeFolderFailed},
		"file is not a login":    {version: "v2", file: []byte(`{"x":1}`), outcome: ReadError, code: CodeLoginUnreadable},
		"access token run out":   {version: "v2", file: claudeLoginFile("t", time.Now().Add(-time.Minute)), outcome: ReadError, code: CodeTokenExpired},
		"inference only":         {version: "v2", file: []byte(`{"claudeAiOauth":{"accessToken":"t","scopes":["user:inference"]}}`), outcome: ReadError, code: CodeNotConfigured},
		"refreshable login":      {version: "v2", file: []byte(`{"claudeAiOauth":{"accessToken":"t","refreshToken":"r","scopes":["user:inference"]}}`), status: 403, outcome: ReadAuthRefused, code: CodeAuthRefused, sent: true},
		"access token no expiry": {version: "v2", file: []byte(`{"claudeAiOauth":{"accessToken":"t"}}`), status: 200, outcome: ReadOK, sent: true},
	} {
		t.Run(name, func(t *testing.T) {
			quota, logins, _, usage := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": tc.version})
			if tc.file != nil {
				logins.claudeFile = tc.file
			}
			logins.claudeErr = tc.fileErr
			usage.status, usage.err = tc.status, tc.fetch
			if tc.windows == 0 {
				usage.windows = nil
			}
			got := quota.Read(context.Background(), claudeTarget, 0)
			if got.Outcome != tc.outcome || got.Code != tc.code || len(got.Windows) != tc.windows || (usage.calls == 1) != tc.sent {
				t.Errorf("%+v calls=%d", got, usage.calls)
			}
			if tc.version != "" && tc.outcome != ReadNotConfigured && got.Version != tc.version {
				t.Errorf("the reading carries the login version %q, not %q", tc.version, got.Version)
			}
			if got.ReadAt.IsZero() {
				t.Error("no read time")
			}
		})
	}
}

// The two failures to read a login are logged with their event names and the principal, never with
// the error text (logging.md).
func TestReadLogsALoginItCannotReadWithAnEventName(t *testing.T) {
	tests := []struct {
		name, event string
		versionErr  error
		fileErr     error
	}{
		{"version unreadable", EventQuotaLoginVersionUnavailable, errors.New("secret-path-detail"), nil},
		{"login folder unreadable", EventQuotaLoginFolderUnavailable, nil, errors.New("secret-path-detail")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			quota, logins, _, _ := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": "v2"})
			if tc.versionErr != nil {
				quota.credentials = versionFails{fakeLogins: logins, err: tc.versionErr}
			}
			logins.claudeErr = tc.fileErr
			var logged bytes.Buffer
			quota.log = slog.New(slog.NewTextHandler(&logged, nil))
			quota.Read(context.Background(), claudeTarget, 0)
			if !strings.Contains(logged.String(), "event="+tc.event) || !strings.Contains(logged.String(), "principal=viena-claude") || strings.Contains(logged.String(), "secret-path-detail") {
				t.Fatalf("log: %s", logged.String())
			}
		})
	}
}

// The fetcher keeps the status of the reader and maps its windows to the raw windows of a check;
// a failure of the reader is an error that wraps the cause and carries no status.
func TestNewClaudeFetcherMapsTheWindowsAndWrapsAFailure(t *testing.T) {
	reset := time.Date(2026, 10, 13, 15, 0, 0, 0, time.UTC)
	fetch := NewClaudeFetcher(func(context.Context, string) (int, json.RawMessage, error) {
		return 200, json.RawMessage(`[{"id":"five_hour","usedPercent":100,"remainingPercent":0,"resetsAt":"2026-10-13T15:00:00Z","windowMinutes":300}]`), nil
	})
	status, windows, err := fetch(context.Background(), "tok")
	if err != nil || status != 200 || len(windows) != 1 || windows[0].ID != "five_hour" || windows[0].UsedPercent != 100 ||
		windows[0].ResetsAt == nil || !windows[0].ResetsAt.Equal(reset) || windows[0].WindowMinutes == nil || *windows[0].WindowMinutes != 300 {
		t.Fatalf("status=%d windows=%+v err=%v", status, windows, err)
	}
	cause := errors.New("no network")
	fetch = NewClaudeFetcher(func(context.Context, string) (int, json.RawMessage, error) { return 0, nil, cause })
	if status, windows, err = fetch(context.Background(), "tok"); status != 0 || windows != nil || !errors.Is(err, cause) {
		t.Fatalf("status=%d windows=%+v err=%v", status, windows, err)
	}
	fetch = NewClaudeFetcher(func(context.Context, string) (int, json.RawMessage, error) { return 401, nil, nil })
	if status, windows, err = fetch(context.Background(), "tok"); status != 401 || len(windows) != 0 || err != nil {
		t.Fatalf("a refusal keeps its status: status=%d windows=%+v err=%v", status, windows, err)
	}
}

// An activation that replaces the login while the provider is asked makes the reading belong to
// neither login; it is reported as changed, under the version it started on, never as an answer.
func TestReadClaudeLoginChangedDuringTheReadIsNotAnAnswer(t *testing.T) {
	quota, logins, _, usage := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": "v2"})
	usage.onCall = func() {
		logins.mu.Lock()
		logins.versions["viena-claude"] = "v3"
		logins.mu.Unlock()
	}
	got := quota.Read(context.Background(), claudeTarget, 0)
	if got.Outcome != ReadError || got.Code != CodeLoginChanged || got.Version != "v2" || len(got.Windows) != 0 {
		t.Fatalf("reading: %+v", got)
	}
}

// Codex is read by the isolated probe in the principal's login folder; a missing or substituted
// login is no login, the CLI's refusal is a refusal, and a failed probe is a failure.
func TestReadCodexUsesTheProbeAndTellsALoginFromARefusal(t *testing.T) {
	refusal := []byte(`[{"id":"codex","status":"unavailable","source":"codex-app-server","observedAt":"2026-10-11T00:00:00Z","reason":"auth_required","windows":[]},` +
		`{"id":"claude","status":"unavailable","source":"claude-code-oauth","observedAt":"2026-10-11T00:00:00Z","reason":"not_configured","windows":[]}]`)
	failure := []byte(`[{"id":"codex","status":"unavailable","source":"codex-app-server","observedAt":"2026-10-11T00:00:00Z","reason":"provider_unavailable","windows":[]},` +
		`{"id":"claude","status":"unavailable","source":"claude-code-oauth","observedAt":"2026-10-11T00:00:00Z","reason":"not_configured","windows":[]}]`)
	for name, tc := range map[string]struct {
		version string
		verify  error
		answer  []byte
		outcome ReadOutcome
		code    string
		windows int
		probed  bool
	}{
		"windows":           {version: "v1", outcome: ReadOK, windows: 1, probed: true},
		"CLI refused":       {version: "v1", answer: refusal, outcome: ReadAuthRefused, code: CodeAuthRefused, probed: true},
		"probe failed":      {version: "v1", answer: failure, outcome: ReadError, code: CodeProviderFailed, probed: true},
		"no login":          {version: "", outcome: ReadNoLogin},
		"login substituted": {version: "v1", verify: ErrLoginSubstituted, outcome: ReadNoLogin},
		"login cleared":     {version: "v1", verify: ErrLoginMissing, outcome: ReadNoLogin},
		"cannot be judged":  {version: "v1", verify: ErrLoginUnreadable, outcome: ReadError, code: CodeFolderFailed},
	} {
		t.Run(name, func(t *testing.T) {
			quota, logins, launcher, _ := newCheckFixture(t, map[string]string{"viena-codex": tc.version, "viena-claude": "v2"})
			logins.verify = map[string]error{"viena-codex": tc.verify}
			if tc.answer != nil {
				quota.launch = func(context.Context, string, string, string) ([]byte, error) { return tc.answer, nil }
			}
			got := quota.Read(context.Background(), codexTarget, 0)
			if got.Outcome != tc.outcome || got.Code != tc.code || len(got.Windows) != tc.windows || got.Version != tc.version {
				t.Errorf("%+v", got)
			}
			if tc.answer == nil && (launcher.calls.Load() == 1) != tc.probed {
				t.Errorf("probes %d", launcher.calls.Load())
			}
			if tc.windows == 1 && (got.Windows[0].ID != "codex/primary" || got.Windows[0].UsedPercent != 12) {
				t.Errorf("window %+v", got.Windows)
			}
		})
	}
}

// A principal this host has no instrument for is not read at all.
func TestReadWithoutAnInstrumentIsNotConfigured(t *testing.T) {
	quota, _, launcher, usage := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": "v2"})
	quota.launch, quota.claudeFetch = nil, nil
	for _, target := range []CheckTarget{codexTarget, claudeTarget, {ID: "viena-fake", Provider: "fake"}} {
		if got := quota.Read(context.Background(), target, 0); got.Outcome != ReadNotConfigured {
			t.Errorf("%s: %+v", target.ID, got)
		}
	}
	if launcher.calls.Load() != 0 || usage.calls != 0 {
		t.Fatalf("something was probed: %d %d", launcher.calls.Load(), usage.calls)
	}
}

// One reading per principal is reused while it is younger than maxAge and of the same login
// version; the schedule's own cap is five minutes; a new login is always read again.
func TestReadReusesAReadingOfTheSameLoginUntilItIsOldEnough(t *testing.T) {
	quota, logins, launcher, usage := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": "v2"})
	now := time.Now()
	quota.now = func() time.Time { return now }
	ctx := context.Background()
	quota.Read(ctx, claudeTarget, 4*time.Minute)
	quota.Read(ctx, codexTarget, 4*time.Minute)
	now = now.Add(3 * time.Minute)
	quota.Read(ctx, claudeTarget, 4*time.Minute)
	quota.Read(ctx, codexTarget, 4*time.Minute)
	if usage.calls != 1 || launcher.calls.Load() != 1 {
		t.Fatalf("a young reading must be reused: %d %d", usage.calls, launcher.calls.Load())
	}
	now = now.Add(2 * time.Minute) // five minutes since the readings
	quota.Read(ctx, claudeTarget, 4*time.Minute)
	if usage.calls != 2 {
		t.Fatalf("an old reading must be read again: %d", usage.calls)
	}
	quota.Read(ctx, claudeTarget, time.Hour)
	if usage.calls != 2 {
		t.Fatalf("a fresh reading must be reused, whatever maxAge asks beyond the cap: %d", usage.calls)
	}
	now = now.Add(6 * time.Minute)
	quota.Read(ctx, claudeTarget, time.Hour)
	if usage.calls != 3 {
		t.Fatalf("no reading outlives the five minute cap: %d", usage.calls)
	}
	logins.mu.Lock()
	logins.versions["viena-claude"] = "v9"
	logins.mu.Unlock()
	if got := quota.Read(ctx, claudeTarget, time.Hour); usage.calls != 4 || got.Version != "v9" {
		t.Fatalf("a new login version must be read again: %d %+v", usage.calls, got)
	}
	quota.Read(ctx, claudeTarget, 0)
	if usage.calls != 5 {
		t.Fatalf("maxAge zero always reads: %d", usage.calls)
	}
}
