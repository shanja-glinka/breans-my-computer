package config

import (
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

var personalHostID = regexp.MustCompile(`^[a-z0-9_-]{1,128}$`)

// ValidatePersonal checks deployment-selected private mode before any provider/key store is opened.
// Local settings are not machine isolation attestation and cannot broaden the server's owner scope.
func (c HostWorkerConfig) ValidatePersonal() error {
	if c.PersonalKeyRoot == "" {
		if c.PersonalExecutor != "" {
			return errors.New("HOST_PERSONAL_EXECUTOR requires HOST_PERSONAL_KEY_ROOT")
		}
		return nil
	}
	if !filepath.IsAbs(c.PersonalKeyRoot) || filepath.Clean(c.PersonalKeyRoot) != c.PersonalKeyRoot || !personalHostID.MatchString(c.HostID) {
		return errors.New("personal worker requires exact absolute key root and bounded host ID")
	}
	if c.PersonalExecutors() == nil {
		return errors.New("HOST_PERSONAL_EXECUTOR must explicitly select none, or known providers (codex, claude, gemini, deepseek), each once")
	}
	if c.OrchKey != "" || c.AttachmentFetchKey != "" {
		return errors.New("personal workers must not receive shared machine or attachment keys")
	}
	if c.AgentUser != "" {
		// The owner's computer uses the owner's own CLI login, never the platform's isolated agent user.
		return errors.New("personal worker runs the CLI with the owner's own login; unset HOST_AGENT_USER")
	}
	if err := validatePersonalVault(c.VaultKeyID, c.VaultKey, c.VaultPreviousKeys); err != nil {
		return err
	}
	return nil
}

// PersonalExecutorNone is the value of HOST_PERSONAL_EXECUTOR for a computer that runs no provider: it is connected with its
// program alone, and the owner adds providers later (D-173).
const PersonalExecutorNone = "none"

// PersonalExecutors returns the provider runtimes HOST_PERSONAL_EXECUTOR selects, in its order: one name, as before
// mixed providers, or a comma-separated set (IMPL-067 B7b); an empty, non-nil list for PersonalExecutorNone (D-173). Nil
// when the value is empty, names an unknown runtime, an empty item or one runtime twice; ValidatePersonal refuses such a
// value.
func (c HostWorkerConfig) PersonalExecutors() []string {
	if c.PersonalExecutor == "" {
		return nil
	}
	if c.PersonalExecutor == PersonalExecutorNone {
		return []string{}
	}
	items := strings.Split(c.PersonalExecutor, ",")
	out := make([]string, 0, len(items))
	for _, item := range items {
		e := strings.TrimSpace(item)
		if !slices.Contains(wire.RuntimeExecutors(), e) || slices.Contains(out, e) {
			return nil
		}
		out = append(out, e)
	}
	return out
}

// DeviceVaultID selects a local platform keystore. No key material travels through
// the environment in this mode. The executable must open the device envelope.
const DeviceVaultID = "device-v2"

func validatePersonalVault(id, key, previous string) error {
	if id == DeviceVaultID {
		if key != "" || previous != "" {
			return errors.New("device vault refuses environment keys")
		}
		return nil
	}
	_, err := (HostWorkerConfig{VaultKeyID: id, VaultKey: key, VaultPreviousKeys: previous}).VaultKeys()
	return err
}
