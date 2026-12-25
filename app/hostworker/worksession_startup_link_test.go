package hostworker

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// slowListRuntime blocks its listing until release is closed, like a tmux that answers slowly.
type slowListRuntime struct {
	leftoverRuntime
	listing chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *slowListRuntime) List(ctx context.Context) ([]orch.LiveWorkSession, error) {
	r.once.Do(func() { close(r.listing) })
	select {
	case <-r.release:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// dialSignalLink reports its first dial and then refuses, so Run keeps retrying.
type dialSignalLink struct {
	dialed chan struct{}
	once   sync.Once
}

func (l *dialSignalLink) Dial(context.Context) (ports.TerminalConn, error) {
	l.once.Do(func() { close(l.dialed) })
	return nil, context.Canceled
}

// The startup sweep lists the runtime, which costs a process per session server. It must not
// stand in front of the terminal link: a person who attaches right after the host restarted is
// refused when the link is not up, and the phone criterion (integration/worksessions) failed
// exactly so after IMPL-059 B7 put the sweep before the dial. The link is dialed while the
// listing is still running, and Run does not return before its startup work has finished.
func TestRunDialsTheTerminalLinkWhileTheStartupSweepIsStillListing(t *testing.T) {
	t.Parallel()
	runtime := &slowListRuntime{listing: make(chan struct{}), release: make(chan struct{})}
	link := &dialSignalLink{dialed: make(chan struct{})}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: taskEchoLauncher{}, Link: link, Root: t.TempDir(), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Backoff:    10 * time.Millisecond,
		Env:        []string{"PATH=/bin", "HOME=/Users/owner", "CODEX_HOME=/Users/owner/.codex"},
		Principals: []ports.PrincipalInfo{{ID: "laptop-codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: &countingVault{home: t.TempDir()},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	select {
	case <-runtime.listing:
	case <-time.After(5 * time.Second):
		t.Fatal("the startup sweep never listed the runtime")
	}
	select {
	case <-link.dialed:
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal link waited for the startup sweep")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end after its context")
	}
}
