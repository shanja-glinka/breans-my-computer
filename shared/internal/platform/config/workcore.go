package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// workCoreSocketName is the file name of the work core socket inside its data directory.
const workCoreSocketName = "workcore.sock"

// WorkHoldWriteTimeout bounds the two held Work routes and leaves room for the default Work bridge timeout.
const WorkHoldWriteTimeout = 34 * time.Second

// WorkCoreConfig configures the local Work core (IMPL-067 B2, B3), the process cmd/workcore runs on the
// owner's machine. Its data directory holds the database, the directory lock and the socket; no
// server runtime starts it. The host fields name the same enrolled personal machine key that the host
// worker of this machine signs with, so the core signs its Orchestrator calls as that host (B3).
type WorkCoreConfig struct {
	// DataDir is WORKCORE_DATA_DIR: the private directory (mode 0700) of the database, the lock and the
	// socket. The --data flag of cmd/workcore takes precedence over it.
	DataDir string `env:"WORKCORE_DATA_DIR"`
	// RequestTimeout is WORKCORE_REQUEST_TIMEOUT; default 10s. It bounds one socket request on the
	// server and on the client side.
	RequestTimeout time.Duration `env:"WORKCORE_REQUEST_TIMEOUT" envDefault:"10s"`
	// ScheduleInterval is WORKCORE_SCHEDULE_INTERVAL; default 1s. How often the scheduler looks for ready
	// items. It runs only with an executor.
	ScheduleInterval time.Duration `env:"WORKCORE_SCHEDULE_INTERVAL" envDefault:"1s"`
	// DeliverInterval is WORKCORE_DELIVER_INTERVAL; default 1s. How often the outbox is delivered to the
	// executor. It runs only with an executor.
	DeliverInterval time.Duration `env:"WORKCORE_DELIVER_INTERVAL" envDefault:"1s"`
	// ReconcileInterval is WORKCORE_RECONCILE_INTERVAL; default 5s. How often the accepted attempts that are still
	// open are asked for their status, so a terminal answer reaches its work. It runs only with an executor.
	ReconcileInterval time.Duration `env:"WORKCORE_RECONCILE_INTERVAL" envDefault:"5s"`
	// PushInterval is WORKCORE_PUSH_INTERVAL; default 1s, at most workbridgev1.DefaultStaleAfter / 3. How often the journal
	// of each work is pushed to Core, and how often an empty push keeps the connection alive while nothing is new (IMPL-067
	// B3b). It runs only with an executor.
	PushInterval time.Duration `env:"WORKCORE_PUSH_INTERVAL" envDefault:"1s"`
	// CommandPoll is WORKCORE_COMMAND_POLL; default 3s. How often the site commands leased to this host are polled from
	// Core (IMPL-067 B3b). It runs only with an executor.
	CommandPoll time.Duration `env:"WORKCORE_COMMAND_POLL" envDefault:"3s"`
	// FolderPollActive is WORKCORE_FOLDER_POLL_ACTIVE; default 400ms. How often the folder requests of the owner's site are
	// polled from Core while Core says an owner is waiting for answers (IMPL-070, D-127); the rest of the time they are
	// polled at WORKCORE_COMMAND_POLL. It runs only with an executor.
	FolderPollActive time.Duration `env:"WORKCORE_FOLDER_POLL_ACTIVE" envDefault:"400ms"`
	// BridgeTimeout is WORKCORE_BRIDGE_TIMEOUT; default 35s, above the Orchestrator long-poll like the host
	// worker's MACHINE_HTTP_TIMEOUT. It bounds one call of the core to the Orchestrator.
	BridgeTimeout time.Duration `env:"WORKCORE_BRIDGE_TIMEOUT" envDefault:"35s"`
	// HostID is HOST_ID: the lower-case id of this machine's host, the same value the host worker uses. It
	// is required only by the core executor.
	HostID string `env:"HOST_ID"`
	// OrchURL is HOST_ORCH_URL: the public Orchestrator base URL the host worker of this machine uses, with
	// trailing slashes trimmed. It is required only by the core executor.
	OrchURL string `env:"HOST_ORCH_URL"`
	// PersonalKeyRoot is HOST_PERSONAL_KEY_ROOT: the private directory of the sealed personal machine key of
	// this host. The core loads that key read-only and never writes it. It is required only by the core
	// executor.
	PersonalKeyRoot string `env:"HOST_PERSONAL_KEY_ROOT"`
	// VaultKeyID is HOST_PROVIDER_VAULT_KEY_ID: the managed sealing key reference that opens the personal key.
	VaultKeyID string `env:"HOST_PROVIDER_VAULT_KEY_ID"`
	// VaultKey is HOST_PROVIDER_VAULT_KEY: the base64 AES-256 key that opens the personal key. It is never logged.
	VaultKey string `env:"HOST_PROVIDER_VAULT_KEY"`
	// VaultPreviousKeys is HOST_PROVIDER_VAULT_PREVIOUS_KEYS: retained key IDs for reading the sealed key.
	VaultPreviousKeys string `env:"HOST_PROVIDER_VAULT_PREVIOUS_KEYS"`
}

// SocketPath returns the socket of the work core in its data directory, or "" when no data directory is set.
func (c WorkCoreConfig) SocketPath() string {
	if c.DataDir == "" {
		return ""
	}
	return filepath.Join(c.DataDir, workCoreSocketName)
}

// VaultKeys resolves the managed keyring that opens the personal machine key, in the format of the host
// worker. It returns an error when the key reference or the key is missing or malformed.
func (c WorkCoreConfig) VaultKeys() (map[string][]byte, error) {
	return (HostWorkerConfig{VaultKeyID: c.VaultKeyID, VaultKey: c.VaultKey, VaultPreviousKeys: c.VaultPreviousKeys}).VaultKeys()
}

// ValidateBridge checks the host identity and the key references that the core executor needs to sign
// its Orchestrator calls. It refuses a missing or relative key root, a host id outside the host worker's
// bounds, a relative Orchestrator URL and an unusable managed key, before any socket or database is used.
func (c WorkCoreConfig) ValidateBridge() error {
	if !personalHostID.MatchString(c.HostID) {
		return errors.New("HOST_ID must be the lower-case host id of this machine")
	}
	if err := absoluteURL("HOST_ORCH_URL", c.OrchURL, false); err != nil {
		return err
	}
	if !filepath.IsAbs(c.PersonalKeyRoot) || filepath.Clean(c.PersonalKeyRoot) != c.PersonalKeyRoot {
		return errors.New("HOST_PERSONAL_KEY_ROOT must be an exact absolute directory")
	}
	if c.VaultKeyID == "" {
		return errors.New("HOST_PROVIDER_VAULT_KEY_ID is required by the core executor")
	}
	if err := validatePersonalVault(c.VaultKeyID, c.VaultKey, c.VaultPreviousKeys); err != nil {
		return err
	}
	return nil
}

// DefaultWorkCoreDataDir returns the data directory of the work core when neither --data nor WORKCORE_DATA_DIR
// names one: the directory .breans/workcore under the owner's home directory. It is the one source of this
// default. cmd/workcore and the host worker both read it, so the host worker denies the directory the core uses.
func DefaultWorkCoreDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("the work core needs WORKCORE_DATA_DIR, or a home directory for its default")
	}
	return filepath.Join(home, ".breans", "workcore"), nil
}

// WorkCoreDataDirConfig is the only work core setting a host worker reads: the data directory it denies to turns.
type WorkCoreDataDirConfig struct {
	// DataDir is WORKCORE_DATA_DIR, the same variable as [WorkCoreConfig.DataDir].
	DataDir string `env:"WORKCORE_DATA_DIR"`
}

// LoadWorkCoreDataDir returns the data directory of the work core from WORKCORE_DATA_DIR alone, or the default
// of [DefaultWorkCoreDataDir] when that variable is unset. The host worker of a machine that runs the work core
// denies that directory to its turns, and it must not hold the core's other settings, the managed vault key
// among them. It never returns an empty directory, so a machine with no variable still denies the default.
func LoadWorkCoreDataDir() (string, error) {
	var cfg WorkCoreDataDirConfig
	if err := env.Parse(&cfg); err != nil {
		return "", fmt.Errorf("parse environment: %w", err)
	}
	if cfg.DataDir != "" {
		return cfg.DataDir, nil
	}
	return DefaultWorkCoreDataDir()
}

// LoadWorkCore reads [WorkCoreConfig] and refuses a non-positive timeout or interval. The Orchestrator
// URL is stored without trailing slashes, as the host worker stores it.
func LoadWorkCore() (WorkCoreConfig, error) {
	var cfg WorkCoreConfig
	if err := env.Parse(&cfg); err != nil {
		return WorkCoreConfig{}, fmt.Errorf("parse environment: %w", err)
	}
	if cfg.RequestTimeout <= 0 || cfg.ScheduleInterval <= 0 || cfg.DeliverInterval <= 0 || cfg.ReconcileInterval <= 0 || cfg.BridgeTimeout <= 0 {
		return WorkCoreConfig{}, errors.New("WORKCORE_REQUEST_TIMEOUT, WORKCORE_SCHEDULE_INTERVAL, WORKCORE_DELIVER_INTERVAL, WORKCORE_RECONCILE_INTERVAL and WORKCORE_BRIDGE_TIMEOUT must be positive")
	}
	if cfg.PushInterval <= 0 || cfg.CommandPoll <= 0 || cfg.FolderPollActive <= 0 {
		return WorkCoreConfig{}, errors.New("WORKCORE_PUSH_INTERVAL, WORKCORE_COMMAND_POLL and WORKCORE_FOLDER_POLL_ACTIVE must be positive")
	}
	if cfg.PushInterval > workbridgev1.DefaultStaleAfter/3 {
		return WorkCoreConfig{}, fmt.Errorf("WORKCORE_PUSH_INTERVAL must be at most %s, a third of the connection threshold of %s, so that three keep-alives fit before the computer shows as stale",
			workbridgev1.DefaultStaleAfter/3, workbridgev1.DefaultStaleAfter)
	}
	cfg.OrchURL = normalizedOrchURL(cfg.OrchURL)
	return cfg, nil
}
