package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// PrincipalHome selects one principal's official login flow. The candidate
// home it writes into is opened by [Credentials]; the flow never sees the
// active login folder.
type PrincipalHome struct {
	// Flow runs the official CLI login of this principal's provider.
	Flow ports.LoginFlow
	// OwnLogin marks the flow that runs the owner's own CLI login on a personal computer, in the
	// owner's home (IMPL-059 B10b). Only Codex has one; the other principals of a personal
	// computer refuse login.
	OwnLogin bool
}

// Credentials is the host-side credential manager (SM-A11/A12, D-92 item 9):
// the version of each principal's active login, the candidate logins with their
// sessions, and the atomic activation of a candidate into the principal's login
// folder. It never returns credential material.
type Credentials struct {
	homes map[string]PrincipalHome
	// store reports the owner's own login on a personal computer, where the CLI keeps that login
	// in the owner's home; nil on a shared host.
	store ports.CredentialStore
	// folders is the login folder store of a shared host; nil on a personal computer.
	folders CredentialFolders
	// proveStop asks the launcher for the completion proof of one unit again; nil where
	// there is no launcher, so a hold there is lifted only by an operator.
	proveStop func(turn string) error
	// binding is the launcher's side of the Codex login bind; nil where there is no launcher.
	binding LoginBinding
	// claude seeds and keeps current the session copies of the host-held Claude login; nil where
	// the host has no Claude refresher.
	claude *ClaudeCopies
	// activated is told of every login that became the active one, after the activation is
	// reported, with its version; nil tells nothing (IMPL-059 B12: the principal check follows a new
	// login).
	activated func(principalID, version string)
	// turnsRunning reports whether a turn of the principal runs on this host; nil reports none
	// (IMPL-059 B10b H1). liveSessions counts the principal's live work sessions; nil counts none.
	turnsRunning func(principalID string) bool
	// turnStarts counts the turns a principal has started on this host; nil counts none (IMPL-059 B10b).
	turnStarts   func(principalID string) uint64
	liveSessions func(principalID string) int
	// verifyPause is the pause of the substitution check; zero uses the default.
	verifyPause time.Duration
	log         *slog.Logger
	mu          sync.Mutex
	sessions    map[string]*loginSession // by command id
}

// ErrRecoveryHold is returned while a principal's folder is under a recovery hold: a CLI
// that used it has not been proven stopped, so nothing may start in it or change its login.
var ErrRecoveryHold = errors.New("login folder under recovery hold")

// unprovableUnit is the hold obligation of an unproven stop that names no launcher unit; it
// is the word the login store keeps (loginfolder.UnprovableUnit) and can never be proven.
const unprovableUnit = "unprovable"

// heldByStore reports whether err is the login store's refusal of a held folder, recognised
// by its method so that this package needs no import of the adapter.
func heldByStore(err error) bool {
	held, ok := errors.AsType[interface {
		error
		Held() bool
	}](err)
	return ok && held.Held()
}

type loginSession struct {
	principal string
	actor     string
	input     chan string
	cancel    context.CancelFunc
}

var (
	_ ports.CredentialStore = (*Credentials)(nil)
	_ ports.CommandHandler  = (*Credentials)(nil)
	_ LoginHomes            = (*Credentials)(nil)
	_ RecoveryGate          = (*Credentials)(nil)
	_ RecoveryHolder        = (*Credentials)(nil)
)

// NewCredentials builds the official login manager. A shared host passes its
// login folders and no store; a personal computer passes its owner's login store
// and no folders. On a personal computer the owner's own Codex login runs in the
// owner's home (see ownLogin); a platform login there is refused and activation is
// never possible.
func NewCredentials(homes map[string]PrincipalHome, store ports.CredentialStore, folders CredentialFolders, log *slog.Logger) *Credentials {
	return &Credentials{homes: homes, store: store, folders: folders, log: log, sessions: map[string]*loginSession{}}
}

// WithRecovery gives c the launcher's proof call, so that a recovery hold is retried and
// lifted on proof. It returns c.
func (c *Credentials) WithRecovery(proveStop func(turn string) error) *Credentials {
	c.proveStop = proveStop
	return c
}

// WithActivation gives c a callback that is told of each principal whose login was activated, and
// of the version of that login, once the activation is complete. It returns c.
func (c *Credentials) WithActivation(activated func(principalID, version string)) *Credentials {
	c.activated = activated
	return c
}

// Unproven implements [RecoveryHolder]. The hold is written under a context that the
// caller's cancel cannot cut short: the fact must outlive the failed request. A stop that
// names no unit holds with [unprovableUnit]. If the write fails the store still blocks
// the principal in memory (and retries the write), so the failure is logged, not lost.
func (c *Credentials) Unproven(ctx context.Context, principalID string, err error) {
	if c.folders == nil || !errors.Is(err, ports.ErrCredentialRecovery) {
		return
	}
	if _, ok := c.homes[principalID]; !ok {
		return
	}
	if herr := c.folders.Hold(context.WithoutCancel(ctx), principalID, ports.UnprovenTurns(err)); herr != nil {
		c.log.ErrorContext(ctx, "recovery hold not written: the folder stays held in memory", slog.String("principal", principalID), slog.String("reason", "hold_write_failed"))
		return
	}
	c.log.WarnContext(ctx, "login folder held: a stop is not proven", slog.String("principal", principalID), slog.String("reason", "stop_unproven"))
}

// gateRounds bounds how often Gate re-reads a hold that gains obligations while it proves.
const gateRounds = 4

// Gate implements [RecoveryGate]. A held principal gets the launcher's proof asked for
// again for every unit it owes; only the proven units are cleared, so an obligation added
// while the proof ran stays and is proven in the next round. A hold with an unprovable
// obligation, a missing proof call or an unreadable hold keeps the principal held.
func (c *Credentials) Gate(ctx context.Context, principalID string) error {
	if c.folders == nil {
		return nil
	}
	cleared := false
	for range gateRounds {
		turns, held, err := c.folders.Held(ctx, principalID)
		if err != nil {
			return errors.Join(ErrRecoveryHold, err)
		}
		if !held {
			if cleared {
				c.log.InfoContext(ctx, "login folder released: every stop is proven", slog.String("principal", principalID))
			}
			return nil
		}
		if len(turns) == 0 || c.proveStop == nil {
			return ErrRecoveryHold
		}
		var proven []string
		for _, turn := range turns {
			if turn == unprovableUnit || c.proveStop(turn) != nil {
				continue
			}
			proven = append(proven, turn)
		}
		if len(proven) == 0 {
			return ErrRecoveryHold
		}
		if err := c.folders.ClearHold(context.WithoutCancel(ctx), principalID, proven); err != nil {
			return errors.Join(ErrRecoveryHold, err)
		}
		cleared = true
	}
	return ErrRecoveryHold
}

// Version reports the active login version of a principal; "" means no login.
// The CredentialStore port carries no context, so the metadata read runs unbounded.
func (c *Credentials) Version(ctx context.Context, principalID string) (string, error) {
	if _, ok := c.homes[principalID]; !ok {
		return "", errors.New("credential principal unknown")
	}
	switch {
	case c.folders != nil:
		return c.folders.Version(ctx, principalID)
	case c.store != nil:
		return c.store.Version(ctx, principalID)
	}
	return "", errors.New("credential store unavailable")
}

// Home implements [LoginHomes]: the login folder of a shared host's principal, or
// "" on a personal computer, where the CLI keeps the owner's own login.
func (c *Credentials) Home(ctx context.Context, principalID string) (string, error) {
	if _, ok := c.homes[principalID]; !ok {
		return "", errors.New("credential principal unknown")
	}
	if c.folders == nil {
		return "", nil
	}
	return c.folders.Home(ctx, principalID)
}

// Share holds the login folder of a principal for a read that runs its CLI there
// (a quota probe): an activation of the principal waits until release is called.
// A personal computer has no folder to hold.
func (c *Credentials) Share(ctx context.Context, principalID string) (release func(), err error) {
	if c.folders == nil {
		return func() {}, nil
	}
	return c.folders.Share(ctx, principalID)
}

// Handle implements [ports.CommandHandler].
func (c *Credentials) Handle(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	switch cmd.Kind {
	case ports.CommandLoginStart:
		c.login(ctx, cmd, report)
	case ports.CommandLoginInput:
		c.input(cmd, report)
	case ports.CommandLoginCancel:
		c.cancel(cmd, report)
	case ports.CommandCredentialActivate:
		c.activate(ctx, cmd, report)
	default:
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "unsupported_command"})
	}
}

type loginArgs struct {
	SessionID string `json:"sessionId"`
	Code      string `json:"code"`
	Version   string `json:"version"`
}

// login runs the official CLI login in a fresh candidate home. Nothing of the
// active login folder is touched: a candidate becomes active only through the
// activation command, after the Orchestrator drained the principal.
func (c *Credentials) login(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	home, ok := c.homes[cmd.PrincipalID]
	if !ok || home.Flow == nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "principal_unknown"})
		return
	}
	c.mu.Lock()
	for _, s := range c.sessions {
		if s.principal == cmd.PrincipalID {
			c.mu.Unlock()
			report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "login_in_progress"})
			return
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	session := &loginSession{principal: cmd.PrincipalID, actor: cmd.RequestedBy, input: make(chan string, 4), cancel: cancel}
	c.sessions[cmd.ID] = session
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		delete(c.sessions, cmd.ID)
		c.mu.Unlock()
	}()
	if c.folders == nil {
		// A personal computer: the owner's own CLI login in the owner's home, with no candidate,
		// no gate and no folder (IMPL-059 B10b). The platform never stores that login.
		c.ownLogin(ctx, runCtx, cmd, home, session, report)
		return
	}
	if err := c.Gate(ctx, cmd.PrincipalID); err != nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "credential_recovery_hold"})
		return
	}
	candidateHome, candidateVersion, err := c.folders.NewCandidate(ctx, cmd.PrincipalID)
	if err != nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "candidate_unavailable"})
		return
	}
	report(ports.HostCommandUpdate{State: ports.CommandRunning})
	result, err := home.Flow.Login(runCtx, candidateHome, func(ch ports.LoginChallenge) {
		raw, _ := json.Marshal(ch)
		report(ports.HostCommandUpdate{State: ports.CommandAwaitingUser, Challenge: raw})
	}, session.input)
	// The provider adapters join ErrCredentialRecovery after checked Kill/
	// Finalize, including cancelled logins. Unknown has priority over expiry.
	if errors.Is(err, ports.ErrCredentialRecovery) {
		// The login CLI may still run in the candidate home inside the principal's folder:
		// nothing may start there or change the login until its stop is proven.
		c.Unproven(ctx, cmd.PrincipalID, err)
		report(ports.HostCommandUpdate{State: ports.CommandOutcomeUnknown, Reason: "runtime_cleanup_failed"})
		return
	}
	if err != nil || !result.Verified || runCtx.Err() != nil {
		// Cleanup runs after a cancel too: it must not be cut short by the login's context.
		// A candidate that cannot be discarded never blocks the principal: it is logged, and the
		// outcome of this login stays what the login itself reported.
		if err := c.folders.Discard(context.WithoutCancel(ctx), cmd.PrincipalID, candidateVersion); err != nil {
			c.log.WarnContext(ctx, "login candidate not discarded", slog.String("principal", cmd.PrincipalID), slog.String("reason", "candidate_cleanup_failed"))
		}
	}
	switch {
	case errors.Is(runCtx.Err(), context.Canceled) && ctx.Err() == nil:
		report(ports.HostCommandUpdate{State: ports.CommandCancelled, Reason: "cancelled"})
		return
	case runCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		report(ports.HostCommandUpdate{State: ports.CommandExpired, Reason: "expired"})
		return
	case err != nil:
		c.log.WarnContext(ctx, "login failed", loginFailureAttrs(cmd.PrincipalID, err)...)
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "provider_login_failed"})
		return
	}
	if !result.Verified {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "login_not_verified"})
		return
	}
	result.CandidateVersion = candidateVersion
	raw, _ := json.Marshal(result)
	report(ports.HostCommandUpdate{State: ports.CommandReadyToActivate, Result: raw})
}

// loginFailureAttrs names the failure class for operators. A provider adapter
// that exposes LoginFailure supplies a class, an exit status and a hint from
// its closed set; no CLI output and nothing else from err is logged, so the
// message of an unclassified error never reaches the log.
func loginFailureAttrs(principal string, err error) []any {
	class, code, hint := "unclassified", 0, ""
	var failure interface {
		LoginFailure() (class string, exitCode int, hint string)
	}
	if errors.As(err, &failure) {
		class, code, hint = failure.LoginFailure()
	}
	attrs := []any{slog.String("principal", principal), slog.String("reason", "provider_login_failed"), slog.String("class", class)}
	if code != 0 {
		attrs = append(attrs, slog.Int("exit_code", code))
	}
	if hint != "" {
		attrs = append(attrs, slog.String("hint", hint))
	}
	return attrs
}

func (c *Credentials) input(cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	var args loginArgs
	if json.Unmarshal(cmd.Args, &args) != nil || args.SessionID == "" || args.Code == "" || len(args.Code) > 4096 {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "invalid_input"})
		return
	}
	c.mu.Lock()
	session, ok := c.sessions[args.SessionID]
	c.mu.Unlock()
	if !ok || session.principal != cmd.PrincipalID || session.actor != cmd.RequestedBy {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "session_not_running"})
		return
	}
	select {
	case session.input <- args.Code:
		report(ports.HostCommandUpdate{State: ports.CommandCompleted})
	default:
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "input_not_accepted"})
	}
}

func (c *Credentials) cancel(cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	var args loginArgs
	_ = json.Unmarshal(cmd.Args, &args)
	c.mu.Lock()
	session, ok := c.sessions[args.SessionID]
	c.mu.Unlock()
	if ok && session.principal == cmd.PrincipalID && session.actor == cmd.RequestedBy {
		session.cancel()
	}
	report(ports.HostCommandUpdate{State: ports.CommandCompleted})
}

// activate promotes the exact candidate into the login folder. It relies on the
// authenticated orchestrator command's completed drain: no turn or session of
// the principal runs while the auth files are replaced.
func (c *Credentials) activate(ctx context.Context, cmd ports.HostCommand, report func(ports.HostCommandUpdate)) {
	if _, ok := c.homes[cmd.PrincipalID]; !ok {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "principal_unknown"})
		return
	}
	var args loginArgs
	if json.Unmarshal(cmd.Args, &args) != nil || args.Version == "" {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "candidate_version_required"})
		return
	}
	if c.folders == nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "candidate_unavailable"})
		return
	}
	if err := c.Gate(ctx, cmd.PrincipalID); err != nil {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "credential_recovery_hold"})
		return
	}
	report(ports.HostCommandUpdate{State: ports.CommandActivating})
	if c.claude != nil {
		// While the login file is replaced no copy is written: a folder that runs on the old login
		// must not receive the new one in the gap before Retire marks it.
		defer c.claude.Freeze(cmd.PrincipalID)()
	}
	found, err := c.folders.Activate(ctx, cmd.PrincipalID, args.Version)
	if heldByStore(err) {
		// Held between the gate and the exclusive lock (a probe recorded an unproven stop): nothing changed.
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "credential_recovery_hold"})
		return
	}
	if err == nil && !found {
		report(ports.HostCommandUpdate{State: ports.CommandFailed, Reason: "candidate_version_mismatch"})
		return
	}
	if err != nil {
		// The cause stays in the host log only (a launcher refusal or a file error names no secret); the command
		// reports the fixed reason.
		c.log.ErrorContext(ctx, "login activation not committed", slog.String("principal", cmd.PrincipalID), slog.String("version", args.Version), slog.String("reason", "activation_not_committed"), slog.String("error", err.Error()))
		report(ports.HostCommandUpdate{State: ports.CommandOutcomeUnknown, Reason: "activation_not_committed"})
		return
	}
	if c.claude != nil {
		// A new Claude login replaces the old one for good: the old one is refreshed no more, so the
		// copies of the sessions that still run on it are left as they are and those sessions are
		// marked "restart". A principal that has no live Claude folder marks nothing.
		c.claude.Retire(ctx, cmd.PrincipalID)
	}
	raw, _ := json.Marshal(map[string]any{"version": args.Version, "activatedAt": time.Now().UTC()})
	report(ports.HostCommandUpdate{State: ports.CommandCompleted, Result: raw})
	if c.activated != nil {
		c.activated(cmd.PrincipalID, args.Version)
	}
}
