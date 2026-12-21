package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The login bind (IMPL-059 B2b, D-92 п. 9): a Codex run does not take its principal's folder as
// its CLI home. It runs in its session's home with a CLI folder of its own, and the root launcher
// binds the principal's one login file into it. These are the narrow interfaces the host uses to
// prepare that, with plain-type signatures; the launcher client and the login folder store satisfy
// them.

// LoginBinding is the root launcher's side of the bind.
type LoginBinding interface {
	// CLIFolder makes the CLI folder of a run (root:agent 2770) at path, below its session root.
	CLIFolder(ctx context.Context, principal, path string) error
	// LoginStoreMigrate moves principal's folder to the v3 layout: the login file into its
	// credential folder, the rest outside the whitelist into the quarantine.
	LoginStoreMigrate(ctx context.Context, principal string) error
	// CleanupRoot removes the attempt root (SESSIONS/<root>/attempts/<turn>) or the probe root
	// (SESSIONS/probe-<turn>) of a turn whose end is proven: the CLI folder in it is root:agent and
	// holds agent-private folders the host cannot delete. A root that is already gone is success; a
	// refusal while the turn's record or reservation is live is an error and removes nothing.
	CleanupRoot(ctx context.Context, turn, path string) error
}

// LoginSeed writes the product config into a CLI folder the launcher made.
type LoginSeed interface {
	// SeedCLIFolder writes config.toml of executor into path, trusting each folder in trusted.
	SeedCLIFolder(ctx context.Context, principal, executor, path string, trusted []string) error
}

// LoginIdentity is the substitution check of a shared login.
type LoginIdentity interface {
	// CheckCredential judges the login file of principal. A file that cannot be judged yet
	// reports Unreadable() true; another account than the activated one reports Substituted() true
	// and may carry what it was judged on (Seen() version, hash); a principal without a login or
	// without a recorded account reports NoLogin() true. It takes the principal's shared lock, so
	// the caller holds none.
	CheckCredential(ctx context.Context, principal string) error
	// ClearLogin records «нет входа» for principal if its record still has that version and its
	// login file that hash, and reports whether it did: a login activated in the meantime is
	// not touched. It takes the principal's exclusive lock, so the caller holds none.
	ClearLogin(ctx context.Context, principal, version, hash string) (cleared bool, err error)
}

// LoginAccounts establishes the trusted identity of a principal moved to the v3 layout.
type LoginAccounts interface {
	// EstablishAccount records the account of the credential file in a login record that has none
	// (trust on migration); it reports whether it wrote it.
	EstablishAccount(ctx context.Context, principal string) (bool, error)
}

// LoginBinder is what a turn needs of [Credentials] to run in a bound CLI folder.
type LoginBinder interface {
	// PrepareCLIFolder makes and seeds the CLI folder of one run.
	PrepareCLIFolder(ctx context.Context, principal, executor, path string, trusted []string) error
	// VerifyLogin runs the substitution check; it returns [ErrLoginSubstituted] for a confirmed
	// substitution, [ErrLoginMissing] for a principal without a login (also one cleared between
	// the admission of a run and its launch) and [ErrLoginUnreadable] while the file cannot be
	// judged. The caller holds no lock of the principal's folder (see [Quota]).
	VerifyLogin(ctx context.Context, principal string) error
	// CleanupRoot removes the attempt or probe root of a turn whose end is proven.
	CleanupRoot(ctx context.Context, turn, path string) error
}

var (
	// ErrLoginSubstituted reports a confirmed substitution of the shared login: the principal is
	// set to «нет входа» and refuses work until an admin logs in again.
	ErrLoginSubstituted = errors.New("shared login belongs to another account")
	// ErrLoginMissing reports a principal without a login, or with a login whose account the host
	// never recorded: nothing is compared, so nothing is launched.
	ErrLoginMissing = errors.New("shared login is missing")
	// ErrLoginUnreadable reports a login file that stayed unreadable or partial over the retries.
	ErrLoginUnreadable = errors.New("shared login file is unreadable")
)

var _ LoginBinder = (*Credentials)(nil)

// WithLoginBinding gives c the launcher's side of the login bind. It returns c.
func (c *Credentials) WithLoginBinding(b LoginBinding) *Credentials {
	c.binding = b
	return c
}

// WithVerifyPause sets the pause between the reads of the substitution check; tests shorten it.
// It returns c.
func (c *Credentials) WithVerifyPause(d time.Duration) *Credentials {
	c.verifyPause = d
	return c
}

// verifyPause is the pause between the reads of the substitution check.
const verifyPause = 300 * time.Millisecond

// verifyReads bounds the reads of an unreadable file before it is reported unreadable.
const verifyReads = 4

// PrepareCLIFolder implements [LoginBinder]. A principal under a recovery hold takes no run.
func (c *Credentials) PrepareCLIFolder(ctx context.Context, principalID, executor, path string, trusted []string) error {
	if _, ok := c.homes[principalID]; !ok || c.folders == nil || c.binding == nil {
		return errors.New("login bind unavailable")
	}
	seed, ok := c.folders.(LoginSeed)
	if !ok {
		return errors.New("login bind unavailable")
	}
	if err := c.Gate(ctx, principalID); err != nil {
		return err
	}
	if err := c.binding.CLIFolder(ctx, principalID, path); err != nil {
		return err
	}
	return seed.SeedCLIFolder(ctx, principalID, executor, path, trusted)
}

type (
	unreadable  interface{ Unreadable() bool }
	substituted interface{ Substituted() bool }
	noLogin     interface{ NoLogin() bool }
	seenLogin   interface{ Seen() (version, hash string) }
)

// CleanupRoot implements [LoginBinder]: the launcher removes the root of a proven-stopped turn.
func (c *Credentials) CleanupRoot(ctx context.Context, turn, path string) error {
	if c.binding == nil {
		return errors.New("login bind unavailable")
	}
	return c.binding.CleanupRoot(ctx, turn, path)
}

// VerifyLogin implements [LoginBinder]. The store compares the login file only when its hash is
// new. An unreadable or partial file is read again after a pause (a CLI that writes in place is
// not a mismatch); a mismatch must be seen twice, on the same record version and the same file,
// before the principal is set to «нет входа» (IMPL-059 B2b N11), and the clearing is conditional
// on that version and file: a login activated since is not cleared, and its file is judged anew.
// A principal without a login is refused, never passed. The store takes its own locks per call,
// so the caller holds none (a probe verifies before it holds the folder). A store without the
// check passes.
func (c *Credentials) VerifyLogin(ctx context.Context, principalID string) error {
	check, ok := c.folders.(LoginIdentity)
	if !ok {
		return nil
	}
	pause := c.verifyPause
	if pause <= 0 {
		pause = verifyPause
	}
	var seenVersion, seenHash string
	mismatches := 0
	for range verifyReads + 1 {
		err := check.CheckCredential(ctx, principalID)
		var wait unreadable
		var wrong substituted
		var none noLogin
		switch {
		case err == nil:
			return nil
		case errors.As(err, &none) && none.NoLogin():
			return ErrLoginMissing
		case errors.As(err, &wrong) && wrong.Substituted():
			version, hash := "", ""
			var seen seenLogin
			if errors.As(err, &seen) {
				version, hash = seen.Seen()
			}
			if mismatches == 0 || version != seenVersion || hash != seenHash {
				// A first sight, or another record or file than the one seen before: confirm again.
				mismatches, seenVersion, seenHash = 1, version, hash
				break
			}
			cleared, cerr := check.ClearLogin(context.WithoutCancel(ctx), principalID, version, hash)
			if cerr != nil {
				c.log.ErrorContext(ctx, "substituted login not cleared", slog.String("principal", principalID), slog.String("reason", "clear_failed"))
			}
			if cerr == nil && !cleared {
				// A login was activated (or cleared) after the last read: nothing is cleared, judge again.
				mismatches = 0
				break
			}
			c.log.WarnContext(ctx, "shared login belongs to another account: the principal has no login",
				event(EventLoginSubstituted), slog.String("principal", principalID), slog.String("reason", "login_substituted"))
			return ErrLoginSubstituted
		case errors.As(err, &wait) && wait.Unreadable():
		default:
			return err
		}
		if !sleep(ctx, pause) {
			return ctx.Err()
		}
	}
	return ErrLoginUnreadable
}

// MigrateLoginStores moves the folders of the shared Codex principals to the v3 layout once the
// retired vault is imported: the launcher quarantines what the whitelist does not name and
// marks the folder (IMPL-059 B2b N6). It runs in the startup stage under the recovery hold: a
// principal whose stop is not proven (Gate) is left alone and stays unusable on the v3 launcher.
//
// A folder moved to the v3 layout whose record has a version and no account (a B2-era record)
// gets its account from the credential file now, while nothing runs and nothing is admitted: that
// is the trust-on-migration that gives the substitution check its identity. Without it the
// principal stays refused («нет входа»), and an admin's login records the account.
type MigrateLoginStores struct {
	// Principals are the Codex principal ids of the shared host.
	Principals []string
	Binding    interface {
		LoginStoreMigrate(ctx context.Context, principal string) error
	}
	// Accounts records the account of a moved folder; nil where the store has no substitution check.
	Accounts LoginAccounts
	Gate     RecoveryGate
	Log      *slog.Logger
}

// Execute migrates every listed principal; a refusal is logged with a fixed reason and the rest go on.
func (m MigrateLoginStores) Execute(ctx context.Context) {
	for _, principal := range m.Principals {
		if m.Gate != nil {
			if err := m.Gate.Gate(ctx, principal); err != nil {
				m.Log.WarnContext(ctx, "login store not migrated", slog.String("principal", principal), slog.String("reason", "credential_recovery_hold"))
				continue
			}
		}
		if err := m.Binding.LoginStoreMigrate(ctx, principal); err != nil {
			m.Log.WarnContext(ctx, "login store not migrated", slog.String("principal", principal), slog.String("reason", "login_store_migrate_refused"))
			continue
		}
		if m.Accounts == nil {
			continue
		}
		recorded, err := m.Accounts.EstablishAccount(ctx, principal)
		switch {
		case err != nil:
			m.Log.WarnContext(ctx, "login account not recorded: the principal needs a sign-in", slog.String("principal", principal), slog.String("reason", "login_account_unreadable"))
		case recorded:
			m.Log.InfoContext(ctx, "login account recorded on migration", slog.String("principal", principal))
		}
	}
}

// attemptsDir is the folder of the attempt CLI folders below a session root.
const attemptsDir = "attempts"

// probeRootPrefix starts the name of the session root of a quota probe, SESSIONS/probe-<turn>.
const probeRootPrefix = "probe-"

// turnRoot matches the name of a turn's root: the 32 hex characters of its launcher unit id.
var turnRoot = regexp.MustCompile(`^[0-9a-f]{32}$`)

// SweepLoginRoots removes the attempt roots (SESSIONS/<root>/attempts/<turn>) and the probe
// roots (SESSIONS/probe-<turn>) that runs of an earlier process left (IMPL-059 B2b L1). It is a
// step of the startup stage, so it ends before the first turn, session or quota probe is admitted
// and no root of a live run can be taken for a leftover.
//
// A root goes only after its own turn is proven stopped: Prove kills the unit of the turn and
// asks the launcher for its completion proof (a turn without a record is proven only by a
// launcher that writes absence marks, which the stage verified first), and the removal itself is
// the launcher's cleanup-root verb, which also refuses while the turn's record or reservation is
// live. A root whose stop is not proven, or that the launcher refuses, stays and is logged; no
// other cleanup of an unproven turn exists.
type SweepLoginRoots struct {
	// StateRoot is HOST_STATE_ROOT; the roots lie below StateRoot/sessions.
	StateRoot string
	// Prove proves the end of one turn (launcher.Prove); a nil error is the proof.
	Prove func(turn string) error
	// Cleanup removes one proven root (the launcher's cleanup-root verb).
	Cleanup func(ctx context.Context, turn, path string) error
	Log     *slog.Logger
}

// Execute sweeps the roots one turn at a time and logs, per reason, how many stayed.
func (s SweepLoginRoots) Execute(ctx context.Context) {
	sessions := filepath.Join(s.StateRoot, "sessions")
	roots, err := os.ReadDir(sessions)
	if err != nil {
		return
	}
	unproven, failed := 0, 0
	sweep := func(turn, path string) {
		if ctx.Err() != nil {
			return
		}
		if s.Prove == nil || s.Prove(turn) != nil {
			unproven++
			return
		}
		if s.Cleanup == nil || s.Cleanup(ctx, turn, path) != nil {
			failed++
		}
	}
	for _, root := range roots {
		name := root.Name()
		if turn, ok := strings.CutPrefix(name, probeRootPrefix); ok {
			// The root of a quota probe that did not end with its run (SESSIONS/probe-<turn>).
			if turnRoot.MatchString(turn) {
				sweep(turn, filepath.Join(sessions, name))
			}
			continue
		}
		attempts, err := os.ReadDir(filepath.Join(sessions, name, attemptsDir))
		if err != nil {
			continue
		}
		for _, attempt := range attempts {
			if turnRoot.MatchString(attempt.Name()) {
				sweep(attempt.Name(), filepath.Join(sessions, name, attemptsDir, attempt.Name()))
			}
		}
	}
	if unproven > 0 {
		s.Log.WarnContext(ctx, "attempt CLI folders kept: the stop of their turn is not proven", event(EventCLIFoldersNotSwept), slog.Int("count", unproven), slog.String("reason", "stop_unproven"))
	}
	if failed > 0 {
		s.Log.WarnContext(ctx, "attempt CLI folders not removed", event(EventCLIFoldersNotSwept), slog.Int("count", failed), slog.String("reason", "remove_failed"))
	}
}
