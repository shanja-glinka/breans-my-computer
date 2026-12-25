package hostworker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type revokedHelperStart struct {
	calls      int
	loseFirst  bool
	firstKey   string
	retriedKey string
}

func (l *revokedHelperStart) Act(_ context.Context, req loopv1.ActRequest) (loopv1.ActReceipt, error) {
	l.calls++
	if l.calls == 1 {
		l.firstKey = req.ActionKey
		if l.loseFirst {
			return loopv1.ActReceipt{}, context.DeadlineExceeded
		}
	} else {
		l.retriedKey = req.ActionKey
	}
	return loopv1.ActReceipt{}, &wire.Error{Code: wire.CodeForbidden}
}

func TestComputerTaskLostStartFollowedByRefusalStaysUnconfirmed(t *testing.T) {
	for _, firstLost := range []bool{false, true} {
		link := &revokedHelperStart{loseFirst: firstLost}
		host := NewAssistantLoops(AssistantLoopsConfig{Link: link})
		in := loopv1.ActRequest{Tool: loopv1.ToolComputerTask, ActionKey: "thread:turn:call"}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, err := host.runComputerTool(ctx, in, loopv1.ComputerOpStart, time.Second, func() bool { return true })
		cancel()
		model := computerToolUnavailable(loopv1.ComputerOpStart, err)
		if model.Success || errors.Is(err, errComputerStartUnknown) != firstLost {
			t.Fatalf("lost first=%t receipt=%+v error=%v", firstLost, model, err)
		}
		if firstLost && (link.calls != 2 || link.firstKey != link.retriedKey || !strings.Contains(model.Text, "Do not start it again")) {
			t.Fatalf("ambiguous response caused an unsafe retry or instruction: link=%+v text=%q", link, model.Text)
		}
		if !firstLost && (link.calls != 1 || !strings.Contains(model.Text, "lacks permission")) {
			t.Fatalf("the definite refusal lost its cause: link=%+v text=%q", link, model.Text)
		}
	}
}
