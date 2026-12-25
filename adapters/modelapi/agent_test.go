package modelapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker/clipolicy"
)

type fixtureGate struct {
	context.Context
	ops            []string
	refuse         bool
	expire         bool
	failAfterWrite bool
}

var errTestGate = errors.New("fixture write refused")

func (g *fixtureGate) LoopWrite(op string, size int, write func(time.Time) (int, error)) error {
	g.ops = append(g.ops, op)
	if g.refuse {
		return errTestGate
	}
	deadline := time.Now().Add(time.Second)
	if g.expire {
		deadline = time.Now().Add(-time.Second)
	}
	n, err := write(deadline)
	if err != nil {
		return err
	}
	if n != size || n < 1 || g.failAfterWrite {
		return errTestGate
	}
	return nil
}

func TestAgentAdmitsThenAcknowledgesBeforeSendingAndMediatesDynamicTools(t *testing.T) {
	var sends atomic.Int32
	called := make(chan ports.ToolCall, 1)
	e := New(Config{Provider: "deepseek", Principal: "person", APIKey: serviceKey, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		stage := sends.Add(1)
		body := readRequest(t, r)
		assertContains(t, body, `"type":"function"`, `"name":"read_fixture"`)
		if strings.Contains(body, publicSearchName) {
			t.Error("provider received a search tool without permission")
		}
		assertRequest(t, r, deepSeekHost, "/chat/completions", "Authorization", "Bearer "+personKey)
		switch stage {
		case 1:
			assertContains(t, body, "first user text")
			return reply(r, 200, `{"model":"`+models.TestDeepSeekFlash+`","choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"reasoning_content":"private fixture reasoning","tool_calls":[{"id":"call-1","type":"function","function":{"name":"read_fixture","arguments":"{\"id\":\"a\"}"}}]}}],"usage":{"prompt_tokens":10,"prompt_cache_hit_tokens":3,"completion_tokens":4}}`), nil
		case 2:
			assertContains(t, body, "bounded fixture tool result", "private fixture reasoning")
			return reply(r, 200, deepSeekText("first answer")), nil
		case 3:
			assertContains(t, body, "first answer", "first user text", "second user text")
			if strings.Contains(body, "bounded fixture tool result") || strings.Contains(body, "private fixture reasoning") {
				t.Error("internal provider or tool context was retained across logical turns")
			}
			return reply(r, 200, deepSeekText("second answer")), nil
		default:
			t.Error("unexpected provider send")
			return nil, errProvider
		}
	})})
	server, err := e.Launch(t.Context(), ports.AgentServerSpec{
		Principal: "person", RequireTurnAcknowledgment: true,
		ToolCalls: func(_ context.Context, call ports.ToolCall) ports.ToolResult {
			called <- call
			return ports.ToolResult{Success: true, Text: "bounded fixture tool result"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close() //nolint:errcheck // fixture
	gate := &fixtureGate{Context: t.Context()}
	spec := ports.ThreadSpec{Model: models.TestDeepSeekFlash, ApprovalPolicy: "never", DynamicTools: []ports.DynamicTool{{
		Name: "read_fixture", Description: "A fixture host tool", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`),
	}}}
	thread, err := server.StartThread(gate, spec)
	if err != nil || thread == "" {
		t.Fatalf("start thread: %q, %v", thread, err)
	}
	input := ports.TurnInput{ClientMessageID: "input1", Text: "first user text", ProviderAPIKey: personKey}
	gate.refuse = true
	if _, err := server.StartTurn(gate, thread, input); !errors.Is(err, errTestGate) {
		t.Fatalf("write refusal lost: %v", err)
	}
	if messages, err := server.UserMessages(t.Context(), thread); err != nil || len(messages) != 0 || sends.Load() != 0 {
		t.Fatal("refused input was queued, or provider called")
	}
	gate.refuse = false
	gate.expire = true
	if _, err := server.StartTurn(gate, thread, input); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline write refusal lost: %v", err)
	}
	gate.expire = false
	turn, err := server.StartTurn(gate, thread, input)
	if err != nil || turn == "" {
		t.Fatalf("start turn: %q, %v", turn, err)
	}
	if sends.Load() != 0 {
		t.Fatal("provider received turn before durable host acknowledgment")
	}
	if _, err := server.SteerTurn(t.Context(), thread, turn, ports.TurnInput{}); !errors.Is(err, ports.ErrSteerUnsupported) {
		t.Fatalf("active SDK steer did not preserve the active turn: %v", err)
	}
	messages, err := server.UserMessages(t.Context(), thread)
	if err != nil || len(messages) != 1 || messages[0].ClientMessageID != input.ClientMessageID || messages[0].TurnStatus != "inProgress" {
		t.Fatalf("admitted input history %+v: %v", messages, err)
	}
	if err := server.(*agentServer).AcknowledgeTurn(thread, turn); err != nil {
		t.Fatal(err)
	}
	events := awaitAgentTurn(t, server, turn)
	want := []ports.AgentEventKind{ports.AgentTurnStarted, ports.AgentUserMessageCompleted, ports.AgentToolCallStarted, ports.AgentToolCallCompleted, ports.AgentTokenUsage, ports.AgentMessageCompleted, ports.AgentTurnCompleted}
	if !slices.Equal(want, agentEventKinds(events)) || events[4].Usage.OutputTokens != 8 || events[5].Text != "first answer" || events[len(events)-1].Status != "completed" {
		t.Fatalf("unexpected agent events: %+v", events)
	}
	select {
	case call := <-called:
		if call.ThreadID != thread || call.TurnID != turn || call.CallID != "call-1" || call.Tool != "read_fixture" || string(call.Arguments) != `{"id":"a"}` {
			t.Fatalf("dynamic call did not retain the admitted identity: %+v", call)
		}
	default:
		t.Fatal("dynamic tool was never called")
	}
	if err := server.ResumeThread(gate, thread, spec); err != nil {
		t.Fatal(err)
	}
	input.ClientMessageID, input.Text = "input2", "second user text"
	second, err := server.StartTurn(gate, thread, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.(*agentServer).AcknowledgeTurn(thread, second); err != nil {
		t.Fatal(err)
	}
	events = awaitAgentTurn(t, server, second)
	if sends.Load() != 3 || events[len(events)-1].Status != "completed" ||
		!slices.Equal(gate.ops, []string{loopv1.WriteThreadStart, loopv1.WriteTurnStart, loopv1.WriteTurnStart, loopv1.WriteTurnStart, loopv1.WriteThreadResume, loopv1.WriteTurnStart}) {
		t.Fatalf("provider sends %d, events %+v, write sequence %v", sends.Load(), events, gate.ops)
	}
	restart, err := e.Launch(t.Context(), ports.AgentServerSpec{Principal: "person", ToolCalls: func(context.Context, ports.ToolCall) ports.ToolResult {
		return ports.ToolResult{}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer restart.Close() //nolint:errcheck // fixture
	if err := restart.ResumeThread(t.Context(), thread, spec); !errors.Is(err, ports.ErrThreadNotFound) {
		t.Fatalf("the old thread survived server restart: %v", err)
	}
}

func TestLoopFailureAfterQueueWriteCancelsBeforeProvider(t *testing.T) {
	var contacted atomic.Bool
	e := New(Config{Provider: "gemini", Principal: "person", APIKey: serviceKey, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		contacted.Store(true)
		return reply(r, 200, geminiText("not expected")), nil
	})})
	server, err := e.Launch(t.Context(), ports.AgentServerSpec{Principal: "person", RequireTurnAcknowledgment: true})
	if err != nil {
		t.Fatal(err)
	}
	gate := &fixtureGate{Context: t.Context()}
	thread, err := server.StartThread(gate, ports.ThreadSpec{})
	if err != nil {
		t.Fatal(err)
	}
	gate.failAfterWrite = true
	if _, err := server.StartTurn(gate, thread, ports.TurnInput{ClientMessageID: "admitted", Text: "accepted after write"}); !errors.Is(err, errTestGate) {
		t.Fatalf("expected unacknowledged write: %v", err)
	}
	messages, err := server.UserMessages(t.Context(), thread)
	if err != nil || len(messages) != 1 || messages[0].ClientMessageID != "admitted" {
		t.Fatalf("queued input identity must stay queryable: %+v (%v)", messages, err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if contacted.Load() {
		t.Fatal("provider was contacted for a turn the host could not acknowledge")
	}
}

func TestDeepSeekPublicSearchRequiresPermissionAndCompatibleTurn(t *testing.T) {
	for _, tc := range []struct {
		name, model                      string
		allowed, tools, structured, want bool
	}{
		{name: "permission", model: models.TestDeepSeekFlash, allowed: true, want: true},
		{name: "without permission", model: models.TestDeepSeekFlash},
		{name: "product tools stay selected", model: models.TestDeepSeekFlash, allowed: true, tools: true},
		{name: "structured output stays selected", model: models.TestDeepSeekFlash, allowed: true, structured: true},
		{name: "pro cannot use flash search", model: models.TestDeepSeekPro, allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.allowed {
				ctx = clipolicy.WithWebSearch(ctx)
			}
			turn := ports.Turn{Model: tc.model, UserPrompt: "look up public facts", ProviderAPIKey: personKey}
			if tc.tools {
				turn.MCPAddress, _ = toolServer(t)
				turn.Tools, turn.MCPToken = "product-read-v1", localToken
			}
			answer := "public answer"
			if tc.structured {
				turn.OutputSchema = json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`)
				answer = `{"answer":"public answer"}`
			}
			e := New(Config{Provider: "deepseek", Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				body := readRequest(t, r)
				if sent := strings.Contains(body, `"type":"deepseek_web_search"`); sent != tc.want {
					t.Errorf("search included %t, want %t", sent, tc.want)
				}
				if sent := strings.Contains(body, `"response_format":{"type":"json_object"}`); sent != tc.structured {
					t.Errorf("JSON object format included %t, want %t", sent, tc.structured)
				}
				return reply(r, 200, deepSeekText(answer)), nil
			})})
			out, err := e.Run(ctx, turn, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.structured && string(out.Output) != answer {
				t.Fatalf("structured answer was not preserved: %s", out.Output)
			}
		})
	}
}

func awaitAgentTurn(t *testing.T, server ports.AgentServer, turn string) []ports.AgentEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var events []ports.AgentEvent
	for {
		select {
		case ev, ok := <-server.Events():
			if !ok {
				t.Fatal("agent event stream exited early")
			}
			if ev.TurnID != turn {
				t.Fatalf("cross-turn event: %+v", ev)
			}
			events = append(events, ev)
			if ev.Kind == ports.AgentTurnCompleted {
				return events
			}
		case <-ctx.Done():
			t.Fatal("agent turn did not complete")
			return nil
		}
	}
}

func agentEventKinds(events []ports.AgentEvent) []ports.AgentEventKind {
	out := make([]ports.AgentEventKind, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.Kind)
	}
	return out
}
