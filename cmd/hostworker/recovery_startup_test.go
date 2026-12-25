package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// These tests compose the real login folder store, the real credentials and the real work
// sessions, as the host does at start; only the launcher, the runtime and the vault are
// stand-ins.

const (
	holdCodex  = "h-codex"
	holdClaude = "h-claude"
	unitOne    = "11111111111111111111111111111111"
	unitTwo    = "22222222222222222222222222222222"
)

func newStore(t *testing.T, holds string) (store *loginfolder.Store, root string) {
	t.Helper()
	root = t.TempDir()
	if holds == "" {
		holds = filepath.Join(root, "login-holds")
	}
	store, err := loginfolder.New(context.Background(), loginfolder.Config{
		Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"), Holds: holds,
		Files: map[string][]string{holdCodex: {"auth.json"}, holdClaude: {".credentials.json"}}, IDs: idgen.NewRandom(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

func newCredentials(store *loginfolder.Store, prove func(string) error) *hostworker.Credentials {
	homes := map[string]hostworker.PrincipalHome{holdCodex: {}, holdClaude: {}}
	return hostworker.NewCredentials(homes, nil, store, slog.New(slog.DiscardHandler)).WithRecovery(prove)
}

// G4: the launcher proves unit one; while it does, a probe records unit two. The proof of
// one must not drop the other, which stays held and is proven in its own round.
func TestProvingOneUnitNeverDropsAnObligationAddedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := newStore(t, "")
	var c *hostworker.Credentials
	c = newCredentials(store, func(turn string) error {
		if turn == unitOne {
			c.Unproven(ctx, holdCodex, &ports.RecoveryError{Turn: unitTwo}) // a probe, meanwhile
			return nil
		}
		return &ports.RecoveryError{Turn: turn} // unit two is still not provable
	})
	c.Unproven(ctx, holdCodex, &ports.RecoveryError{Turn: unitOne})
	if err := c.Gate(ctx, holdCodex); !errors.Is(err, hostworker.ErrRecoveryHold) {
		t.Fatalf("gate = %v: unit two is still owed", err)
	}
	if turns, held, _ := store.Held(ctx, holdCodex); !held || !slices.Equal(turns, []string{unitTwo}) {
		t.Fatalf("hold = %v %v, want unit two alone", turns, held)
	}
}

// G3: a probe holds the folder, the activation passes its gate and waits for the exclusive
// lock, the probe records an unproven stop and releases; the activation must not replace the login.
func TestActivationDoesNotReplaceTheLoginWhenAHoldAppearsAfterItsGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, root := newStore(t, "")
	c := newCredentials(store, func(turn string) error { return &ports.RecoveryError{Turn: turn} })
	if _, err := store.Migrate(ctx, holdCodex, "vault-v1", map[string][]byte{"auth.json": []byte(`{"old":true}`)}); err != nil {
		t.Fatal(err)
	}
	home, version, err := store.NewCandidate(ctx, holdCodex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"new":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := c.Share(ctx, holdCodex) // the quota probe's hold on the folder
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var updates []ports.HostCommandUpdate
	activating := make(chan struct{})
	finished := make(chan struct{})
	args, _ := json.Marshal(map[string]string{"version": version})
	go func() {
		defer close(finished)
		c.Handle(ctx, ports.HostCommand{ID: "a1", PrincipalID: holdCodex, Kind: ports.CommandCredentialActivate, Args: args}, func(u ports.HostCommandUpdate) {
			mu.Lock()
			updates = append(updates, u)
			mu.Unlock()
			if u.State == ports.CommandActivating {
				close(activating)
			}
		})
	}()
	<-activating // the gate has passed; the activation now waits for the lock
	select {
	case <-finished:
		t.Fatal("the activation ran while the probe held the folder")
	case <-time.After(100 * time.Millisecond):
	}
	c.Unproven(ctx, holdCodex, &ports.RecoveryError{Turn: unitOne}) // the probe's unproven stop
	release()
	<-finished
	mu.Lock()
	last := updates[len(updates)-1]
	mu.Unlock()
	if last.State != ports.CommandFailed || last.Reason != "credential_recovery_hold" {
		t.Fatalf("activation outcome %+v, want failed credential_recovery_hold", last)
	}
	if raw, _ := os.ReadFile(filepath.Join(root, "principals", holdCodex, "auth.json")); string(raw) != `{"old":true}` {
		t.Fatalf("the login was replaced under a held folder: %s", raw)
	}
}

// G7: the hold file cannot be written (the rest of the store is healthy): the principal is
// still refused admission and activation, so is every other principal (their hold state cannot
// be read either: fail-closed), and a durable hold appears once the store can write.
func TestFailedHoldWriteStillRefusesAdmissionAndActivation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := t.TempDir()
	holds := filepath.Join(base, "login-holds")
	if err := os.WriteFile(holds, []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, _ := newStore(t, holds)
	c := newCredentials(store, func(turn string) error { return &ports.RecoveryError{Turn: turn} })
	c.Unproven(ctx, holdCodex, &ports.RecoveryError{Turn: unitOne})
	if err := c.Gate(ctx, holdCodex); !errors.Is(err, hostworker.ErrRecoveryHold) {
		t.Fatalf("admission of a principal whose hold could not be written = %v, want refused", err)
	}
	if err := c.Gate(ctx, holdClaude); !errors.Is(err, hostworker.ErrRecoveryHold) {
		t.Fatalf("with the hold directory unusable no principal can be shown free (fail-closed): %v", err)
	}
	var last ports.HostCommandUpdate
	args, _ := json.Marshal(map[string]string{"version": "login-00000000000000000000000000000001"})
	c.Handle(ctx, ports.HostCommand{ID: "a1", PrincipalID: holdCodex, Kind: ports.CommandCredentialActivate, Args: args}, func(u ports.HostCommandUpdate) { last = u })
	if last.State != ports.CommandFailed || last.Reason != "credential_recovery_hold" {
		t.Fatalf("activation of a memory-held principal: %+v", last)
	}
	if err := os.Remove(holds); err != nil {
		t.Fatal(err)
	}
	_ = c.Gate(ctx, holdCodex) // the read makes the hold durable
	if raw, err := os.ReadFile(filepath.Join(holds, holdCodex)); err != nil || strings.TrimSpace(string(raw)) != unitOne {
		t.Fatalf("the hold was not made durable: %q %v", raw, err)
	}
}

// startupFixtures: a legacy lease session of h-codex, a vault with a login for each principal.

type startupLog struct {
	mu     sync.Mutex
	events []string
}

func (l *startupLog) add(e string) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

func (l *startupLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// legacyRuntime ends a session only when released, then fails with err.
type legacyRuntime struct {
	ports.WorkSessionRuntime
	log     *startupLog
	release chan struct{}
	err     error
}

func (r *legacyRuntime) List(context.Context) ([]orch.LiveWorkSession, error) { return nil, nil }

func (r *legacyRuntime) Stop(context.Context, string) error {
	r.log.add("stop-begin")
	if r.release != nil {
		<-r.release
	}
	r.log.add("stop-end")
	return r.err
}

type idleLauncher struct{}

func (idleLauncher) Launch(ws1.StartArgs, string, string, string) (ports.InteractiveLaunch, error) {
	return ports.InteractiveLaunch{}, errors.New("not used")
}
func (idleLauncher) PrivateFiles(string) []string { return nil }

type idleLink struct{}

func (idleLink) Dial(context.Context) (ports.TerminalConn, error) { return nil, context.Canceled }

type recordingVault struct{ log *startupLog }

func (v recordingVault) Present(context.Context) bool { return true }
func (v recordingVault) Active(_ context.Context, principal string) (version string, files map[string][]byte, err error) {
	v.log.add("vault-active:" + principal)
	name := "auth.json"
	if principal == holdClaude {
		name = ".credentials.json"
	}
	return "vault-v1", map[string][]byte{name: []byte(`{}`)}, nil
}
func (v recordingVault) Close() error { return nil }

// startupWith builds the startup stage of the host over a legacy lease session of h-codex.
func startupWith(t *testing.T, runtime *legacyRuntime) (stage startupStage, store *loginfolder.Store, log *startupLog) {
	t.Helper()
	log = &startupLog{}
	runtime.log = log
	store, root := newStore(t, "")
	credentials := newCredentials(store, func(turn string) error { return &ports.RecoveryError{Turn: turn} })
	const key = "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8"
	keys := filepath.Join(root, "work", "work-state", "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"key": key, "workspace": key, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": holdCodex, "lease": "/run/threads-provider-credentials/lease-AbCdEfGhIjKlMnOpQrSt"})
	if err := os.WriteFile(filepath.Join(keys, key+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	sessions, err := hostworker.NewWorkSessions(hostworker.WorkSessionsConfig{
		Runtime: runtime, Launcher: idleLauncher{}, Link: idleLink{}, Root: filepath.Join(root, "work"), InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: holdCodex, AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	migration := hostworker.MigrateLegacyLogins{Vault: recordingVault{log: log}, Folders: store, Gate: credentials, Log: slog.New(slog.DiscardHandler)}
	return startupStage{Retire: sessions.RetireLegacy, Migrate: migration.Execute}, store, log
}

// G6: the legacy session is stopped to completion before the migration starts, so a slow
// stop delays the migration (and everything served after the stage) instead of racing it.
func TestStartupWaitsForADelayedLegacyStopBeforeMigrating(t *testing.T) {
	t.Parallel()
	runtime := &legacyRuntime{release: make(chan struct{})}
	stage, _, log := startupWith(t, runtime)
	done := make(chan struct{})
	go func() {
		_ = stage.run(context.Background())
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the startup stage returned while the legacy stop was still running")
	case <-time.After(200 * time.Millisecond):
	}
	if got := log.all(); !slices.Equal(got, []string{"stop-begin"}) {
		t.Fatalf("events %v: nothing may run next to the stop", got)
	}
	close(runtime.release)
	<-done
	want := []string{"stop-begin", "stop-end", "vault-active:" + holdClaude, "vault-active:" + holdCodex}
	if got := log.all(); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}

// G6: a legacy stop that cannot be proven holds its principal before the migration: the
// vault is not opened for that principal, the other principal migrates.
func TestStartupHoldsAPrincipalWhoseLegacyStopFailsAndSkipsItsMigration(t *testing.T) {
	t.Parallel()
	runtime := &legacyRuntime{err: &ports.RecoveryError{Turn: unitOne}}
	stage, store, log := startupWith(t, runtime)
	_ = stage.run(context.Background())
	if turns, held, _ := store.Held(context.Background(), holdCodex); !held || !slices.Equal(turns, []string{unitOne}) {
		t.Fatalf("hold = %v %v", turns, held)
	}
	want := []string{"stop-begin", "stop-end", "vault-active:" + holdClaude}
	if got := log.all(); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v: the held principal's vault login must stay untouched", got, want)
	}
	if v, _ := store.Version(context.Background(), holdCodex); v != "" {
		t.Fatalf("a held principal was migrated: %q", v)
	}
	if v, _ := store.Version(context.Background(), holdClaude); v != "vault-v1" {
		t.Fatalf("the healthy principal was not migrated: %q", v)
	}
}

// G1: without the B2 launcher contract the migration writes nothing and does not open the
// vault; with it, the migration runs.
func TestMigrationNeedsTheLauncherContractAndLeavesTheVaultUntouchedWithout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, ready := range []bool{false, true} {
		log := &startupLog{}
		store, _ := newStore(t, "")
		credentials := newCredentials(store, nil)
		migration := hostworker.MigrateLegacyLogins{
			Vault: recordingVault{log: log}, Folders: store, Gate: credentials, Log: slog.New(slog.DiscardHandler),
			Preflight: func(context.Context) error {
				if ready {
					return nil
				}
				return errors.New("login store contract unavailable")
			},
		}
		migration.Execute(ctx)
		touched := len(log.all()) > 0
		if touched != ready {
			t.Fatalf("contract ready=%v: vault touched=%v (%v)", ready, touched, log.all())
		}
		need, _ := store.NeedsMigration(ctx, holdCodex)
		if ready == need {
			t.Fatalf("contract ready=%v: needs migration=%v (a refused migration must leave the marker unwritten so a later start retries)", ready, need)
		}
	}
}

// The application and the store keep the same word for an obligation no unit can prove, and
// the application recognises the store's refusal of a held folder.
func TestUnprovableUnitAndTheHeldErrorAgreeBetweenStoreAndApplication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := newStore(t, "")
	c := newCredentials(store, func(string) error { return nil })
	c.Unproven(ctx, holdCodex, errors.Join(errors.New("killed"), ports.ErrCredentialRecovery)) // names no unit
	turns, held, _ := store.Held(ctx, holdCodex)
	if !held || !slices.Equal(turns, []string{loginfolder.UnprovableUnit}) {
		t.Fatalf("hold = %v %v", turns, held)
	}
	if err := c.Gate(ctx, holdCodex); !errors.Is(err, hostworker.ErrRecoveryHold) {
		t.Fatalf("an unprovable hold must never be lifted by a proof: %v", err)
	}
}
