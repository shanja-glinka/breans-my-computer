package hostworker

import (
	"context"
	"log/slog"
)

// LegacyVault is the narrow port the one-time migration reads the retired
// encrypted vault through (IMPL-059, D-92 item 9). The adapter is
// internal/adapters/credentialvault; it opens the sealed state and its keys only
// when Active is first asked for a principal, so a host whose logins are already
// in their folders never needs a key.
type LegacyVault interface {
	// Present reports whether sealed legacy state exists at all.
	Present(ctx context.Context) bool
	// Active returns the version and the auth files of the principal's active
	// login, or an empty version when the vault holds none for it.
	Active(ctx context.Context, principal string) (version string, files map[string][]byte, err error)
	// Close releases what Active opened.
	Close() error
}

// MigrateLegacyLogins moves each retired login into its principal's folder, once
// (IMPL-059, D-92 item 9). It asks the vault only for principals whose folder still
// has no login record. A principal that cannot be checked or migrated (an unreadable
// folder, no key, an unreadable generation, a failed write) is logged with a fixed
// reason and skipped: that principal shows "no login" and the rest of the start goes
// on. Logs carry the principal and a reason from a fixed set, never a file name, a
// key or an error text.
type MigrateLegacyLogins struct {
	Vault   LegacyVault
	Folders LoginMigration
	// Gate refuses a principal whose folder is under a recovery hold: no login is written
	// into a folder where a CLI may still run. Nil means no gate.
	Gate RecoveryGate
	// Preflight proves that the host can finish what a migration starts: on an isolated host,
	// that the launcher and the login store layout are the ones activation needs. An error
	// refuses the whole migration before it writes anything and before it opens the vault, so
	// the vault stays as it is and a later start retries. Nil means no preflight.
	Preflight func(ctx context.Context) error
	Log       *slog.Logger
}

// Execute migrates every principal that needs it.
func (m MigrateLegacyLogins) Execute(ctx context.Context) {
	if !m.Vault.Present(ctx) {
		return
	}
	if m.Preflight != nil {
		if err := m.Preflight(ctx); err != nil {
			m.Log.WarnContext(ctx, "legacy login not migrated", slog.String("reason", "login_store_contract_missing"))
			return
		}
	}
	defer func() {
		if err := m.Vault.Close(); err != nil {
			m.Log.WarnContext(ctx, "legacy login store not closed", slog.String("reason", "close_failed"))
		}
	}()
	for _, principal := range m.Folders.Principals() {
		if m.Gate != nil && m.Gate.Gate(ctx, principal) != nil {
			m.Log.WarnContext(ctx, "legacy login not migrated", slog.String("principal", principal), slog.String("reason", "credential_recovery_hold"))
			continue
		}
		need, err := m.Folders.NeedsMigration(ctx, principal)
		if err != nil {
			m.Log.WarnContext(ctx, "legacy login not migrated", slog.String("principal", principal), slog.String("reason", "folder_unreadable"))
			continue
		}
		if need {
			m.migrate(ctx, principal)
		}
	}
}

// migrate moves one principal's retired login, logging a fixed reason on failure.
func (m MigrateLegacyLogins) migrate(ctx context.Context, principal string) {
	version, files, err := m.Vault.Active(ctx, principal)
	if err != nil {
		m.Log.WarnContext(ctx, "legacy login not migrated", slog.String("principal", principal), slog.String("reason", "vault_unreadable"))
		return
	}
	if version == "" {
		m.Log.InfoContext(ctx, "no legacy login to migrate", slog.String("principal", principal))
		return
	}
	moved, err := m.Folders.Migrate(ctx, principal, version, files)
	if err != nil {
		m.Log.WarnContext(ctx, "legacy login not migrated", slog.String("principal", principal), slog.String("reason", "folder_write_failed"))
		return
	}
	if moved {
		m.Log.InfoContext(ctx, "login moved from the retired vault into its folder", slog.String("principal", principal))
	}
}
