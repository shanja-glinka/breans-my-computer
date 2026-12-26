package config

import (
	"fmt"
	"strings"

	"github.com/caarlos0/env/v11"
)

// HostPairConfig supplies only host identity and managed key references for one-use pairing.
// It carries no shared operator machine or attachment secret.
type HostPairConfig struct {
	// HostID is HOST_ID: the exact approved lower-case machine label.
	HostID string `env:"HOST_ID,required,notEmpty"`
	// OrchURL is HOST_ORCH_URL; required for enrollment, optional for local key creation.
	OrchURL string `env:"HOST_ORCH_URL"`
	// VaultKeyID is HOST_PROVIDER_VAULT_KEY_ID: an independently managed sealing key reference.
	VaultKeyID string `env:"HOST_PROVIDER_VAULT_KEY_ID,required,notEmpty"`
	// VaultKey is HOST_PROVIDER_VAULT_KEY: base64 AES-256 key, never a machine/operator fallback.
	VaultKey string `env:"HOST_PROVIDER_VAULT_KEY"`
	// VaultPreviousKeys is HOST_PROVIDER_VAULT_PREVIOUS_KEYS: retained key IDs for reading sealed state.
	VaultPreviousKeys string `env:"HOST_PROVIDER_VAULT_PREVIOUS_KEYS"`
}

// LoadHostPair reads canonical pairing environment configuration without requiring an operator pair key.
func LoadHostPair() (HostPairConfig, error) {
	var cfg HostPairConfig
	if err := env.Parse(&cfg); err != nil {
		return cfg, fmt.Errorf("parse pairing environment: %w", err)
	}
	cfg.HostID = strings.ToLower(cfg.HostID)
	cfg.OrchURL = normalizedOrchURL(cfg.OrchURL)
	if cfg.OrchURL != "" {
		if err := absoluteURL("HOST_ORCH_URL", cfg.OrchURL, false); err != nil {
			return cfg, err
		}
	}
	if err := validatePersonalVault(cfg.VaultKeyID, cfg.VaultKey, cfg.VaultPreviousKeys); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// VaultKeys resolves the existing independently managed vault keyring format for machine sealing.
func (c HostPairConfig) VaultKeys() (map[string][]byte, error) {
	return (HostWorkerConfig{VaultKeyID: c.VaultKeyID, VaultKey: c.VaultKey, VaultPreviousKeys: c.VaultPreviousKeys}).VaultKeys()
}
