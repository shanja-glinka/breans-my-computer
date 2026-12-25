package credentialvault

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// claudeLogin is a synthetic Claude login file with the given expiry and refresh token.
func claudeLogin(refresh string, expiresAt int64) []byte {
	return fmt.Appendf(nil, `{"claudeAiOauth":{"accessToken":"a-%d","refreshToken":%q,"expiresAt":%d}}`, expiresAt, refresh, expiresAt)
}

// claudeConfig is a synthetic .claude.json of one account.
func claudeConfig(account string) []byte {
	return fmt.Appendf(nil, `{"oauthAccount":{"accountUuid":%q}}`, account)
}

// lease writes one unsealed copy the way the retired vault materialised it: a lease-<hex>
// directory with the auth files at its top level.
func lease(t *testing.T, runtime, dir string, files map[string][]byte) {
	t.Helper()
	path := filepath.Join(runtime, dir)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(path, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// activeLogin imports the Claude generation through the legacy reader with leases consulted.
func activeLogin(t *testing.T, root, runtime string) (version string, files map[string][]byte) {
	t.Helper()
	cfg := testConfig(t, root)
	legacy := NewLegacy(root, cfg.KeyID, func() (map[string][]byte, error) { return cfg.Keys, nil }, cfg.Principals).WithLeases(runtime)
	defer func() { _ = legacy.Close() }()
	version, files, err := legacy.Active(context.Background(), "viena-claude")
	if err != nil {
		t.Fatalf("active: %v", err)
	}
	return version, files
}

// Among the sealed generation and the unsealed copies of the same account, the login that
// expires last is taken; the rest of the generation (the account record, the version) stays.
func TestLegacyTakesTheNewestUnsealedClaudeCopyOfTheSameAccount(t *testing.T) {
	t.Parallel()
	root, runtime := t.TempDir(), t.TempDir()
	seal(t, root, "viena-claude", "vault-v3", []File{{Name: ".credentials.json", Data: claudeLogin("r-sealed", 1000)}, {Name: ".claude.json", Data: claudeConfig("acc-1")}})
	lease(t, runtime, "lease-aa", map[string][]byte{".credentials.json": claudeLogin("r-mid", 2000), ".claude.json": claudeConfig("acc-1")})
	lease(t, runtime, "lease-bb", map[string][]byte{".credentials.json": claudeLogin("r-new", 3000), ".claude.json": claudeConfig("acc-1")})
	version, files := activeLogin(t, root, runtime)
	if version != "vault-v3" {
		t.Fatalf("the sealed version must stay: %q", version)
	}
	if got := string(files[".credentials.json"]); got != string(claudeLogin("r-new", 3000)) {
		t.Fatalf("the newest copy must be taken: %s", got)
	}
	if got := string(files[".claude.json"]); got != string(claudeConfig("acc-1")) {
		t.Fatalf("the sealed account record must stay: %s", got)
	}
}

// A copy of another account, an older one, one without an account record, one without a
// refresh token and one that is not a lease directory never replace the sealed login.
func TestLegacyKeepsTheSealedClaudeLoginUnlessTheCopyIsNewerAndSameAccount(t *testing.T) {
	t.Parallel()
	sealed := claudeLogin("r-sealed", 5000)
	root, runtime := t.TempDir(), t.TempDir()
	seal(t, root, "viena-claude", "vault-v3", []File{{Name: ".credentials.json", Data: sealed}, {Name: ".claude.json", Data: claudeConfig("acc-1")}})
	lease(t, runtime, "lease-other", map[string][]byte{".credentials.json": claudeLogin("r-x", 9000), ".claude.json": claudeConfig("acc-2")})
	lease(t, runtime, "lease-old", map[string][]byte{".credentials.json": claudeLogin("r-y", 4000), ".claude.json": claudeConfig("acc-1")})
	lease(t, runtime, "lease-noaccount", map[string][]byte{".credentials.json": claudeLogin("r-z", 9000)})
	lease(t, runtime, "lease-norefresh", map[string][]byte{".credentials.json": claudeLogin("", 9000), ".claude.json": claudeConfig("acc-1")})
	lease(t, runtime, "lease-garbage", map[string][]byte{".credentials.json": []byte("not json"), ".claude.json": claudeConfig("acc-1")})
	lease(t, runtime, "scratch", map[string][]byte{".credentials.json": claudeLogin("r-w", 9000), ".claude.json": claudeConfig("acc-1")})
	if err := os.Symlink(filepath.Join(runtime, "lease-old"), filepath.Join(runtime, "lease-link")); err != nil {
		t.Fatal(err)
	}
	_, files := activeLogin(t, root, runtime)
	if got := string(files[".credentials.json"]); got != string(sealed) {
		t.Fatalf("the sealed login must stay: %s", got)
	}
}

// A sealed generation whose account cannot be read takes no copy, and a vault that has no
// runtime root consults none.
func TestLegacyTakesNoCopyWithoutASealedAccountOrARuntimeRoot(t *testing.T) {
	t.Parallel()
	sealed := claudeLogin("r-sealed", 1000)
	for name, withRuntime := range map[string]bool{"unreadable sealed account": true, "no runtime root": false} {
		root, runtime := t.TempDir(), t.TempDir()
		files := []File{{Name: ".credentials.json", Data: sealed}, {Name: ".claude.json", Data: claudeConfig("acc-1")}}
		if withRuntime {
			files = []File{{Name: ".credentials.json", Data: sealed}, {Name: ".claude.json", Data: []byte("{}")}}
		}
		seal(t, root, "viena-claude", "vault-v3", files)
		lease(t, runtime, "lease-aa", map[string][]byte{".credentials.json": claudeLogin("r-new", 9000), ".claude.json": claudeConfig("acc-1")})
		if !withRuntime {
			runtime = ""
		}
		_, got := activeLogin(t, root, runtime)
		if string(got[".credentials.json"]) != string(sealed) {
			t.Fatalf("%s: the sealed login must stay: %s", name, got[".credentials.json"])
		}
	}
}

// A Codex principal never consults the lease copies.
func TestLegacyCodexIgnoresLeaseCopies(t *testing.T) {
	t.Parallel()
	root, runtime := t.TempDir(), t.TempDir()
	seal(t, root, "viena-codex", "vault-v1", []File{{Name: "auth.json", Data: []byte(`{"a":1}`)}})
	lease(t, runtime, "lease-aa", map[string][]byte{".credentials.json": claudeLogin("r-new", 9000), ".claude.json": claudeConfig("acc-1")})
	cfg := testConfig(t, root)
	legacy := NewLegacy(root, cfg.KeyID, func() (map[string][]byte, error) { return cfg.Keys, nil }, cfg.Principals).WithLeases(runtime)
	defer func() { _ = legacy.Close() }()
	_, files, err := legacy.Active(context.Background(), "viena-codex")
	if err != nil || len(files) != 1 || string(files["auth.json"]) != `{"a":1}` {
		t.Fatalf("codex files %v %v", files, err)
	}
}
