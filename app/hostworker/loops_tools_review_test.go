package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func TestLoopToolUsesTheConfirmedSteersTrace(t *testing.T) {
	first := loopArgs("s1", "first", 1, "d1")
	steer := loopArgs("s1", "steer", 2, "d1")
	steer.Trace = "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01"
	first.Manifest.ToolProfile, first.Manifest.HelperTextLimitRunes = loopv1.ToolProfileComputer, 32
	session := loopSession{key: "s1", st: loopState{TurnKind: loopv1.KindMessage, Inputs: map[string]*loopInput{
		"first": {Args: first}, "steer": {Args: steer},
	}}}
	call := ports.ToolCall{Tool: loopv1.ToolComputerTask, ThreadID: "cli-thread", TurnID: "cli-turn", CallID: "cli-call"}
	req, err := session.toolRequest(call, []string{"first", "steer"})
	if err != nil || req.Trace != steer.Trace || req.ActionKey != "cli-thread:cli-turn:cli-call" || req.HelperTextLimitRunes != 32 {
		t.Fatalf("steered computer task used wrong trace, turn, or catalog: %+v, %v", req, err)
	}
	session.st.TurnKind = loopv1.KindReaction
	req, err = session.toolRequest(call, []string{"first", "steer"})
	if err != nil || req.Trace != first.Trace {
		t.Fatalf("reaction lost its own authority: %+v, %v", req, err)
	}
}

type lostHelperStart struct {
	request loopv1.ActRequest
	child   string
	calls   int
	changed bool
}

func (l *lostHelperStart) Act(ctx context.Context, req loopv1.ActRequest) (loopv1.ActReceipt, error) {
	l.calls++
	if l.child == "" {
		l.request = req
		l.child = "original-child"
		<-ctx.Done()
		return loopv1.ActReceipt{}, ctx.Err()
	}
	if !reflect.DeepEqual(req, l.request) {
		l.changed = true
		return loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "different_call", Text: "different call"}, nil
	}
	return loopv1.ActReceipt{
		Status: loopv1.ActApplied, Text: "pending", HelperTaskID: l.child, HelperStatus: loopv1.HelperPending,
		HelperTextLimitBytes: req.HelperTextLimitBytes, Replayed: true,
	}, nil
}

func TestComputerTaskLostStartResponsesRecoverTheOriginalChildID(t *testing.T) {
	link := &lostHelperStart{}
	l := NewAssistantLoops(AssistantLoopsConfig{Link: link, Log: slog.New(slog.DiscardHandler)})
	req := loopv1.ActRequest{ActionKey: "thread:turn:call", Trace: "original-trace", Tool: loopv1.ToolComputerTask, Arguments: []byte(`{"op":"start","goal":"observe"}`)}
	if err := req.BindHelperTextLimits(loopv1.Manifest{ToolProfile: loopv1.ToolProfileComputer, HelperTextLimitRunes: 100}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := l.runComputerTool(ctx, req, loopv1.ComputerOpStart, 20*time.Millisecond, func() bool { return true })
	model := helperToolResult(got)
	if err != nil || !got.Replayed || link.calls != 2 || link.changed || !model.Success ||
		!strings.Contains(model.Text, `"helperTaskId":"original-child"`) {
		t.Fatalf("recovered %+v, model %+v, calls %d, changed %t, err %v", got, model, link.calls, link.changed, err)
	}
}

func TestComputerTaskLostStartStopsWhenToolContextEnds(t *testing.T) {
	link := &lostHelperStart{}
	l := NewAssistantLoops(AssistantLoopsConfig{Link: link, Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := l.runComputerTool(ctx, loopv1.ActRequest{}, loopv1.ComputerOpStart, time.Second, func() bool { return true })
	if !errors.Is(err, context.DeadlineExceeded) || link.calls != 1 {
		t.Fatalf("cancelled start = %v, made %d calls", err, link.calls)
	}
}

type refusedHelperStart struct {
	calls int
}

func (l *refusedHelperStart) Act(context.Context, loopv1.ActRequest) (loopv1.ActReceipt, error) {
	l.calls++
	return loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "helper_unavailable", Text: "Unavailable."}, nil
}

func TestComputerTaskStartDoesNotReplayDefinitiveRefusal(t *testing.T) {
	link := &refusedHelperStart{}
	l := NewAssistantLoops(AssistantLoopsConfig{Link: link, Log: slog.New(slog.DiscardHandler)})
	req := loopv1.ActRequest{Tool: loopv1.ToolComputerTask, Arguments: []byte(`{"op":"start","goal":"observe"}`)}
	if err := req.BindHelperTextLimits(loopv1.Manifest{ToolProfile: loopv1.ToolProfileComputer, HelperTextLimitRunes: 100}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := l.runComputerTool(ctx, req, loopv1.ComputerOpStart, time.Second, func() bool { return true })
	if err != nil || got.Code != "helper_unavailable" || link.calls != 1 {
		t.Fatalf("refused start = %+v, %v, made %d calls", got, err, link.calls)
	}
}
