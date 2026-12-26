package hostworker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

func TestWorkHeartbeatSurvivesLeaseLossUntilStop(t *testing.T) {
	for _, stop := range []error{errCancelRequested, orch.ErrStaleFence} {
		t.Run(stop.Error(), func(t *testing.T) {
			server := &jobServer{beat: func(n int) (bool, error) {
				if n < 3 {
					return false, orch.ErrLeaseLost
				}
				if errors.Is(stop, errCancelRequested) {
					return true, nil
				}
				return false, stop
			}}
			w := jobWorker(server, t.TempDir())
			var logged bytes.Buffer
			w.log = slog.New(slog.NewTextHandler(&logged, nil))
			env := jobEnvelope("a-1", "chat", 1)
			env.Payload.LoopParent = nil
			env.Payload.WorkAttempt = &workskillv1.AttemptRef{}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			w.heartbeat(ctx, env, cancel, make(chan struct{}))
			if got := context.Cause(ctx); !errors.Is(got, stop) || server.beats != 3 {
				t.Fatalf("cause %v after %d heartbeats, want %v on heartbeat 3", got, server.beats, stop)
			}
			if count := strings.Count(logged.String(), "attempt lease lost"); count != 1 {
				t.Fatalf("logged lease loss %d times: %s", count, logged.String())
			}
		})
	}
}
