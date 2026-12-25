package loginfolder

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// authFile is a Codex auth.json whose access token names account; apiKey is its OPENAI_API_KEY.
func authFile(account, apiKey string) string {
	enc := base64.RawURLEncoding.EncodeToString
	payload := `{"https://api.openai.com/auth":{"chatgpt_account_id":"` + account + `"}}`
	key := "null"
	if apiKey != "" {
		key = `"` + apiKey + `"`
	}
	return `{"OPENAI_API_KEY":` + key + `,"tokens":{"access_token":"` + enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(payload)) + `.sig"}}`
}

func newCredentialStore(t *testing.T) (store *Store, root string) {
	t.Helper()
	root = t.TempDir()
	store, err := New(context.Background(), Config{
		Root: filepath.Join(root, "principals"), Migrated: filepath.Join(root, "login-migration"),
		Files: map[string][]string{"h-codex": {"auth.json"}, "h-claude": {".credentials.json"}}, Credential: map[string]string{"h-codex": "auth.json"}, IDs: &sequenceIDs{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, root
}

func activate(t *testing.T, store *Store, content string) {
	t.Helper()
	_, version := candidateWith(t, store, "h-codex", map[string]string{"auth.json": content})
	if found, err := store.Activate(context.Background(), "h-codex", version); err != nil || !found {
		t.Fatalf("activate: found=%v err=%v", found, err)
	}
}

// IMPL-059 B2b item 4: a Codex activation writes the one login file into the credential folder
// (0700) by rename, the folder top level gets no copy, and the account is recorded with the version.
func TestCodexActivationWritesTheCredentialFolderOnly(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	activate(t, store, authFile("acct-1", ""))
	folder := filepath.Join(root, "principals", "h-codex")
	if _, err := os.Stat(filepath.Join(folder, "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no copy at the top of the folder: %v", err)
	}
	info, err := os.Stat(filepath.Join(folder, "credential"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("credential folder: %v %v", info, err)
	}
	raw, err := os.ReadFile(filepath.Join(folder, "credential", "auth.json"))
	if err != nil || string(raw) != authFile("acct-1", "") {
		t.Fatalf("credential file: %v", err)
	}
	record, err := os.ReadFile(filepath.Join(folder, ".breans-login.json"))
	if err != nil || !strings.Contains(string(record), `"account":"acct-1"`) || strings.Contains(string(record), "access_token") {
		t.Fatalf("record %s %v", record, err)
	}
}

// A running unit keeps the old inode when the file is replaced: the replacement is a new file.
func TestCodexActivationReplacesTheCredentialFileByRename(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	activate(t, store, authFile("acct-1", ""))
	path := filepath.Join(root, "principals", "h-codex", "credential", "auth.json")
	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	activate(t, store, authFile("acct-2", ""))
	if raw := make([]byte, 4096); true {
		n, _ := old.Read(raw)
		if string(raw[:n]) != authFile("acct-1", "") {
			t.Fatal("a unit that holds the old file must still read the old login")
		}
	}
	if raw, _ := os.ReadFile(path); string(raw) != authFile("acct-2", "") {
		t.Fatal("the next launch must bind the new login")
	}
}

// The vault import of a Codex principal goes straight to its credential folder.
func TestCodexVaultImportWritesTheCredentialFolder(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	if ok, err := store.Migrate(context.Background(), "h-codex", "vault-1", map[string][]byte{"auth.json": []byte(authFile("acct-v", ""))}); err != nil || !ok {
		t.Fatalf("migrate: %v %v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(root, "principals", "h-codex", "credential", "auth.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "principals", "h-codex", "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("top level: %v", err)
	}
	// Claude keeps the older layout in this block.
	if ok, err := store.Migrate(context.Background(), "h-claude", "vault-2", map[string][]byte{".credentials.json": []byte("{}")}); err != nil || !ok {
		t.Fatalf("claude migrate: %v %v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(root, "principals", "h-claude", ".credentials.json")); err != nil {
		t.Fatal(err)
	}
}

func TestCheckCredentialAcceptsTheActivatedAccountAndRemembersTheHash(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	activate(t, store, authFile("acct-1", ""))
	ctx := context.Background()
	if err := store.CheckCredential(ctx, "h-codex"); err != nil {
		t.Fatal(err)
	}
	// A refreshed token of the same account is a new hash and passes.
	path := filepath.Join(root, "principals", "h-codex", "credential", "auth.json")
	if err := os.WriteFile(path, []byte(authFile("acct-1", "")+" "), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckCredential(ctx, "h-codex"); err != nil {
		t.Fatal(err)
	}
	// The hash of a proven file is not judged again: a file broken afterwards with the same
	// content cannot happen, so garbage is a new hash and unreadable.
	if err := os.WriteFile(path, []byte("{"), 0o660); err != nil {
		t.Fatal(err)
	}
	var u interface{ Unreadable() bool }
	if err := store.CheckCredential(ctx, "h-codex"); !errors.As(err, &u) {
		t.Fatalf("a partial file is unreadable, not a mismatch: %v", err)
	}
	if err := store.CheckCredential(ctx, "h-claude"); err != nil {
		t.Fatalf("a principal of the older layout is not checked: %v", err)
	}
}

func TestCheckCredentialFindsAnotherAccountOrAnAPIKey(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	activate(t, store, authFile("acct-1", ""))
	path := filepath.Join(root, "principals", "h-codex", "credential", "auth.json")
	for name, content := range map[string]string{"another account": authFile("acct-2", ""), "an API key": authFile("acct-1", "sk-test")} {
		if err := os.WriteFile(path, []byte(content), 0o660); err != nil {
			t.Fatal(err)
		}
		var s interface{ Substituted() bool }
		if err := store.CheckCredential(context.Background(), "h-codex"); !errors.As(err, &s) || !s.Substituted() {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// substituted writes another account over the credential file and returns what the check judged.
func substituted(t *testing.T, store *Store, root string) (version, hash string) {
	t.Helper()
	path := filepath.Join(root, "principals", "h-codex", "credential", "auth.json")
	if err := os.WriteFile(path, []byte(authFile("acct-2", "")), 0o660); err != nil {
		t.Fatal(err)
	}
	var seen interface{ Seen() (string, string) }
	if err := store.CheckCredential(context.Background(), "h-codex"); !errors.As(err, &seen) {
		t.Fatalf("a swapped account must be a substitution with its evidence: %v", err)
	}
	version, hash = seen.Seen()
	if version == "" || hash == "" {
		t.Fatalf("evidence %q %q", version, hash)
	}
	return version, hash
}

func TestClearLoginRecordsNoLoginForTheLoginThatWasJudged(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	activate(t, store, authFile("acct-1", ""))
	version, hash := substituted(t, store, root)
	cleared, err := store.ClearLogin(context.Background(), "h-codex", version, hash)
	if err != nil || !cleared {
		t.Fatalf("cleared %v %v", cleared, err)
	}
	if v, err := store.Version(context.Background(), "h-codex"); err != nil || v != "" {
		t.Fatalf("version %q %v", v, err)
	}
}

// Finding 6: a login activated between the last read and the clear is not cleared, and the new
// login is accepted afterwards.
func TestClearLoginLeavesALoginActivatedSinceTheLastRead(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	ctx := context.Background()
	activate(t, store, authFile("acct-1", ""))
	version, hash := substituted(t, store, root)
	// The admin's activation lands after the second read and before the clear.
	activate(t, store, authFile("acct-3", ""))
	cleared, err := store.ClearLogin(ctx, "h-codex", version, hash)
	if err != nil || cleared {
		t.Fatalf("a newer login must not be cleared: %v %v", cleared, err)
	}
	if v, err := store.Version(ctx, "h-codex"); err != nil || v == "" || v == version {
		t.Fatalf("the activated login must stay: %q %v", v, err)
	}
	if err := store.CheckCredential(ctx, "h-codex"); err != nil {
		t.Fatalf("the new login is judged on its own: %v", err)
	}
	// The same file under the same version but another content is not the one judged either.
	version, hash = substituted(t, store, root)
	if err := os.WriteFile(filepath.Join(root, "principals", "h-codex", "credential", "auth.json"), []byte(authFile("acct-3", "")), 0o660); err != nil {
		t.Fatal(err)
	}
	if cleared, err := store.ClearLogin(ctx, "h-codex", version, hash); err != nil || cleared {
		t.Fatalf("a repaired file must not be cleared: %v %v", cleared, err)
	}
}

// Finding 2: a record cleared meanwhile refuses the launch instead of passing it.
func TestCheckCredentialRefusesAClearedRecord(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	ctx := context.Background()
	activate(t, store, authFile("acct-1", ""))
	if err := store.CheckCredential(ctx, "h-codex"); err != nil {
		t.Fatal(err)
	}
	version, hash := substituted(t, store, root)
	if cleared, err := store.ClearLogin(ctx, "h-codex", version, hash); err != nil || !cleared {
		t.Fatalf("clear: %v %v", cleared, err)
	}
	var none interface{ NoLogin() bool }
	if err := store.CheckCredential(ctx, "h-codex"); !errors.As(err, &none) || !none.NoLogin() {
		t.Fatalf("a cleared record must refuse the launch: %v", err)
	}
	// A principal that never had a record is refused the same way.
	other, _ := newCredentialStore(t)
	if err := other.CheckCredential(ctx, "h-codex"); !errors.As(err, &none) {
		t.Fatalf("no record: %v", err)
	}
}

// Finding 4: a B2-era record holds only the version. It refuses launches until the account is
// established on migration; the substitution that follows is then caught.
func TestAnAccountlessRecordIsRefusedUntilItIsEstablishedOnMigration(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	ctx := context.Background()
	folder := filepath.Join(root, "principals", "h-codex")
	if err := os.MkdirAll(filepath.Join(folder, "credential"), 0o700); err != nil {
		t.Fatal(err)
	}
	creds := filepath.Join(folder, "credential", "auth.json")
	if err := os.WriteFile(creds, []byte(authFile("acct-1", "")), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, ".breans-login.json"), []byte(`{"version":"login-b2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var none interface{ NoLogin() bool }
	if err := store.CheckCredential(ctx, "h-codex"); !errors.As(err, &none) {
		t.Fatalf("no trusted identity yet, the launch must be refused: %v", err)
	}
	if recorded, err := store.EstablishAccount(ctx, "h-codex"); err != nil || !recorded {
		t.Fatalf("establish: %v %v", recorded, err)
	}
	if v, err := store.Version(ctx, "h-codex"); err != nil || v != "login-b2" {
		t.Fatalf("the version must stay: %q %v", v, err)
	}
	if err := store.CheckCredential(ctx, "h-codex"); err != nil {
		t.Fatal(err)
	}
	if recorded, err := store.EstablishAccount(ctx, "h-codex"); err != nil || recorded {
		t.Fatalf("a second establish must change nothing: %v %v", recorded, err)
	}
	// Another valid JWT afterwards is a substitution, not a new trusted identity.
	if err := os.WriteFile(creds, []byte(authFile("acct-2", "")), 0o660); err != nil {
		t.Fatal(err)
	}
	var s interface{ Substituted() bool }
	if err := store.CheckCredential(ctx, "h-codex"); !errors.As(err, &s) || !s.Substituted() {
		t.Fatalf("a later substitution must be caught: %v", err)
	}
	// A file that cannot be read, or that carries a key, records nothing and leaves the principal refused.
	for name, content := range map[string]string{"partial": "{", "an API key": authFile("acct-1", "sk-test")} {
		other, otherRoot := newCredentialStore(t)
		dir := filepath.Join(otherRoot, "principals", "h-codex")
		if err := os.MkdirAll(filepath.Join(dir, "credential"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "credential", "auth.json"), []byte(content), 0o660); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".breans-login.json"), []byte(`{"version":"login-b2"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if recorded, err := other.EstablishAccount(ctx, "h-codex"); err == nil || recorded {
			t.Errorf("%s: %v %v", name, recorded, err)
		}
		if err := other.CheckCredential(ctx, "h-codex"); !errors.As(err, &none) {
			t.Errorf("%s must stay refused: %v", name, err)
		}
	}
}

func TestParseCodexAuthReadsOnlyTheAccount(t *testing.T) {
	t.Parallel()
	id, err := ParseCodexAuth([]byte(authFile("acct-9", "")))
	if err != nil || id.Account != "acct-9" || id.HasAPIKey {
		t.Fatalf("%+v %v", id, err)
	}
	for _, bad := range []string{"", "{", `{"tokens":{"access_token":"a.b"}}`, `{"tokens":{"access_token":"a.!!.c"}}`, `{"OPENAI_API_KEY":null}`} {
		if _, err := ParseCodexAuth([]byte(bad)); err == nil {
			t.Errorf("%q must be unreadable", bad)
		}
	}
}

// Finding 8: a complete file with a key and no access token is the forbidden key, not a file to
// retry for ever; a partial write is still retried.
func TestParseCodexAuthFindsTheKeyWithoutAnAccessToken(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"OPENAI_API_KEY":"sk-test"}`, `{"OPENAI_API_KEY":"sk-test","tokens":{"access_token":"not-a-jwt"}}`, `{"OPENAI_API_KEY":"sk-test","tokens":null}`} {
		id, err := ParseCodexAuth([]byte(raw))
		if err != nil || !id.HasAPIKey || id.Account != "" {
			t.Errorf("%s: %+v %v", raw, id, err)
		}
	}
	var u interface{ Unreadable() bool }
	if _, err := ParseCodexAuth([]byte(`{"OPENAI_API_KEY":"sk-te`)); !errors.As(err, &u) {
		t.Errorf("a partial write is unreadable: %v", err)
	}
	// Through the check it is a substitution, so the principal is not retried into «credential_unreadable».
	store, root := newCredentialStore(t)
	activate(t, store, authFile("acct-1", ""))
	path := filepath.Join(root, "principals", "h-codex", "credential", "auth.json")
	if err := os.WriteFile(path, []byte(`{"OPENAI_API_KEY":"sk-test"}`), 0o660); err != nil {
		t.Fatal(err)
	}
	var s interface{ Substituted() bool }
	if err := store.CheckCredential(context.Background(), "h-codex"); !errors.As(err, &s) {
		t.Fatalf("a key without a token must be a substitution: %v", err)
	}
}

// The seeded config carries the product keys and the trust record, and only for a served Codex principal.
func TestSeedCLIFolderWritesTheProductConfigThroughAHandle(t *testing.T) {
	t.Parallel()
	store, root := newCredentialStore(t)
	cli := filepath.Join(root, "cli")
	if err := os.Mkdir(cli, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.SeedCLIFolder(ctx, "h-codex", "codex", cli, []string{"/s/b/work"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(cli, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`cli_auth_credentials_store = "file"`, `persistence = "none"`, `[projects."/s/b/work"]`, `trust_level = "trusted"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("config lacks %q:\n%s", want, raw)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(cli, link); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"a linked folder":   func() error { return store.SeedCLIFolder(ctx, "h-codex", "codex", link, nil) },
		"gemini":            func() error { return store.SeedCLIFolder(ctx, "h-codex", "gemini", cli, nil) },
		"unknown principal": func() error { return store.SeedCLIFolder(ctx, "other", "codex", cli, nil) },
		"relative path":     func() error { return store.SeedCLIFolder(ctx, "h-codex", "codex", "cli", nil) },
		"quote in trust":    func() error { return store.SeedCLIFolder(ctx, "h-codex", "codex", cli, []string{`/a"b`}) },
	} {
		if call() == nil {
			t.Errorf("%s must be refused", name)
		}
	}
}
