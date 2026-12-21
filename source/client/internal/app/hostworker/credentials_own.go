package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// protocolRefused is implemented by a login error that names an App Server protocol this worker
// does not speak (IMPL-059 B10b M5). The check is by method, so that this package imports no adapter.
type protocolRefused interface{ ProtocolUnsupported() bool }

// WithOwnLoginGuards gives c the check of a personal login against the turns that run on this host:
// busy reports whether a turn of the principal runs now (IMPL-059 B10b H1). It is asked when a
// login starts and again before it reports completion. It returns c.
func (c *Credentials) WithOwnLoginGuards(busy func(principalID string) bool) *Credentials {
	c.turnsRunning = busy
	return c
}

// WithTurnStarts gives c the count of the turns a principal has started on this host. A personal login
// reports turnStarted when the count moved while the login waited for its browser (IMPL-059 B10b). It returns c.
func (c *Credentials) WithTurnStarts(count func(principalID string) uint64) *Credentials {
	c.turnStarts = count
	return c
}

// WithLiveSessions gives c the count of the principal's live work sessions on this host. A personal
// login reports the count with its challenge as a note; it never blocks the login. It returns c.
func (c *Credentials) WithLiveSessions(count func(principalID string) int) *Credentials {
	c.liveSessions = count
	return c
}

// ownLogin runs the owner's own official login on a personal computer (IMPL-059 B10b). The CLI keeps
// the login in the owner's home, so there is no gate, no candidate and nothing to discard, and the
// login is not activated: it completes with the verified result. Only a principal whose flow is
// marked OwnLogin runs it (Codex, M6); a login that the browser completes alone needs no input.
// Every outcome is reported once and logged once with its reason.
func (c *Credentials) ownLogin(ctx, runCtx context.Context, cmd ports.HostCommand, home PrincipalHome, session *loginSession, report func(ports.HostCommandUpdate)) {
	principal := cmd.PrincipalID
	if !home.OwnLogin {
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "login_not_supported"}, report)
		return
	}
	if c.busy(principal) {
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "principal_busy"}, report)
		return
	}
	// The count is taken before the login waits: a turn that starts and ends during the wait leaves no
	// busy mark, but it moved the count.
	startsBefore := c.turnStartCount(principal)
	report(ports.HostCommandUpdate{State: ports.CommandRunning})
	result, err := home.Flow.Login(runCtx, "", func(ch ports.LoginChallenge) {
		raw, _ := json.Marshal(ch)
		update := ports.HostCommandUpdate{State: ports.CommandAwaitingUser, Challenge: raw}
		if live := c.liveCount(principal); live > 0 {
			update.Result, _ = json.Marshal(map[string]int{"liveSessions": live})
		}
		report(update)
	}, session.input)
	// The provider adapters join ErrCredentialRecovery after checked Kill/Finalize. This host keeps no
	// folder for the owner's login, so the outcome is unknown and nothing is held.
	switch {
	case errors.Is(err, ports.ErrCredentialRecovery):
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandOutcomeUnknown, Reason: "runtime_cleanup_failed"}, report)
	case errors.Is(runCtx.Err(), context.Canceled) && ctx.Err() == nil:
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandCancelled, Reason: "cancelled"}, report)
	case runCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		// A stop of the host cancels the context of the login: the login ends as expired.
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandExpired, Reason: "expired"}, report)
	case refusedProtocol(err):
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "cli_protocol_unsupported"}, report)
	case err != nil:
		c.log.WarnContext(ctx, "login failed", loginFailureAttrs(principal, err)...)
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "provider_login_failed"})
	case !result.Verified:
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "login_not_verified"}, report)
	case c.busy(principal) || c.turnStartCount(principal) != startsBefore:
		// A turn started while the CLI logged in, and may have ended: the CLI has already written the new
		// login, so the login completes and says so; the panel asks the owner to log in again if the account is wrong.
		raw, _ := json.Marshal(map[string]bool{"verified": true, "turnStarted": true})
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandCompleted, Result: raw}, report)
	default:
		raw, _ := json.Marshal(map[string]bool{"verified": true})
		c.ownOutcome(ctx, principal, ports.HostCommandUpdate{State: ports.CommandCompleted, Result: raw}, report)
	}
}

// ownOutcome reports the final state of a personal login and logs it once with its reason. The
// log never carries the challenge, the code or any CLI output.
func (c *Credentials) ownOutcome(ctx context.Context, principal string, update ports.HostCommandUpdate, report func(ports.HostCommandUpdate)) {
	report(update)
	level := slog.LevelInfo
	if update.State == ports.CommandFailed || update.State == ports.CommandOutcomeUnknown {
		level = slog.LevelWarn
	}
	c.log.Log(ctx, level, "login outcome", slog.String("principal", principal), slog.String("state", update.State), slog.String("reason", update.Reason))
}

// busy reports whether a turn of the principal runs on this host; without a guard none does.
func (c *Credentials) busy(principal string) bool {
	return c.turnsRunning != nil && c.turnsRunning(principal)
}

// turnStartCount is the number of turns the principal has started on this host; without a count there are none.
func (c *Credentials) turnStartCount(principal string) uint64 {
	if c.turnStarts == nil {
		return 0
	}
	return c.turnStarts(principal)
}

// liveCount is the number of the principal's live work sessions; without a count there are none.
func (c *Credentials) liveCount(principal string) int {
	if c.liveSessions == nil {
		return 0
	}
	return c.liveSessions(principal)
}

// refusedProtocol reports whether err names an App Server protocol this worker does not speak.
func refusedProtocol(err error) bool {
	var refused protocolRefused
	return errors.As(err, &refused) && refused.ProtocolUnsupported()
}
