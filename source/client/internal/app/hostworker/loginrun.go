package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// boundCredentials is [Credentials] when the host has the launcher's login bind.
type boundCredentials interface {
	LoginBinder
	LoginBound() bool
}

// LoginBound reports whether c can bind a principal's login into a run: a shared host with a
// launcher.
func (c *Credentials) LoginBound() bool { return c.binding != nil && c.folders != nil }

// attemptRootTimeout bounds the launcher's removal of an attempt root after a turn.
const attemptRootTimeout = 30 * time.Second

// loginRefusal maps the verdict of the substitution check to the no_send reason of the turn: a
// substituted login and a principal without a login read «нет входа», anything else is a login
// file that cannot be judged.
func loginRefusal(err error) string {
	if errors.Is(err, ErrLoginSubstituted) || errors.Is(err, ErrLoginMissing) {
		return "credential_missing"
	}
	return "credential_unreadable"
}

// claudeSeedRefusal maps the failure of a Claude copy seed to the no_send reason: a login that
// cannot outlive the run is repeatable, a missing login reads «нет входа».
func claudeSeedRefusal(err error) string {
	switch {
	case errors.Is(err, ErrClaudeTokenShort):
		return "credential_token_short"
	case errors.Is(err, ErrLoginMissing):
		return "credential_missing"
	case errors.Is(err, ErrClaudeLoginChanging):
		return "credential_login_changing"
	}
	return "credential_home_unavailable"
}

// loginRun gives a turn of a principal with a CLI login the home its CLI runs in, and returns what
// removes the turn's own folder afterwards. A Codex turn on a host with the login bind runs in
// its session home with a CLI folder of its own for this attempt (SESSIONS/<binding>/attempts/
// <turn>/cli, made by the launcher, seeded here); only the journal of its binding survives
// between turns. The returned cleanup removes the attempt root through the launcher, and only
// when the end of the turn is proven: a run whose stop is not proven (a is marked unproven) keeps
// its root for the startup sweep, because its unit may still run in it. Any other turn runs in
// the principal's login folder: no copy, no lease, nothing to reseal. A Claude turn without the
// bind runs only on a personal computer (an empty Home); a shared host refuses it. A personal
// computer's own login has no folder. A non-empty code is the no_send reason of a turn that must not start.
func (w *Worker) loginRun(ctx context.Context, env ports.Envelope, turn *ports.Turn, a *attempt) (cleanup func() bool, code string) {
	cleanup = func() bool { return true }
	if bound, ok := w.cfg.Credentials.(boundCredentials); ok && (env.Executor == "codex" || env.Executor == "claude") && bound.LoginBound() {
		root := filepath.Dir(turn.Workdir)
		launcherTurn := orch.LauncherTurn(env.AttemptID, env.Fence)
		attempt := filepath.Join(root, attemptsDir, launcherTurn)
		if err := bound.VerifyLogin(ctx, env.PrincipalID); err != nil {
			return cleanup, loginRefusal(err)
		}
		journal := filepath.Join(root, "journal")
		journalDirs := []string{filepath.Join(journal, "sessions"), filepath.Join(journal, "codex-state")}
		if env.Executor == "claude" {
			journalDirs = []string{filepath.Join(journal, "projects")}
		}
		for _, dir := range journalDirs {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return cleanup, "workspace_unavailable"
			}
		}
		// From here the launcher may have made the attempt root, whether or not the folder is ready.
		var once sync.Once
		var removed bool
		// The cleanup is asked for at the end of the turn and again by the defer: the launcher is
		// asked once, and both calls report the same outcome.
		cleanup = func() bool {
			once.Do(func() { removed = w.removeAttemptRoot(ctx, bound, env.AttemptID, launcherTurn, attempt, a) })
			return removed
		}
		cli := filepath.Join(attempt, "cli")
		if err := bound.PrepareCLIFolder(ctx, env.PrincipalID, env.Executor, cli, []string{turn.Workdir}); err != nil {
			if errors.Is(err, ErrRecoveryHold) {
				return cleanup, "credential_recovery_hold"
			}
			return cleanup, "credential_home_unavailable"
		}
		if env.Executor == "claude" {
			// The login is the host's session copy without the refresh token. A turn is seeded
			// once and not tracked: the launch is refused unless the token outlives the turn plus the
			// CLI's own self-refresh window.
			seeder, ok := w.cfg.Credentials.(ClaudeSeeder)
			if !ok {
				return cleanup, "credential_home_unavailable"
			}
			if _, err := seeder.SeedClaudeCopy(ctx, env.PrincipalID, root, cli, turn.Timeout+ClaudeSelfRefreshWindow, false); err != nil {
				return cleanup, claudeSeedRefusal(err)
			}
		}
		turn.Principal, turn.LoginBind, turn.CLIHome, turn.Journal = env.PrincipalID, env.Executor, cli, journal
		return cleanup, ""
	}
	homes, ok := w.cfg.Credentials.(LoginHomes)
	if !ok {
		return cleanup, "credential_home_unavailable"
	}
	home, err := homes.Home(ctx, env.PrincipalID)
	if err != nil {
		return cleanup, "credential_home_unavailable"
	}
	if env.Executor == "claude" && home != "" {
		// A Claude turn never runs in a principal's folder: the host-held login is not a unit's.
		// Only a personal computer, whose Home is empty, keeps the owner's own login: it has no
		// folder, no bind and no copy.
		return cleanup, "credential_home_unavailable"
	}
	turn.CredentialHome = home
	turn.Principal = env.PrincipalID
	return cleanup, ""
}

// removeAttemptRoot removes the attempt root of a turn through the launcher when its end is
// proven. The host cannot delete it itself: the CLI folder is root:agent and the agent keeps
// private folders in it. An unproven end removes nothing; a failure is logged and the startup
// sweep tries again once the stop is proven. It reports whether the root is gone: false for an
// unproven end and for a launcher that refused (a live record or reservation names the turn or
// its session root: not an error of the turn, the root stays and is retried) or failed.
func (w *Worker) removeAttemptRoot(ctx context.Context, bound boundCredentials, attemptID, turn, path string, a *attempt) bool {
	if a != nil && a.unproven {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attemptRootTimeout)
	defer cancel()
	if err := bound.CleanupRoot(ctx, turn, path); err != nil {
		w.log.WarnContext(ctx, "attempt CLI folder not removed", event(EventAttemptRootNotRemoved), slog.String("attempt", attemptID), slog.String("reason", "cleanup_root_failed"))
		return false
	}
	return true
}
