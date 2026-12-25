package hostworker

import (
	"context"
	"slices"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// restoreComputerInput repairs a restored owner-computer pane only before typing an authorized input.
// inputMu orders it with queued input, manual writes and terminal attachment.
func (m *WorkSessions) restoreComputerInput(ctx context.Context, in *hostInput, state *keyState, pending map[string]time.Time, open []*hostInput) {
	a := in.Args
	r := a.ComputerResume
	const unavailable = "session_tools_unavailable"
	if r == nil || in.ResumeAttempted || in.Invalidated || !m.cfg.OwnLogin || m.cfg.WorkTools == nil || m.cfg.ToolLink == nil ||
		a.ActorRole != "admin" && a.ActorRole != "user" || a.CredentialGeneration < 1 || !currentWorkToolScope(in) ||
		state == nil || !state.ProductTools || state.Profile != nil || state.Key != a.Key || state.Executor != a.Executor ||
		state.Workspace != workspace(a.Key, a.Workspace) || state.Dir != m.cfg.ComputerHome || !orch.ValidNativeID(r.NativeID) ||
		state.NativeID != r.NativeID || r.Model == "" {
		m.undeliver(in, unavailable)
		return
	}
	if _, waiting := pending[a.Key]; waiting || slices.ContainsFunc(open, func(other *hostInput) bool {
		return other != in && other.Args.Key == a.Key && (other.Status == ws1.InputTyped || other.Status == ws1.InputAnswering ||
			other.Status == ws1.InputQueued && other.Created.Before(in.Created))
	}) {
		return
	}
	runtime, ok := m.cfg.Runtime.(interface {
		BarePrompt(context.Context, string, string) (bool, error)
	})
	p, principal := m.principal(r.PrincipalID)
	if !ok || !principal || !slices.Contains(p.Executors, a.Executor) {
		m.undeliver(in, unavailable)
		return
	}

	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	if m.key(a.Key) != state || m.workToolsReady(in) {
		return
	}
	m.mu.Lock()
	_, launchedHere := m.starts[a.Key]
	manual := time.Since(m.keyed[a.Key]) < m.cfg.TypingIdle
	for _, attach := range m.attaches {
		manual = manual || attach.key == a.Key
	}
	m.mu.Unlock()
	if launchedHere {
		m.undeliver(in, unavailable)
		return
	}
	if manual {
		return
	}
	stillPending, err := m.cfg.Runtime.Pending(ctx)
	if _, waiting := stillPending[a.Key]; err != nil || waiting {
		return
	}
	ready, err := m.cfg.Runtime.Readiness(ctx, a.Key)
	if err != nil || ready != ports.InputReady {
		return
	}
	path, known := m.journalState(a.Key)
	if !known || path == "" || m.turnRunning(a.Key, path, ready) || m.opening(a.Key, path) {
		return
	}
	bare, err := runtime.BarePrompt(ctx, a.Key, a.Executor)
	if err != nil || !bare || !currentWorkToolScope(in) {
		return
	}

	// On provider logins the pane resumes on the login it runs on, while that login may still run and passes the checks of a new pane;
	// it never changes login here (IMPL-087 sessions v1). A pane that started on a login keeps to it also on a link whose Orchestrator
	// has not announced the answer to stored refusals; one without a login resumes as before while no login is chosen (round 4).
	var acct *sessionAccount
	if m.loginsConfigured(ws1.StartArgs{Executor: a.Executor}) && (state.LoginID != "" || m.loginsOn(ws1.StartArgs{Executor: a.Executor})) {
		if state.LoginID == "" || state.Refused != "" || !state.BindingProven || !m.cfg.Logins.Usable(state.LoginID, state.LoginGeneration, time.Now()) {
			m.undeliver(in, unavailable)
			return
		}
		login, ok := m.cfg.Logins.Login(state.LoginID)
		if !ok || login.Generation != state.LoginGeneration {
			m.undeliver(in, unavailable)
			return
		}
		prepared, _, reason := m.newStartChoice(ctx, a.Executor).prepare(LoginRoute{Login: login})
		if reason != "" {
			m.undeliver(in, unavailable)
			return
		}
		prepared.resumed = true
		acct = &prepared
	}
	m.mu.Lock()
	in.ResumeAttempted = true
	m.mu.Unlock()
	if !m.saveInput(in) {
		m.undeliver(in, unavailable)
		return
	}
	defer m.beginKey(a.Key)()
	if err := m.stopLocked(ctx, a.Key, a.Workspace); err != nil {
		m.undeliver(in, "input_outcome_unknown")
		return
	}
	start := ws1.StartArgs{
		SessionID: a.SessionID, Key: a.Key, ConversationID: state.ConversationID, Workspace: a.Workspace, Executor: a.Executor,
		Computer: true, SignalOnly: true, RequireProductMCP: true, Profile: orch.WorkProfileWrite,
		ResumeNativeID: r.NativeID, Model: r.Model, Effort: r.Effort, AgentName: r.AgentName, SystemPrompt: r.SystemPrompt,
	}
	if reason := m.launchLocked(ctx, r.PrincipalID, p, start, ws1.NoteResumed, acct); reason != "" {
		m.undeliver(in, unavailable)
	}
}
