package credentialvault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// B2b-2 fix round 3: "no vault" and "cannot be checked" are different answers. A missing root and
// an empty directory are a definite none; a cancelled context, a link, a file in place of the
// directory and an unlistable directory are errors, never a none.
func TestLegacyCheckSeparatesNoVaultFromACheckThatFailed(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	legacy := func(root string) *Legacy { return NewLegacy(root, "k", nil, nil) }
	if present, err := legacy(filepath.Join(base, "missing")).Check(context.Background()); present || err != nil {
		t.Fatalf("a missing root is a definite none: %v %v", present, err)
	}
	empty := filepath.Join(base, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	if present, err := legacy(empty).Check(context.Background()); present || err != nil {
		t.Fatalf("an empty root is a definite none: %v %v", present, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := legacy(empty).Check(cancelled); err == nil {
		t.Fatal("a cancelled check is an error")
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(empty, link); err != nil {
		t.Fatal(err)
	}
	for name, root := range map[string]string{"a file": file, "a link": link} {
		if _, err := legacy(root).Check(context.Background()); err == nil {
			t.Fatalf("%s in place of the root is an error", name)
		}
	}
	if os.Geteuid() != 0 {
		locked := filepath.Join(base, "locked")
		if err := os.Mkdir(locked, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		if _, err := legacy(locked).Check(context.Background()); err == nil {
			t.Fatal("an unlistable root is an error")
		}
	}
}

// The legacy reader opens the sealed state and reads its keys only when a principal
// is asked for; a principal with no generation answers an empty version.
func TestLegacyReadsKeysOnlyWhenAPrincipalIsAsked(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seal(t, root, "viena-claude", "vault-v3", []File{{Name: ".credentials.json", Data: []byte(`{"t":"x"}`)}, {Name: ".claude.json", Data: []byte(`{}`)}})
	cfg := testConfig(t, root)
	keyCalls := 0
	legacy := NewLegacy(root, cfg.KeyID, func() (map[string][]byte, error) {
		keyCalls++
		return cfg.Keys, nil
	}, cfg.Principals)
	defer func() { _ = legacy.Close() }()
	if !legacy.Present(context.Background()) {
		t.Fatal("sealed state must be present")
	}
	if keyCalls != 0 {
		t.Fatalf("keys were read before any principal was asked: %d", keyCalls)
	}
	version, files, err := legacy.Active(context.Background(), "viena-claude")
	if err != nil || version != "vault-v3" || len(files) != 2 || string(files[".credentials.json"]) != `{"t":"x"}` {
		t.Fatalf("active generation %q %v %v", version, files, err)
	}
	version, files, err = legacy.Active(context.Background(), "viena-codex")
	if err != nil || version != "" || files != nil {
		t.Fatalf("a principal without a generation must answer empty: %q %v %v", version, files, err)
	}
	if keyCalls != 1 {
		t.Fatalf("keys must be read once per run, read %d times", keyCalls)
	}
}

// A keyring that cannot be read fails the principal with an error that names no
// key, no path and no file: the wrapped cause is the package's fixed one.
func TestLegacyKeyFailureNamesNothingSecret(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seal(t, root, "viena-codex", "vault-v1", []File{{Name: "auth.json", Data: []byte("{}")}})
	cfg := testConfig(t, root)
	legacy := NewLegacy(root, cfg.KeyID, func() (map[string][]byte, error) {
		return nil, errors.New("keyring at /etc/threads/runtime.json: synthetic")
	}, cfg.Principals)
	_, _, err := legacy.Active(context.Background(), "viena-codex")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a missing key must fail the principal with the fixed cause: %v", err)
	}
	if msg := err.Error(); strings.Contains(msg, "/etc") || strings.Contains(msg, "synthetic") || strings.Contains(msg, ".json") {
		t.Fatalf("the error names a path or a cause of the keyring: %q", msg)
	}
}

// An empty state directory (provisioning creates one on every host) is not present.
func TestLegacyWithoutStateIsNotPresent(t *testing.T) {
	t.Parallel()
	legacy := NewLegacy(t.TempDir(), "key-1", func() (map[string][]byte, error) {
		return nil, errors.New("must not be asked")
	}, map[string]Principal{"viena-codex": {File: "auth.json"}})
	if legacy.Present(context.Background()) {
		t.Fatal("an empty vault directory holds no sealed state")
	}
}
