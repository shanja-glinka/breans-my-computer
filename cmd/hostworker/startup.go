package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
)

// startupStage is what the host worker does, one step after the other and each to completion,
// before it serves a turn, a quota probe or a work session (G6). The order is the point:
//
//  0. Verify checks that the root launcher is the one the host relies on (the login store
//     contract: tombstones, login-access, the 3770 layout). A mismatch refuses the start
//     before anything below runs or is served (J3).
//  1. Prove stops the units of turns that the last run left unfinished and proves their end
//     (IMPL-059 B7): the journal records `process_gone` for each, or the principal is held.
//     It needs the verified launcher (absence marks) and runs before the journal is
//     recovered, so a proven turn is never reported as a bare dispatch_interrupted. A journal
//     that cannot be listed refuses the start: no principal can be named as safe.
//  2. Retire stops the work sessions that an earlier version started on a credential lease and
//     records a recovery hold for every principal whose stop is not proven.
//  3. ReturnLeases hands back through the launcher the lease homes that a vault-era supervisor
//     left in its staging folder when it died (`return-staged-leases`): they become the lease
//     copies the import looks at, so the import never picks an older sealed login over the copy
//     that holds the freshest refresh token (IMPL-059 B2b-2, fix round 2). A launcher that
//     cannot do it refuses the start. It runs only where the vault import runs.
//     Migrate moves a retired vault's login into a folder (for Codex straight into its
//     credential folder); it skips a held principal.
//  4. StoreMigrate moves each Codex folder to the v3 layout through the launcher (the login file
//     into credential/, the rest to the quarantine), under the same recovery hold (IMPL-059 B2b).
//     SweepLeases comes next: the vault's unsealed lease copies are removed only after the import
//     and the migration, because the import takes the freshest Claude login from them.
//  5. Release retries the holds that survived a restart.
//  6. Sweep removes the attempt and probe roots that the last run left, each only after its own
//     turn is proven stopped, through the launcher (IMPL-059 B2b). It is the only place that
//     removes them in bulk, and it ends before the first turn, session or quota probe exists, so
//     the root of a live run is never taken for a leftover.
//
// Admission of new execution (the worker's polling, the work sessions, the principal checks) starts
// only after run returns, so nothing runs next to a legacy session whose stop is unproven, no
// login is replaced under it, and no sweep runs next to a new probe.
type startupStage struct {
	// Verify checks the launcher contract; nil where the host has no isolation or no login folder.
	Verify func(ctx context.Context) error
	// Prove proves the end of the interrupted turns; nil where neither a launcher with absence marks
	// makes "no record" a proof nor the process groups of an earlier worker were ended first (a personal
	// computer, D-238). An error means the journal could
	// not be listed, so no principal can be named as safe: the start is refused.
	Prove func(ctx context.Context) error
	// Retire stops the legacy sessions; nil where the host has no work sessions.
	Retire func(ctx context.Context) []string
	// ReturnLeases hands back the staged lease homes of dead vault-era supervisors, before the
	// import; nil where the import does not run. An error means the staged copies could not be
	// settled, so the import could take an older login: the start is refused.
	ReturnLeases func(ctx context.Context) error
	// Migrate runs the one-time migration; nil where there is none.
	Migrate func(ctx context.Context)
	// StoreMigrate moves each Codex principal's folder to the v3 layout through the launcher
	// (IMPL-059 B2b); nil where there is no launcher.
	StoreMigrate func(ctx context.Context)
	// SweepLeases removes the unsealed credential leases of the retired vault. It runs only after
	// the import and the store migration: until the Claude login is chosen and written, an
	// unsealed lease may hold the freshest refresh token (IMPL-059 B2b-2); nil where there are no
	// work sessions.
	SweepLeases func(ctx context.Context)
	// Release retries the recovery holds; nil where there is no login folder.
	Release func(ctx context.Context)
	// Sweep removes the leftover attempt and probe roots of proven-stopped turns; nil where Prove is
	// nil, because without the launcher's absence marks no root can be shown to be dead.
	Sweep func(ctx context.Context)
}

// launcherVerifier is the check of the login store contract on an isolated shared host (one
// login folder per principal). It is independent of any retired vault: an older launcher has no
// tombstones, so its "no record" answer proves nothing, and the host must not run next to it.
func launcherVerifier(isolation *agentlauncher.Launcher, shared bool) func(ctx context.Context) error {
	if isolation == nil || !shared {
		return nil
	}
	return isolation.LoginStoreContract
}

// stagedLeaseReturner is the launcher's `return-staged-leases`.
type stagedLeaseReturner interface {
	ReturnStagedLeases(ctx context.Context) (int, error)
}

// returnStagedLeases is the ReturnLeases step over the launcher.
func returnStagedLeases(launcher stagedLeaseReturner, log *slog.Logger) func(context.Context) error {
	return func(ctx context.Context) error {
		n, err := launcher.ReturnStagedLeases(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			log.InfoContext(ctx, "staged credential leases of dead supervisors returned for the import", slog.Int("count", n))
		}
		return nil
	}
}

// claudeLoginSettlement reads what the login folder holds of a Claude principal's login: its
// recorded version and the host-held login file.
type claudeLoginSettlement interface {
	Version(ctx context.Context, principal string) (string, error)
	ClaudeHostCredential(ctx context.Context, principal string) ([]byte, error)
}

// vaultGenerations tells whether the retired vault holds a login for a principal.
type vaultGenerations interface {
	// Check tells whether the vault holds state; an error means it cannot be told (a cancelled
	// startup, an unreadable root), which is not the same as no vault.
	Check(ctx context.Context) (present bool, err error)
	Active(ctx context.Context, principal string) (version string, files map[string][]byte, err error)
	Close() error
}

// claudeLoginSaved reports whether principal's Claude login was saved by the import: its folder
// records a version and the host-held login file is readable and not empty. The migration marker
// does not say so: it is written before anything is published, so a failure after it leaves a
// marker and no login (IMPL-059 B2b-2, fix round 2, finding 1).
func claudeLoginSaved(ctx context.Context, folders claudeLoginSettlement, principal string) bool {
	if version, err := folders.Version(ctx, principal); err != nil || version == "" {
		return false
	}
	raw, err := folders.ClaudeHostCredential(ctx, principal)
	return err == nil && len(raw) > 0
}

// sweepLeasesAfterImport is the SweepLeases step: it runs sweep only when the Claude login of
// every listed principal that had a login in the retired vault has been saved (see
// [claudeLoginSaved]). An unsealed lease can hold the only current refresh token, so a principal
// whose login was not saved (the vault was unreadable, the launcher refused, a write failed after
// the marker) keeps the leases for the next start. A principal for which the vault holds no login
// has nothing a lease could add; an unreadable vault keeps the leases. A nil vault means the
// retired vault is not consulted on this host.
func sweepLeasesAfterImport(folders claudeLoginSettlement, vault vaultGenerations, principals []string, sweep func(context.Context)) func(context.Context) {
	return func(ctx context.Context) {
		if ctx.Err() != nil || !leasesAreSpare(ctx, folders, vault, principals) {
			return
		}
		sweep(ctx)
	}
}

// leasesAreSpare reports whether no unsaved Claude login can still depend on an unsealed lease.
func leasesAreSpare(ctx context.Context, folders claudeLoginSettlement, vault vaultGenerations, principals []string) bool {
	var unsaved []string
	for _, principal := range principals {
		if !claudeLoginSaved(ctx, folders, principal) {
			unsaved = append(unsaved, principal)
		}
	}
	if len(unsaved) == 0 {
		return true
	}
	if vault == nil {
		return true
	}
	// "No vault" is a definite answer only: a root that cannot be checked, or a startup that is
	// cancelled, keeps the leases.
	if present, err := vault.Check(ctx); err != nil {
		return false
	} else if !present {
		return true
	}
	defer func() { _ = vault.Close() }()
	for _, principal := range unsaved {
		if version, _, err := vault.Active(ctx, principal); err != nil || version != "" {
			return false
		}
	}
	return true
}

// run executes the steps in order and returns when the last has finished. A refused contract
// stops the stage before any other step.
func (s startupStage) run(ctx context.Context) error {
	if s.Verify != nil {
		if err := s.Verify(ctx); err != nil {
			return fmt.Errorf("startup refused: %w", err)
		}
	}
	if s.Prove != nil {
		if err := s.Prove(ctx); err != nil {
			return fmt.Errorf("startup refused: %w", err)
		}
	}
	if s.Retire != nil {
		s.Retire(ctx)
	}
	if s.ReturnLeases != nil {
		if err := s.ReturnLeases(ctx); err != nil {
			return fmt.Errorf("startup refused: %w", err)
		}
	}
	if s.Migrate != nil {
		s.Migrate(ctx)
	}
	if s.StoreMigrate != nil {
		s.StoreMigrate(ctx)
	}
	if s.SweepLeases != nil {
		s.SweepLeases(ctx)
	}
	if s.Release != nil {
		s.Release(ctx)
	}
	if s.Sweep != nil {
		s.Sweep(ctx)
	}
	return nil
}
