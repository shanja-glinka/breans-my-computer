package hostworker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// ownFlow is a personal computer's Codex login. It records the home it was given, shows the
// challenge and completes by itself, unless hold is set: then it waits for the operator's release.
type ownFlow struct {
	homes  chan string
	hold   chan struct{}
	result ports.LoginResult
	err    error
}

func newOwnFlow() ownFlow {
	return ownFlow{homes: make(chan string, 4), result: ports.LoginResult{Verified: true}}
}

func (f ownFlow) Login(ctx context.Context, home string, challenge func(ports.LoginChallenge), _ <-chan string) (ports.LoginResult, error) {
	f.homes <- home
	challenge(ports.LoginChallenge{VerificationURL: "https://auth.openai.com/oauth/authorize", NeedsInput: true})
	if f.hold != nil {
		select {
		case <-ctx.Done():
			return ports.LoginResult{}, ctx.Err()
		case <-f.hold:
		}
	}
	return f.result, f.err
}

// protocolRefusal is an App Server answer that the login flow does not understand.
type protocolRefusal struct{}

func (protocolRefusal) Error() string { return "codex app-server protocol unsupported" }

func (protocolRefusal) ProtocolUnsupported() bool { return true }

// personalCredentials serves one Codex principal of a personal computer, which has no login folder.
func personalCredentials(flow ports.LoginFlow, ownLogin bool) *hostworker.Credentials {
	return hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {Flow: flow, OwnLogin: ownLogin}}, fixedOwnLogin{}, nil, slog.New(slog.DiscardHandler))
}

// lastOf returns the last report and fails when none was made.
func lastOf(t *testing.T, updates *reports) ports.HostCommandUpdate {
	t.Helper()
	if len(updates.all()) == 0 {
		t.Fatal("no command report")
	}
	return updates.last()
}

func TestPersonalLoginRunsTheOwnCLIInTheOwnHomeWithoutInput(t *testing.T) {
	t.Parallel()
	flow := newOwnFlow()
	c := personalCredentials(flow, true)
	updates := &reports{}
	<-startLogin(c, "viena-codex", "p1", updates)
	if last := lastOf(t, updates); last.State != ports.CommandCompleted || string(last.Result) != `{"verified":true}` {
		t.Fatalf("the browser completes the login alone: %+v", last)
	}
	if home := <-flow.homes; home != "" {
		t.Fatalf("the owner's login runs in the owner's home, not a candidate: %q", home)
	}
	for _, u := range updates.all() {
		if u.State == ports.CommandReadyToActivate || u.State == ports.CommandActivating {
			t.Fatalf("a personal login is never activated: %+v", u)
		}
	}
	activate := ports.HostCommand{ID: "a1", PrincipalID: "viena-codex", Kind: ports.CommandCredentialActivate, Args: json.RawMessage(`{"version":"v2"}`)}
	var activated reports
	c.Handle(context.Background(), activate, activated.add)
	if got := activated.last(); got.State != ports.CommandFailed || got.Reason != "candidate_unavailable" {
		t.Fatalf("activation on a personal computer stays refused: %+v", got)
	}
}

func TestPersonalLoginIsRefusedForAPrincipalItDoesNotOwn(t *testing.T) {
	t.Parallel()
	flow := newOwnFlow()
	updates := &reports{}
	<-startLogin(personalCredentials(flow, false), "viena-codex", "p1", updates)
	if last := lastOf(t, updates); last.State != ports.CommandFailed || last.Reason != "login_not_supported" {
		t.Fatalf("a Claude principal of a personal computer is not logged in here: %+v", last)
	}
	select {
	case home := <-flow.homes:
		t.Fatalf("the flow ran for a refused login in %q", home)
	default:
	}
}

func TestPersonalLoginIsRefusedWhileATurnRuns(t *testing.T) {
	t.Parallel()
	flow := newOwnFlow()
	c := personalCredentials(flow, true).WithOwnLoginGuards(func(string) bool { return true })
	updates := &reports{}
	<-startLogin(c, "viena-codex", "p1", updates)
	if last := lastOf(t, updates); last.State != ports.CommandFailed || last.Reason != "principal_busy" {
		t.Fatalf("a running turn refuses the login: %+v", last)
	}
	select {
	case <-flow.homes:
		t.Fatal("the CLI started while a turn runs")
	default:
	}
}

func TestPersonalLoginChecksTurnsAgainBeforeItReportsCompletion(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	busy := func(string) bool { return calls.Add(1) > 1 }
	c := personalCredentials(newOwnFlow(), true).WithOwnLoginGuards(busy)
	updates := &reports{}
	<-startLogin(c, "viena-codex", "p1", updates)
	// The CLI already wrote the new login, so the login completes and says a turn started (B10b).
	last := lastOf(t, updates)
	if last.State != ports.CommandCompleted || last.Reason != "" {
		t.Fatalf("a turn that started during the login completes: %+v", last)
	}
	var result map[string]bool
	if err := json.Unmarshal(last.Result, &result); err != nil || !result["verified"] || !result["turnStarted"] || len(result) != 2 {
		t.Fatalf("the completed result names the verified login and the started turn: %s (%v)", last.Result, err)
	}
}

// instantExecutor runs every turn at once; a turn of it starts and ends in the same call.
type instantExecutor struct{}

func (instantExecutor) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{}, nil
}

func (instantExecutor) Run(context.Context, ports.Turn, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return ports.TurnResult{}, nil
}

// turnDuringLoginFlow is a personal Codex login during which one turn of the principal starts and ends
// (IMPL-059 B10b): the turn leaves no busy mark when the login checks again.
type turnDuringLoginFlow struct {
	ownFlow
	turn ports.CLIExecutor
}

func (f turnDuringLoginFlow) Login(ctx context.Context, home string, challenge func(ports.LoginChallenge), input <-chan string) (ports.LoginResult, error) {
	result, err := f.ownFlow.Login(ctx, home, challenge, input)
	_, _ = f.turn.Run(ctx, ports.Turn{Principal: "viena-codex"}, nil)
	return result, err
}

func TestPersonalLoginReportsATurnThatStartedAndEndedDuringTheWait(t *testing.T) {
	t.Parallel()
	turns := hostworker.NewTurnTracker()
	flow := turnDuringLoginFlow{ownFlow: newOwnFlow(), turn: turns.Wrap(instantExecutor{})}
	c := personalCredentials(flow, true).WithOwnLoginGuards(turns.Busy).WithTurnStarts(turns.Starts)
	updates := &reports{}
	<-startLogin(c, "viena-codex", "p1", updates)
	if turns.Busy("viena-codex") {
		t.Fatal("the turn of the test is still running")
	}
	last := lastOf(t, updates)
	var result map[string]bool
	if last.State != ports.CommandCompleted || json.Unmarshal(last.Result, &result) != nil || !result["turnStarted"] || !result["verified"] {
		t.Fatalf("a turn that started and ended during the login is not reported: %+v %s", last, last.Result)
	}
}

func TestPersonalLoginNotesLiveSessionsWithTheChallenge(t *testing.T) {
	t.Parallel()
	c := personalCredentials(newOwnFlow(), true).WithLiveSessions(func(string) int { return 2 })
	updates := &reports{}
	<-startLogin(c, "viena-codex", "p1", updates)
	var note map[string]int
	for _, u := range updates.all() {
		if u.State == ports.CommandAwaitingUser {
			if err := json.Unmarshal(u.Result, &note); err != nil {
				t.Fatalf("the challenge carries the note: %v", err)
			}
		}
	}
	if note["liveSessions"] != 2 {
		t.Fatalf("live sessions are noted with the challenge: %+v", note)
	}
	if last := lastOf(t, updates); last.State != ports.CommandCompleted {
		t.Fatalf("live sessions never block the login: %+v", last)
	}
}

func TestPersonalLoginWithoutLiveSessionsNotesNothing(t *testing.T) {
	t.Parallel()
	updates := &reports{}
	<-startLogin(personalCredentials(newOwnFlow(), true), "viena-codex", "p1", updates)
	for _, u := range updates.all() {
		if u.State == ports.CommandAwaitingUser && u.Result != nil {
			t.Fatalf("no live session, no note: %s", u.Result)
		}
	}
}

func TestPersonalLoginNamesAnUnsupportedProtocol(t *testing.T) {
	t.Parallel()
	flow := newOwnFlow()
	flow.err = protocolRefusal{}
	updates := &reports{}
	<-startLogin(personalCredentials(flow, true), "viena-codex", "p1", updates)
	if last := lastOf(t, updates); last.State != ports.CommandFailed || last.Reason != "cli_protocol_unsupported" {
		t.Fatalf("an unsupported CLI protocol is named for the owner: %+v", last)
	}
}

func TestPersonalLoginEndsWhenTheHostStops(t *testing.T) {
	t.Parallel()
	flow := newOwnFlow()
	flow.hold = make(chan struct{})
	c := personalCredentials(flow, true)
	ctx, stop := context.WithCancel(context.Background())
	updates := &reports{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Handle(ctx, ports.HostCommand{ID: "p1", PrincipalID: "viena-codex", Kind: ports.CommandLoginStart}, updates.add)
	}()
	if !updates.waitFor(ports.CommandAwaitingUser) {
		t.Fatal("the login never asked for the browser step")
	}
	stop()
	<-done
	if last := lastOf(t, updates); last.State != ports.CommandExpired {
		t.Fatalf("a stopped host ends its login session: %+v", last)
	}
}
