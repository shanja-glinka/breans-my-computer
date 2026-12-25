package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/idgen"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/loginfolder"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// leaseVault stands in for the retired vault: it answers with the sealed (spent) login unless an
// unsealed lease copy is still on disk when it is asked, which is what the real reader does.
type leaseVault struct {
	leases string
	sealed []byte
	err    error
	// none is a vault that holds no login for the principal.
	none bool
	// leaseName is the lease directory read instead of the default one.
	leaseName string
	// absent is a vault root that does not exist; checkErr is a root that cannot be inspected.
	absent   bool
	checkErr error
}

func (v leaseVault) Present(context.Context) bool { return !v.absent && v.checkErr == nil }
func (leaseVault) Close() error                   { return nil }

func (v leaseVault) Check(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return !v.absent, v.checkErr
}

func (v leaseVault) Active(context.Context, string) (version string, files map[string][]byte, err error) {
	if v.err != nil {
		return "", nil, v.err
	}
	if v.none {
		return "", nil, nil
	}
	login := v.sealed
	name := "lease-aaaaaaaaaaaaaaaaaaaa"
	if v.leaseName != "" {
		name = v.leaseName
	}
	if raw, err := os.ReadFile(filepath.Join(v.leases, name, ".credentials.json")); err == nil {
		login = raw
	}
	return "vault-v1", map[string][]byte{".credentials.json": login, ".claude.json": []byte(`{"oauthAccount":{"accountUuid":"acc-1"}}`)}, nil
}

// startupWithLease runs the real stage order around a fresher unsealed lease: retire, the vault
// import into a real login store, the lease sweep.
func startupWithLease(t *testing.T, vault leaseVault) (store *loginfolder.Store, leaseDir string) {
	t.Helper()
	return startupWithLeaseBlocked(t, vault, false, false)
}

// startupWithLeaseBlocked is startupWithLease with an optional failure after the migration
// marker: a directory sits where the login record is written, so the import publishes the
// login file and the marker is in place but the record cannot be written.
func startupWithLeaseBlocked(t *testing.T, vault leaseVault, blockRecord, cancelAfterReturn bool) (store *loginfolder.Store, leaseDir string) {
	t.Helper()
	root := t.TempDir()
	leaseDir = filepath.Join(vault.leases, "lease-aaaaaaaaaaaaaaaaaaaa")
	if err := os.MkdirAll(leaseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leaseDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"a-lease","refreshToken":"r-lease","expiresAt":9000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := loginfolder.New(t.Context(), loginfolder.Config{
		Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"),
		Files:     map[string][]string{"h-claude": {".credentials.json", ".claude.json"}},
		HostLogin: map[string]string{"h-claude": ".credentials.json"},
		IDs:       idgen.NewRandom(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if blockRecord {
		if _, err := store.Home(t.Context(), "h-claude"); err != nil {
			t.Fatal(err)
		}
		blocker := filepath.Join(root, "principals", "h-claude", "..breans-login.json.tmp", "stuck")
		if err := os.MkdirAll(blocker, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	log := slog.New(slog.DiscardHandler)
	migration := hostworker.MigrateLegacyLogins{Vault: vault, Folders: store, Log: log}
	var retired bool
	stage := startupStage{
		// The stop of the lease sessions removes no lease: the sweep is its own step.
		Retire:  func(context.Context) []string { retired = true; return nil },
		Migrate: migration.Execute,
		SweepLeases: sweepLeasesAfterImport(store, vault, []string{"h-claude"}, func(context.Context) {
			if err := os.RemoveAll(leaseDir); err != nil {
				t.Error(err)
			}
		}),
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if cancelAfterReturn {
		// The startup is cancelled right after the staged leases came back (a shutdown mid-start).
		stage.ReturnLeases = func(context.Context) error { cancel(); return nil }
	}
	if err := stage.run(ctx); err != nil || !retired {
		t.Fatalf("stage: %v (retired %v)", err, retired)
	}
	return store, leaseDir
}

// B2b-2 fix round 1, finding 2: the unsealed lease copy is still there when the vault import
// compares logins, so the fresher login is the one that reaches host/; the lease goes afterwards.
func TestStartupImportsTheFresherLeaseBeforeTheLeasesAreSwept(t *testing.T) {
	t.Parallel()
	vault := leaseVault{leases: t.TempDir(), sealed: []byte(`{"claudeAiOauth":{"accessToken":"a-old","refreshToken":"r-spent","expiresAt":100}}`)}
	store, leaseDir := startupWithLease(t, vault)
	got, err := store.ClaudeHostCredential(t.Context(), "h-claude")
	if err != nil || string(got) != `{"claudeAiOauth":{"accessToken":"a-lease","refreshToken":"r-lease","expiresAt":9000}}` {
		t.Fatalf("the host login must be the lease's: %s %v", got, err)
	}
	if _, err := os.Stat(leaseDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the lease is removed after the import: %v", err)
	}
}

// A login that could not be imported keeps the unsealed leases for the next start.
func TestStartupKeepsTheLeasesWhenTheLoginWasNotImported(t *testing.T) {
	t.Parallel()
	vault := leaseVault{leases: t.TempDir(), err: errors.New("vault unreadable")}
	store, leaseDir := startupWithLease(t, vault)
	if v, _ := store.Version(t.Context(), "h-claude"); v != "" {
		t.Fatalf("nothing was imported: %q", v)
	}
	if _, err := os.Stat(leaseDir); err != nil {
		t.Fatalf("the lease must stay while the login is not settled: %v", err)
	}
}

// B2b-2 fix round 2, finding 1: the import writes the migration marker before it publishes. A
// failure after the marker (here the record write) leaves the marker and no recorded login, so
// "no migration needed" is true while the login was not saved: the lease holds the only current
// refresh token and stays.
func TestStartupKeepsTheLeasesWhenTheImportFailedAfterTheMarker(t *testing.T) {
	t.Parallel()
	vault := leaseVault{leases: t.TempDir(), sealed: []byte(`{"claudeAiOauth":{"accessToken":"a-old","refreshToken":"r-spent","expiresAt":100}}`)}
	store, leaseDir := startupWithLeaseBlocked(t, vault, true, false)
	if need, err := store.NeedsMigration(t.Context(), "h-claude"); err != nil || need {
		t.Fatalf("the marker must be in place (need=%v, %v): the test is about the state after it", need, err)
	}
	if v, _ := store.Version(t.Context(), "h-claude"); v != "" {
		t.Fatalf("the record write was meant to fail: %q", v)
	}
	if _, err := os.Stat(leaseDir); err != nil {
		t.Fatalf("the lease must stay while the login was not saved: %v", err)
	}
}

// stagedLaunch stands in for the launcher's return-staged-leases: it moves the staged home to the
// lease directory, as lease-<turn>, the way the root verb does.
type stagedLaunch struct {
	staged, leases string
	err            error
	calls          *[]string
}

func (s stagedLaunch) ReturnStagedLeases(context.Context) (int, error) {
	*s.calls = append(*s.calls, "return")
	if s.err != nil {
		return 0, s.err
	}
	if err := os.Rename(s.staged, filepath.Join(s.leases, "lease-bbbbbbbbbbbbbbbbbbbb")); err != nil {
		return 0, err
	}
	return 1, nil
}

// B2b-2 fix round 2, finding 3: a vault-era supervisor that died left the freshest login in its
// staging folder. The stage hands it back before the import, so the import takes it as the
// freshest login (it would take the older sealed one otherwise); a launcher that cannot hand it
// back refuses the start before the import runs.
func TestStartupReturnsTheStagedLeaseBeforeTheImportChoosesTheFreshest(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		root, leases := t.TempDir(), t.TempDir()
		staged := filepath.Join(root, "staged-home")
		if err := os.MkdirAll(staged, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staged, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"a-staged","refreshToken":"r-staged","expiresAt":9000}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := loginfolder.New(t.Context(), loginfolder.Config{
			Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"),
			Files:     map[string][]string{"h-claude": {".credentials.json", ".claude.json"}},
			HostLogin: map[string]string{"h-claude": ".credentials.json"},
			IDs:       idgen.NewRandom(),
		})
		if err != nil {
			t.Fatal(err)
		}
		vault := leaseVault{leases: leases, sealed: []byte(`{"claudeAiOauth":{"accessToken":"a-old","refreshToken":"r-spent","expiresAt":100}}`), leaseName: "lease-bbbbbbbbbbbbbbbbbbbb"}
		var calls []string
		launcher := stagedLaunch{staged: staged, leases: leases, calls: &calls}
		if refused {
			launcher.err = errors.New("launcher refused")
		}
		migration := hostworker.MigrateLegacyLogins{Vault: vault, Folders: store, Log: slog.New(slog.DiscardHandler)}
		stage := startupStage{
			ReturnLeases: returnStagedLeases(launcher, slog.New(slog.DiscardHandler)),
			Migrate:      func(ctx context.Context) { calls = append(calls, "import"); migration.Execute(ctx) },
		}
		err = stage.run(t.Context())
		if refused {
			if err == nil || len(calls) != 1 || calls[0] != "return" {
				t.Fatalf("a launcher that cannot return the staged leases refuses the start before the import: %v %v", err, calls)
			}
			continue
		}
		if err != nil || len(calls) != 2 || calls[0] != "return" || calls[1] != "import" {
			t.Fatalf("the staged leases come back first: %v %v", err, calls)
		}
		got, err := store.ClaudeHostCredential(t.Context(), "h-claude")
		if err != nil || string(got) != `{"claudeAiOauth":{"accessToken":"a-staged","refreshToken":"r-staged","expiresAt":9000}}` {
			t.Fatalf("the import must take the returned lease as the freshest login: %s %v", got, err)
		}
	}
}

// settledLogins reports every login as saved.
type settledLogins struct{}

func (settledLogins) Version(context.Context, string) (string, error) { return "v1", nil }
func (settledLogins) ClaudeHostCredential(context.Context, string) ([]byte, error) {
	return []byte(`{}`), nil
}

// B2b-2 fix round 3, finding 1: "no vault" is a definite answer only. A cancelled startup, a vault
// root that cannot be inspected and a failed listing all keep the leases; a vault root that does not
// exist still lets them go. The sweep itself does not run on a cancelled context.
func TestStartupKeepsTheLeasesWhenTheVaultCannotBeChecked(t *testing.T) {
	t.Parallel()
	sealed := []byte(`{"claudeAiOauth":{"accessToken":"a-old","refreshToken":"r-spent","expiresAt":100}}`)
	for name, tc := range map[string]struct {
		vault  leaseVault
		cancel bool
		kept   bool
	}{
		"cancelled startup":  {vault: leaseVault{sealed: sealed}, cancel: true, kept: true},
		"listing error":      {vault: leaseVault{sealed: sealed, checkErr: errors.New("legacy state cannot be listed")}, kept: true},
		"vault root missing": {vault: leaseVault{sealed: sealed, absent: true}, kept: false},
	} {
		tc.vault.leases = t.TempDir()
		_, leaseDir := startupWithLeaseBlocked(t, tc.vault, false, tc.cancel)
		_, err := os.Stat(leaseDir)
		if tc.kept != (err == nil) {
			t.Errorf("%s: lease kept = %v, want %v (%v)", name, err == nil, tc.kept, err)
		}
	}
	// Even when every login is saved, a cancelled context does not sweep.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	swept := false
	sweepLeasesAfterImport(settledLogins{}, nil, []string{"h-claude"}, func(context.Context) { swept = true })(ctx)
	if swept {
		t.Error("the sweep must not run on a cancelled context")
	}
}

// A principal for which the retired vault holds no login has nothing a lease could add: the
// leases go. The unreadable vault of the test above keeps them.
func TestStartupSweepsTheLeasesWhenTheVaultHoldsNoLogin(t *testing.T) {
	t.Parallel()
	vault := leaseVault{leases: t.TempDir(), none: true}
	_, leaseDir := startupWithLease(t, vault)
	if _, err := os.Stat(leaseDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the lease is removed when no login depends on it: %v", err)
	}
}
