package hostworker_test

import (
	"context"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// blockingExecutor runs a turn until release is closed; started tells that the turn runs.
type blockingExecutor struct {
	started chan struct{}
	release chan struct{}
}

func (e *blockingExecutor) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{}, nil
}

func (e *blockingExecutor) Run(context.Context, ports.Turn, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	e.started <- struct{}{}
	<-e.release
	return ports.TurnResult{}, nil
}

// nativeBlockingExecutor is an executor that also has a native file source.
type nativeBlockingExecutor struct{ blockingExecutor }

func (*nativeBlockingExecutor) NativeFiles(context.Context, ports.Turn, ports.TurnResult) (ports.NativeFiles, error) {
	return ports.NativeFiles{}, nil
}

func TestTurnTrackerCountsTurnsUnderTheirPrincipal(t *testing.T) {
	t.Parallel()
	exec := &blockingExecutor{started: make(chan struct{}, 1), release: make(chan struct{})}
	turns := hostworker.NewTurnTracker()
	wrapped := turns.Wrap(exec)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = wrapped.Run(context.Background(), ports.Turn{Principal: "viena-codex"}, nil)
	}()
	<-exec.started
	if !turns.Busy("viena-codex") || turns.Busy("viena-claude") {
		t.Fatal("a running turn counts for its own principal only")
	}
	close(exec.release)
	<-done
	if turns.Busy("viena-codex") {
		t.Fatal("a finished turn no longer counts")
	}
}

func TestTurnTrackerKeepsTheNativeFileSourceOfTheExecutor(t *testing.T) {
	t.Parallel()
	turns := hostworker.NewTurnTracker()
	if _, ok := turns.Wrap(&blockingExecutor{}).(ports.NativeFileSource); ok {
		t.Fatal("an executor without native files gains none")
	}
	if _, ok := turns.Wrap(&nativeBlockingExecutor{}).(ports.NativeFileSource); !ok {
		t.Fatal("the wrapper keeps the native file source")
	}
}

// TestTurnTrackerCountsTheStartsOfAPrincipal checks that the start count of a principal only grows, also
// after its turns have ended (IMPL-059 B10b).
func TestTurnTrackerCountsTheStartsOfAPrincipal(t *testing.T) {
	t.Parallel()
	turns := hostworker.NewTurnTracker()
	if turns.Starts("viena-codex") != 0 {
		t.Fatal("no turn started, no count")
	}
	wrapped := turns.Wrap(instantExecutor{})
	for range 2 {
		_, _ = wrapped.Run(context.Background(), ports.Turn{Principal: "viena-codex"}, nil)
	}
	if got := turns.Starts("viena-codex"); got != 2 || turns.Busy("viena-codex") || turns.Starts("viena-claude") != 0 {
		t.Fatalf("two finished turns: starts=%d busy=%v", got, turns.Busy("viena-codex"))
	}
}
