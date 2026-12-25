package hostworker

import (
	"context"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// restartRuntime holds the first Stop (the failed resume's) until released, so
// an explicit stop can be raced against the restart in between.
type restartRuntime struct {
	ports.WorkSessionRuntime
	mu      sync.Mutex
	live    bool
	stops   int
	stopped chan struct{}
	release chan struct{}
}

func (r *restartRuntime) isLive() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live
}

func (r *restartRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live {
		return []orch.LiveWorkSession{{Key: "a1b2c3d4e5f6a7b8", Alive: true}}, nil
	}
	return nil, nil
}

func (r *restartRuntime) Start(context.Context, ports.WorkSessionSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.live = true
	return nil
}

func (r *restartRuntime) Stop(context.Context, string) error {
	r.mu.Lock()
	r.stops++
	first := r.stops == 1
	r.live = false
	r.mu.Unlock()
	if first {
		close(r.stopped)
		<-r.release
	}
	return nil
}

// TestExplicitStopDuringRestartFreshLeavesNothingRunning: an explicit stop that
// arrives while a failed resume is restarted waits for the restart, so the
// session is not started after the stop.
func TestExplicitStopDuringRestartFreshLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	const key = "a1b2c3d4e5f6a7b8"
	m, _ := startManager(t)
	r := &restartRuntime{stopped: make(chan struct{}), release: make(chan struct{})}
	m.cfg.Runtime = r
	m.mu.Lock()
	m.starts[key] = startArgs{args: ws1.StartArgs{SessionID: "s", Key: key, Executor: "codex", Profile: orch.WorkProfileRead, Task: "t", ResumeNativeID: "n"}, principal: "laptop-codex"}
	m.mu.Unlock()
	released := false
	release := func() {
		if !released {
			released = true
			close(r.release)
		}
	}
	defer release()

	restarted := make(chan bool, 1)
	go func() { restarted <- m.restartFresh(context.Background(), key) }()
	<-r.stopped
	stopped := make(chan error, 1)
	go func() { stopped <- m.stopWith(context.Background(), key, "") }()
	select {
	case err := <-stopped:
		t.Fatalf("an explicit stop ran inside the restart of a failed resume (err=%v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	if !<-restarted {
		t.Fatal("the failed resume was not restarted")
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if r.isLive() {
		t.Fatal("a session was running after the explicit stop")
	}
}
