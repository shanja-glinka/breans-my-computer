package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
)

// pairEnv sets the environment hostpair reads and returns a private key root inside a temporary directory.
func pairEnv(t *testing.T) string {
	t.Helper()
	t.Setenv("HOST_ID", "w1")
	t.Setenv("HOST_PROVIDER_VAULT_KEY_ID", "machine-1")
	t.Setenv("HOST_PROVIDER_VAULT_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	root := filepath.Join(t.TempDir(), "machine-key")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

// capture runs fn with os.Stdout replaced and returns what it printed.
func capture(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = write
	runErr := fn()
	os.Stdout = saved
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

func TestPublicNeverCreatesAKey(t *testing.T) {
	root := pairEnv(t)
	ctx := context.Background()
	out, err := capture(t, func() error { return run(ctx, modeShared, "public", root, "", true) })
	if !errors.Is(err, errNoKey) || out != "" {
		t.Fatalf("public without a key = %q, %v; want errNoKey and no output", out, err)
	}
	if _, statErr := os.Lstat(filepath.Join(root, keyFile)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("public created a key: %v", statErr)
	}
	generated, err := capture(t, func() error { return run(ctx, modeShared, "generate", root, "", true) })
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(root, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	shown, err := capture(t, func() error { return run(ctx, modeShared, "public", root, "", true) })
	if err != nil {
		t.Fatal(err)
	}
	var a, b personalkey.Identity
	if json.Unmarshal([]byte(generated), &a) != nil || json.Unmarshal([]byte(shown), &b) != nil {
		t.Fatalf("not json: %q / %q", generated, shown)
	}
	if a.HostID != "w1" || len(a.PublicKey) != 32 || !bytes.Equal(a.PublicKey, b.PublicKey) || a.HostID != b.HostID {
		t.Fatalf("generate printed %+v, public printed %+v", a, b)
	}
	after, err := os.ReadFile(filepath.Join(root, keyFile))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("public changed the key file")
	}
	// The sealed private key never reaches the output.
	var sealed struct{ Ciphertext []byte }
	if json.Unmarshal(before, &sealed) == nil && len(sealed.Ciphertext) > 0 && strings.Contains(shown, base64.StdEncoding.EncodeToString(sealed.Ciphertext)) {
		t.Fatal("public printed the sealed private key")
	}
}

func TestPublicDoesNotReplaceAKeyItCannotRead(t *testing.T) {
	root := pairEnv(t)
	if err := os.WriteFile(filepath.Join(root, keyFile), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := capture(t, func() error { return run(context.Background(), modeShared, "public", root, "", true) })
	if err == nil || errors.Is(err, errNoKey) || out != "" {
		t.Fatalf("public of a corrupt key = %q, %v; a key that exists but cannot be read is a fault, not 'no key'", out, err)
	}
	raw, readErr := os.ReadFile(filepath.Join(root, keyFile))
	if readErr != nil || string(raw) != "garbage" {
		t.Fatal("the unreadable key file was touched")
	}
}

func TestPublicExitStatusIsDistinct(t *testing.T) {
	if exitNoKey != 3 {
		t.Fatalf("exitNoKey = %d; the Orchestrator reads status 3 as 'no key yet'", exitNoKey)
	}
}

// withStdin makes os.Stdin a pipe that holds content, for the test and its cleanup.
func withStdin(t *testing.T, content string) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := write.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	saved := os.Stdin
	os.Stdin = read
	t.Cleanup(func() {
		os.Stdin = saved
		_ = read.Close()
	})
}

func TestChallengeFileDashReadsStdinAndNoDisk(t *testing.T) {
	ticket := `{"v":1,"id":"00000000-0000-4000-8000-000000000009","hostId":"w1","token":"tok","expiresAt":"2026-10-12T10:00:00Z"}`
	withStdin(t, ticket)
	got, err := readSharedTicket("-")
	if err != nil || got.HostID != "w1" || got.Token != "tok" || got.ID == "" {
		t.Fatalf("ticket from stdin = %+v, %v", got, err)
	}
	for name, body := range map[string]string{"not json": "token=t", "missing token": `{"v":1,"id":"x","hostId":"w1"}`, "empty": "", "too large": strings.Repeat("x", 9000)} {
		t.Run(name, func(t *testing.T) {
			withStdin(t, body)
			if _, err := readSharedTicket("-"); err == nil {
				t.Errorf("%s was accepted from stdin", name)
			}
		})
	}
	// A file named "-" in the working directory is not read: the dash is stdin.
	t.Chdir(t.TempDir())
	if err := os.WriteFile("-", []byte(ticket), 0o600); err != nil {
		t.Fatal(err)
	}
	withStdin(t, "")
	if _, err := readSharedTicket("-"); err == nil {
		t.Fatal("the file named - was read instead of stdin")
	}
}

func TestPersonalChallengeAlsoTakesStdin(t *testing.T) {
	withStdin(t, `{"v":1,"id":"c","ownerId":"o","hostId":"w1","token":"t","expiresAt":"2999-01-01T00:00:00Z"}`)
	if _, err := readChallenge("-"); err != nil {
		t.Fatalf("personal challenge from stdin: %v", err)
	}
}
