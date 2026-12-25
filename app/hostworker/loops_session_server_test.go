package hostworker

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

// perSessionLauncher starts fake servers the way the Codex app-server keeps its threads: a process started in a home that an earlier
// process used resumes the threads of that process. It records the directory of every launch.
type perSessionLauncher struct {
	mu      sync.Mutex
	servers []*fakeAgentServer
	dirs    []string
	homes   map[string]*fakeAgentServer
}

func (l *perSessionLauncher) Launch(_ context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	srv := newFakeAgentServer()
	if prev := l.homes[spec.Dir]; prev != nil {
		prev.mu.Lock()
		srv.threads = slices.Clone(prev.threads)
		prev.mu.Unlock()
	}
	srv.tools = spec.ToolCalls
	l.homes[spec.Dir] = srv
	l.servers = append(l.servers, srv)
	l.dirs = append(l.dirs, spec.Dir)
	return guardedServer{srv}, nil
}

func (l *perSessionLauncher) launched() []*fakeAgentServer {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.servers)
}

func (l *perSessionLauncher) directories() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.dirs)
}

// serverCount is the number of servers the loop holds.
func serverCount(l *AssistantLoops) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.servers)
}

// newPerSessionLoops starts a host whose sessions each have a server of their own in a tree of their own.
func newPerSessionLoops(t *testing.T, launcher *perSessionLauncher, reports *loopReports) *AssistantLoops {
	t.Helper()
	root := t.TempDir()
	cfg := AssistantLoopsConfig{
		Launcher: launcher, Link: &fakeBarrier{ttl: 1000}, WriteFence: func(string) bool { return true }, Report: reports.report, Root: root,
		ServerPerSession: true, TurnMax: 48 * time.Hour,
		SessionServer: func(_ context.Context, principal, key string) (ports.AgentServerSpec, func() error, error) {
			return ports.AgentServerSpec{Bin: "/bin/codex", Dir: filepath.Join(root, "tree", principal, key)}, nil, nil
		},
		WorkDir: func(principal, key string) string {
			return filepath.Join(root, "tree", principal, key, "loop-cwd", key)
		},
		Log: slog.New(slog.DiscardHandler),
	}
	loops := NewAssistantLoops(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return loops
}

// Two sessions of one principal on a system host run in servers of their own, and each thread directory lies in its session's tree, so
// the unit of one session reads none of the other's threads (IMPL-083 F01).
func TestSessionsOfOnePrincipalRunInTheirOwnServers(t *testing.T) {
	launcher := &perSessionLauncher{homes: map[string]*fakeAgentServer{}}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := newPerSessionLoops(t, launcher, reports)
	f := &loopFixture{loops: loops, reports: reports}
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	f.send(t, loopArgs("s2", "c2", 1, "d2"))
	eventually(t, "both sessions delivered", func() bool {
		return f.status("c1") == loopv1.StatusDelivered && f.status("c2") == loopv1.StatusDelivered
	})
	if n := len(launcher.launched()); n != 2 {
		t.Fatalf("servers launched: %d, want one per session", n)
	}
	if n := serverCount(loops); n != 2 {
		t.Fatalf("servers held by the loop: %d, want one per session", n)
	}
	if dirs := launcher.directories(); len(dirs) != 2 || dirs[0] == dirs[1] {
		t.Fatalf("the two sessions share a server home: %q", dirs)
	}
	d1, d2 := loops.workDir("s1"), loops.workDir("s2")
	if d1 == d2 || !strings.HasSuffix(d1, filepath.Join("loop-cwd", "s1")) || !strings.HasSuffix(d2, filepath.Join("loop-cwd", "s2")) {
		t.Fatalf("thread directories %q and %q are not one per session", d1, d2)
	}
	if filepath.Dir(filepath.Dir(d1)) == filepath.Dir(filepath.Dir(d2)) {
		t.Fatalf("the sessions' thread directories lie in one tree: %q and %q", d1, d2)
	}
}

// Without ServerPerSession a personal computer keeps one server per executor and principal, as before (IMPL-083 F01).
func TestSharedServerWithoutPerSessionKeepsOnePerPrincipal(t *testing.T) {
	f := newLoopFixture(t, "", 0, nil)
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	f.send(t, loopArgs("s2", "c2", 1, "d2"))
	eventually(t, "both sessions delivered", func() bool {
		return f.status("c1") == loopv1.StatusDelivered && f.status("c2") == loopv1.StatusDelivered
	})
	f.launcher.mu.Lock()
	n := len(f.launcher.servers)
	f.launcher.mu.Unlock()
	if n != 1 {
		t.Fatalf("servers launched on a personal computer: %d, want one shared by the sessions", n)
	}
}

// A per-session server needs its builder: with none, no executor is served from a tree the sessions share, and no input is given.
func TestPerSessionServerNeedsItsBuilder(t *testing.T) {
	launcher := &perSessionLauncher{homes: map[string]*fakeAgentServer{}}
	reports := &loopReports{by: map[string][]loopv1.InputResult{}}
	loops := NewAssistantLoops(AssistantLoopsConfig{
		Launcher: launcher, Link: &fakeBarrier{ttl: 1000}, WriteFence: func(string) bool { return true }, Report: reports.report, Root: t.TempDir(),
		ServerPerSession: true, Log: slog.New(slog.DiscardHandler),
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = loops.Close() })
	if err := loops.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f := &loopFixture{loops: loops, reports: reports}
	f.send(t, loopArgs("s1", "c1", 1, "d1"))
	time.Sleep(3 * loopTick)
	if f.status("c1") == loopv1.StatusDelivered || len(launcher.launched()) != 0 {
		t.Fatalf("an input was given without a per-session server: status %q, launches %d", f.status("c1"), len(launcher.launched()))
	}
}
