package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"strconv"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// Interactive sessions of the computer on its provider logins (IMPL-087 sessions v1, D-192 item 13). A new pane chooses its login once,
// when it starts, and keeps it until it stops: an input is never moved to another pane or typed twice. A login the provider refuses inside
// the session is marked, the input ends with the cause, the pane stops when it is safe, and the next message of the conversation opens a
// new session on the next ready login. A native session resumes only on the login it ran on, while that login may still run.

const (
	// profileGrace is how long after the first input the journal of a session on a command login may take to appear in the folder the probe
	// of the login named. Past it the folder is not proven, and the pane stops (Sol r4 M1).
	profileGrace = 30 * time.Second
	// refusalMemory is how long a refusal of a key's login or start answers the messages still queued for that key.
	refusalMemory = 10 * time.Minute
	// refusedNativeMemory is how long a native session whose login was refused is never resumed by this process, whatever the Orchestrator
	// recorded (Sol r4 R6).
	refusedNativeMemory = 24 * time.Hour
	// trialOwnerPrefix starts the owner of the trial a pane holds ([providerlogins.Health.TrialOwner]).
	trialOwnerPrefix = "ws:"
	// reasonProfileUnproven refuses a start no login of which has proven folders: a login command must start claude or codex by name.
	reasonProfileUnproven = "login_profile_unproven"
	// reasonUnverified refuses a start whose CLI is not what was checked (D-181).
	reasonUnverified = "executor_unverified"
)

// UseLogins turns on the provider logins of the computer for its interactive sessions before Run: logins chooses and records, executorOf
// probes the CLI of a login, snapshot names the private copy of a command login, and profiles proves the folders of a command login.
// The trials of panes this host chose and lost before their record (a crash) are released here. A nil logins leaves every session on the
// program's CLI, as before.
func (m *WorkSessions) UseLogins(logins SessionLogins, executorOf func(providerlogins.Login) (ports.CLIExecutor, bool), snapshot func(providerlogins.Login) string, profiles ports.LoginProfileProber) {
	if logins == nil || executorOf == nil || snapshot == nil || profiles == nil {
		return
	}
	m.cfg.Logins, m.cfg.LoginExecutor, m.cfg.LoginSnapshot, m.cfg.LoginProfiles = logins, executorOf, snapshot, profiles
	m.trials.Lock()
	m.sweepLostTrials()
	m.trials.Unlock()
	// The messages typed before a restart count on their login again until they end (D-192 item 13, «works on …»).
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	m.mu.Lock()
	open := make([]*hostInput, 0, len(m.inputs))
	for _, in := range m.inputs {
		if in.Status == ws1.InputTyped || in.Status == ws1.InputAnswering {
			open = append(open, in)
		}
	}
	m.mu.Unlock()
	for _, in := range open {
		m.beginLoginTurn(in, m.key(in.Args.Key))
	}
}

// loginsOn reports whether a start of args chooses a provider login: a session of the owner's own computer with a login registry, on
// Claude or Codex, without a worker profile, while the Orchestrator of the link announced that it answers stored refusals. Before that
// announcement (an older Orchestrator, or a link not yet open) sessions start as before IMPL-087 sessions v1, without choosing a login:
// a refused pane could never stop (code review R6, round 4). The announcement holds only while its link is open (round 5).
func (m *WorkSessions) loginsOn(args ws1.StartArgs) bool {
	if !m.loginsConfigured(args) {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refusalAcks && m.out != nil
}

// loginsConfigured reports whether sessions of args may run on provider logins at all (see loginsOn), whatever the link announced.
func (m *WorkSessions) loginsConfigured(args ws1.StartArgs) bool {
	return m.cfg.OwnLogin && m.cfg.Logins != nil && args.WorkerProfile == nil && (args.Executor == executorClaude || args.Executor == executorCodex)
}

// sessionAccount is the provider login a new pane runs on, with what was proven for it before the start.
type sessionAccount struct {
	route LoginRoute
	// launch is the executable and the Claude configuration folder of a command login; zero for the default login, which runs the
	// launcher's own executable as before.
	launch ports.LaunchAccount
	// journalRoot is the folder the CLI of a command login named for its journals; empty for the default login (journalRoot).
	journalRoot string
	// version is the CLI version the probe of a command login read; command marks a command login, whose snapshot is checked again at
	// the last moment and whose journal must appear in journalRoot.
	version string
	command bool
	// resumed is true when the native session to resume was found in the journal folder of the login.
	resumed bool
}

// verify checks the snapshot of a command login once more right before its pane starts (D-181): its content is still what was added.
func (a *sessionAccount) verify() error {
	if a == nil || !a.command {
		return nil
	}
	digest, err := fileSHA256(a.launch.CLI)
	if err != nil {
		return err
	}
	if !providerlogins.SameDigest(a.route.Login.Binding.SHA256, digest) {
		return errors.New("the snapshot of the login command changed since it was added")
	}
	return nil
}

// loginProbe of a session start: whether the login can run a pane, and the version its CLI reported.
type sessionProbe struct {
	ok      bool
	version string
}

// startChoice is the choice of the login of one new pane: the probes are made once per login, and the last technical refusal of the
// circle is kept so the start names it when no login is left (Sol r4 M4).
type startChoice struct {
	m        *WorkSessions
	ctx      context.Context
	executor string
	// probes are keyed by login and generation: a login confirmed again between two choices is probed again (code review R1).
	probes   map[string]sessionProbe
	lastTech string
}

func (m *WorkSessions) newStartChoice(ctx context.Context, executor string) *startChoice {
	return &startChoice{m: m, ctx: ctx, executor: executor, probes: map[string]sessionProbe{}}
}

// runs reports whether a pane can start on the login. The default login runs the program's CLI under the checks the launcher already
// makes. A command login runs its snapshot only when the snapshot still has the digest it was added with — compared in one form, before
// any probe runs it (Sol r4 B1) — and its probe answers, is not blocked and reports that same digest. Other kinds of login cannot run.
func (c *startChoice) runs(l providerlogins.Login) bool {
	return c.probe(l).ok
}

func (c *startChoice) probe(l providerlogins.Login) sessionProbe {
	id := l.ID + ":" + strconv.FormatInt(l.Generation, 10)
	if p, ok := c.probes[id]; ok {
		return p
	}
	p := c.m.probeSessionLogin(c.ctx, l)
	if !p.ok {
		c.lastTech = reasonUnverified
	}
	c.probes[id] = p
	return p
}

// probeSessionLogin probes the CLI of a login for a pane (see startChoice.runs).
func (m *WorkSessions) probeSessionLogin(ctx context.Context, l providerlogins.Login) sessionProbe {
	switch l.Kind {
	case providerlogins.KindDefault:
		return sessionProbe{ok: true}
	case providerlogins.KindCommand:
	default:
		return sessionProbe{}
	}
	snapshot := m.cfg.LoginSnapshot(l)
	if snapshot == "" {
		return sessionProbe{}
	}
	digest, err := fileSHA256(snapshot)
	if err != nil || !providerlogins.SameDigest(l.Binding.SHA256, digest) {
		return sessionProbe{}
	}
	exec, ok := m.cfg.LoginExecutor(l)
	if !ok {
		return sessionProbe{}
	}
	current, err := exec.Probe(ctx)
	if err != nil || current.Blocked != "" || !providerlogins.SameDigest(l.Binding.SHA256, current.BinaryDigest) {
		return sessionProbe{}
	}
	return sessionProbe{ok: true, version: current.CLIVersion}
}

// prepare proves what a pane on route needs before its CLI starts. The default login needs nothing more. A command login gets its folders
// from its own CLI (claude auth status, or the PATH stub of Codex): not proven is reasonProfileUnproven, and a Claude CLI that says it is
// signed out is a needs_login outcome. reason is empty when the pane may start.
func (c *startChoice) prepare(route LoginRoute) (acct sessionAccount, outcome *providerlogins.Outcome, reason string) {
	l := route.Login
	p := c.probe(l)
	if !p.ok {
		return sessionAccount{}, nil, reasonUnverified
	}
	if l.Kind == providerlogins.KindDefault {
		return sessionAccount{route: route}, nil, ""
	}
	snapshot := c.m.cfg.LoginSnapshot(l)
	// The profile probe runs the snapshot of the login chosen: its content is checked against that login's own digest first, whatever an
	// earlier probe of the circle saw (code review R1).
	if digest, err := fileSHA256(snapshot); err != nil || !providerlogins.SameDigest(l.Binding.SHA256, digest) {
		c.lastTech = reasonUnverified
		return sessionAccount{}, nil, reasonUnverified
	}
	profile, err := c.m.cfg.LoginProfiles.Prove(c.ctx, c.executor, snapshot, c.m.cfg.Env)
	if err != nil {
		c.lastTech = reasonProfileUnproven
		return sessionAccount{}, nil, reasonProfileUnproven
	}
	if profile.LoggedOut {
		return sessionAccount{}, &providerlogins.Outcome{Kind: providerlogins.OutcomeNeedsLogin, Reason: "auth_status"}, orch.LoginRefusedReason(providerlogins.RefusalNeedsLogin)
	}
	acct = sessionAccount{route: route, launch: ports.LaunchAccount{CLI: snapshot}, journalRoot: profile.JournalRoot, version: p.version, command: true}
	if c.executor == executorClaude {
		// The consent of the computer session is accepted in the folder the CLI of this login named, never in the program's own (M1).
		acct.launch.ClaudeConfigDir = profile.ConfigDir
	}
	return acct, nil, ""
}

// sessionOwner is the owner of the trial a new pane of args holds: unique for each start, also for a restart in the same session.
func sessionOwner(args ws1.StartArgs) string {
	return trialOwnerPrefix + args.SessionID + ":" + newSessionID()
}

// chooseSessionLogin chooses the login of a new pane of executor whose trial owner holds; from is the login of the session it replaces.
// A login that cannot start it before its CLI runs (a changed program, unproven folders, a Claude CLI signed out) hands the start to the
// next login of the owner's order, each left at most once; its own trial is released first. When no login is left, the reason names why:
// every login at its limit gives provider_limit with the earliest reset, else the last technical refusal of the circle, else
// provider_logins_exhausted with the action the logins wait for.
func (m *WorkSessions) chooseSessionLogin(ctx context.Context, executor, owner, from string) (acct sessionAccount, reason string) {
	c := m.newStartChoice(ctx, executor)
	logins := m.cfg.Logins
	now := time.Now()
	route, ok := logins.SelectFor(executor, owner, from, c.runs, now)
	if ok && route.Limited {
		// No ready or unchecked login: the start does not run into the limit, it names it (Sol r4 M4).
		m.releaseTrial(route)
		ok = false
	}
	if !ok {
		return sessionAccount{}, m.exhausted(executor, c.lastTech)
	}
	job := "session-start:" + owner
	defer logins.EndCircle(job, executor)
	for {
		acct, outcome, reason := c.prepare(route)
		if reason == "" {
			return acct, ""
		}
		m.releaseTrial(route)
		visit := ""
		if outcome != nil {
			if err := logins.Record(route, "start:"+owner+":"+route.Login.ID, *outcome, now); err != nil {
				m.log.WarnContext(ctx, "provider login outcome of a session start is not recorded", slog.String("login", route.Login.ID), slog.Any("error", err))
			}
			visit = providerlogins.OutcomeReason(*outcome)
		}
		if !logins.Visit(job, executor, route.Login.ID, visit) {
			return sessionAccount{}, m.exhausted(executor, c.lastTech)
		}
		next, found := logins.SelectAfterFor(executor, owner, logins.Circle(job, executor), c.runs, now)
		if !found {
			return sessionAccount{}, m.exhausted(executor, c.lastTech)
		}
		route = next
	}
}

// exhausted is the reason of a start no login can take now (Sol r4 M4): the limit with the earliest reset when every enabled login waits
// for it, the last technical refusal of the circle when there was one, else the action the logins wait for.
func (m *WorkSessions) exhausted(executor, tech string) string {
	cause, reset, limited := m.cfg.Logins.Exhaustion(executor, nil, time.Now())
	switch {
	case limited:
		return (&ports.ProviderLimitError{ResetAt: reset}).Code()
	case tech != "":
		return tech
	}
	return orch.LoginsExhaustedCode(cause)
}

// resumeAccount is the login a native session of args resumes on: the login it ran on, at the same generation, while it may still run and
// passes the checks of a new pane, and only when its journal is in that login's folder. ok is false otherwise: the session starts new.
func (m *WorkSessions) resumeAccount(ctx context.Context, args ws1.StartArgs) (sessionAccount, bool) {
	if args.ResumeLoginID == "" || m.refusedNative(args.ResumeNativeID) || m.cfg.Journals == nil {
		return sessionAccount{}, false
	}
	login, ok := m.cfg.Logins.Login(args.ResumeLoginID)
	if !ok || login.Generation != args.ResumeLoginGeneration || login.Executor != args.Executor ||
		!m.cfg.Logins.Usable(login.ID, login.Generation, time.Now()) {
		return sessionAccount{}, false
	}
	c := m.newStartChoice(ctx, args.Executor)
	acct, outcome, reason := c.prepare(LoginRoute{Login: login})
	if reason != "" {
		if outcome != nil {
			if err := m.cfg.Logins.Record(LoginRoute{Login: login}, "resume:"+args.SessionID+":"+login.ID, *outcome, time.Now()); err != nil {
				m.log.WarnContext(ctx, "provider login outcome of a session resume is not recorded", slog.String("login", login.ID), slog.Any("error", err))
			}
		}
		return sessionAccount{}, false
	}
	root := acct.journalRoot
	if root == "" {
		root = m.journalRoot(args.Executor, workspace(args.Key, args.Workspace))
	}
	if _, err := m.cfg.Journals.Find(args.Executor, root, args.ResumeNativeID); err != nil {
		return sessionAccount{}, false
	}
	acct.resumed = true
	return acct, true
}

// startOnLogin starts a session of the owner's computer on a provider login: a resume on the login its native session ran on, or a new
// pane on the login chosen now. A signal never chooses a login: without the proven login of its native session it is refused.
func (m *WorkSessions) startOnLogin(ctx context.Context, principalID string, p ports.PrincipalInfo, args ws1.StartArgs) string {
	// From the choice to the record of the pane no sweep of lost trials runs (code review R4, round 4).
	m.trials.RLock()
	defer m.trials.RUnlock()
	note := ""
	if args.ResumeNativeID != "" {
		if acct, ok := m.resumeAccount(ctx, args); ok {
			return m.launchOn(ctx, principalID, p, args, "", acct)
		}
		if args.SignalOnly {
			return "signal_resume_unavailable"
		}
		args, note = freshArgs(args), ws1.NoteRestarted
	}
	acct, reason := m.chooseSessionLogin(ctx, args.Executor, sessionOwner(args), args.ResumeLoginID)
	if reason != "" {
		return reason
	}
	return m.launchOn(ctx, principalID, p, args, note, acct)
}

// launchOn launches the pane of args on acct; a start that did not become this pane releases the trial it held.
func (m *WorkSessions) launchOn(ctx context.Context, principalID string, p ports.PrincipalInfo, args ws1.StartArgs, note string, acct sessionAccount) string {
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	return m.launchOnLocked(ctx, principalID, p, args, note, acct)
}

// launchOnLocked is launchOn for a caller that holds launchMu.
func (m *WorkSessions) launchOnLocked(ctx context.Context, principalID string, p ports.PrincipalInfo, args ws1.StartArgs, note string, acct sessionAccount) string {
	reason := m.launchLocked(ctx, principalID, p, args, note, &acct)
	if k := m.key(args.Key); reason != "" || k == nil || k.TrialOwner != acct.route.Owner || acct.route.Owner == "" {
		// A refused start, or a pane of this key that was already live, holds no trial of this choice (Sol r4 M3).
		m.releaseTrial(acct.route)
	}
	return reason
}

// keyRoute is the route of the pane of k for reports and counts: the login and generation it started on, and the trial it holds.
func keyRoute(k *keyState) LoginRoute {
	return LoginRoute{Login: providerlogins.Login{ID: k.LoginID, Generation: k.LoginGeneration, Executor: k.Executor}, Owner: k.TrialOwner}
}

// releaseKeyTrial releases the trial the pane of k still holds: a pane that stops before its first input ends (Sol r4 M3).
func (m *WorkSessions) releaseKeyTrial(k *keyState) {
	if k == nil || m.cfg.Logins == nil || k.LoginID == "" || k.TrialOwner == "" {
		return
	}
	m.mu.Lock()
	route := keyRoute(k)
	m.mu.Unlock()
	m.releaseTrial(route)
}

// releaseTrial releases the trial route.Owner holds. A release the registry file did not take is kept and tried again at every tick until
// it is written or there is nothing left to release, also when the pane that held it is gone (code review R4).
func (m *WorkSessions) releaseTrial(route LoginRoute) {
	if m.cfg.Logins == nil || route.Owner == "" || route.Login.ID == "" {
		return
	}
	id := route.Owner + "/" + route.Login.ID
	if _, err := m.cfg.Logins.ReleaseTrial(route); err != nil {
		m.log.Warn("provider login trial is not released yet; it is tried again", slog.String("login", route.Login.ID), slog.Any("error", err))
		m.mu.Lock()
		m.releases[id] = route
		m.mu.Unlock()
		return
	}
	m.mu.Lock()
	delete(m.releases, id)
	m.mu.Unlock()
}

// sweepLostTrials releases the trials of panes this host lost (a crash between the choice and its record), keeping those of the panes it
// remembers now. A sweep the registry file did not take is tried again at every tick with the list of that moment (code review R4). The
// caller holds trials for writing: no start is between its choice and its record, so every trial not kept is lost (round 4).
func (m *WorkSessions) sweepLostTrials() {
	keep := map[string]bool{}
	m.mu.Lock()
	for _, k := range m.keys {
		if k.TrialOwner != "" {
			keep[k.TrialOwner] = true
		}
	}
	m.mu.Unlock()
	err := m.cfg.Logins.ReleaseTrialsExcept(trialOwnerPrefix, keep)
	if err != nil {
		m.log.Warn("provider login trials of lost sessions are not released yet; it is tried again", slog.Any("error", err))
	}
	m.mu.Lock()
	m.sweepPending = err != nil
	m.mu.Unlock()
}

// retryReleases tries again the trial releases and the sweep of lost trials the registry file did not take.
func (m *WorkSessions) retryReleases() {
	m.mu.Lock()
	sweep := m.sweepPending
	m.mu.Unlock()
	// A start between its choice and its record holds trials: the sweep waits for the next tick rather than release that trial.
	if sweep && m.trials.TryLock() {
		m.sweepLostTrials()
		m.trials.Unlock()
	}
	m.mu.Lock()
	routes := make([]LoginRoute, 0, len(m.releases))
	for _, route := range m.releases {
		routes = append(routes, route)
	}
	m.mu.Unlock()
	for _, route := range routes {
		m.releaseTrial(route)
	}
}

// loginTurn is a message typed into a pane on a provider login: counted on the login until it ends (D-192 item 13, «works on …»).
type loginTurn struct {
	route LoginRoute
	end   func()
}

// beginLoginTurn counts the message on the login of its pane until settleLoginTurn; a pane without a login counts nothing.
func (m *WorkSessions) beginLoginTurn(in *hostInput, k *keyState) {
	if m.cfg.Logins == nil || k == nil || k.LoginID == "" {
		return
	}
	m.mu.Lock()
	_, counted := m.loginTurns[in.CommandID]
	m.mu.Unlock()
	if counted {
		return
	}
	route := keyRoute(k)
	end := m.cfg.Logins.Begin(route)
	m.mu.Lock()
	m.loginTurns[in.CommandID] = loginTurn{route: route, end: end}
	m.mu.Unlock()
}

// settleLoginTurn ends the count of a message that has its result and records its outcome on the login once: an answer is a success, a
// refusal was recorded with its kind when it was read, and any other end changes no health and releases only the pane's own trial.
func (m *WorkSessions) settleLoginTurn(in *hostInput) {
	if !terminalInput(in.Status) {
		return
	}
	m.mu.Lock()
	lt, counted := m.loginTurns[in.CommandID]
	delete(m.loginTurns, in.CommandID)
	m.mu.Unlock()
	if !counted {
		return
	}
	lt.end()
	outcome := providerlogins.Outcome{Kind: providerlogins.OutcomeUnknown}
	if in.Status == ws1.InputAnswered {
		outcome = providerlogins.Outcome{Kind: providerlogins.OutcomeSuccess}
	}
	if err := m.cfg.Logins.Record(lt.route, inputAttempt(in.CommandID), outcome, time.Now()); err != nil {
		m.log.Warn("provider login outcome of a session message is not recorded", slog.String("login", lt.route.Login.ID), slog.Any("error", err))
	}
}

// endKeyTurns ends the counts of the messages of a pane that stopped.
func (m *WorkSessions) endKeyTurns(key string) {
	m.mu.Lock()
	var ends []func()
	for id, lt := range m.loginTurns {
		if in := m.inputs[id]; in == nil || in.Args.Key == key {
			ends = append(ends, lt.end)
			delete(m.loginTurns, id)
		}
	}
	m.mu.Unlock()
	for _, end := range ends {
		end()
	}
}

// inputAttempt is the attempt ID of a message typed into a session, applied once on its login.
func inputAttempt(commandID string) string { return "ws-input:" + commandID }

// pendingOutcome is a refusal whose record in the registry file failed: it is written again before the pane stops (Sol r4 R6).
type pendingOutcome struct {
	AttemptID string                 `json:"attemptId"`
	Outcome   providerlogins.Outcome `json:"outcome"`
}

// refusalOutcome is the outcome of the login a refusal of kind records; a limit without a reset the journal names keeps the login limited
// for unknownLimitRetry.
func refusalOutcome(kind string, now time.Time) providerlogins.Outcome {
	switch kind {
	case providerlogins.RefusalNeedsLogin:
		return providerlogins.Outcome{Kind: providerlogins.OutcomeNeedsLogin, Reason: "session"}
	case providerlogins.RefusalNeedsBilling:
		return providerlogins.Outcome{Kind: providerlogins.OutcomeNeedsBilling, Reason: "session"}
	}
	return limitedOutcome(time.Time{}, now, "session")
}

// refusalReason is the reason of a message and a session the provider refused: login_refused with the cause, or provider_limit with the
// time the login can run again (ValidCause takes no limit, Sol r4 M4).
func refusalReason(o providerlogins.Outcome) string {
	switch o.Kind {
	case providerlogins.OutcomeNeedsLogin:
		return orch.LoginRefusedReason(providerlogins.RefusalNeedsLogin)
	case providerlogins.OutcomeNeedsBilling:
		return orch.LoginRefusedReason(providerlogins.RefusalNeedsBilling)
	}
	return (&ports.ProviderLimitError{ResetAt: o.Until}).Code()
}

// refuse marks the pane of k as ended by a refusal of its login: the messages of the key are no longer typed, the reason goes to the
// Orchestrator with the next report, and the pane stops when it is safe (stopRefusedPanes). The outcome is recorded on the login now; a
// record that fails is kept and written again before the pane stops, never dropped in silence (Sol r4 R6).
func (m *WorkSessions) refuse(k *keyState, reason string, pending *pendingOutcome) {
	m.mu.Lock()
	if k.Refused == "" {
		k.Refused, k.RefusedReported = reason, false
	}
	if pending != nil {
		k.PendingOutcome = pending
	}
	m.refusals[k.Key] = refusalNote{reason: k.Refused, at: time.Now()}
	m.mu.Unlock()
	m.saveKey(k)
	m.flushRefusalOutcome(k)
}

// flushRefusalOutcome writes the refusal outcome of the pane of k that is still pending.
func (m *WorkSessions) flushRefusalOutcome(k *keyState) {
	m.mu.Lock()
	pending := k.PendingOutcome
	m.mu.Unlock()
	if pending == nil || m.cfg.Logins == nil {
		return
	}
	if err := m.cfg.Logins.Record(keyRoute(k), pending.AttemptID, pending.Outcome, time.Now()); err != nil {
		m.log.Warn("provider login refusal is not recorded yet; it is written again before the session stops", slog.String("login", k.LoginID), slog.Any("error", err))
		return
	}
	m.mu.Lock()
	if k.PendingOutcome == pending {
		k.PendingOutcome = nil
	}
	m.mu.Unlock()
	m.saveKey(k)
}

// refusedInput ends a message whose turn the provider refused on the login of its pane: the login gets the outcome, the message ends
// with the reason, and the pane is marked to stop. It is never typed again or moved to another pane. A pane without a login (a host without
// the registry) ends the message as an empty answer, as before.
func (m *WorkSessions) refusedInput(in *hostInput, kind string) {
	k := m.key(in.Args.Key)
	if k == nil || k.LoginID == "" || m.cfg.Logins == nil {
		m.undeliver(in, "no_answer")
		return
	}
	outcome := refusalOutcome(kind, time.Now())
	reason := refusalReason(outcome)
	m.refuse(k, reason, &pendingOutcome{AttemptID: inputAttempt(in.CommandID), Outcome: outcome})
	m.undeliver(in, reason)
}

// refusalNote is a refusal that answers the messages still queued for a key.
type refusalNote struct {
	reason string
	at     time.Time
}

// noteStartRefusal keeps the reason a start of key was refused for when it names the provider logins, so the messages queued for that
// key end with it instead of a lost session.
func (m *WorkSessions) noteStartRefusal(key, reason string) {
	if orch.StartRefusalReason(reason) == "" {
		return
	}
	m.mu.Lock()
	m.refusals[key] = refusalNote{reason: reason, at: time.Now()}
	m.mu.Unlock()
}

// refusal is the reason a key's login or start was refused recently, "" when none.
func (m *WorkSessions) refusal(key string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if k := m.keys[key]; k != nil && k.Refused != "" {
		return k.Refused
	}
	n, ok := m.refusals[key]
	if !ok {
		return ""
	}
	if time.Since(n.at) > refusalMemory {
		delete(m.refusals, key)
		return ""
	}
	return n.reason
}

// refusedNative reports whether this process stopped a pane of the native session for a refusal of its login.
func (m *WorkSessions) refusedNative(native string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.refusedNatives[native]
	if ok && time.Since(at) > refusedNativeMemory {
		delete(m.refusedNatives, native)
		return false
	}
	return ok
}

// stopRefusedPanes stops the panes a refusal of their login ended, each once it is safe: its refusal is recorded on the login and was
// reported to the Orchestrator, no message of it is typed or answered, the person has not typed into it for a while, and its journal shows
// no open turn. A pane that cannot stop yet is tried again at the next tick, with or without queued messages (Sol r4 R6).
func (m *WorkSessions) stopRefusedPanes(ctx context.Context) {
	if m.cfg.Logins == nil {
		return
	}
	m.retryReleases()
	m.watchTerminalRefusals()
	m.mu.Lock()
	var refused []*keyState
	for _, k := range m.keys {
		if k.Refused != "" {
			refused = append(refused, k)
		}
	}
	m.mu.Unlock()
	for _, k := range refused {
		if ctx.Err() != nil {
			return
		}
		m.flushRefusalOutcome(k)
		m.stopRefusedPane(ctx, k)
	}
}

// stopRefusedPane stops one refused pane when it is safe (see stopRefusedPanes).
func (m *WorkSessions) stopRefusedPane(ctx context.Context, k *keyState) {
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	m.mu.Lock()
	reported, pending := k.RefusedReported, k.PendingOutcome != nil
	busy := time.Since(m.keyed[k.Key]) < m.cfg.TypingIdle
	for _, in := range m.inputs {
		if in.Args.Key == k.Key && (in.Status == ws1.InputTyped || in.Status == ws1.InputAnswering) {
			busy = true
		}
	}
	m.mu.Unlock()
	if !reported || pending || busy {
		return
	}
	readiness, err := m.cfg.Runtime.Readiness(ctx, k.Key)
	if err != nil {
		return
	}
	if path := m.journalPath(k.Key); path != "" && m.turnRunning(k.Key, path, readiness) {
		return
	}
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	if m.key(k.Key) != k {
		return
	}
	m.mu.Lock()
	native := k.NativeID
	m.mu.Unlock()
	if err := m.stopLocked(ctx, k.Key, k.Workspace); err != nil {
		m.log.WarnContext(ctx, "session on a refused provider login not stopped", slog.String("login", k.LoginID), slog.Any("error", err))
		return
	}
	m.mu.Lock()
	m.refusals[k.Key] = refusalNote{reason: k.Refused, at: time.Now()}
	if native != "" {
		m.refusedNatives[native] = time.Now()
	}
	m.mu.Unlock()
}

// watchTerminalRefusals reads the journals of the panes on a provider login for a turn the person typed in the terminal that the provider
// refused: the login is marked as for a message (attempt term:<native>:<turn>) and the pane stops by the same rules. Only a native session
// that is the pane's own is read (NativeOwned): a Codex rollout found by its folder and time alone never marks a login (code review R3). A
// resumed session is read from the end its journal had when it was first watched, so a refusal recorded before the resume counts nothing.
func (m *WorkSessions) watchTerminalRefusals() {
	type watched struct {
		k             *keyState
		key, executor string
		native        string
		resumed       bool
	}
	m.mu.Lock()
	var keys []watched
	for _, k := range m.keys {
		if k.LoginID != "" && k.Refused == "" && k.NativeOwned && k.NativeID != "" {
			keys = append(keys, watched{k: k, key: k.Key, executor: k.Executor, native: k.NativeID, resumed: k.Resumed})
		}
	}
	m.mu.Unlock()
	for _, w := range keys {
		path := m.journalPath(w.key)
		if path == "" || m.cfg.Journals == nil {
			continue
		}
		m.mu.Lock()
		j := m.watch[w.key]
		m.mu.Unlock()
		if j == nil || j.path != path {
			var offset int64
			if w.resumed {
				if info, err := os.Stat(path); err == nil {
					offset = info.Size()
				}
			}
			tracker, err := m.cfg.Journals.Track(w.executor, path, offset)
			if err != nil {
				continue
			}
			j = &idleJournal{path: path, tracker: tracker, changed: time.Now()}
			m.mu.Lock()
			m.watch[w.key] = j
			m.mu.Unlock()
		}
		for {
			changed, err := j.tracker.Read()
			if err != nil || !changed {
				break
			}
		}
		for _, turn := range j.tracker.Turns() {
			if !turn.Done || turn.Failure == "" || m.inputTurn(w.key, turn) {
				continue
			}
			outcome := refusalOutcome(string(turn.Failure), time.Now())
			m.refuse(w.k, refusalReason(outcome), &pendingOutcome{AttemptID: "term:" + w.native + ":" + turn.ID, Outcome: outcome})
			break
		}
	}
}

// inputTurn reports whether a turn of the journal of key belongs to a message from the conversation, whose own follow reads its refusal: a
// message of the key that names the turn, or one typed and not yet matched to a turn.
func (m *WorkSessions) inputTurn(key string, turn ports.SessionTurn) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, in := range m.inputs {
		if in.Args.Key != key {
			continue
		}
		if in.TurnID == turn.ID || (in.TurnID == "" && in.Status == ws1.InputTyped) || sameMessage(turn.User, in.Args.Text) {
			return true
		}
	}
	return false
}

// profileUnproven ends a message on a pane on a provider login whose journal did not appear within profileGrace after it was typed. On a
// command login the folder its CLI named is not proven for this start (Sol r4 M1): a journal found in the program's own folder instead is a
// profile_mismatch, none at all a journal_missing — neither is called a changed program — and the login waits for the owner's
// confirmation. On the default login there is nothing to confirm: the message ends with default_journal_missing and the login keeps its
// state (code review R2). Either way the pane stops.
func (m *WorkSessions) profileUnproven(in *hostInput) bool {
	k := m.key(in.Args.Key)
	if k == nil || m.cfg.Logins == nil || time.Since(in.Typed) < profileGrace {
		return false
	}
	m.mu.Lock()
	login, generation, command, refused := k.LoginID, k.LoginGeneration, k.CommandLogin, k.Refused
	executor, ws, root, native, dir, started := k.Executor, k.Workspace, k.JournalRoot, k.NativeID, k.Dir, k.Started
	m.mu.Unlock()
	if login == "" || refused != "" {
		return false
	}
	if !command {
		reason := orch.LoginRefusedReason(providerlogins.RefusalDefaultJournalMissing)
		m.refuse(k, reason, nil)
		m.undeliver(in, reason)
		return true
	}
	cause := providerlogins.RefusalJournalMissing
	if m.cfg.Journals != nil {
		other := m.journalRoot(executor, ws)
		switch {
		case other == "" || other == root:
		case native != "":
			if _, err := m.cfg.Journals.Find(executor, other, native); err == nil {
				cause = providerlogins.RefusalProfileMismatch
			}
		default:
			if found, _ := m.cfg.Journals.Discover(executor, other, dir, time.UnixMilli(started), nil); found != "" {
				cause = providerlogins.RefusalProfileMismatch
			}
		}
	}
	if l, ok := m.cfg.Logins.Login(login); ok && l.Generation == generation {
		if err := m.cfg.Logins.MarkBindingChanged(l, cause); err != nil {
			m.log.Warn("provider login is not marked for confirmation", slog.String("login", login), slog.Any("error", err))
		}
	}
	reason := orch.LoginRefusedReason(cause)
	m.refuse(k, reason, nil)
	m.undeliver(in, reason)
	return true
}

// fileSHA256 is the SHA-256 of the content of the file at path, in the form a probe reports (sha256:<hex>).
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // the private snapshot of a login the owner added
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
