package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// leftoverTools is a product-tool factory that counts the transports it opened and closed.
type leftoverTools struct {
	mu      sync.Mutex
	started int
	closed  int
}

type leftoverSession struct{ tools *leftoverTools }

func (leftoverSession) Address() string   { return "http://127.0.0.1:1/mcp" }
func (leftoverSession) Token() string     { return strings.Repeat("a", 64) }
func (leftoverSession) Initialized() bool { return false }
func (s leftoverSession) Close() error {
	s.tools.mu.Lock()
	s.tools.closed++
	s.tools.mu.Unlock()
	return nil
}

func (f *leftoverTools) StartWork(context.Context, string, string, func(context.Context, producttools.Call) (producttools.Result, error)) (ports.WorkToolSession, error) {
	f.mu.Lock()
	f.started++
	f.mu.Unlock()
	return leftoverSession{f}, nil
}

// leftoverRuntime lists a fixed state, refuses or accepts the start, and records the keys the
// token sweep was told are alive.
type leftoverRuntime struct {
	ports.WorkSessionRuntime
	live     []orch.LiveWorkSession
	listErr  error
	startErr error
	sweepErr error
	swept    map[string]bool
	sweeps   int
}

func (r *leftoverRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	return r.live, r.listErr
}
func (r *leftoverRuntime) Start(context.Context, ports.WorkSessionSpec) error { return r.startErr }
func (r *leftoverRuntime) SweepToolTokens(live map[string]bool) (int, error) {
	r.swept, r.sweeps = live, r.sweeps+1
	return 0, r.sweepErr
}

func toolManager(t *testing.T, runtime *leftoverRuntime) (*WorkSessions, *leftoverTools) {
	t.Helper()
	return toolManagerLogging(t, runtime, slog.New(slog.DiscardHandler))
}

func toolManagerLogging(t *testing.T, runtime *leftoverRuntime, logger *slog.Logger) (*WorkSessions, *leftoverTools) {
	t.Helper()
	tools := &leftoverTools{}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: taskEchoLauncher{}, Link: nilLink{}, Root: t.TempDir(), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin", "HOME=/Users/owner", "CODEX_HOME=/Users/owner/.codex"},
		Principals: []ports.PrincipalInfo{{ID: "laptop-codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: &countingVault{home: t.TempDir()},
		WorkTools: tools, ToolLink: &identityWorkToolLink{},
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	return m, tools
}

const leftoverKey = "a1b2c3d4e5f6a7b8"

// IMPL-058 tail: a start that is refused after the product transport was opened closes it and
// removes tool-sessions/<key>.json; a start that reaches a pane keeps both for that pane.
func TestRefusedStartLeavesNoToolTransportOrKeyFile(t *testing.T) {
	t.Parallel()
	args := ws1.StartArgs{SessionID: "s", Key: leftoverKey, Executor: "codex", Profile: orch.WorkProfileRead}
	for _, tc := range []struct {
		name     string
		startErr error
		reason   string
		kept     bool
	}{
		{name: "refused", startErr: errors.New("tmux refused"), reason: "start_failed"},
		{name: "started", kept: true},
		{name: "duplicate pane", startErr: ports.ErrWorkSessionExists, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, tools := toolManager(t, &leftoverRuntime{startErr: tc.startErr})
			if got := m.start(t.Context(), "laptop-codex", args); got != tc.reason {
				t.Fatalf("start = %q, want %q", got, tc.reason)
			}
			_, statErr := os.Stat(m.workToolPath(leftoverKey))
			m.toolMu.Lock()
			open := m.tools[leftoverKey] != nil
			m.toolMu.Unlock()
			tools.mu.Lock()
			started, closed := tools.started, tools.closed
			tools.mu.Unlock()
			if started != 1 {
				t.Fatalf("transports opened %d, want 1", started)
			}
			if tc.kept && (statErr != nil || !open || closed != 0) {
				t.Fatalf("a pane may read the transport: file %v open %v closed %d", statErr, open, closed)
			}
			if !tc.kept && (!errors.Is(statErr, os.ErrNotExist) || open || closed != 1) {
				t.Fatalf("a refused start left its transport: file %v open %v closed %d", statErr, open, closed)
			}
		})
	}
}

// At startup, before the transports are restored, the key files of sessions without a live pane
// go (also a half-written one); those of a live pane stay, and the runtime is asked to sweep
// its token payloads by the same live set. A listing that fails removes nothing.
func TestStartupSweepsToolKeyFilesOfSessionsWithoutALivePane(t *testing.T) {
	t.Parallel()
	const aliveKey, deadPaneKey, goneKey = "b1b2b3b4b5b6b7b8", "c1c2c3c4c5c6c7c8", "d1d2d3d4d5d6d7d8"
	runtime := &leftoverRuntime{live: []orch.LiveWorkSession{{Key: aliveKey, Alive: true}, {Key: deadPaneKey, Alive: false}}}
	m, _ := toolManager(t, runtime)
	dir := filepath.Dir(m.workToolPath("x"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{aliveKey + ".json", deadPaneKey + ".json", goneKey + ".json", goneKey + ".json.tmp", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runtime.listErr = errors.New("tmux does not answer")
	m.sweepToolLeftovers(t.Context())
	if entries, _ := os.ReadDir(dir); len(entries) != 5 {
		t.Fatalf("an unknown state removed files: %d left", len(entries))
	}
	runtime.listErr = nil
	m.sweepToolLeftovers(t.Context())
	left := map[string]bool{}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		left[e.Name()] = true
	}
	if len(left) != 2 || !left[aliveKey+".json"] || !left["notes.txt"] {
		t.Fatalf("left %v; want the live pane's file and the unrelated one", left)
	}
	if runtime.sweeps != 1 || len(runtime.swept) != 1 || !runtime.swept[aliveKey] {
		t.Fatalf("the runtime sweep got %v (%d calls); want only the live key once", runtime.swept, runtime.sweeps)
	}
}

// A first listing that fails leaves the sweep pending: orphan key files stay while the state is
// unknown, a start or stop in progress (launchMu) is not waited for, and the next reconcile tick
// with a successful listing sweeps them, once, without another restart.
func TestToolSweepStaysPendingUntilAListingSucceedsAndRetriesOnTheReconcileTick(t *testing.T) {
	t.Parallel()
	const aliveKey, goneKey = "b1b2b3b4b5b6b7b8", "d1d2d3d4d5d6d7d8"
	runtime := &leftoverRuntime{live: []orch.LiveWorkSession{{Key: aliveKey, Alive: true}}, listErr: errors.New("tmux does not answer")}
	m, _ := toolManager(t, runtime)
	dir := filepath.Dir(m.workToolPath("x"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{aliveKey + ".json", goneKey + ".json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := func() int { entries, _ := os.ReadDir(dir); return len(entries) }

	m.toolSweepPending.Store(true) // what Run does before the startup sweep
	m.sweepToolLeftovers(t.Context())
	m.reconcileLoopOnce(t.Context()) // still unlistable: nothing is removed
	if files() != 2 || !m.toolSweepPending.Load() {
		t.Fatalf("an unknown state: %d files, pending %v; want 2 and pending", files(), m.toolSweepPending.Load())
	}

	runtime.listErr = nil
	m.launchMu.Lock() // a start is in progress
	m.reconcileLoopOnce(t.Context())
	m.launchMu.Unlock()
	if files() != 2 || !m.toolSweepPending.Load() {
		t.Fatalf("the tick waited for or overtook a start in progress: %d files, pending %v", files(), m.toolSweepPending.Load())
	}

	m.reconcileLoopOnce(t.Context())
	if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != aliveKey+".json" || m.toolSweepPending.Load() {
		t.Fatalf("the orphan file was not swept on the tick: %v, pending %v", entries, m.toolSweepPending.Load())
	}
	if runtime.sweeps != 1 || !runtime.swept[aliveKey] {
		t.Fatalf("the runtime token sweep got %v (%d calls)", runtime.swept, runtime.sweeps)
	}
	m.reconcileLoopOnce(t.Context())
	if runtime.sweeps != 1 {
		t.Fatalf("a finished sweep ran again (%d calls)", runtime.sweeps)
	}
}

// Failures of the sweep are not dropped: they are counted and logged once for the sweep, with the
// event name, and the files that could be removed still go.
func TestToolSweepLogsItsFailuresOncePerSweep(t *testing.T) {
	t.Parallel()
	const stuckKey, goneKey = "c1c2c3c4c5c6c7c8", "d1d2d3d4d5d6d7d8"
	var out bytes.Buffer
	runtime := &leftoverRuntime{sweepErr: errors.New("2 token files of the sweep failed")}
	m, _ := toolManagerLogging(t, runtime, slog.New(slog.NewJSONHandler(&out, nil)))
	dir := filepath.Dir(m.workToolPath("x"))
	// A non-empty directory under a key file's name cannot be removed as a file.
	if err := os.MkdirAll(filepath.Join(dir, stuckKey+".json", "keep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, goneKey+".json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.sweepToolLeftovers(t.Context())
	if _, err := os.Lstat(filepath.Join(dir, goneKey+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the removable file stayed: %v", err)
	}
	var failed, removed int
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		switch rec["event"] {
		case "tool_key_files_sweep_failed":
			failed++
			if rec["failures"] != float64(2) {
				t.Fatalf("failures %v, want the directory entry and the runtime sweep", rec["failures"])
			}
		case "tool_key_files_removed":
			removed++
		default:
			t.Fatalf("unexpected record %v", rec)
		}
	}
	if failed != 1 || removed != 1 {
		t.Fatalf("records: %d failures, %d removals; want one each", failed, removed)
	}
}
