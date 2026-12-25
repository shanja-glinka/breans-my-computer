package credentialvault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

var testKey = bytes.Repeat([]byte{7}, 32)

func testConfig(t *testing.T, root string) Config {
	t.Helper()
	return Config{
		Root: root, KeyID: "key-1", Keys: map[string][]byte{"key-1": testKey},
		Principals: map[string]Principal{"viena-codex": {File: "auth.json"}, "viena-claude": {File: ".credentials.json", Optional: []string{".claude.json"}}},
	}
}

// seal writes one active generation the way the retired vault did: AES-GCM with
// the principal, slot, version and key id as associated data.
func seal(t *testing.T, root, id, version string, files []File) {
	t.Helper()
	block, err := aes.NewCipher(testKey)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	ct := aead.Seal(nil, nonce, raw, aad(id, "active", version, "key-1"))
	state := map[string]any{"Principal": id, "Active": map[string]any{"Version": version, "KeyId": "key-1", "Nonce": nonce, "Ciphertext": ct}}
	out, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name(id)), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestActiveDecryptsRegisteredFiles(t *testing.T) {
	root := t.TempDir()
	seal(t, root, "viena-claude", "v-1", []File{{Name: ".credentials.json", Data: []byte(`{"t":"x"}`)}, {Name: ".claude.json", Data: []byte(`{}`)}})
	imp, err := Open(testConfig(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = imp.Close() }()
	gen, err := imp.Active("viena-claude")
	if err != nil {
		t.Fatal(err)
	}
	if gen.Version != "v-1" || len(gen.Files) != 2 || gen.Files[0].Name != ".credentials.json" || string(gen.Files[0].Data) != `{"t":"x"}` {
		t.Fatalf("unexpected generation %+v", gen)
	}
}

func TestActiveWithoutGenerationReportsNoGeneration(t *testing.T) {
	root := t.TempDir()
	imp, err := Open(testConfig(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = imp.Close() }()
	if _, err := imp.Active("viena-codex"); !errors.Is(err, ErrNoGeneration) {
		t.Fatalf("want ErrNoGeneration, got %v", err)
	}
}

func TestActiveRejectsWrongKeyAndCrossPrincipalState(t *testing.T) {
	root := t.TempDir()
	seal(t, root, "viena-codex", "v-1", []File{{Name: "auth.json", Data: []byte("{}")}})
	cfg := testConfig(t, root)
	cfg.Keys = map[string][]byte{"key-1": bytes.Repeat([]byte{9}, 32)}
	imp, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = imp.Close() }()
	if _, err := imp.Active("viena-codex"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("wrong key must fail closed, got %v", err)
	}
	// A state file copied under another principal's hash is refused by its principal field.
	raw, err := os.ReadFile(filepath.Join(root, name("viena-codex")))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name("viena-claude")), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	good, err := Open(testConfig(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = good.Close() }()
	if _, err := good.Active("viena-claude"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cross-principal state must fail closed, got %v", err)
	}
}

func TestOpenRefusesMissingDirectoryAndUnknownKey(t *testing.T) {
	root := t.TempDir()
	if _, err := Open(testConfig(t, filepath.Join(root, "absent"))); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing vault directory must not open: %v", err)
	}
	cfg := testConfig(t, root)
	cfg.KeyID = "unknown"
	if _, err := Open(cfg); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unknown current key must not open: %v", err)
	}
}

// An empty vault directory (every host provisions one) has nothing to migrate;
// only a directory with a principal state file counts as sealed state.
func TestPresentNeedsASealedStateFile(t *testing.T) {
	root := t.TempDir()
	if Present(root) {
		t.Fatal("an empty directory holds no sealed state")
	}
	if err := os.WriteFile(filepath.Join(root, ".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if Present(root) {
		t.Fatal("a lock file is not sealed state")
	}
	if err := os.WriteFile(filepath.Join(root, name("viena-codex")), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !Present(root) {
		t.Fatal("a principal state file is sealed state")
	}
	if Present(filepath.Join(root, "absent")) || Present(filepath.Join(root, ".lock")) {
		t.Fatal("absent paths and files are not a vault")
	}
}
