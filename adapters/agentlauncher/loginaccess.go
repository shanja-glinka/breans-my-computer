package agentlauncher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// loginAccessTimeout bounds one login-access call: the launcher walks a bounded tree.
const loginAccessTimeout = 20 * time.Second

// Normalize runs the root launcher's login-access command for principal: it gives the
// files that a login CLI created as the agent user the owner, group and mode that the host
// and the agent share, and it follows no link (loginfolder.Access). With a candidate
// ("login-" and 32 hex characters) it covers the candidate home's whole tree; without
// one, only the auth and config files at the top of the principal's folder.
func (l *Launcher) Normalize(ctx context.Context, principal, candidate string) error {
	if principal == "" {
		return errors.New("agent isolation: login access needs a principal")
	}
	ctx, cancel := context.WithTimeout(ctx, loginAccessTimeout)
	defer cancel()
	args := []string{"-n", l.launcher, "login-access", "--principal", principal}
	if candidate != "" {
		args = append(args, "--candidate", candidate)
	}
	cmd := exec.CommandContext(ctx, l.sudo, args...) //nolint:gosec // deployment-configured sudo and launcher; the launcher validates both names
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return fmt.Errorf("agent isolation: login access refused (exit %d%s)", exit.ExitCode(), launcherReason(stderr.Bytes()))
		}
		return errors.New("agent isolation: login access not run")
	}
	return nil
}

// launcherReason is the refusal line of the root launcher ("launch: <reason>", its own fixed
// wording that names no secret) for an error, as ": <reason>", or "" when stderr holds no such
// line. Only the first line is kept, bounded and reduced to printable ASCII, so nothing else the
// command printed reaches a log.
func launcherReason(stderr []byte) string {
	line, _, _ := strings.Cut(string(stderr), "\n")
	reason, ok := strings.CutPrefix(line, "launch: ")
	if !ok {
		return ""
	}
	reason = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, reason)
	if len(reason) > 160 {
		reason = reason[:160]
	}
	if reason == "" {
		return ""
	}
	return ": " + reason
}

// loginStoreContract is the line the root launcher prints when it is the B2b launcher
// (login-access, --principal, --login-bind, login-store-migrate, cli-folder) and the login
// store has the layout it relies on. The older launcher reports the same product-tool
// contract, so only this line tells them apart (IMPL-059 B2b).
const loginStoreContract = "breans-login-store-v3\n"

// LoginStoreMigrate asks the root launcher to move principal's Codex login file into its
// credential folder and to quarantine everything else outside the v3 whitelist, then mark
// the folder (IMPL-059 B2b). The caller holds the principal's gate and recovery hold and has
// proven every unit on the folder stopped; the launcher refuses a live record on its own.
func (l *Launcher) LoginStoreMigrate(ctx context.Context, principal string) error {
	if principal == "" {
		return errors.New("agent isolation: login store migration needs a principal")
	}
	ctx, cancel := context.WithTimeout(ctx, loginAccessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "login-store-migrate", "--principal", principal) //nolint:gosec // deployment-configured sudo and launcher; the launcher validates the name
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return fmt.Errorf("agent isolation: login store migration refused (exit %d)", exit.ExitCode())
		}
		return errors.New("agent isolation: login store migration not run")
	}
	return nil
}

// CLIFolder asks the root launcher to make the CLI folder of a --login-bind run (root:agent
// 2770) so that the host can seed it before the run (IMPL-059 B2b). path is
// SESSIONS/<root>/home/.codex or SESSIONS/<root>/attempts/<turn>/cli.
func (l *Launcher) CLIFolder(ctx context.Context, principal, path string) error {
	if principal == "" || path == "" {
		return errors.New("agent isolation: a CLI folder needs a principal and a path")
	}
	ctx, cancel := context.WithTimeout(ctx, loginAccessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "cli-folder", "--principal", principal, "--path", path) //nolint:gosec // deployment-configured sudo and launcher; the launcher validates both
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return fmt.Errorf("agent isolation: CLI folder refused (exit %d)", exit.ExitCode())
		}
		return errors.New("agent isolation: CLI folder not made")
	}
	return nil
}

// ProbeRoot is the session root of the quota probe that runs as the unit turn:
// SESSIONS/probe-<turn> (IMPL-059 B2b). The launcher makes it when it assembles the probe, and
// the host removes it after the run.
func (l *Launcher) ProbeRoot(turn string) string {
	return filepath.Join(l.sessions, "probe-"+turn)
}

// ErrRootRefused is returned by [Launcher.CleanupRoot] when the root launcher refused to remove a
// root because the turn's completion record or its session-root reservation is still live (exit
// 126): nothing was removed, and the root must be proven stopped before it is tried again.
var ErrRootRefused = errors.New("agent isolation: root cleanup refused while the turn is live")

// noRoot is the root launcher's exit status for a root that is already gone.
const noRoot = 127

// CleanupRoot asks the root launcher to remove a root of one proven-stopped turn: an attempt root
// SESSIONS/<root>/attempts/<turn> (the CLI folder of a bound run lives in it, root:agent 2770 with
// agent-private subfolders the host cannot delete) or a probe root SESSIONS/probe-<turn>
// (IMPL-059 B2b). The argv is exactly `cleanup-root --turn <32 hex> --path <path>`. Exit 0 means
// removed and exit 127 means absent: both are success. Exit 126 means the turn's record or
// reservation is live and nothing was removed: [ErrRootRefused]. The caller has proven the end of
// the turn first; a path that is neither root of that turn is refused here without a call.
func (l *Launcher) CleanupRoot(ctx context.Context, turn, path string) error {
	if !turnID.MatchString(turn) || !l.rootOfTurn(turn, path) {
		return errors.New("agent isolation: not a root of that turn")
	}
	ctx, cancel := context.WithTimeout(ctx, loginAccessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "cleanup-root", "--turn", turn, "--path", path) //nolint:gosec // deployment-configured sudo and launcher; the launcher validates both
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		switch exit.ExitCode() {
		case noRoot:
			return nil
		case 126:
			return ErrRootRefused
		}
		return fmt.Errorf("agent isolation: root cleanup failed (exit %d)", exit.ExitCode())
	}
	return errors.New("agent isolation: root cleanup not run")
}

// returnedLeases is the shape of the answer of `return-staged-leases`: the number of homes
// handed back.
var returnedLeases = regexp.MustCompile(`^returned (\d{1,6})\n$`)

// ReturnStagedLeases asks the root launcher to hand back the lease homes that a vault-era
// supervisor left in its staging folder when it died (IMPL-059 B2b-2, fix round 2): each home
// whose turn is proven stopped goes back to the credential runtime as lease-<turn>, where the
// vault import looks for the freshest Claude login. The call has no arguments and may be repeated.
// It returns the number of homes handed back; an entry that cannot be handed back safely is left
// by the launcher and is not an error. Any failure of the call itself (exit 126, an unknown
// answer, a launcher without the verb) is an error, because the import must not then pick an
// older login.
func (l *Launcher) ReturnStagedLeases(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "return-staged-leases") //nolint:gosec // deployment-configured sudo and launcher; fixed verb without arguments
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	out, err := cmd.Output()
	if err != nil {
		return 0, errors.New("agent isolation: staged leases not returned")
	}
	match := returnedLeases.FindStringSubmatch(string(out))
	if match == nil {
		return 0, errors.New("agent isolation: staged leases answer unknown")
	}
	n, _ := strconv.Atoi(match[1])
	return n, nil
}

// turnID is the shape of a launcher turn (unit) id.
var turnID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// rootOfTurn reports whether path is the attempt root or the probe root of turn below the session
// tree: SESSIONS/<root>/attempts/<turn> or SESSIONS/probe-<turn>.
func (l *Launcher) rootOfTurn(turn, path string) bool {
	if !l.underSessions(path) {
		return false
	}
	if path == l.ProbeRoot(turn) {
		return true
	}
	attempts := filepath.Dir(path)
	return filepath.Base(path) == turn && filepath.Base(attempts) == "attempts" && filepath.Dir(filepath.Dir(attempts)) == l.sessions
}

// LoginStoreContract asks the root launcher to verify the login store layout and report the
// v3 contract. The host checks it before it migrates a login: with an older launcher or an
// unprovisioned layout the activation could not follow, and the migration marker would then
// forbid a retry (G1).
func (l *Launcher) LoginStoreContract(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "login-store-contract") //nolint:gosec // deployment-configured sudo and launcher; fixed query
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	out, err := cmd.Output()
	if err != nil || string(out) != loginStoreContract {
		return errors.New("agent isolation: login store contract unavailable; run threads-provision agent")
	}
	return nil
}
