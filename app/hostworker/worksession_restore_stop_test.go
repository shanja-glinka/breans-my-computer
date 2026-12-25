package hostworker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// gatedTools opens a transport only after the test lets it, so that a stop can be issued while the
// startup restore is inside StartWork.
type gatedTools struct {
	leftoverTools
	inside  chan struct{}
	release chan struct{}
}

func (g *gatedTools) StartWork(ctx context.Context, address, token string, call func(context.Context, producttools.Call) (producttools.Result, error)) (ports.WorkToolSession, error) {
	close(g.inside)
	<-g.release
	return g.leftoverTools.StartWork(ctx, address, token, call)
}

// stoppingRuntime lists nothing and stops every session.
type stoppingRuntime struct{ leftoverRuntime }

func (*stoppingRuntime) Stop(context.Context, string) error { return nil }

// gatedStopRuntime holds a stop inside the runtime until the test lets it go.
type gatedStopRuntime struct {
	stoppingRuntime
	stopping chan struct{}
	proceed  chan struct{}
}

func (r *gatedStopRuntime) Stop(context.Context, string) error {
	close(r.stopping)
	<-r.proceed
	return nil
}

// A stop that is already in progress when the startup restore begins (the early terminal link
// accepts one) comes first: the restore waits for launchMu, and when it gets it the stop has
// removed the key file and the session, so it opens nothing for the stopped key.
func TestStartupRestoreWaitsForAStopInProgressAndOpensNothing(t *testing.T) {
	t.Parallel()
	tools := &gatedTools{inside: make(chan struct{}), release: make(chan struct{})}
	close(tools.release)
	m, _ := toolManager(t, &leftoverRuntime{})
	runtime := &gatedStopRuntime{stoppingRuntime: stoppingRuntime{leftoverRuntime{live: []orch.LiveWorkSession{{Key: leftoverKey, Alive: true}}}}, stopping: make(chan struct{}), proceed: make(chan struct{})}
	m.cfg.Runtime, m.cfg.WorkTools = runtime, tools
	if err := os.MkdirAll(filepath.Dir(m.workToolPath(leftoverKey)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.workToolPath(leftoverKey), []byte(`{"address":"http://127.0.0.1:1/mcp","token":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.keys[leftoverKey] = &keyState{Key: leftoverKey, Workspace: leftoverKey, Executor: "codex", ProductTools: true}
	m.mu.Unlock()

	stopped := make(chan error, 1)
	go func() { stopped <- m.stop(t.Context(), leftoverKey) }()
	<-runtime.stopping
	restored := make(chan struct{})
	go func() { m.startupWorkTools(t.Context()); close(restored) }()
	select {
	case <-tools.inside:
		t.Fatal("the restore opened a transport for a session that is being stopped")
	case <-restored:
		t.Fatal("the restore did not wait for the stop")
	case <-time.After(100 * time.Millisecond):
	}
	close(runtime.proceed)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	<-restored
	tools.mu.Lock()
	started := tools.started
	tools.mu.Unlock()
	m.toolMu.Lock()
	open := len(m.tools)
	m.toolMu.Unlock()
	if _, err := os.Stat(m.workToolPath(leftoverKey)); started != 0 || open != 0 || !os.IsNotExist(err) {
		t.Fatalf("transports opened %d, registered %d, key file %v; want none after the stop", started, open, err)
	}
}

// The startup restore reopens the transport of a surviving session from its key file. A stop that
// arrives while the restore is opening it (the early terminal link accepts one) must not be
// overtaken: the restore and the stop are serialized by launchMu, so the stop closes what the
// restore opened and removes the key file, and no transport stays open for the stopped key
// (IMPL-059 B7 fix).
func TestStopDuringStartupRestoreLeavesNoTransportOpen(t *testing.T) {
	t.Parallel()
	tools := &gatedTools{inside: make(chan struct{}), release: make(chan struct{})}
	m, _ := toolManager(t, &leftoverRuntime{})
	// The pane is alive, so the startup sweep keeps its key file and the restore reopens it.
	m.cfg.Runtime = &stoppingRuntime{leftoverRuntime{live: []orch.LiveWorkSession{{Key: leftoverKey, Alive: true}}}}
	m.cfg.WorkTools = tools
	if err := os.MkdirAll(filepath.Dir(m.workToolPath(leftoverKey)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.workToolPath(leftoverKey), []byte(`{"address":"http://127.0.0.1:1/mcp","token":"`+strings.Repeat("a", 64)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.keys[leftoverKey] = &keyState{Key: leftoverKey, Workspace: leftoverKey, Executor: "codex", ProductTools: true}
	m.mu.Unlock()

	restored := make(chan struct{})
	go func() { m.startupWorkTools(t.Context()); close(restored) }()
	select {
	case <-tools.inside:
	case <-time.After(5 * time.Second):
		t.Fatal("the restore never opened the transport")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- m.stop(t.Context(), leftoverKey) }()
	select {
	case err := <-stopped:
		t.Fatalf("the stop overtook the restore (%v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(tools.release)
	select {
	case <-restored:
	case <-time.After(5 * time.Second):
		t.Fatal("the restore did not finish")
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stop did not finish")
	}
	tools.mu.Lock()
	started, closed := tools.started, tools.closed
	tools.mu.Unlock()
	m.toolMu.Lock()
	open := len(m.tools)
	m.toolMu.Unlock()
	_, statErr := os.Stat(m.workToolPath(leftoverKey))
	if started != 1 || closed != 1 || open != 0 || !os.IsNotExist(statErr) {
		t.Fatalf("transports opened %d closed %d, still registered %d, key file %v; want one opened, one closed, none left", started, closed, open, statErr)
	}
}
