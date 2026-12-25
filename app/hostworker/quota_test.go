package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// fakeLogins reports each principal's login version and its login folder, as
// Credentials does on a shared host. A missing folder entry fails the lookup.
type fakeLogins struct {
	versions map[string]string
	homes    map[string]string
	homeErr  map[string]error
	// verify is the verdict of the substitution check per principal; nested is set when the check
	// ran while the folder of its principal was held.
	verify map[string]error
	mu     sync.Mutex
	held   map[string]int
	nested bool
	// claudeFile and claudeErr answer ClaudeHostCredential; claudeHeld is set when the file was
	// read while the principal's folder was held by the quota itself (a nested lock).
	claudeFile []byte
	claudeErr  error
	claudeHeld bool
}

func (f *fakeLogins) ClaudeHostCredential(_ context.Context, id string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held[id] > 0 {
		f.claudeHeld = true
	}
	if f.claudeErr != nil {
		return nil, f.claudeErr
	}
	return append([]byte(nil), f.claudeFile...), nil
}

// claudeLoginFile is a host login file with the given access token and expiry.
func claudeLoginFile(token string, expires time.Time) []byte {
	return []byte(`{"claudeAiOauth":{"accessToken":"` + token + `","refreshToken":"r-` + token + `","expiresAt":` + strconv.FormatInt(expires.UnixMilli(), 10) + `}}`)
}

func (f *fakeLogins) VerifyLogin(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held[id] > 0 {
		f.nested = true
	}
	return f.verify[id]
}

func (f *fakeLogins) Version(_ context.Context, id string) (string, error) {
	return f.versions[id], nil
}

func (f *fakeLogins) Share(_ context.Context, id string) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]int{}
	}
	f.held[id]++
	return func() {
		f.mu.Lock()
		f.held[id]--
		f.mu.Unlock()
	}, nil
}

func (f *fakeLogins) Home(_ context.Context, id string) (string, error) {
	if err := f.homeErr[id]; err != nil {
		return "", err
	}
	return f.homes[id], nil
}

// probeAnswer is what the root launcher's usage mode prints: normalized quotas only.
const probeAnswer = `[{"id":"codex","status":"available","source":"codex-app-server","observedAt":"2026-10-11T00:00:00Z","reason":"","windows":[{"id":"codex/primary","usedPercent":12,"remainingPercent":88}]},` +
	`{"id":"claude","status":"unavailable","source":"claude-code-oauth","observedAt":"2026-10-11T00:00:00Z","reason":"usage_cli_timeout","windows":[]}]`

// fakeLauncher answers like the root launcher's probe turn and records the login
// folder it was given for each provider. Each provider's probe is one call.
type fakeLauncher struct {
	calls   atomic.Int32
	mu      sync.Mutex
	homes   map[string]string
	failErr error
}

func (f *fakeLauncher) run(_ context.Context, _, providerID, home string) ([]byte, error) {
	f.calls.Add(1)
	f.mu.Lock()
	if f.homes == nil {
		f.homes = map[string]string{}
	}
	f.homes[providerID] = home
	f.mu.Unlock()
	if f.failErr != nil {
		return nil, f.failErr
	}
	return []byte(probeAnswer), nil
}

func (f *fakeLauncher) homeOf(providerID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.homes[providerID]
}

// newQuotaFixture is a Quota over fake logins with a launcher and a host login store, without a
// Claude usage read ([newCheckFixture] adds one).
func newQuotaFixture(t *testing.T, versions map[string]string) (*Quota, *fakeLogins, *fakeLauncher) {
	t.Helper()
	logins := &fakeLogins{
		versions: versions,
		homes:    map[string]string{"viena-codex": t.TempDir() + "/viena-codex", "viena-claude": t.TempDir() + "/viena-claude"},
		homeErr:  map[string]error{},
	}
	logins.claudeFile = claudeLoginFile("tok-1", time.Now().Add(2*time.Hour))
	launcher := &fakeLauncher{}
	quota := NewQuota(logins, launcher.run, slog.New(slog.DiscardHandler))
	return quota, logins, launcher
}

// The Codex probe runs in the login folder the turns of the principal use: the same folder, with
// no copy, so the reading describes the login that runs turns. Claude runs no probe: its limits are
// read with the access token of the host login, and no launcher turn is made for it.
func TestReadProbesCodexInItsLoginFolderAndReadsClaudeWithTheHostToken(t *testing.T) {
	quota, logins, launcher, usage := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": "v2"})
	codex := quota.Read(context.Background(), codexTarget, 0)
	claude := quota.Read(context.Background(), claudeTarget, 0)
	if launcher.homeOf(quotaCodexID) != logins.homes["viena-codex"] || launcher.homeOf(quotaClaudeID) != "" || launcher.calls.Load() != 1 {
		t.Fatalf("only Codex is probed, in its login folder: %v", launcher.homes)
	}
	if codex.Outcome != ReadOK || claude.Outcome != ReadOK || len(codex.Windows) != 1 || len(claude.Windows) != 2 {
		t.Fatalf("readings: %+v %+v", codex, claude)
	}
	if len(usage.tokens) != 1 || usage.tokens[0] != "tok-1" || logins.claudeHeld {
		t.Fatalf("Claude is read with the host token and no folder hold of the quota: %v held=%v", usage.tokens, logins.claudeHeld)
	}
}

// A Codex login folder that cannot be opened is not probed: the reading is a failure of the folder,
// not a missing login and not a quota.
func TestReadCodexFolderFailureIsNotProbed(t *testing.T) {
	quota, logins, launcher, _ := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": "v2"})
	logins.homeErr["viena-codex"] = errors.New("synthetic folder failure")
	got := quota.Read(context.Background(), codexTarget, 0)
	if got.Outcome != ReadError || got.Code != CodeFolderFailed || launcher.calls.Load() != 0 {
		t.Fatalf("an unreadable login folder must not be probed: %+v calls=%d", got, launcher.calls.Load())
	}
}

// An unproven completion leaves the CLI possibly running in the folder, so the reading is a failure
// even though the probe returned an answer, and the other provider is not touched.
func TestReadCodexUnprovenCompletionIsAFailure(t *testing.T) {
	quota, _, launcher, usage := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": "v2"})
	launcher.failErr = ports.ErrCredentialRecovery
	got := quota.Read(context.Background(), codexTarget, 0)
	if got.Outcome != ReadError || got.Code != CodeProviderFailed || len(got.Windows) != 0 || usage.calls != 0 {
		t.Fatalf("an unproven Codex probe must not report windows and must not touch Claude: %+v", got)
	}
}

// A login file that belongs to another account, or a principal cleared to "not signed in" (IMPL-059
// B2b), is refused before the probe runs; the principal then needs a sign-in, not a retry. A login
// that cannot be judged is a failure of the folder. The check runs before the folder is held, never
// under the shared hold (it clears the login under the exclusive lock).
func TestReadLoginVerdictsDecideTheOutcomeBeforeAnyProbe(t *testing.T) {
	for name, tc := range map[string]struct {
		verdict error
		outcome ReadOutcome
	}{
		"substituted": {ErrLoginSubstituted, ReadNoLogin},
		"cleared":     {ErrLoginMissing, ReadNoLogin},
		"unreadable":  {ErrLoginUnreadable, ReadError},
	} {
		quota, logins, launcher, _ := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": "v2"})
		logins.verify = map[string]error{"viena-codex": tc.verdict}
		got := quota.Read(context.Background(), codexTarget, 0)
		if got.Outcome != tc.outcome || launcher.homeOf("codex") != "" {
			t.Errorf("%s: %+v (probed the Codex folder: %q)", name, got, launcher.homeOf("codex"))
		}
		if other := quota.Read(context.Background(), claudeTarget, 0); other.Outcome != ReadOK {
			t.Errorf("%s: the other provider must be read on its own: %+v", name, other)
		}
		if logins.nested {
			t.Errorf("%s: the login was verified while the folder was held", name)
		}
	}
}
