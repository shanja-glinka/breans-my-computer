package personalkey_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
)

func TestSealedMachineKeySurvivesRestartWithoutPlaintextOrIdentitySubstitution(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "machine")
	keys := map[string][]byte{"managed-key": bytes.Repeat([]byte{9}, 32)}
	store, err := personalkey.New(root, "managed-key", keys)
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.Create("owner-machine")
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := personalkey.New(root, "managed-key", keys)
	if err != nil {
		t.Fatal(err)
	}
	loaded, key, err := restarted.Load("owner-machine")
	if err != nil || !bytes.Equal(id.PublicKey, loaded.PublicKey) {
		t.Fatalf("restart: %#v %v", loaded, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "machine-key.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, key) {
		t.Fatal("private key stored in plaintext")
	}
	if _, err := store.Create("owner-machine"); !errors.Is(err, personalkey.ErrUnavailable) {
		t.Fatalf("second generation replaced identity: %v", err)
	}
	if _, _, err := store.Load("foreign-machine"); !errors.Is(err, personalkey.ErrUnavailable) {
		t.Fatalf("identity substitution: %v", err)
	}
	wrong, err := personalkey.New(root, "managed-key", map[string][]byte{"managed-key": bytes.Repeat([]byte{8}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := wrong.Load("owner-machine"); !errors.Is(err, personalkey.ErrUnavailable) {
		t.Fatalf("wrong encryption key: %v", err)
	}
	var changed map[string]any
	if err := json.Unmarshal(raw, &changed); err != nil {
		t.Fatal(err)
	}
	changed["generation"] = float64(2)
	raw, err = json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "machine-key.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Load("owner-machine"); !errors.Is(err, personalkey.ErrUnavailable) {
		t.Fatalf("generation substitution: %v", err)
	}
}

func TestMachineKeyRejectsPublicAndSymlinkStorage(t *testing.T) {
	t.Parallel()
	keys := map[string][]byte{"key": bytes.Repeat([]byte{5}, 32)}
	root := filepath.Join(t.TempDir(), "public")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := personalkey.New(root, "key", keys); !errors.Is(err, personalkey.ErrUnavailable) {
		t.Fatalf("public root: %v", err)
	}
	private := filepath.Join(t.TempDir(), "private")
	store, err := personalkey.New(private, "key", keys)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "target"), filepath.Join(private, "machine-key.json")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Load("machine"); !errors.Is(err, personalkey.ErrUnavailable) {
		t.Fatalf("symlink read: %v", err)
	}
	if _, err := store.Create("machine"); !errors.Is(err, personalkey.ErrUnavailable) {
		t.Fatalf("symlink overwrite: %v", err)
	}
}
