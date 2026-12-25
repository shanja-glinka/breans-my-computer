package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// sessionCredentials is a shared host's credentials as the sessions see them: a login
// folder, a recovery gate and the record of the unproven stops it was told about.
type sessionCredentials struct {
	home string
	gate error
	mu   sync.Mutex
	held map[string][]string
}

func (c *sessionCredentials) Version(context.Context, string) (string, error) { return "v1", nil }
func (c *sessionCredentials) Home(context.Context, string) (string, error)    { return c.home, nil }
func (c *sessionCredentials) Gate(context.Context, string) error              { return c.gate }

// The login bind of a Codex session (IMPL-059 B2b): the CLI folder is made, nothing is substituted.
func (c *sessionCredentials) LoginBound() bool                          { return true }
func (c *sessionCredentials) VerifyLogin(context.Context, string) error { return nil }
func (c *sessionCredentials) PrepareCLIFolder(_ context.Context, _, _, path string, _ []string) error {
	return os.MkdirAll(path, 0o700)
}
func (c *sessionCredentials) CleanupRoot(context.Context, string, string) error { return nil }

func (c *sessionCredentials) Unproven(_ context.Context, principal string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held == nil {
		c.held = map[string][]string{}
	}
	c.held[principal] = append(c.held[principal], ports.UnprovenTurns(err)...)
}

// recordingStopRuntime records stops and fails them with err when it is set.
type recordingStopRuntime struct {
	ports.WorkSessionRuntime
	mu    sync.Mutex
	stops []string
	err   error
}

func (r *recordingStopRuntime) List(context.Context) ([]orch.LiveWorkSession, error) { return nil, nil }

func (r *recordingStopRuntime) Stop(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stops = append(r.stops, key)
	return r.err
}

// sessionFixture builds a manager of a shared host over root with the given runtime.
func sessionFixture(t *testing.T, root string, runtime ports.WorkSessionRuntime, credentials ports.CredentialStore) *WorkSessions {
	t.Helper()
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: codexLauncher{}, Link: nilLink{}, Root: root, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "h-codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// writeKey writes a persisted session state as an earlier worker version would have.
func writeKey(t *testing.T, root string, k map[string]any) {
	t.Helper()
	dir := filepath.Join(root, "work-state", "keys")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(k)
	if err := os.WriteFile(filepath.Join(dir, k["key"].(string)+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

const (
	legacyKey = "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
	liveKey   = "b1b2c3d4e5f6a7b8b1b2c3d4e5f6a7b8"
)

// F8 / D5: a session that an earlier worker started on a credential lease is stopped
// through the usual stop path at the next start, never adopted; a session on the login
// folder is left alone, and the stopped session's journal stays for a new session.
func TestLegacyLeaseSessionsAreStoppedAtStartAndJournalsKept(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeKey(t, root, map[string]any{"key": legacyKey, "workspace": legacyKey, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": "h-codex", "lease": "/run/threads-provider-credentials/lease-AbCdEfGhIjKlMnOpQrSt"})
	writeKey(t, root, map[string]any{"key": liveKey, "workspace": liveKey, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": "h-codex"})
	journal := filepath.Join(root, "work-state", "journals", legacyKey, "sessions")
	if err := os.MkdirAll(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(journal, "rollout.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := &recordingStopRuntime{}
	m := sessionFixture(t, root, runtime, &sessionCredentials{home: t.TempDir()})
	if got := m.retireLegacy(t.Context()); !slices.Equal(got, []string{legacyKey}) {
		t.Fatalf("retired %v, want the lease session only", got)
	}
	if !slices.Equal(runtime.stops, []string{legacyKey}) {
		t.Fatalf("stops %v, want the stop path of the lease session only", runtime.stops)
	}
	if _, err := os.Stat(filepath.Join(root, "work-state", "keys", legacyKey+".json")); !os.IsNotExist(err) {
		t.Fatalf("the stopped session's state must be dropped: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "work-state", "keys", liveKey+".json")); err != nil {
		t.Fatalf("a session on the login folder must stay: %v", err)
	}
	if _, err := os.Stat(filepath.Join(journal, "rollout.jsonl")); err != nil {
		t.Fatalf("the session journal must be kept for a new session: %v", err)
	}
}

// Once every lease session is proven stopped, the leftover lease directories (plaintext
// logins in tmpfs) are removed and nothing else in the runtime is; with an unproven
// stop they stay.
func TestLegacyLeaseDirectoriesAreSweptOnlyAfterEverySessionIsProven(t *testing.T) {
	t.Parallel()
	lease := "lease-AbCdEfGhIjKlMnOpQrSt"
	for _, proven := range []bool{true, false} {
		root, leases := t.TempDir(), t.TempDir()
		if err := os.MkdirAll(filepath.Join(leases, lease, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(leases, lease, "auth.json"), []byte("plaintext"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(leases, "other.secret"), []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeKey(t, root, map[string]any{"key": legacyKey, "workspace": legacyKey, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": "h-codex", "lease": filepath.Join(leases, lease)})
		runtime := &recordingStopRuntime{}
		if !proven {
			runtime.err = &ports.RecoveryError{Turn: legacyKey}
		}
		m, err := NewWorkSessions(WorkSessionsConfig{
			Runtime: runtime, Launcher: codexLauncher{}, Link: nilLink{}, Root: root, InputTimeout: time.Minute, QuestionGrace: time.Second, LegacyLeaseRoot: leases,
			Env:        []string{"PATH=/bin"},
			Principals: []ports.PrincipalInfo{{ID: "h-codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: &sessionCredentials{home: t.TempDir()},
		}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		m.retireLegacy(t.Context())
		// The stop alone removes no lease: the login import still needs the unsealed copies.
		if _, err := os.Stat(filepath.Join(leases, lease)); err != nil {
			t.Fatalf("the lease must stay until the sweep step: %v", err)
		}
		m.SweepLegacyLeases(t.Context())
		_, err = os.Stat(filepath.Join(leases, lease))
		if proven && !os.IsNotExist(err) {
			t.Fatalf("the lease directory of a proven stop must be removed: %v", err)
		}
		if !proven && err != nil {
			t.Fatalf("with an unproven stop the lease must stay: %v", err)
		}
		if _, err := os.Stat(filepath.Join(leases, "other.secret")); err != nil {
			t.Fatalf("only lease directories are removed: %v", err)
		}
	}
}

// An unproven stop of a lease session holds its principal and keeps the session for the
// next start to retry.
func TestUnprovenLegacyStopHoldsThePrincipalAndRetriesNextStart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeKey(t, root, map[string]any{"key": legacyKey, "workspace": legacyKey, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": "h-codex", "lease": "/run/threads-provider-credentials/lease-AbCdEfGhIjKlMnOpQrSt"})
	runtime := &recordingStopRuntime{err: &ports.RecoveryError{Turn: legacyKey}}
	credentials := &sessionCredentials{home: t.TempDir()}
	m := sessionFixture(t, root, runtime, credentials)
	if got := m.retireLegacy(t.Context()); len(got) != 0 {
		t.Fatalf("an unproven stop retired %v", got)
	}
	if !slices.Equal(credentials.held["h-codex"], []string{legacyKey}) {
		t.Fatalf("held %v, want the unit of the unproven stop", credentials.held)
	}
	if _, err := os.Stat(filepath.Join(root, "work-state", "keys", legacyKey+".json")); err != nil {
		t.Fatalf("an unproven session must stay for a retry: %v", err)
	}
	runtime.err = nil
	again := sessionFixture(t, root, runtime, credentials)
	if got := again.retireLegacy(t.Context()); !slices.Equal(got, []string{legacyKey}) {
		t.Fatalf("the next start retired %v", got)
	}
}

// An explicit stop of a session whose stop is not proven holds its principal too.
func TestUnprovenSessionStopHoldsThePrincipal(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeKey(t, root, map[string]any{"key": liveKey, "workspace": liveKey, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": "h-codex"})
	runtime := &recordingStopRuntime{err: &ports.RecoveryError{Turn: liveKey}}
	credentials := &sessionCredentials{home: t.TempDir()}
	m := sessionFixture(t, root, runtime, credentials)
	if err := m.stopWith(t.Context(), liveKey, ""); !errors.Is(err, ports.ErrCredentialRecovery) {
		t.Fatalf("stop = %v", err)
	}
	if !slices.Equal(credentials.held["h-codex"], []string{liveKey}) {
		t.Fatalf("held %v", credentials.held)
	}
}

// A new session is refused while its principal's folder is under a recovery hold.
func TestSessionStartIsRefusedWhileTheFolderIsHeld(t *testing.T) {
	t.Parallel()
	runtime := &specRuntime{}
	credentials := &sessionCredentials{home: t.TempDir(), gate: ErrRecoveryHold}
	m := sessionFixture(t, t.TempDir(), runtime, credentials)
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Task: "t", Profile: orch.WorkProfileRead}
	if reason := m.start(t.Context(), "h-codex", args); reason != "credential_recovery_hold" {
		t.Fatalf("start reason %q, want credential_recovery_hold", reason)
	}
	if runtime.spec.Key != "" {
		t.Fatal("a session was started in a held folder")
	}
	credentials.gate = nil
	if reason := m.start(t.Context(), "h-codex", args); reason == "credential_recovery_hold" {
		t.Fatalf("a released folder must not be refused: %q", reason)
	}
}

// failedStartRuntime refuses a start after its pane exists and cannot prove the unit stopped.
type failedStartRuntime struct {
	ports.WorkSessionRuntime
}

func (failedStartRuntime) List(context.Context) ([]orch.LiveWorkSession, error) { return nil, nil }

func (failedStartRuntime) Start(context.Context, ports.WorkSessionSpec) error {
	return errors.Join(errors.New("first input not written"), &ports.RecoveryError{Turn: legacyKey})
}

// G5: a start that fails after the pane exists and whose unit cannot be proven stopped puts
// the principal under a recovery hold before the refusal is returned.
func TestFailedStartWithAnUnprovenUnitHoldsThePrincipal(t *testing.T) {
	t.Parallel()
	credentials := &sessionCredentials{home: t.TempDir()}
	m := sessionFixture(t, t.TempDir(), failedStartRuntime{}, credentials)
	args := ws1.StartArgs{SessionID: "s", Key: legacyKey, Executor: "codex", Task: "t", Profile: orch.WorkProfileRead}
	if reason := m.start(t.Context(), "h-codex", args); reason != "start_failed" {
		t.Fatalf("start reason %q, want start_failed", reason)
	}
	if !slices.Equal(credentials.held["h-codex"], []string{legacyKey}) {
		t.Fatalf("held %v: the unproven stop of a refused start must be recorded", credentials.held)
	}
}
