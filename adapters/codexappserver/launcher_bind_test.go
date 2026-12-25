package codexappserver

import (
	"strings"
	"testing"
	"time"
)

// A spec with a login bind hands the bind and its journals to the process, so the launcher can bind the principal's login into
// the run (IMPL-083 F01).
func TestLaunchPassesTheLoginBindAndJournalsToTheProcess(t *testing.T) {
	spec := specFor()
	spec.LoginBind = "codex"
	spec.LauncherTurn = "0123456789abcdef0123456789abcdef"
	spec.Journals = []string{"/state/sessions/loopsrv-1/journal/sessions", "/state/sessions/loopsrv-1/journal/codex-state"}
	runner := &fakeRunner{handle: handshakeThen(nil)}
	l, err := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := l.Launch(t.Context(), spec)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	p := runner.process(t)
	if p.LoginBind != "codex" || p.Principal != "principal-1" || strings.Join(p.Journals, "|") != strings.Join(spec.Journals, "|") || p.LauncherTurn != spec.LauncherTurn {
		t.Fatalf("process = %+v", p)
	}
}

// A spec without a bind leaves the process as it was: no bind and no journal.
func TestLaunchWithoutLoginBindKeepsTheProcess(t *testing.T) {
	runner, _ := launchFake(t, nil)
	p := runner.process(t)
	if p.LoginBind != "" || p.Journals != nil {
		t.Fatalf("process = %+v", p)
	}
}
