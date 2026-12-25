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
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workparticipantmcp"
)

func TestStrictLoopHistoryAndSilentCompletion(t *testing.T) {
	for _, provider := range []string{"gemini", "deepseek"} {
		t.Run(provider, func(t *testing.T) {
			var calls atomic.Int32
			e := New(Config{Provider: provider, Principal: "person", APIKey: personKey, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				if provider == "gemini" {
					return reply(r, 200, `{"status":"completed","steps":[{"type":"thought","signature":"fixture-silent-signature"}]}`), nil
				}
				return reply(r, 200, deepSeekText("")), nil
			})})
			srv, err := e.Launch(t.Context(), ports.AgentServerSpec{Principal: "person", RequireTurnAcknowledgment: true})
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close() //nolint:errcheck // fixture
			server := srv.(*agentServer)
			if !server.SupportsProtectedWrites() {
				t.Fatal("strict server did not announce protection")
			}
			spec := ports.ThreadSpec{Cwd: t.TempDir()}
			if _, err := server.StartThread(t.Context(), spec); !errors.Is(err, ports.ErrNotStarted) {
				t.Fatalf("server accepted unprotected thread: %v", err)
			}
			gate := &fixtureGate{Context: t.Context()}
			thread, err := server.StartThread(gate, spec)
			if err != nil {
				t.Fatal(err)
			}
			turn, err := server.StartTurn(gate, thread, ports.TurnInput{ClientMessageID: "input", Text: "you may remain silent"})
			if err != nil {
				t.Fatal(err)
			}
			if err := server.AcknowledgeTurn(thread, turn); err != nil {
				t.Fatal(err)
			}
			events := awaitAgentTurn(t, server, turn)
			kinds := agentEventKinds(events)
			if events[len(events)-1].Status != "completed" || slices.Contains(kinds, ports.AgentMessageCompleted) {
				t.Fatalf("silence did not settle without a message: %+v", events)
			}
			history, err := server.ReadInputHistory(t.Context(), thread, spec.Cwd)
			if err != nil || len(history) != 1 || history[0].ClientMessageID != "input" || history[0].TurnStatus != "completed" {
				t.Fatalf("unexpected protected history: %+v (%v)", history, err)
			}
			if _, err := server.ReadInputHistory(t.Context(), thread, spec.Cwd+"-foreign"); !errors.Is(err, ports.ErrThreadNotFound) {
				t.Fatalf("thread history disclosed through another folder: %v", err)
			}
			restarted, err := e.Launch(t.Context(), ports.AgentServerSpec{Principal: "person"})
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close() //nolint:errcheck // fixture
			other := restarted.(*agentServer)
			if other.SupportsProtectedWrites() {
				t.Fatal("unprotected test server advertised a write gate")
			}
			if _, err := other.ReadInputHistory(t.Context(), thread, spec.Cwd); !errors.Is(err, ports.ErrThreadNotFound) {
				t.Fatalf("old history survived a restart: %v", err)
			}
			for _, schema := range []json.RawMessage{nil, json.RawMessage(`{"type":"object"}`)} {
				_, err := e.Run(t.Context(), ports.Turn{Principal: "person", UserPrompt: "strict final", OutputSchema: schema}, nil)
				if !errors.Is(err, errResponse) {
					t.Fatalf("one-shot turn accepted silence with schema %q: %v", schema, err)
				}
			}
			if calls.Load() != 3 {
				t.Fatalf("provider calls = %d, want 3", calls.Load())
			}
		})
	}
}

func TestProviderStatusUsesSafeTypedFailure(t *testing.T) {
	for _, provider := range []string{"gemini", "deepseek"} {
		for _, tc := range []struct {
			code int
			kind ports.ErrorKind
		}{
			{401, ports.ErrorKindAuthLost}, {403, ports.ErrorKindAuthLost}, {402, ports.ErrorKindBilling}, {429, ports.ErrorKindRateLimit},
		} {
			var calls atomic.Int32
			e := New(Config{Provider: provider, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				res := reply(r, tc.code, `{"error":{"message":"`+personKey+`"}}`)
				res.Header.Set("Retry-After", "120")
				return res, nil
			})})
			_, err := e.Run(t.Context(), ports.Turn{ProviderAPIKey: personKey, UserPrompt: "known request"}, nil)
			failure, ok := errors.AsType[*ports.ProviderFailure](err)
			if !ok || failure.Kind != tc.kind || strings.Contains(err.Error(), personKey) || calls.Load() != 1 || errors.Is(err, ports.ErrNotStarted) {
				t.Fatalf("%s HTTP %d returned %v (calls=%d)", provider, tc.code, err, calls.Load())
			}
			if tc.code == http.StatusTooManyRequests {
				limit, ok := errors.AsType[*ports.ProviderLimitError](err)
				if !ok || time.Until(limit.ResetAt) < time.Minute || time.Until(limit.ResetAt) > 2*time.Minute {
					t.Fatalf("rate limit had no usable reset: %v", err)
				}
			}
		}
	}
}

func TestWorkspaceNoneUsesRealParticipantCatalog(t *testing.T) {
	var seen atomic.Int32
	server, err := (workparticipantmcp.Factory{}).StartWithRoleTools(t.Context(), func(_ context.Context, _ ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		t.Error("unexpected native participant action")
		return ports.WorkParticipantResponse{}, nil
	}, func(_ context.Context, call ports.WorkRoleToolCall) (ports.WorkParticipantResponse, error) {
		seen.Add(1)
		if call.Name != "fixture" || call.Arguments["selection"] != "admitted" {
			t.Errorf("role tool got %+v", call)
		}
		return ports.WorkParticipantResponse{Status: "applied", Effect: "none", Message: "native tool result"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close() //nolint:errcheck // fixture
	var requests int
	e := New(Config{Provider: "gemini", Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		body := readRequest(t, r)
		assertContains(t, body, `"name":"work_prepare"`, `"name":"work_tool"`, `"name":"rich_check"`)
		if strings.Contains(body, server.Address()) || strings.Contains(body, server.Token()) {
			t.Fatal("private Work MCP authority crossed API transport")
		}
		if requests == 1 {
			return reply(r, 200, `{"status":"requires_action","steps":[{"type":"function_call","id":"role-1","name":"work_tool","arguments":{"name":"fixture","arguments":{"selection":"admitted"}}}]}`), nil
		}
		assertContains(t, body, "native tool result")
		return reply(r, 200, geminiText("Work complete")), nil
	})})
	in := ports.Turn{ProviderAPIKey: personKey, UserPrompt: "Work", WorkSkillMCPAddress: server.Address(), WorkSkillMCPToken: server.Token(), WorkSkillNames: workskillv1.SkillNamesV2()}
	profile := orch.WorkspaceProfile{Mode: workbridgev1.WorkspaceNone, NativeWorkSkills: true}
	for _, mode := range []string{workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite} {
		other := profile
		other.Mode = mode
		if report, err := e.ProbeWorkspace(t.Context(), t.TempDir(), mode, nil); err == nil || report.Passed() {
			t.Fatalf("unproven workspace mode %q was announced", mode)
		}
		if _, err := e.RunWorkspace(t.Context(), in, other, nil); !errors.Is(err, ports.ErrNotStarted) {
			t.Fatalf("workspace mode %q got %v", mode, err)
		}
	}
	out, err := e.RunWorkspace(t.Context(), in, profile, nil)
	if err != nil || out.RawText != "Work complete" || seen.Load() != 1 || requests != 2 {
		t.Fatalf("native Work did not complete: %v, output=%+v calls=%d requests=%d", err, out, seen.Load(), requests)
	}
}

func TestStrictFlashSearchUsesOnlyAQueryAndSameUsageBudget(t *testing.T) {
	var requests atomic.Int32
	e := New(Config{Provider: "deepseek", Principal: "person", APIKey: serviceKey, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		assertRequest(t, r, deepSeekHost, "/chat/completions", "Authorization", "Bearer "+personKey)
		body := readRequest(t, r)
		switch requests.Add(1) {
		case 1:
			assertContains(t, body, "private thread transcript", publicSearchName, "host_fixture")
			if strings.Contains(body, `"type":"deepseek_web_search"`) {
				t.Error("outer request mixed incompatible tool types")
			}
			return reply(r, 200, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"reasoning_content":"private reasoning","tool_calls":[{"id":"search-id","type":"function","function":{"name":"public_web_search","arguments":"{\"query\":\"Berlin public forecast\"}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`), nil
		case 2:
			assertContains(t, body, "Berlin public forecast", `"type":"deepseek_web_search"`, `"max_tokens":512`)
			for _, unwanted := range []string{"private thread transcript", "private instructions", "private reasoning", "host_fixture"} {
				if strings.Contains(body, unwanted) {
					t.Errorf("search included %q", unwanted)
				}
			}
			return reply(r, 200, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Public forecast","server_tool_calls":[{"calls":[{"type":"deepseek_web_search","status":"completed"}]}],"annotations":[{"url_citation":{"url":"https://example.test/berlin"}}]}}],"usage":{"prompt_tokens":20,"completion_tokens":8}}`), nil
		case 3:
			assertContains(t, body, `"max_tokens":32756`, "Public forecast", "https://example.test/berlin", "private reasoning", "host_fixture")
			return reply(r, 200, deepSeekText("Forecast with a source")), nil
		default:
			t.Error("search triggered more than one hosted request")
			return nil, errProvider
		}
	})})
	srv, err := e.Launch(t.Context(), ports.AgentServerSpec{
		Principal: "person", RequireTurnAcknowledgment: true, ToolCalls: func(context.Context, ports.ToolCall) ports.ToolResult {
			t.Error("a provider search call reached the host dynamic callback")
			return ports.ToolResult{}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close() //nolint:errcheck // fixture
	gate := &fixtureGate{Context: t.Context()}
	thread, err := srv.StartThread(gate, ports.ThreadSpec{
		Model: models.TestDeepSeekFlash, BaseInstructions: "private instructions", Config: map[string]any{"web_search": "live"},
		DynamicTools: []ports.DynamicTool{{Name: "host_fixture", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := srv.StartTurn(gate, thread, ports.TurnInput{ClientMessageID: "search", Text: "private thread transcript", ProviderAPIKey: personKey})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.(*agentServer).AcknowledgeTurn(thread, turn); err != nil {
		t.Fatal(err)
	}
	events := awaitAgentTurn(t, srv, turn)
	var usage *ports.AgentUsage
	for _, ev := range events {
		if ev.Kind == ports.AgentTokenUsage {
			usage = ev.Usage
		}
	}
	if requests.Load() != 3 || events[len(events)-1].Status != "completed" || usage == nil || usage.OutputTokens != 16 || usage.InputTokens != 40 {
		t.Fatalf("nested search result: requests=%d events=%+v usage=%+v", requests.Load(), events, usage)
	}
}
