package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	toolv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

func TestCloseWorkToolRetiresActiveReadWithoutWaitingOrReopening(t *testing.T) {
	root := t.TempDir()
	workdir := t.TempDir()
	resourceRoot, err := os.OpenRoot(workdir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := resourceRoot.Close(); err != nil {
			t.Errorf("close resource root: %v", err)
		}
	})
	const key = "a1b2c3d4e5f6a7b8"
	started := make(chan struct{})
	allowOriginReturn := make(chan struct{})
	var originCalls atomic.Int32
	reads := &toolReads{
		workKey:        key,
		workdir:        workdir,
		resourceRoot:   resourceRoot,
		resourcePrefix: key,
		remaining:      4096,
		cache:          map[string]cachedToolResult{},
		trace:          func(context.Context, toolTrace) error { return nil },
		invoke: func(ctx context.Context, _ producttools.Call) (producttools.Result, error) {
			originCalls.Add(1)
			close(started)
			select {
			case <-allowOriginReturn:
				return producttools.Result{Resources: []contextstate.ToolResource{}}, nil
			case <-ctx.Done():
				return producttools.Result{}, ctx.Err()
			}
		},
	}
	m := &WorkSessions{
		cfg:       WorkSessionsConfig{Root: root},
		tools:     map[string]*workToolTransport{},
		toolReads: map[string]*toolReads{"host-command-1": reads},
	}
	call := producttools.Call{CallID: "call-1", Operation: "list_resources", Limit: 1}
	readDone := make(chan error, 1)
	go func() {
		_, readErr := reads.read(context.Background(), call)
		readDone <- readErr
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("origin read did not start")
	}

	closed := make(chan struct{})
	go func() {
		m.closeWorkTool(key)
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(250 * time.Millisecond):
		t.Fatal("closing a work tool waited for the active bounded read")
	}
	m.toolMu.Lock()
	_, retained := m.toolReads["host-command-1"]
	m.toolMu.Unlock()
	if retained {
		t.Fatal("closing a work tool retained its per-command read scope")
	}

	close(allowOriginReturn)
	select {
	case err := <-readDone:
		if err != nil {
			t.Fatalf("the already admitted bounded read did not finish cleanly: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("active read did not release its scope lock")
	}

	deadline := time.Now().Add(time.Second)
	for {
		reads.mu.Lock()
		retired := reads.closed && reads.cache == nil
		reads.mu.Unlock()
		if retired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("retirement did not close the cache after the active read drained")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := resourceRoot.Stat("."); err == nil {
		t.Fatalf("resource root remained usable after retirement: %v", err)
	}
	if _, err := reads.read(context.Background(), call); !errors.Is(err, producttools.ErrDenied) {
		t.Fatalf("a stale read pointer reopened a retired scope: %v", err)
	}
	if got := originCalls.Load(); got != 1 {
		t.Fatalf("stale read reached origin again: calls=%d", got)
	}
}

type recoveredInputRuntime struct {
	specRuntime
	live  []orchestration.LiveWorkSession
	types atomic.Int32
}

func (r *recoveredInputRuntime) List(context.Context) ([]orchestration.LiveWorkSession, error) {
	return r.live, nil
}

func (*recoveredInputRuntime) Pending(context.Context) (map[string]time.Time, error) {
	return nil, nil
}

func (r *recoveredInputRuntime) Type(context.Context, string, []byte) error {
	r.types.Add(1)
	return nil
}

type recoveredInputReporter struct {
	mu      sync.Mutex
	updates map[string][]ports.HostCommandUpdate
}

func (r *recoveredInputReporter) UpdateCommand(_ context.Context, id string, update ports.HostCommandUpdate) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.updates == nil {
		r.updates = map[string][]ports.HostCommandUpdate{}
	}
	r.updates[id] = append(r.updates[id], update)
	return nil
}

func (r *recoveredInputReporter) snapshot(id string) []ports.HostCommandUpdate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ports.HostCommandUpdate(nil), r.updates[id]...)
}

func TestRestartWithQueuedInputReportsUnknownAndNeverTypesIt(t *testing.T) {
	root := t.TempDir()
	const (
		key       = "a1b2c3d4e5f6a7b8"
		commandID = "host-command-1"
	)
	input := &hostInput{
		CommandID: commandID,
		Args:      ws1.InputArgs{Key: key, CommandID: "messenger-task-1", Text: "synthetic message", Executor: "codex"},
		Status:    ws1.InputQueued,
		Created:   time.Now().Add(-time.Minute),
	}
	inputPath := filepath.Join(root, "work-state", "inputs", commandID+".json")
	if err := os.MkdirAll(filepath.Dir(inputPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeState(inputPath, input); err != nil {
		t.Fatal(err)
	}
	runtime := &recoveredInputRuntime{live: []orchestration.LiveWorkSession{{Key: key, Alive: true, Phase: orchestration.WorkPhaseAgent}}}
	reporter := &recoveredInputReporter{}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: codexLauncher{}, Link: nilLink{}, Root: root,
		InputTimeout: time.Minute, QuestionGrace: time.Second, Reports: reporter,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.inputs[commandID]; got.Status != ws1.InputUndelivered || got.Reason != "input_outcome_unknown" {
		t.Fatalf("restored queued input = status %q reason %q; want undelivered/input_outcome_unknown", got.Status, got.Reason)
	}

	m.processInputs(context.Background())
	m.processInputs(context.Background())
	updates := reporter.snapshot(commandID)
	if len(updates) != 1 || updates[0].State != ports.CommandFailed || updates[0].Reason != "input_outcome_unknown" {
		t.Fatalf("restart report = %+v; want one durable unknown delivery result", updates)
	}
	var result ws1.InputResult
	if err := json.Unmarshal(updates[0].Result, &result); err != nil {
		t.Fatalf("decode unknown delivery result: %v", err)
	}
	if result.Status != ws1.InputUndelivered {
		t.Fatalf("reported input status = %q; want undelivered", result.Status)
	}
	if got := runtime.types.Load(); got != 0 {
		t.Fatalf("recovered queued input was typed %d times", got)
	}
	if _, err := os.Stat(inputPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successfully reported terminal input was not retired from disk: %v", err)
	}
}

type identityJournalTracker struct {
	turns []ports.SessionTurn
}

func (*identityJournalTracker) Read() (bool, error)          { return false, nil }
func (t *identityJournalTracker) Turns() []ports.SessionTurn { return t.turns }
func (*identityJournalTracker) Open() bool                   { return true }
func (*identityJournalTracker) AbortOpen()                   {}
func (*identityJournalTracker) Offset() int64                { return 0 }
func (*identityJournalTracker) Version() string              { return "" }

type identityWorkToolSession struct{}

func (identityWorkToolSession) Address() string   { return "http://127.0.0.1" }
func (identityWorkToolSession) Token() string     { return "synthetic" }
func (identityWorkToolSession) Close() error      { return nil }
func (identityWorkToolSession) Initialized() bool { return true }

type inputIdentityRuntime struct {
	specRuntime
	readiness  ports.InputReadiness
	interrupts int
}

func (r *inputIdentityRuntime) Readiness(context.Context, string) (ports.InputReadiness, error) {
	return r.readiness, nil
}

func (r *inputIdentityRuntime) Interrupt(context.Context, string) error {
	r.interrupts++
	return nil
}

type identityWorkToolLink struct {
	calls int
	query producttools.WorkQuery
}

func (l *identityWorkToolLink) ProductWorkTool(_ context.Context, query producttools.WorkQuery) (producttools.Result, error) {
	l.calls++
	l.query = query
	return producttools.Result{Status: "full"}, nil
}

func newInputIdentityFixture(t *testing.T) (*WorkSessions, *hostInput, *inputIdentityRuntime) {
	t.Helper()
	const (
		key      = "a1b2c3d4e5f6a7b8"
		taskID   = "11111111-1111-4111-8111-111111111111"
		text     = "read the selected source"
		scope    = "scope-digest-1"
		turnID   = "native-turn-1"
		nativeID = "native-session-1"
	)
	typed := time.Now().Add(-time.Second)
	tracker := &identityJournalTracker{turns: []ports.SessionTurn{{ID: turnID, User: text}}}
	in := &hostInput{
		CommandID: "host-command-1",
		Args: ws1.InputArgs{
			SessionID: "session-1", Key: key, Workspace: "workspace-1", Executor: "codex",
			CommandID: taskID, SourceMessageID: "source-1", Text: text,
			ToolScope: &toolv1.WorkScopeRef{TaskID: taskID, Digest: scope, Deadline: time.Now().Add(time.Minute), InputBytes: int64(len(text))},
		},
		Status: ws1.InputAnswering, Path: "/synthetic/journal", TurnID: turnID, NativeID: nativeID,
		Typed: typed, canInterrupt: true, tracker: tracker,
	}
	runtime := &inputIdentityRuntime{readiness: ports.InputBusy}
	workdir := t.TempDir()
	m := &WorkSessions{
		cfg: WorkSessionsConfig{Root: t.TempDir(), Runtime: runtime},
		log: slog.New(slog.DiscardHandler),
		keys: map[string]*keyState{key: {
			Key: key, Workspace: "workspace-1", Executor: "codex", NativeID: nativeID, Dir: workdir, ProductTools: true,
		}},
		inputs:    map[string]*hostInput{in.CommandID: in},
		keyed:     map[string]time.Time{key: typed.Add(-time.Second)},
		tools:     map[string]*workToolTransport{key: {session: identityWorkToolSession{}, cancel: func() {}, configured: true}},
		toolReads: map[string]*toolReads{},
	}
	if err := os.MkdirAll(m.inputsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return m, in, runtime
}

func TestWorkSessionInputIdentityFencesReadsAndCancellation(t *testing.T) {
	t.Run("exact automatic turn admits; mismatched, stale or dirty context denies", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*WorkSessions, *hostInput, *producttools.Call)
			allow  bool
		}{
			{name: "exact current turn", allow: true},
			{name: "different task", mutate: func(_ *WorkSessions, _ *hostInput, c *producttools.Call) { c.WorkTaskID = "task-other" }},
			{name: "different scope", mutate: func(_ *WorkSessions, _ *hostInput, c *producttools.Call) { c.WorkScopeDigest = "scope-other" }},
			{name: "later manual turn", mutate: func(m *WorkSessions, in *hostInput, _ *producttools.Call) {
				m.keyed[in.Args.Key] = in.Typed.Add(time.Second)
			}},
			{name: "newer native turn", mutate: func(_ *WorkSessions, in *hostInput, _ *producttools.Call) {
				in.tracker.(*identityJournalTracker).turns = []ports.SessionTurn{{ID: "native-turn-2", User: in.Args.Text}}
			}},
			{name: "terminal input", mutate: func(_ *WorkSessions, in *hostInput, _ *producttools.Call) { in.Status = ws1.InputAnswered }},
			{name: "invalidated input", mutate: func(_ *WorkSessions, in *hostInput, _ *producttools.Call) { in.Invalidated = true }},
			{name: "dirty workspace", mutate: func(m *WorkSessions, in *hostInput, _ *producttools.Call) {
				_ = m.dirtyInputContext(in.Args.Key, in.Args.Workspace)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				m, in, _ := newInputIdentityFixture(t)
				call := producttools.Call{WorkTaskID: in.Args.CommandID, WorkScopeDigest: in.Args.ToolScope.Digest}
				if tc.mutate != nil {
					tc.mutate(m, in, &call)
				}
				m.inputMu.Lock()
				got, err := m.currentWorkInput(t.Context(), in.Args.Key, call)
				m.inputMu.Unlock()
				if tc.allow && (err != nil || got != in) {
					t.Fatalf("exact current input denied: got=%p input=%p err=%v", got, in, err)
				}
				if !tc.allow && (!errors.Is(err, producttools.ErrDenied) || got != nil) {
					t.Fatalf("stale or mismatched input admitted: got=%p err=%v", got, err)
				}
			})
		}
	})

	t.Run("cached result remains fenced after a later manual turn", func(t *testing.T) {
		m, in, _ := newInputIdentityFixture(t)
		link := &identityWorkToolLink{}
		m.cfg.ToolLink, m.cfg.Reports = link, &recoveredInputReporter{}
		t.Cleanup(func() { m.closeWorkTool(in.Args.Key) })
		call := producttools.Call{
			CallID: "call-1", Operation: "read_message", MessageID: "22222222-2222-4222-8222-222222222222", Revision: 1,
			WorkTaskID: in.Args.CommandID, WorkScopeDigest: in.Args.ToolScope.Digest,
		}
		got, err := m.readWorkTool(t.Context(), in.Args.Key, call)
		if err != nil || got.Status != "full" {
			t.Fatalf("initial authorized read = %+v, %v", got, err)
		}
		m.toolMu.Lock()
		reads := m.toolReads[in.CommandID]
		cached := reads != nil && len(reads.cache) == 1
		m.toolMu.Unlock()
		if !cached || link.calls != 1 || link.query.NativeTurnID != in.TurnID || link.query.HostCommandID != in.CommandID || link.query.TaskID != in.Args.CommandID || link.query.ScopeDigest != in.Args.ToolScope.Digest {
			t.Fatalf("initial read did not use the exact cached input authority: cached=%v calls=%d query=%+v", cached, link.calls, link.query)
		}
		m.keyed[in.Args.Key] = in.Typed.Add(time.Second)
		if _, err := m.readWorkTool(t.Context(), in.Args.Key, call); !errors.Is(err, producttools.ErrDenied) {
			t.Fatalf("cached read after later manual turn error = %v; want denied", err)
		}
		if link.calls != 1 {
			t.Fatalf("a cached read after later manual input reached the source %d times", link.calls-1)
		}
	})

	t.Run("cancellation interrupts only the exact active turn", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			mutate     func(*WorkSessions, *hostInput, *ws1.InputCancelArgs)
			result     string
			interrupts int
			unknown    bool
		}{
			{name: "exact current turn", interrupts: 1},
			{name: "wrong session", mutate: func(_ *WorkSessions, _ *hostInput, args *ws1.InputCancelArgs) { args.SessionID = "session-other" }, result: "input_outcome_unknown"},
			{name: "wrong source message", mutate: func(_ *WorkSessions, _ *hostInput, args *ws1.InputCancelArgs) { args.SourceMessageID = "source-other" }, result: "input_outcome_unknown"},
			{name: "wrong command", mutate: func(_ *WorkSessions, _ *hostInput, args *ws1.InputCancelArgs) { args.CommandID = "command-other" }, result: "input_outcome_unknown"},
			{name: "later manual turn", mutate: func(m *WorkSessions, in *hostInput, _ *ws1.InputCancelArgs) {
				m.keyed[in.Args.Key] = in.Typed.Add(time.Second)
			}, unknown: true},
			{name: "different native turn", mutate: func(_ *WorkSessions, in *hostInput, _ *ws1.InputCancelArgs) {
				in.tracker.(*identityJournalTracker).turns = []ports.SessionTurn{{ID: "native-turn-2", User: in.Args.Text}}
			}, unknown: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				m, in, runtime := newInputIdentityFixture(t)
				args := ws1.InputCancelArgs{
					SessionID: in.Args.SessionID, Key: in.Args.Key, Workspace: in.Args.Workspace,
					CommandID: in.Args.CommandID, SourceMessageID: in.Args.SourceMessageID, Reason: "message_basis_changed",
				}
				if tc.mutate != nil {
					tc.mutate(m, in, &args)
				}
				if got := m.cancelInput(t.Context(), args); got != tc.result {
					t.Fatalf("cancel result = %q; want %q", got, tc.result)
				}
				if runtime.interrupts != tc.interrupts {
					t.Fatalf("interrupt count = %d; want %d", runtime.interrupts, tc.interrupts)
				}
				if tc.unknown && (in.Status != ws1.InputUndelivered || in.Reason != "input_outcome_unknown") {
					t.Fatalf("non-current input = status %q reason %q; want unknown and not interrupted", in.Status, in.Reason)
				}
				if tc.interrupts == 0 && !tc.unknown && in.Status != ws1.InputAnswering {
					t.Fatalf("unmatched cancellation changed original input to status %q", in.Status)
				}
			})
		}
	})
}
