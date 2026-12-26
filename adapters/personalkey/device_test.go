package personalkey

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/keycipher"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

type syntheticProtector map[string][]byte

func (p syntheticProtector) create(e *envelope, key []byte) error {
	e.Backend = "test"
	p[e.ID] = bytes.Clone(key)
	return nil
}

func (p syntheticProtector) read(e envelope) ([]byte, error) {
	if key := p[e.ID]; key != nil {
		return bytes.Clone(key), nil
	}
	return nil, ErrUnavailable
}

func TestDeviceVaultRejectsCopiedDirectoryAndDamagedEnvelope(t *testing.T) {
	root := filepath.Join(t.TempDir(), "machine")
	keystore := syntheticProtector{}
	if _, err := deviceKey(root, machine, false, keystore); err == nil {
		t.Fatal("missing vault created on restart")
	}
	first, err := deviceKey(root, machine, true, keystore)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := deviceKey(root, machine, false, keystore)
	if err != nil || !bytes.Equal(first, restored) {
		t.Fatal("restart lost identity")
	}
	second, err := deviceKey(root, telegram, false, keystore)
	if err != nil || bytes.Equal(first, second) {
		t.Fatal("shared Telegram key")
	}
	sdk, err := deviceKey(root, provider, false, keystore)
	if err != nil || bytes.Equal(first, sdk) || bytes.Equal(second, sdk) {
		t.Fatal("shared SDK key")
	}
	path := filepath.Join(root, envelopeFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(keystore) != 1 {
		t.Fatal("unexpected device creation")
	}
	for _, key := range keystore {
		if bytes.Contains(raw, key) || bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(key))) {
			t.Fatal("wrapping key on disk")
		}
	}
	copyRoot := filepath.Join(t.TempDir(), "machine")
	if err := os.Mkdir(copyRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyRoot, envelopeFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stranger := syntheticProtector{}
	if _, err := deviceKey(copyRoot, machine, true, stranger); !errors.Is(err, ErrUnavailable) || len(stranger) > 0 {
		t.Fatal("foreign device inherited access")
	}
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := deviceKey(root, machine, true, keystore); !errors.Is(err, ErrUnavailable) || len(keystore) != 1 {
		t.Fatal("damaged vault replaced")
	}
}

func TestCredentialMigrationRetriesWithoutLosingTelegramOrSDKData(t *testing.T) {
	computer, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	keystore := syntheticProtector{}
	root := filepath.Join(computer, "machine")
	if _, err := deviceKey(root, machine, true, keystore); err != nil {
		t.Fatal(err)
	}
	old := bytes.Repeat([]byte{7}, 32)
	if err := os.WriteFile(filepath.Join(computer, "vault.key"), []byte(base64.StdEncoding.EncodeToString(old)), 0o600); err != nil {
		t.Fatal(err)
	}
	prev, err := keycipher.New("personal", map[string][]byte{"personal": old})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(computer, "state", "telegram")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	aad, plain := []byte("breans-telegram-session-v1"), []byte("synthetic-session")
	sealed, err := keycipher.NewTelegramSealer(prev).Seal(plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session.sealed")
	if err := os.WriteFile(path, sealed, 0o600); err != nil {
		t.Fatal(err)
	}
	peers := filepath.Join(dir, "peers.sealed")
	if err := os.WriteFile(peers, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.StorePersonalProviderAPIKey(root, "gemini", strings.NewReader("synthetic-sdk")); err != nil {
		t.Fatal(err)
	}
	if err := completeReplacement(root, keystore); err == nil {
		t.Fatal("ignored corrupt peer cache")
	}
	if err := os.Remove(peers); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := completeReplacement(root, keystore); err != nil {
			t.Fatal(err)
		}
	}
	wrapped, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keycipher.NewTelegramSealer(prev).Open(wrapped, aad); err == nil {
		t.Fatal("legacy key opened new session")
	}
	current, err := credentialCipher(root, telegram, keystore)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := keycipher.NewTelegramSealer(current).Open(wrapped, aad); err != nil || !bytes.Equal(data, plain) {
		t.Fatal("session lost")
	}
	sdk, err := credentialCipher(root, provider, keystore)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := config.SealedProviderAPIKey(root, "gemini", keycipher.NewTelegramSealer(sdk)); err != nil || data != "synthetic-sdk" {
		t.Fatal("SDK key lost")
	}
}

func TestSystemdRequiresScopedAndRecognizedProtection(t *testing.T) {
	for hexID, want := range map[string]string{
		"55b9ed1d38594d43a8319d2ebb332ac6": "systemd-host",
		"ef4ac13679a9480ea7db68897f9f165d": "systemd-host+tpm2",
		"00000000000000000000000000000000": "",
	} {
		raw, err := hex.DecodeString(hexID)
		if err != nil {
			t.Fatal(err)
		}
		encoded := base64.StdEncoding.EncodeToString(raw)
		if got := systemdProtection([]byte(encoded + "\n")); got != want {
			t.Fatalf("profile %q, want %q", got, want)
		}
	}
}

func TestPendingMigrationCannotUsePartialData(t *testing.T) {
	computer := t.TempDir()
	root := filepath.Join(computer, "machine")
	if err := os.WriteFile(filepath.Join(computer, "vault.key"), []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Signer(root, "host", config.DeviceVaultID, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatal("signed before migration")
	}
	if _, err := TelegramCipher(root); !errors.Is(err, ErrUnavailable) {
		t.Fatal("opened Telegram before migration")
	}
	if _, err := ProviderCipher(root); !errors.Is(err, ErrUnavailable) {
		t.Fatal("opened SDK key before migration")
	}
}

func TestLegacyResetRewrapsLocalCredentialsWithoutNeedingAnActiveMachine(t *testing.T) {
	computer, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(computer, "machine")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	previous := bytes.Repeat([]byte{9}, 32)
	if err := os.WriteFile(filepath.Join(computer, "vault.key"), []byte(base64.StdEncoding.EncodeToString(previous)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.StorePersonalProviderAPIKey(root, "gemini", strings.NewReader("synthetic-login")); err != nil {
		t.Fatal(err)
	}
	platform := syntheticProtector{}
	if err := protectBeforeReset(root, platform); err != nil {
		t.Fatal(err)
	}
	sdk, err := credentialCipher(root, provider, platform)
	if err != nil {
		t.Fatal(err)
	}
	if value, err := config.SealedProviderAPIKey(root, "gemini", keycipher.NewTelegramSealer(sdk)); err != nil || value != "synthetic-login" {
		t.Fatal("lost credential")
	}
	if _, err := os.Stat(filepath.Join(root, deviceFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created a new machine identity")
	}
}
