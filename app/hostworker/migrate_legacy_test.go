package hostworker_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// fakeLegacy is a retired vault with one generation per principal. Active records
// every principal it was asked about, so a case can prove the vault was not read.
type fakeLegacy struct {
	present  bool
	versions map[string]string
	files    map[string]map[string][]byte
	failFor  map[string]bool
	asked    []string
	closed   bool
}

func (f *fakeLegacy) Present(context.Context) bool { return f.present }

func (f *fakeLegacy) Active(_ context.Context, principal string) (version string, files map[string][]byte, err error) {
	f.asked = append(f.asked, principal)
	if f.failFor[principal] {
		return "", nil, errors.New("legacy login: keys unavailable")
	}
	return f.versions[principal], f.files[principal], nil
}

func (f *fakeLegacy) Close() error {
	f.closed = true
	return nil
}

// fakeFolders is an in-memory login folder store: a principal has its login once its
// record exists, and migration records the version it was given. needErr names the
// principals whose folder cannot be read.
type fakeFolders struct {
	has      map[string]bool
	versions map[string]string
	needErr  map[string]bool
	writeErr map[string]bool
}

func (f *fakeFolders) Principals() []string { return []string{"h-claude", "h-codex"} }

func (f *fakeFolders) NeedsMigration(_ context.Context, p string) (bool, error) {
	if f.needErr[p] {
		return false, errors.New("folder: /var/lib/threads/principals/" + p + " unreadable")
	}
	return !f.has[p], nil
}

func (f *fakeFolders) Migrate(_ context.Context, p, version string, _ map[string][]byte) (bool, error) {
	if f.has[p] {
		return false, nil
	}
	if f.writeErr[p] {
		return false, errors.New("write failed")
	}
	f.has[p] = true
	f.versions[p] = version
	return true, nil
}

// version reads the version a principal's folder holds, "" when it has none.
func (f *fakeFolders) version(p string) string { return f.versions[p] }

// migrationFixture returns an empty login store and a logger writing into buf.
func migrationFixture(t *testing.T) (*fakeFolders, *bytes.Buffer, *slog.Logger) {
	t.Helper()
	var buf bytes.Buffer
	folders := &fakeFolders{has: map[string]bool{}, versions: map[string]string{}, needErr: map[string]bool{}, writeErr: map[string]bool{}}
	return folders, &buf, slog.New(slog.NewTextHandler(&buf, nil))
}

// The one-time migration reads the retired vault only for principals whose folder
// still has no login record, moves each generation with its own version, and logs a
// failing principal with a fixed reason while the others are migrated.
func TestMigrateLegacyLoginsOnlyForPrincipalsThatNeedIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("a vault without sealed state is never read", func(t *testing.T) {
		folders, _, log := migrationFixture(t)
		vault := &fakeLegacy{present: false}
		hostworker.MigrateLegacyLogins{Vault: vault, Folders: folders, Log: log}.Execute(ctx)
		if len(vault.asked) != 0 {
			t.Fatalf("an absent vault was asked for %v", vault.asked)
		}
	})
	t.Run("a principal whose folder already holds its login is not read", func(t *testing.T) {
		folders, _, log := migrationFixture(t)
		folders.has["h-codex"] = true
		vault := &fakeLegacy{present: true, versions: map[string]string{"h-claude": "v1"}, files: map[string]map[string][]byte{"h-claude": {".credentials.json": []byte("c"), ".claude.json": []byte("j")}}}
		hostworker.MigrateLegacyLogins{Vault: vault, Folders: folders, Log: log}.Execute(ctx)
		for _, p := range vault.asked {
			if p == "h-codex" {
				t.Fatalf("the vault was asked for a principal that already has its login: %v", vault.asked)
			}
		}
		if v := folders.version("h-claude"); v != "v1" {
			t.Fatalf("the pending principal was not migrated: %q", v)
		}
		if !vault.closed {
			t.Fatal("the vault was not closed")
		}
	})
	t.Run("a failing principal is logged with a fixed reason and the others still move", func(t *testing.T) {
		folders, buf, log := migrationFixture(t)
		vault := &fakeLegacy{
			present:  true,
			versions: map[string]string{"h-claude": "v9"},
			files:    map[string]map[string][]byte{"h-claude": {".credentials.json": []byte("c")}},
			failFor:  map[string]bool{"h-codex": true},
		}
		hostworker.MigrateLegacyLogins{Vault: vault, Folders: folders, Log: log}.Execute(ctx)
		if v := folders.version("h-claude"); v != "v9" {
			t.Fatalf("the other principal was not migrated: %q", v)
		}
		if v := folders.version("h-codex"); v != "" {
			t.Fatalf("the failing principal must show no login: %q", v)
		}
		logged := buf.String()
		if !strings.Contains(logged, "reason=vault_unreadable") || !strings.Contains(logged, "principal=h-codex") {
			t.Fatalf("the failure is not logged with its fixed reason: %s", logged)
		}
		if strings.Contains(logged, "keys unavailable") || strings.Contains(logged, ".json") {
			t.Fatalf("the log carries an error text or a file name: %s", logged)
		}
	})
}

// A folder that cannot be checked does not stop the start: its principal is logged with
// a fixed reason and the next principal is still migrated.
func TestMigrateLegacyLoginsContinuesPastAnUnreadableFolder(t *testing.T) {
	t.Parallel()
	folders, buf, log := migrationFixture(t)
	folders.needErr["h-claude"] = true
	vault := &fakeLegacy{present: true, versions: map[string]string{"h-codex": "v2"}, files: map[string]map[string][]byte{"h-codex": {"auth.json": []byte("c")}}}
	hostworker.MigrateLegacyLogins{Vault: vault, Folders: folders, Log: log}.Execute(context.Background())
	if v := folders.version("h-codex"); v != "v2" {
		t.Fatalf("the next principal was not migrated after an unreadable folder: %q", v)
	}
	logged := buf.String()
	if !strings.Contains(logged, "reason=folder_unreadable") || !strings.Contains(logged, "principal=h-claude") {
		t.Fatalf("the unreadable folder is not logged with its fixed reason: %s", logged)
	}
	if strings.Contains(logged, "/var/lib") {
		t.Fatalf("the log carries a path: %s", logged)
	}
}

// A migration whose write failed leaves the principal without a login and is logged
// with a fixed reason; the principal needs the migration again on the next start.
func TestMigrateLegacyLoginsLogsAFailedWriteWithAFixedReason(t *testing.T) {
	t.Parallel()
	folders, buf, log := migrationFixture(t)
	folders.writeErr["h-codex"] = true
	vault := &fakeLegacy{present: true, versions: map[string]string{"h-codex": "v3"}, files: map[string]map[string][]byte{"h-codex": {"auth.json": []byte("c")}}}
	hostworker.MigrateLegacyLogins{Vault: vault, Folders: folders, Log: log}.Execute(context.Background())
	if v := folders.version("h-codex"); v != "" {
		t.Fatalf("a failed write must leave no login: %q", v)
	}
	if !strings.Contains(buf.String(), "reason=folder_write_failed") {
		t.Fatalf("the failed write is not logged with its fixed reason: %s", buf.String())
	}
}

// Nothing of the retired login reaches a folder except through Migrate: a principal the
// vault answers with no generation stays without a login.
func TestMigrateLegacyLoginsLeavesAPrincipalWithoutAGenerationAlone(t *testing.T) {
	t.Parallel()
	folders, _, log := migrationFixture(t)
	vault := &fakeLegacy{present: true, versions: map[string]string{}}
	hostworker.MigrateLegacyLogins{Vault: vault, Folders: folders, Log: log}.Execute(context.Background())
	if v := folders.version("h-codex"); v != "" {
		t.Fatalf("a principal without a generation got a login: %q", v)
	}
}
