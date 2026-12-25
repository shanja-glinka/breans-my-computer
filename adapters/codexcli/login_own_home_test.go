package codexcli

import (
	"context"
	"errors"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// recordingRunner records the processes that a login starts. Its session answers nothing, so
// each login ends at the first answer it cannot read.
type recordingRunner struct {
	loginRunner
	procs chan ports.Process
}

func (r *recordingRunner) Start(_ context.Context, p ports.Process) (ports.Session, error) {
	r.procs <- p
	return r.session, nil
}

func newRecordingRunner() *recordingRunner {
	base := loginRunner{session: &loginSession{lines: make(chan string, 8)}}
	return &recordingRunner{loginRunner: base, procs: make(chan ports.Process, 1)}
}

func TestOwnHomeLoginKeepsTheBaseEnvironmentWithoutAHomeOverride(t *testing.T) {
	t.Parallel()
	runner := newRecordingRunner()
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, Env: []string{"PATH=/usr/bin"}, OwnHome: true})
	if _, err := login.Login(context.Background(), "", func(ports.LoginChallenge) {}, nil); err == nil {
		t.Fatal("the fake app-server answers nothing usable")
	}
	p := <-runner.procs
	if !slices.Equal(p.Env, []string{"PATH=/usr/bin"}) {
		t.Fatalf("an own-home login sets no CODEX_HOME or HOME: %v", p.Env)
	}
}

func TestSharedLoginRunsInTheCandidateHome(t *testing.T) {
	t.Parallel()
	runner := newRecordingRunner()
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, Env: []string{"PATH=/usr/bin"}})
	if _, err := login.Login(context.Background(), "/candidate", func(ports.LoginChallenge) {}, nil); err == nil {
		t.Fatal("the fake app-server answers nothing usable")
	}
	p := <-runner.procs
	if !slices.Contains(p.Env, "CODEX_HOME=/candidate") || !slices.Contains(p.Env, "HOME=/candidate") {
		t.Fatalf("a shared login runs in its candidate home: %v", p.Env)
	}
}

func TestSharedLoginWithoutAHomeIsAnError(t *testing.T) {
	t.Parallel()
	runner := newRecordingRunner()
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, Env: []string{"PATH=/usr/bin"}})
	if _, err := login.Login(context.Background(), "", func(ports.LoginChallenge) {}, nil); err == nil {
		t.Fatal("a login without a home must fail")
	}
	select {
	case p := <-runner.procs:
		t.Fatalf("no CLI starts without a home: %v", p.Env)
	default:
	}
}

func TestLoginProtocolFailureNamesItselfAsUnsupported(t *testing.T) {
	t.Parallel()
	runner := &loginRunner{session: &loginSession{lines: make(chan string, 8)}}
	login := NewLogin(LoginConfig{Runner: runner, Sessions: runner, OwnHome: true})
	_, err := login.Login(context.Background(), "", func(ports.LoginChallenge) {}, nil)
	var refused interface{ ProtocolUnsupported() bool }
	if !errors.Is(err, ErrProtocol) || !errors.As(err, &refused) || !refused.ProtocolUnsupported() {
		t.Fatalf("an unsupported answer is a named protocol failure: %v", err)
	}
}
