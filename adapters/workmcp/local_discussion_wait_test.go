package workmcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type blockedDiscussionPoll struct {
	started chan workv1.Request
	stopped chan struct{}
	count   atomic.Int64
}

func (c *blockedDiscussionPoll) Do(ctx context.Context, req workv1.Request) (workv1.Response, error) {
	if c.count.Add(1) == 1 {
		c.started <- req
		<-ctx.Done()
		close(c.stopped)
		return workv1.Response{}, ctx.Err()
	}
	return workv1.Response{V: workv1.Version, LocalDiscussion: &localdiscussionv1.Answer{Status: "idle"}}, nil
}

func TestDiscussionWaitLimitsOneStandbyAndCancels(t *testing.T) {
	t.Parallel()
	caller := &blockedDiscussionPoll{started: make(chan workv1.Request, 1), stopped: make(chan struct{})}
	cs := connect(t, NewLocalDiscussion(caller, localdiscussionv1.Credential{DiscussionID: "room-a", ActorID: "agent-a", Secret: "test"}))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "local_discussion_wait", Arguments: map[string]any{
			"kind": "turn", "request_id": "first-wait", "timeout_ms": 1900,
		}})
		finished <- err
	}()
	select {
	case req := <-caller.started:
		var in localdiscussionv1.Input
		if err := json.Unmarshal(req.Payload, &in); err != nil || in.DiscussionID != "room-a" || in.Action != "claim_turn" || req.Actor != "agent-a" || req.CommandID != "first-wait" {
			t.Fatalf("standby used the wrong claim scope: %+v, %v", req, err)
		}
	case <-ctx.Done():
		t.Fatal("first standby call did not reach the core")
	}
	second := callTool(t, cs, "local_discussion_wait", map[string]any{"kind": "plan", "request_id": "second-wait", "timeout_ms": 100})
	if !second.IsError || !strings.Contains(text(t, second), "already has") || caller.count.Load() != 1 {
		t.Fatalf("a second standby reached the core: %+v", second)
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected a canceled wait, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not finish standby")
	}
	select {
	case <-caller.stopped:
	case <-time.After(time.Second):
		t.Fatal("cancellation did not stop the in-flight socket call")
	}

	deadline := time.Now().Add(time.Second)
	for {
		res := callTool(t, cs, "local_discussion_wait", map[string]any{"kind": "plan", "request_id": "try-after-cancel", "timeout_ms": 10})
		if res.IsError && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		var out discussionWaitTimeout
		if err := json.Unmarshal([]byte(text(t, res)), &out); err != nil || res.IsError || out.Status != "timeout" || out.RequestID != "try-after-cancel" || !out.Retryable {
			t.Fatalf("wait slot or timeout was not restored: %+v, %v", out, err)
		}
		break
	}
}
