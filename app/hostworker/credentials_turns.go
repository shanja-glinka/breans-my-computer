package hostworker

import (
	"context"
	"errors"
	"sync"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TurnTracker counts the model turns that run in each principal's CLI on this host. A personal
// computer refuses its owner's login while a turn of that principal runs (IMPL-059 B10b H1).
type TurnTracker struct {
	mu      sync.Mutex
	running map[string]int
	// started counts the turns each principal has started on this host. It never goes back, so a login
	// can tell that a turn ran during it even when the turn has ended (IMPL-059 B10b).
	started map[string]uint64
}

// NewTurnTracker returns a tracker with no running turn.
func NewTurnTracker() *TurnTracker {
	return &TurnTracker{running: map[string]int{}, started: map[string]uint64{}}
}

// Wrap returns exec with every turn it runs counted under the turn's principal until the run ends.
// The wrapper keeps the native file source of exec, when exec has one, so the host's checks of
// native files see the same executor.
func (t *TurnTracker) Wrap(exec ports.CLIExecutor) ports.CLIExecutor {
	tracked := &trackedExecutor{CLIExecutor: exec, turns: t}
	if source, ok := exec.(ports.NativeFileSource); ok {
		return &trackedNativeExecutor{trackedExecutor: tracked, source: source}
	}
	return tracked
}

// Busy reports whether a turn of the principal runs on this host now.
func (t *TurnTracker) Busy(principal string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running[principal] > 0
}

// Starts returns how many turns of the principal have started on this host. The count only grows.
func (t *TurnTracker) Starts(principal string) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.started[principal]
}

func (t *TurnTracker) begin(principal string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running[principal]++
	t.started[principal]++
}

func (t *TurnTracker) end(principal string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running[principal]--
	if t.running[principal] <= 0 {
		delete(t.running, principal)
	}
}

// trackedExecutor counts the turns that its executor runs. Probe is not a turn and is not counted.
type trackedExecutor struct {
	ports.CLIExecutor
	turns *TurnTracker
}

// Run counts the turn for as long as the wrapped executor runs it.
func (e *trackedExecutor) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	e.turns.begin(turn.Principal)
	defer e.turns.end(turn.Principal)
	return e.CLIExecutor.Run(ctx, turn, events)
}

// GenerateNativeImage counts a Work image sidecar against the same selected principal as its enclosing turn.
func (e *trackedExecutor) GenerateNativeImage(ctx context.Context, turn ports.Turn, prompt string) (ports.TurnResult, error) {
	inner, ok := e.CLIExecutor.(ports.NativeImageExecutor)
	if !ok {
		return ports.TurnResult{}, errors.New("executor has no native image route")
	}
	e.turns.begin(turn.Principal)
	defer e.turns.end(turn.Principal)
	return inner.GenerateNativeImage(ctx, turn, prompt)
}

// trackedNativeExecutor is a tracked executor whose inner executor is a native file source.
type trackedNativeExecutor struct {
	*trackedExecutor
	source ports.NativeFileSource
}

// NativeFiles forwards to the wrapped executor's native file source.
func (e *trackedNativeExecutor) NativeFiles(ctx context.Context, turn ports.Turn, result ports.TurnResult) (ports.NativeFiles, error) {
	return e.source.NativeFiles(ctx, turn, result)
}

// RunWorkspace counts a Work turn like any other and runs it through the wrapped executor's folder profile; an executor without
// one starts nothing.
func (e *trackedExecutor) RunWorkspace(ctx context.Context, turn ports.Turn, ws orch.WorkspaceProfile, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	inner, ok := e.CLIExecutor.(WorkspaceExecutor)
	if !ok {
		return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, errors.New("executor has no work folder profile"))
	}
	e.turns.begin(turn.Principal)
	defer e.turns.end(turn.Principal)
	return inner.RunWorkspace(ctx, turn, ws, events)
}

// ProbeWorkspace runs the wrapped executor's conformance probe; a probe is not a turn and is not counted.
func (e *trackedExecutor) ProbeWorkspace(ctx context.Context, root, mode string, readRoots []string) (orch.CanaryReport, error) {
	inner, ok := e.CLIExecutor.(WorkspaceExecutor)
	if !ok {
		return orch.CanaryReport{}, errors.New("executor has no work folder profile")
	}
	return inner.ProbeWorkspace(ctx, root, mode, readRoots)
}

// WorkspaceProbeDigest retains the identity of the CLI behind the wrapped workspace probe.
func (e *trackedExecutor) WorkspaceProbeDigest() (string, error) {
	if inner, ok := e.CLIExecutor.(workspaceProbeIdentity); ok {
		return inner.WorkspaceProbeDigest()
	}
	return "", errors.New("executor has no separate workspace probe binary")
}

// TaskCLIHome forwards to the wrapped executor the CLI home of a turn of a task session (IMPL-072 A1), so the host finds the native session through
// the tracker as well; "" when the wrapped executor names none.
func (e *trackedExecutor) TaskCLIHome(turn ports.Turn) string {
	if s, ok := e.CLIExecutor.(ports.TaskCLIHomeSource); ok {
		return s.TaskCLIHome(turn)
	}
	return ""
}

// LoginTurns counts the live turns that run on each provider login of this computer (IMPL-084 D-192, active). A turn is counted from its
// start until its end, and each Begin releases its count exactly once.
type LoginTurns struct {
	mu      sync.Mutex
	running map[string]int
}

// NewLoginTurns returns a counter with no running turn.
func NewLoginTurns() *LoginTurns {
	return &LoginTurns{running: map[string]int{}}
}

// Begin counts a turn on loginID and returns the function that ends it. The function releases the count once; a second call does
// nothing.
func (t *LoginTurns) Begin(loginID string) func() {
	t.mu.Lock()
	t.running[loginID]++
	t.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.running[loginID] <= 1 {
				delete(t.running, loginID)
				return
			}
			t.running[loginID]--
		})
	}
}

// Active returns how many turns run on loginID now.
func (t *LoginTurns) Active(loginID string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running[loginID]
}
