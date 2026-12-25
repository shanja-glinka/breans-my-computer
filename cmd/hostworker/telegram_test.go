package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/keycipher"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/telegramclient"
)

// telegramPurpose is the aad of the Telegram session in the real client; the test uses the same value to open what it seals.
const telegramPurpose = "breans-telegram-session-v1"

func testKeyring(t *testing.T) *keycipher.Cipher {
	t.Helper()
	cipher, err := keycipher.New("k1", map[string][]byte{"k1": bytes.Repeat([]byte{9}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

func TestTelegramSealerRoundTripsAndBindsThePurpose(t *testing.T) {
	sealer := keycipher.NewTelegramSealer(testKeyring(t))
	session := []byte("synthetic session bytes")
	stored, err := sealer.Seal(session, []byte(telegramPurpose))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, session) {
		t.Fatal("the stored form holds the plain session")
	}
	plain, err := sealer.Open(stored, []byte(telegramPurpose))
	if err != nil || !bytes.Equal(plain, session) {
		t.Fatalf("round trip: %q %v", plain, err)
	}
	if _, err := sealer.Open(stored, []byte("another purpose")); err == nil {
		t.Fatal("a value opened for another purpose")
	}
	stored[len(stored)-5] ^= 0x01
	if _, err := sealer.Open(stored, []byte(telegramPurpose)); err == nil {
		t.Fatal("a changed value opened")
	}
}

func TestTelegramClientIsUnconfiguredWithoutAPersonalComputerAndKey(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(discardWriter{}, nil))
	client, err := newTelegramClient(config.HostWorkerConfig{TelegramAPIID: 1, TelegramAPIHash: strings.Repeat("a", 32)}, t.TempDir(), logger)
	if err != nil {
		t.Fatal(err)
	}
	st, err := client.Status(t.Context())
	if err == nil && st.Configured {
		t.Fatal("a shared worker without a personal keyring is configured for telegram")
	}
}

func TestTelegramClientIsUnconfiguredWhenTheKeyringIsMissing(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(discardWriter{}, nil))
	cfg := config.HostWorkerConfig{PersonalKeyRoot: t.TempDir(), TelegramAPIID: 1, TelegramAPIHash: strings.Repeat("a", 32)}
	client, err := newTelegramClient(cfg, t.TempDir(), logger)
	if err != nil {
		t.Fatalf("a missing keyring stops the worker: %v", err)
	}
	st, err := client.Status(t.Context())
	if err == nil && st.Configured {
		t.Fatal("telegram configured without a keyring")
	}
}

func TestTelegramCipherOpensTheManagedPersonalKeyring(t *testing.T) {
	cfg := config.HostWorkerConfig{VaultKeyID: "managed", VaultKey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32))}
	cipher, err := telegramCipher(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := cipher.Seal([]byte("x"), []byte(telegramPurpose))
	if err != nil || sealed.KeyID != "managed" {
		t.Fatalf("seal with managed key: %+v %v", sealed, err)
	}
}

func TestPruneStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client, err := telegramclient.New(telegramclient.Options{})
	if err != nil {
		t.Fatal(err)
	}
	runTelegramPrune(ctx, client, slog.New(slog.NewTextHandler(discardWriter{}, nil)))
}

// discardWriter drops every log line of a test.
type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
