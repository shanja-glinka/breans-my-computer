package main

import (
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
)

// checkExecutorMode validates the --executor flag. Mode none needs no host configuration. Mode core needs
// the host identity and the sealed key that the host worker of this machine uses, and any other mode is
// refused, because this build has no other executor.
func checkExecutorMode(mode string, cfg config.WorkCoreConfig) error {
	switch mode {
	case "none":
		return nil
	case "core":
		return cfg.ValidateBridge()
	case "":
		return errors.New("serve needs --executor=none or --executor=core")
	}
	return fmt.Errorf("executor %q is not built into this binary", mode)
}

// hostSigner opens the sealed personal key of this host and returns the signer of its Orchestrator calls,
// built exactly as the host worker builds its own. The key is read here only, never written, and it is
// never logged; a failure names the step and not the key material.
func hostSigner(cfg config.WorkCoreConfig) (machinehttp.Signer, error) {
	keys, err := cfg.VaultKeys()
	if err != nil {
		return nil, err
	}
	store, err := personalkey.New(cfg.PersonalKeyRoot, cfg.VaultKeyID, keys)
	if err != nil {
		return nil, fmt.Errorf("open personal key store: %w", err)
	}
	identity, key, err := store.Load(cfg.HostID)
	if err != nil {
		return nil, fmt.Errorf("load personal key of host %q: %w", cfg.HostID, err)
	}
	signer, err := serviceauth.NewPersonalSigner(key, identity.HostID, identity.Generation)
	if err != nil {
		return nil, fmt.Errorf("build personal signer: %w", err)
	}
	return signer, nil
}
