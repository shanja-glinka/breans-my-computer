package loginfolder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type noLoginErr struct{}

func (noLoginErr) Error() string { return "refused" }
func (noLoginErr) NoLogin() bool { return true }

func newHostStore(t *testing.T) (store *Store, root string) {
	t.Helper()
	root = t.TempDir()
	store, err := New(context.Background(), Config{
		Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"),
		Files:     map[string][]string{"h-claude": {".credentials.json", ".claude.json"}},
		HostLogin: map[string]string{"h-claude": ".credentials.json"},
		IDs:       &sequenceIDs{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

// A migration of a host-refresher principal writes the login into host/ with 0600 and keeps the
// account record beside it; nothing lands at the top of the principal folder.
func TestMigrateHostLoginWritesHostFolderPrivately(t *testing.T) {
	store, root := newHostStore(t)
	ctx := context.Background()
	wrote, err := store.Migrate(ctx, "h-claude", "v1", map[string][]byte{".credentials.json": []byte(`{"claudeAiOauth":{"accessToken":"a"}}`), ".claude.json": []byte(`{"oauthAccount":{}}`)})
	if err != nil || !wrote {
		t.Fatalf("migrate: %v %v", wrote, err)
	}
	host := filepath.Join(root, "principals", "h-claude", "host")
	for _, name := range []string{".credentials.json", "claude.json"} {
		info, err := os.Stat(filepath.Join(host, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", name, info, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "principals", "h-claude", ".credentials.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the login must not sit at the top of the folder: %v", err)
	}
	got, err := store.ClaudeHostCredential(ctx, "h-claude")
	if err != nil || string(got) != `{"claudeAiOauth":{"accessToken":"a"}}` {
		t.Fatalf("read: %s %v", got, err)
	}
}

// RefreshClaude writes the callback's result, and an error that says NoLogin records "not signed in"
// without touching the login file.
func TestRefreshClaudeWritesAndNeverWipes(t *testing.T) {
	store, root := newHostStore(t)
	ctx := context.Background()
	if _, err := store.Migrate(ctx, "h-claude", "v1", map[string][]byte{".credentials.json": []byte(`old`)}); err != nil {
		t.Fatal(err)
	}
	changed, err := store.RefreshClaude(ctx, "h-claude", func(_ context.Context, cur []byte) ([]byte, error) {
		if string(cur) != "old" {
			t.Fatalf("current: %s", cur)
		}
		return []byte("new"), nil
	})
	if err != nil || !changed {
		t.Fatalf("refresh: %v %v", changed, err)
	}
	if got, _ := store.ClaudeHostCredential(ctx, "h-claude"); string(got) != "new" {
		t.Fatalf("file: %s", got)
	}
	refusedVersion, err := store.Version(ctx, "h-claude")
	if err != nil || refusedVersion == "" {
		t.Fatalf("version before invalid_grant: %q %v", refusedVersion, err)
	}
	_, refusal := store.RefreshClaude(ctx, "h-claude", func(context.Context, []byte) ([]byte, error) { return nil, noLoginErr{} })
	if refusal == nil {
		t.Fatal("the callback's error must be returned")
	}
	// The error still says "not signed in" and names the login that was refused, which the cleared
	// record no longer does.
	var named interface{ RefusedVersion() string }
	var none interface{ NoLogin() bool }
	if !errors.As(refusal, &none) || !none.NoLogin() || !errors.As(refusal, &named) || named.RefusedVersion() != refusedVersion {
		t.Fatalf("refusal %v does not carry version %q", refusal, refusedVersion)
	}
	if v, _ := store.Version(ctx, "h-claude"); v != "" {
		t.Fatalf("version after invalid_grant: %q", v)
	}
	raw, err := os.ReadFile(filepath.Join(root, "principals", "h-claude", "host", ".credentials.json"))
	if err != nil || string(raw) != "new" {
		t.Fatalf("the login file must stay: %s %v", raw, err)
	}
	// A principal without a recorded login is not refreshed.
	if _, err := store.RefreshClaude(ctx, "h-claude", func(context.Context, []byte) ([]byte, error) { return []byte("x"), nil }); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refresh without a login: %v", err)
	}
}

// ClaudeSeed makes the onboarding done, trusts each folder and takes oauthAccount from the
// migrated account record; the rest of that record (projects, servers) is never copied.
func TestClaudeSeedHasOnboardingTrustAndTheAccount(t *testing.T) {
	t.Parallel()
	account := []byte(`{"oauthAccount":{"accountUuid":"acc-1","emailAddress":"a@example.test"},"projects":{"/other":{"hasTrustDialogAccepted":true}},"mcpServers":{"x":{}}}`)
	raw, err := ClaudeSeed([]string{"/s/a/work", "/s/a/tmp"}, account)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Onboarding bool                       `json:"hasCompletedOnboarding"`
		Projects   map[string]map[string]bool `json:"projects"`
		Account    map[string]string          `json:"oauthAccount"`
		Extra      map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Onboarding || len(got.Projects) != 2 || !got.Projects["/s/a/work"]["hasTrustDialogAccepted"] || !got.Projects["/s/a/tmp"]["hasTrustDialogAccepted"] {
		t.Fatalf("onboarding and trust: %s", raw)
	}
	if got.Account["accountUuid"] != "acc-1" || got.Extra != nil || strings.Contains(string(raw), "/other") {
		t.Fatalf("only oauthAccount is taken from the account record: %s", raw)
	}
	// No account record, an unreadable one or one without oauthAccount seeds none.
	for name, rec := range map[string][]byte{"none": nil, "garbage": []byte("not json"), "no account": []byte(`{"projects":{}}`)} {
		raw, err := ClaudeSeed(nil, rec)
		if err != nil || strings.Contains(string(raw), "oauthAccount") || !strings.Contains(string(raw), `"hasCompletedOnboarding": true`) {
			t.Errorf("%s: %s %v", name, raw, err)
		}
	}
	if _, err := ClaudeSeed([]string{""}, nil); err == nil {
		t.Fatal("an empty folder cannot be trusted")
	}
}

// SeedCLIFolder of a Claude principal writes .claude.json into the session's own CLI folder with
// the account of the host folder's record, and never into the principal's folder.
func TestSeedCLIFolderClaudeTakesTheHostAccount(t *testing.T) {
	store, root := newHostStore(t)
	ctx := context.Background()
	if _, err := store.Migrate(ctx, "h-claude", "v1", map[string][]byte{".credentials.json": []byte(`{}`), ".claude.json": []byte(`{"oauthAccount":{"accountUuid":"acc-1"}}`)}); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(root, "cli")
	if err := os.Mkdir(cli, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.SeedCLIFolder(ctx, "h-claude", "claude", cli, []string{"/s/a/work"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(cli, ".claude.json"))
	if err != nil || ClaudeAccountOf(raw) != "acc-1" || !strings.Contains(string(raw), "/s/a/work") {
		t.Fatalf("seed: %s %v", raw, err)
	}
	if info, err := os.Stat(filepath.Join(cli, ".claude.json")); err != nil || info.Mode().Perm() != 0o660 {
		t.Fatalf("the seeded config is 0660 for the agent's group: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(root, "principals", "h-claude", ".claude.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nothing is written into the principal's folder: %v", err)
	}
	// A principal without an account record seeds no account.
	other, root2 := newHostStore(t)
	if _, err := other.Migrate(ctx, "h-claude", "v1", map[string][]byte{".credentials.json": []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	cli2 := filepath.Join(root2, "cli")
	if err := os.Mkdir(cli2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := other.SeedCLIFolder(ctx, "h-claude", "claude", cli2, nil); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(cli2, ".claude.json")); strings.Contains(string(raw), "oauthAccount") {
		t.Fatalf("no account record, no account: %s", raw)
	}
}

// A record with a version and no account learns the account of the host folder's record, once;
// a login without an account record records nothing and is not an error.
func TestEstablishAccountOfAHostLogin(t *testing.T) {
	store, root := newHostStore(t)
	ctx := context.Background()
	if _, err := store.Migrate(ctx, "h-claude", "v1", map[string][]byte{".credentials.json": []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if recorded, err := store.EstablishAccount(ctx, "h-claude"); err != nil || recorded {
		t.Fatalf("no account record: %v %v", recorded, err)
	}
	host := filepath.Join(root, "principals", "h-claude", "host")
	if err := os.WriteFile(filepath.Join(host, "claude.json"), []byte(`{"oauthAccount":{"organizationUuid":"org-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if recorded, err := store.EstablishAccount(ctx, "h-claude"); err != nil || !recorded {
		t.Fatalf("the account must be recorded: %v %v", recorded, err)
	}
	rec, err := os.ReadFile(filepath.Join(root, "principals", "h-claude", ".breans-login.json"))
	if err != nil || !strings.Contains(string(rec), `"account":"org-1"`) || !strings.Contains(string(rec), `"version":"v1"`) {
		t.Fatalf("record: %s %v", rec, err)
	}
	if recorded, err := store.EstablishAccount(ctx, "h-claude"); err != nil || recorded {
		t.Fatalf("a record that has an account is left alone: %v %v", recorded, err)
	}
}

// loginAt is a synthetic Claude login file; refresh may be empty (the key then reads "").
func loginAt(access, refresh string, expiresAt int64) []byte {
	return fmt.Appendf(nil, `{"claudeAiOauth":{"accessToken":%q,"refreshToken":%q,"expiresAt":%d}}`, access, refresh, expiresAt)
}

// accountRecord is a synthetic .claude.json of one account with the rest an old file carries.
func accountRecord(account string) []byte {
	return fmt.Appendf(nil, `{"oauthAccount":{"accountUuid":%q},"projects":{"/old":{"hasTrustDialogAccepted":true}},"mcpServers":{"x":{}}}`, account)
}

// plantFolderLogin writes the login of the B2 layout at the top of the principal folder, the way
// the previous build left it.
func plantFolderLogin(t *testing.T, root string, login, config []byte) {
	t.Helper()
	folder := filepath.Join(root, "principals", "h-claude")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{".credentials.json": login, ".claude.json": config} {
		if data == nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(folder, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The import publishes the freshest login of the same account among the vault's choice and the
// folder's own file (B2 layout), because the launcher keeps what host/ holds and quarantines the
// folder's copy. A folder login of another or an unknown account, one that cannot be refreshed and
// an older one never win.
func TestMigrateHostLoginPublishesTheFreshestLoginOfTheSameAccount(t *testing.T) {
	t.Parallel()
	vault := loginAt("a-vault", "r-vault", 1000)
	for name, tc := range map[string]struct {
		folder      []byte
		folderCfg   []byte
		vaultLogin  []byte
		vaultConfig []byte
		wantFolder  bool
	}{
		"fresher folder login of the same account": {loginAt("a-p", "r-p", 2000), accountRecord("acc-1"), vault, accountRecord("acc-1"), true},
		"older folder login":                       {loginAt("a-p", "r-p", 500), accountRecord("acc-1"), vault, accountRecord("acc-1"), false},
		"fresher folder login of another account":  {loginAt("a-p", "r-p", 2000), accountRecord("acc-2"), vault, accountRecord("acc-1"), false},
		"folder account unknown":                   {loginAt("a-p", "r-p", 2000), nil, vault, accountRecord("acc-1"), false},
		"vault account unknown":                    {loginAt("a-p", "r-p", 2000), accountRecord("acc-1"), vault, nil, false},
		"fresher folder login without a refresh":   {loginAt("a-p", "", 2000), accountRecord("acc-1"), vault, accountRecord("acc-1"), false},
		"vault login cannot be refreshed":          {loginAt("a-p", "r-p", 100), accountRecord("acc-1"), loginAt("a-vault", "", 1000), accountRecord("acc-1"), true},
		"folder login unreadable":                  {[]byte("not json"), accountRecord("acc-1"), vault, accountRecord("acc-1"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, root := newHostStore(t)
			ctx := context.Background()
			plantFolderLogin(t, root, tc.folder, tc.folderCfg)
			files := map[string][]byte{".credentials.json": tc.vaultLogin}
			if tc.vaultConfig != nil {
				files[".claude.json"] = tc.vaultConfig
			}
			if wrote, err := store.Migrate(ctx, "h-claude", "vault-v1", files); err != nil || !wrote {
				t.Fatalf("migrate: %v %v", wrote, err)
			}
			got, err := store.ClaudeHostCredential(ctx, "h-claude")
			if err != nil {
				t.Fatal(err)
			}
			want := tc.vaultLogin
			if tc.wantFolder {
				want = tc.folder
			}
			if string(got) != string(want) {
				t.Fatalf("host login %s, want %s", got, want)
			}
			if v, _ := store.Version(ctx, "h-claude"); v != "vault-v1" {
				t.Fatalf("the vault's version stays the record: %q", v)
			}
		})
	}
}

// The account record in host/ keeps oauthAccount and nothing else of the old .claude.json.
func TestMigrateHostLoginKeepsOnlyTheAccountOfTheOldConfig(t *testing.T) {
	t.Parallel()
	store, root := newHostStore(t)
	if _, err := store.Migrate(context.Background(), "h-claude", "v1", map[string][]byte{".credentials.json": loginAt("a", "r", 1), ".claude.json": accountRecord("acc-1")}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "principals", "h-claude", "host", "claude.json"))
	if err != nil || string(raw) != `{"oauthAccount":{"accountUuid":"acc-1"}}` {
		t.Fatalf("host/claude.json %s %v", raw, err)
	}
}

// moveToHost places what the launcher's login-store-migrate leaves in host/ for a Claude folder of
// the B2 layout: the whole old files, as they were.
func moveToHost(t *testing.T, root string, login, config []byte) {
	t.Helper()
	host := filepath.Join(root, "principals", "h-claude", "host")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{".credentials.json": login, "claude.json": config} {
		if data != nil {
			if err := os.WriteFile(filepath.Join(host, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A Claude folder that the launcher moved to the host/ layout with no vault generation has no
// record: EstablishAccount makes the login the active one (a new version, the account of
// claude.json), so that it is refreshed and seeded; the old config is cut down to the account.
func TestEstablishAccountAdoptsALoginMovedWithoutAVaultGeneration(t *testing.T) {
	t.Parallel()
	store, root := newHostStore(t)
	ctx := context.Background()
	login := loginAt("a-p", "r-p", 5000)
	moveToHost(t, root, login, accountRecord("acc-1"))
	if v, _ := store.Version(ctx, "h-claude"); v != "" {
		t.Fatalf("no record yet: %q", v)
	}
	recorded, err := store.EstablishAccount(ctx, "h-claude")
	if err != nil || !recorded {
		t.Fatalf("adopt: %v %v", recorded, err)
	}
	version, err := store.Version(ctx, "h-claude")
	if err != nil || !candidatePattern.MatchString(version) {
		t.Fatalf("version %q %v", version, err)
	}
	rec, err := os.ReadFile(filepath.Join(root, "principals", "h-claude", ".breans-login.json"))
	if err != nil || !strings.Contains(string(rec), `"account":"acc-1"`) {
		t.Fatalf("record %s %v", rec, err)
	}
	account, err := store.ClaudeAccountRecord(ctx, "h-claude")
	if err != nil || string(account) != `{"oauthAccount":{"accountUuid":"acc-1"}}` {
		t.Fatalf("account record %s %v", account, err)
	}
	// The login works: the refresher can take it, and a turn can read it.
	changed, err := store.RefreshClaude(ctx, "h-claude", func(_ context.Context, cur []byte) ([]byte, error) {
		if string(cur) != string(login) {
			t.Fatalf("current %s", cur)
		}
		return nil, nil
	})
	if err != nil || changed {
		t.Fatalf("refresh of an adopted login: %v %v", changed, err)
	}
	if again, err := store.EstablishAccount(ctx, "h-claude"); err != nil || again {
		t.Fatalf("adopted once: %v %v", again, err)
	}
}

// The adoption never resurrects a login the host cleared (a record with an empty version), never
// overrides a migration marker, and takes a login that cannot be refreshed for no login.
func TestEstablishAccountAdoptionRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		login  []byte
		record bool
		marker bool
	}{
		"no refresh token":        {login: loginAt("a", "", 1)},
		"cleared record":          {login: loginAt("a", "r", 1), record: true},
		"deleted record, marker":  {login: loginAt("a", "r", 1), marker: true},
		"login is not even JSON":  {login: []byte("garbage")},
		"login without an access": {login: loginAt("", "r", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, root := newHostStore(t)
			ctx := context.Background()
			moveToHost(t, root, tc.login, accountRecord("acc-1"))
			if tc.record {
				if err := os.WriteFile(filepath.Join(root, "principals", "h-claude", ".breans-login.json"), []byte(`{"version":""}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.marker {
				if err := store.markMigrated(ctx, "h-claude"); err != nil {
					t.Fatal(err)
				}
			}
			if recorded, err := store.EstablishAccount(ctx, "h-claude"); err != nil || recorded {
				t.Fatalf("nothing is adopted: %v %v", recorded, err)
			}
			if v, _ := store.Version(ctx, "h-claude"); v != "" {
				t.Fatalf("version %q", v)
			}
		})
	}
}

// A B2-era record with a version and no account learns the account of a launcher-moved
// claude.json, and the whole old file there is cut down to oauthAccount.
func TestEstablishAccountCutsTheMovedAccountRecordDownToTheAccount(t *testing.T) {
	t.Parallel()
	store, root := newHostStore(t)
	ctx := context.Background()
	moveToHost(t, root, loginAt("a", "r", 1), accountRecord("acc-1"))
	if err := os.WriteFile(filepath.Join(root, "principals", "h-claude", ".breans-login.json"), []byte(`{"version":"login-00000000000000000000000000000001"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if recorded, err := store.EstablishAccount(ctx, "h-claude"); err != nil || !recorded {
		t.Fatalf("establish: %v %v", recorded, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "principals", "h-claude", "host", "claude.json"))
	if err != nil || string(raw) != `{"oauthAccount":{"accountUuid":"acc-1"}}` {
		t.Fatalf("host/claude.json %s %v", raw, err)
	}
}

// A login that comes without an account record must not keep the record of the login it replaces.
func TestPublishHostLoginDropsAStaleAccountRecord(t *testing.T) {
	store, root := newHostStore(t)
	ctx := context.Background()
	dir, err := store.openRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Home(ctx, "h-claude"); err != nil {
		t.Fatal(err)
	}
	pdir, err := dir.Subdir(ctx, "h-claude")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pdir.Close(); _ = dir.Close() }()
	if err := store.publishHostLogin(ctx, pdir, ".credentials.json", map[string][]byte{".credentials.json": []byte(`1`), ".claude.json": []byte(`{"oauthAccount":{"accountUuid":"a"}}`)}); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(root, "principals", "h-claude", "host")
	if _, err := os.Stat(filepath.Join(host, "claude.json")); err != nil {
		t.Fatal(err)
	}
	if err := store.publishHostLogin(ctx, pdir, ".credentials.json", map[string][]byte{".credentials.json": []byte(`2`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(host, "claude.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the previous login's account record stays: %v", err)
	}
}
