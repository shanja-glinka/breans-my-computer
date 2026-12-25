package codexappserver

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// deadlineSession is a fake process whose stdin takes a write deadline, as the host's process runner does: the server writes protected
// requests through it.
type deadlineSession struct{ *fakeSession }

func (s deadlineSession) SupportsWriteDeadline() bool { return true }

func (s deadlineSession) WriteLineUntil(line string, _ time.Time) (int, error) {
	if err := s.Write(line); err != nil {
		return 0, err
	}
	return len(line) + 1, nil
}

// deadlineRunner starts deadline sessions.
type deadlineRunner struct{ *fakeRunner }

func (r deadlineRunner) Start(ctx context.Context, p ports.Process) (ports.Session, error) {
	s, err := r.fakeRunner.Start(ctx, p)
	if err != nil {
		return nil, err
	}
	return deadlineSession{s.(*fakeSession)}, nil
}

// barrierContext is the host's write barrier as the server sees it: a context with LoopWrite, which records each operation and writes.
type barrierContext struct {
	context.Context
	mu  *sync.Mutex
	ops *[]string
}

func (c barrierContext) LoopWrite(operation string, _ int, write func(time.Time) (int, error)) error {
	c.mu.Lock()
	*c.ops = append(*c.ops, operation)
	c.mu.Unlock()
	_, err := write(time.Now().Add(time.Second))
	return err
}

// The live path of a refused turn on the real server (IMPL-087 r2): turn/start goes through the host's barrier as the one transport operation
// turn_start, nothing else of the turn does, and the usage limit that fails the turn reaches the host typed, so the host may carry the turn
// to its next login (hostworker liveRequeue).
func TestARefusedTurnWritesOnlyItsTransportAndArrivesTyped(t *testing.T) {
	runner := &fakeRunner{handle: handshakeThen(func(f *fakeSession, req wireLine) {
		if req.Method == "turn/start" {
			f.respond(req.ID, map[string]any{"turn": map[string]any{"id": "tu-1", "status": "inProgress"}})
			f.notify("turn/completed", json.RawMessage(`{"threadId":"th-1","turn":{"id":"tu-1","status":"failed","error":{"message":"You've hit your usage limit.","codexErrorInfo":"usageLimitExceeded"}}}`))
		}
	})}
	l, err := NewLauncher(Config{Sessions: deadlineRunner{runner}, HandshakeTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := l.Launch(t.Context(), specFor())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	var mu sync.Mutex
	var ops []string
	if _, err := srv.StartTurn(barrierContext{Context: t.Context(), mu: &mu, ops: &ops}, "th-1", ports.TurnInput{ClientMessageID: "c1", Text: "hi"}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-srv.Events():
			if ev.Kind != ports.AgentTurnCompleted {
				continue
			}
			if ev.Status != "failed" || ev.ErrorKind != ports.ErrorKindRateLimit {
				t.Fatalf("the refused turn reached the host as %+v, want a failed turn with the limit kind", ev)
			}
			mu.Lock()
			written := append([]string(nil), ops...)
			mu.Unlock()
			if len(written) != 1 || written[0] != "turn_start" {
				t.Fatalf("operations through the barrier = %v, want only turn_start", written)
			}
			return
		case <-deadline:
			t.Fatal("the failed turn never reached the host")
		}
	}
}
