package personalkey

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/keycipher"
	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
)

// Signer opens the machine key briefly at startup and again only on renewal.
// Neither the key nor the wrapping secret is held between renewals.
func Signer(root, host, id string, managed func() (map[string][]byte, error)) (*serviceauth.PersonalSigner, error) {
	load := func() (ed25519.PrivateKey, error) {
		if id == config.DeviceVaultID && migrationPending(root) {
			return nil, ErrUnavailable
		}
		store, err := Open(root, id, managed, false)
		if err != nil {
			return nil, err
		}
		defer clear(store.keys[id])
		_, key, err := store.Load(host)
		return key, err
	}
	key, err := load()
	if err != nil {
		return nil, err
	}
	clear(key)
	return serviceauth.NewPersonalProcess(host, 1, load)
}

func migrationPending(root string) bool {
	_, err := os.Lstat(filepath.Join(filepath.Dir(root), "vault.key"))
	return !errors.Is(err, os.ErrNotExist)
}

// TelegramCipher opens the Telegram data key independently of machine signing.
func TelegramCipher(root string) (*keycipher.Cipher, error) {
	if migrationPending(root) {
		return nil, ErrUnavailable
	}
	return credentialCipher(root, telegram, operatingSystem{})
}

// ProviderCipher opens the SDK credential data key for this installation.
func ProviderCipher(root string) (keycipher.TelegramSealer, error) {
	if migrationPending(root) {
		return keycipher.TelegramSealer{}, ErrUnavailable
	}
	c, err := credentialCipher(root, provider, operatingSystem{})
	return keycipher.NewTelegramSealer(c), err
}

func credentialCipher(root, purpose string, p protector) (*keycipher.Cipher, error) {
	key, err := deviceKey(root, purpose, false, p)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return keycipher.New(purpose, map[string][]byte{purpose: key})
}

// SDKKey reads an SDK key only under the independent provider envelope.
func SDKKey(root, name string) (string, error) {
	c, err := ProviderCipher(root)
	if err != nil {
		return "", err
	}
	return config.SealedProviderAPIKey(root, name, c)
}

func legacyKey(root string) ([]byte, error) {
	raw, err := readPrivate(filepath.Join(filepath.Dir(root), "vault.key"), 128)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer clear(raw)
	key, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(key) != 32 {
		return nil, ErrUnavailable
	}
	return key, nil
}

// Previous opens the previous identity only to co-sign a browser-approved replacement.
func Previous(root, host string) (ed25519.PrivateKey, error) {
	key, err := legacyKey(root)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	store, err := New(root, "personal", map[string][]byte{"personal": key})
	if err != nil {
		return nil, err
	}
	defer clear(store.keys["personal"])
	_, previous, err := store.Load(host)
	return previous, err
}

// PrepareReplacement is the only migration entry point. Retries reuse a staged
// identity, and a damaged envelope or credential is never regenerated.
func PrepareReplacement(root, host string) (Identity, error) {
	previous, err := Previous(root, host)
	if err != nil {
		return Identity{}, err
	}
	clear(previous)
	store, err := Open(root, config.DeviceVaultID, nil, true)
	if err != nil {
		return Identity{}, err
	}
	if _, err := os.Lstat(filepath.Join(root, deviceFile)); errors.Is(err, os.ErrNotExist) {
		return store.Create(host)
	}
	identity, key, err := store.Load(host)
	clear(key)
	return identity, err
}

// CompleteReplacement rewraps each credential atomically after enrollment.
// A crash or error keeps the old secret available for the remaining files.
func CompleteReplacement(root string) error {
	return completeReplacement(root, operatingSystem{})
}

func completeReplacement(root string, p protector) error {
	key, err := legacyKey(root)
	if err != nil {
		return err
	}
	defer clear(key)
	old, err := keycipher.New("personal", map[string][]byte{"personal": key})
	if err != nil {
		return err
	}
	next, err := credentialCipher(root, telegram, p)
	if err != nil {
		return err
	}
	dir := filepath.Join(filepath.Dir(root), "state", "telegram")
	for _, file := range []struct{ name, aad string }{
		{"session.sealed", "breans-telegram-session-v1"}, {"peers.sealed", "breans-telegram-peers-v1"},
	} {
		path := filepath.Join(dir, file.name)
		raw, err := readPrivate(path, 8<<20)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return ErrUnavailable
		}
		aad := []byte(file.aad)
		sealer := keycipher.NewTelegramSealer(next)
		if plain, err := sealer.Open(raw, aad); err == nil {
			clear(plain)
			continue
		}
		plain, err := keycipher.NewTelegramSealer(old).Open(raw, aad)
		if err != nil {
			return ErrUnavailable
		}
		sealed, err := sealer.Seal(plain, aad)
		clear(plain)
		if err != nil || writePrivate(dir, path, sealed, true) != nil {
			return ErrUnavailable
		}
	}
	sdk, err := credentialCipher(root, provider, p)
	if err != nil {
		return err
	}
	sealer := keycipher.NewTelegramSealer(sdk)
	for _, name := range []string{"gemini", "deepseek"} {
		if _, err := config.SealedProviderAPIKey(root, name, sealer); err == nil {
			continue
		}
		value, err := config.PersonalProviderAPIKey(root, name)
		if err != nil || value == "" || config.StoreSealedProviderAPIKey(root, name, strings.NewReader(value), sealer) != nil {
			return ErrUnavailable
		}
	}
	return nil
}

// ProtectBeforeReset preserves local credentials when the owner explicitly
// abandons a legacy pairing. No enrollment or machine key is created.
func ProtectBeforeReset(root string) error {
	return protectBeforeReset(root, operatingSystem{})
}

func protectBeforeReset(root string, p protector) error {
	previous, err := legacyKey(root)
	if err != nil {
		return err
	}
	clear(previous)
	key, err := deviceKey(root, telegram, true, p)
	if err != nil {
		return err
	}
	clear(key)
	return completeReplacement(root, p)
}
