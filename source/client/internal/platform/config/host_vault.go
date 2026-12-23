package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
)

var vaultID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// VaultKeys decodes independently configured encryption keys without exposing
// rejected values in errors. The machine pair key is never used as a fallback.
func (c HostWorkerConfig) VaultKeys() (map[string][]byte, error) {
	return decodeKeyring(keyringNames{id: "HOST_PROVIDER_VAULT_KEY_ID", previous: "HOST_PROVIDER_VAULT_PREVIOUS_KEYS", label: "provider vault"}, c.VaultKeyID, c.VaultKey, c.VaultPreviousKeys)
}

// keyringNames name one keyring's variables in its errors.
type keyringNames struct{ id, previous, label string }

// decodeKeyring is the single decoder of a current AES-256 key plus a JSON
// object of retained previous keys. Errors never repeat a key value.
func decodeKeyring(n keyringNames, currentID, current, previous string) (map[string][]byte, error) {
	if !vaultID.MatchString(currentID) {
		return nil, errors.New(n.id + " is required and must be a bounded identifier")
	}
	raw := map[string]string{}
	if previous != "" && json.Unmarshal([]byte(previous), &raw) != nil {
		return nil, errors.New(n.previous + " must be a keyring object")
	}
	if raw == nil { // the JSON text "null" leaves the map nil; it means no previous keys
		raw = map[string]string{}
	}
	if len(raw) > 8 {
		return nil, errors.New(n.label + " previous keyring exceeds limit")
	}
	if _, exists := raw[currentID]; exists {
		return nil, errors.New("current " + n.label + " key ID duplicates previous key ID")
	}
	raw[currentID] = current
	keys := map[string][]byte{}
	for id, text := range raw {
		if !vaultID.MatchString(id) {
			return nil, errors.New("invalid " + n.label + " key ID")
		}
		key, err := base64.StdEncoding.DecodeString(text)
		if err != nil || len(key) != 32 {
			return nil, errors.New(n.label + " keys must be base64 encoded 32 bytes")
		}
		keys[id] = key
	}
	return keys, nil
}

// ValidateVault checks the shared-host auth configuration: an isolated agent user,
// the pinned tmpfs runtime for own keys, and configured vault keys that are valid and
// independent of the machine pair keys. The vault keys are optional (D-92 item 9): they
// are needed only to migrate a login the retired encrypted vault still holds, and that
// migration reads them per principal, so a host with nothing to migrate starts without
// them. A personal worker (HOST_PERSONAL_KEY_ROOT) runs its owner's own login instead;
// its constraints are [HostWorkerConfig.ValidatePersonal].
func (c HostWorkerConfig) ValidateVault() error {
	if c.Fake || c.PersonalKeyRoot != "" {
		return nil
	}
	if c.AgentUser == "" {
		return errors.New("real provider CLI requires HOST_AGENT_USER isolation")
	}
	if c.VaultKeyID != "" || c.VaultKey != "" || c.VaultPreviousKeys != "" {
		keys, err := c.VaultKeys()
		if err != nil {
			return err
		}
		for _, pair := range []string{c.OrchKey, c.AttachmentFetchKey} {
			if pair == "" {
				continue
			}
			decoded, _ := decodeKey(pair)
			for _, key := range keys {
				if bytes.Equal(key, []byte(pair)) || bytes.Equal(key, decoded) {
					return errors.New("provider vault keys must be independent of machine pair keys")
				}
			}
		}
	}
	if !filepath.IsAbs(c.CredentialRuntime) {
		return errors.New("HOST_PROVIDER_CREDENTIAL_RUNTIME must be an absolute dedicated tmpfs path")
	}
	// The pinned root-owned launcher exposes only this provisioned runtime, for own keys.
	if c.CredentialRuntime != "/run/threads-provider-credentials" {
		return errors.New("provider credential runtime must match the pinned launcher path")
	}
	return nil
}
