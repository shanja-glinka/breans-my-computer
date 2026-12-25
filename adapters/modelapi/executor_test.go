package modelapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	personKey  = "fixture-turn-key"
	serviceKey = "fixture-local-key"
	localToken = "fixture-local-tool-token"
)

func TestCredentialBoundaryAndStructuredOutput(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://other.invalid/")
	t.Setenv("OPENAI_API_KEY", "fixture-other-key")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Custom-Private: fixture-other-value")
	t.Setenv("GOOGLE_API_KEY", "fixture-other-google-key")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "https://other.invalid/")
	for _, provider := range []string{"gemini", "deepseek"} {
		t.Run(provider, func(t *testing.T) {
			var calls, start, first int
			wantKey := personKey
			e := New(Config{Provider: provider, Principal: "person", APIKey: serviceKey, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				body := readRequest(t, r)
				if strings.Contains(body, wantKey) || strings.Contains(body, "fixture-other-") || r.Header.Get("X-Custom-Private") != "" {
					t.Fatal("configured credential or unrelated environment crossed into provider input")
				}
				if start != calls {
					t.Fatal("provider request did not emit start before initial send")
				}
				if provider == "gemini" {
					assertRequest(t, r, geminiHost, "/v1beta/interactions", "X-Goog-Api-Key", wantKey)
					assertContains(t, body, `"store":false`, `"model":"`+models.TestNeon+`"`, `"mime_type":"application/json"`, "user request", "system instruction")
					return reply(r, 200, geminiText(`{"answer":"ok"}`)), nil
				}
				assertRequest(t, r, deepSeekHost, "/chat/completions", "Authorization", "Bearer "+wantKey)
				assertContains(t, body, `"model":"`+models.TestDeepSeekFlash+`"`, `"type":"json_object"`, "user request", "system instruction")
				return reply(r, 200, deepSeekText(`{"answer":"ok"}`)), nil
			})})
			caps, err := e.Probe(t.Context())
			if err != nil || caps.Executor != provider || caps.Login != ports.LoginPresent || calls != 0 {
				t.Fatalf("unexpected offline probe: %+v, %v", caps, err)
			}
			turn := ports.Turn{
				Principal: "person", ProviderAPIKey: personKey, UserPrompt: "user request", SystemPrompt: "system instruction",
				OutputSchema: json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`),
				Lifecycle:    &ports.TurnLifecycle{Started: func() { start++ }, FirstOutput: func() { first++ }},
			}
			result, err := e.Run(t.Context(), turn, nil)
			if err != nil || string(result.Output) != `{"answer":"ok"}` || result.ReportedModel == "" || result.Usage == nil ||
				!result.Usage.Complete || result.Usage.InputTokens != 7 || result.Usage.CachedTokens != 3 || result.Usage.OutputTokens != 4 ||
				result.Usage.ContextTokens != 10 || calls != 1 || first != 1 {
				t.Fatalf("unexpected structured result: %+v usage=%+v err=%v first=%d", result, result.Usage, err, first)
			}
			wantKey = serviceKey
			turn.ProviderAPIKey = ""
			if _, err := e.Run(t.Context(), turn, nil); err != nil {
				t.Fatal(err)
			}
			for _, wrong := range []ports.Turn{
				{Principal: "someone-else"},
				{Principal: "person", CrossPerson: true},
				{Principal: "person", ProviderAPIKey: " "},
				{Principal: "person", Mode: ports.TurnResume, NativeHandle: "old-provider-session"},
				{Principal: "person", Model: "unrecognized-model"},
			} {
				if _, err := e.Run(t.Context(), wrong, nil); !errors.Is(err, ports.ErrNotStarted) {
					t.Fatalf("expected unsent refusal, got %v", err)
				}
			}
			if calls != 2 {
				t.Fatalf("provider was called for an inadmissible turn: %d", calls)
			}
		})
	}
}

func TestNativeToolLoop(t *testing.T) {
	for _, m := range models.All() {
		if m.State != models.StateCurrent || (m.Executor != "gemini" && m.Executor != "deepseek") {
			continue
		}
		for _, effort := range m.Efforts {
			t.Run(m.ID+"/"+effort, func(t *testing.T) {
				testNativeToolLoop(t, m.Executor, m.ID, effort)
			})
		}
	}
}

func testNativeToolLoop(t *testing.T, provider, model, effort string) {
	t.Helper()
	address, count := toolServer(t)
	var calls int
	e := New(Config{Provider: provider, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		body := readRequest(t, r)
		assertContains(t, body, `"model":"`+model+`"`)
		if provider == "gemini" {
			assertContains(t, body, `"thinking_level":"`+effort+`"`)
		} else {
			assertContains(t, body, `"reasoning_effort":"`+effort+`"`, `"thinking":{"type":"enabled"}`)
		}
		if strings.Contains(body, localToken) || strings.Contains(body, address) || strings.Contains(body, "ungranted_tool") {
			t.Fatal("attempt tool authority or ungranted tool was disclosed")
		}
		assertContains(t, body, "read_message", "list_resources", "read_attachment")
		if calls == 1 && provider == "gemini" {
			return reply(r, 200, `{"status":"requires_action","steps":[{"type":"thought","signature":"fixture-signature"},{"type":"function_call","id":"call-1","name":"read_message","arguments":{"messageId":"m"}}],"usage":{"total_input_tokens":10,"total_cached_tokens":3,"total_output_tokens":2,"total_thought_tokens":2}}`), nil
		}
		if calls == 1 {
			return reply(r, 200, `{"model":"`+model+`","choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"reasoning_content":"fixture-private-reasoning","tool_calls":[{"id":"call-1","type":"function","function":{"name":"read_message","arguments":"{\"messageId\":\"m\"}"}}]}}],"usage":{"prompt_tokens":10,"prompt_cache_hit_tokens":3,"completion_tokens":4}}`), nil
		}
		if calls != 2 || count.Load() != 1 {
			t.Fatalf("provider calls %d; MCP callbacks %d", calls, count.Load())
		}
		if provider == "gemini" {
			assertContains(t, body, `"store":false`, `"signature":"fixture-signature"`, `"call_id":"call-1"`, "admitted resource content")
			return reply(r, 200, strings.Replace(geminiText("answer after MCP"), models.TestCarbon, model, 1)), nil
		}
		assertContains(t, body, `"reasoning_content":"fixture-private-reasoning"`, `"tool_call_id":"call-1"`, "admitted resource content")
		return reply(r, 200, strings.Replace(deepSeekText("answer after MCP"), models.TestDeepSeekPro, model, 1)), nil
	})})
	out, err := e.Run(t.Context(), ports.Turn{
		Model: model, Effort: effort, ProviderAPIKey: personKey, UserPrompt: "read a message", Tools: producttools.Catalog, MCPAddress: address, MCPToken: localToken,
	}, nil)
	if err != nil || calls != 2 || count.Load() != 1 || out.RawText != "answer after MCP" || out.Model != model || out.ReportedModel != model || out.Usage == nil || !out.Usage.Complete || out.Usage.Model != model || out.Usage.InputTokens != 14 || out.Usage.OutputTokens != 8 {
		t.Fatalf("unexpected turn output: %+v usage=%+v err=%v provider calls=%d tool calls=%d", out, out.Usage, err, calls, count.Load())
	}
}

func TestUnadmittedToolRefusedBeforeAnyBatchEffect(t *testing.T) {
	address, count := toolServer(t)
	e := New(Config{Provider: "gemini", Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		return reply(r, 200, `{"status":"requires_action","steps":[{"type":"function_call","id":"one","name":"read_message","arguments":{"messageId":"m"}},{"type":"function_call","id":"two","name":"ungranted_tool","arguments":{}}]}`), nil
	})})
	_, err := e.Run(t.Context(), ports.Turn{
		ProviderAPIKey: personKey, UserPrompt: "read a message", Tools: producttools.Catalog, MCPAddress: address, MCPToken: localToken,
	}, nil)
	if !errors.Is(err, errTools) || errors.Is(err, ports.ErrNotStarted) || count.Load() != 0 {
		t.Fatalf("err=%v, tool invocations=%d", err, count.Load())
	}
}

func TestProviderErrorDoesNotRetryOrLeak(t *testing.T) {
	for _, provider := range []string{"gemini", "deepseek"} {
		t.Run(provider, func(t *testing.T) {
			for _, status := range []int{302, 429, 500} {
				var calls int
				e := New(Config{Provider: provider, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					res := reply(r, status, `{"error":{"message":"`+personKey+`"}}`)
					res.Header.Set("Location", "https://other.invalid/receiver")
					return res, nil
				})})
				_, err := e.Run(t.Context(), ports.Turn{ProviderAPIKey: personKey, UserPrompt: "request"}, nil)
				if !errors.Is(err, errProvider) || errors.Is(err, ports.ErrNotStarted) || strings.Contains(err.Error(), personKey) || calls != 1 {
					t.Fatalf("status %d yielded err=%v provider calls=%d", status, err, calls)
				}
			}
		})
	}
}

func TestCancellationDuringRequestKeepsSendUncertainty(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e := New(Config{Provider: "deepseek", Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		cancel()
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(time.Second):
			t.Error("provider context was not cancelled")
			return nil, errProvider
		}
	})})
	_, err := e.Run(ctx, ports.Turn{ProviderAPIKey: personKey, UserPrompt: "request"}, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("expected cancelled possible send, got %v", err)
	}
}

func TestGeminiImageUsesSameKeyAndOnlyAdmittedPrompt(t *testing.T) {
	var imageBytes bytes.Buffer
	if err := jpeg.Encode(&imageBytes, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	var calls int
	imageJSON := fmt.Sprintf(`{"status":"completed","model":%q,"steps":[{"type":"model_output","content":[{"type":"image","mime_type":"image/jpeg","data":%q}]}],"usage":{"total_input_tokens":10,"total_output_tokens":2}}`, GeminiImageModel, base64.StdEncoding.EncodeToString(imageBytes.Bytes()))
	e := New(Config{Provider: "gemini", Principal: "person", APIKey: serviceKey, Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		assertRequest(t, r, geminiHost, "/v1beta/interactions", "X-Goog-Api-Key", personKey)
		body := readRequest(t, r)
		assertContains(t, body, GeminiImageModel, `"store":false`, `"type":"image"`, `"image_size":"1K"`, `"input":"Create an image of a puppy."`)
		if strings.Contains(body, "private transcript") || strings.Contains(body, "system instructions") || strings.Contains(body, `"tools":`) {
			t.Fatal("image provider received unrelated conversation input or tools")
		}
		return reply(r, 200, imageJSON), nil
	})})
	out, err := e.Run(t.Context(), ports.Turn{
		Principal: "person", ProviderAPIKey: personKey, ImagePrompt: "Create an image of a puppy.",
		UserPrompt: "private transcript", SystemPrompt: "system instructions",
	}, nil)
	if err != nil || out.Model != GeminiImageModel || out.ReportedModel != GeminiImageModel || out.Usage == nil || out.Usage.Model != GeminiImageModel || !out.Usage.Complete || !out.Usage.IncludesImageGeneration || calls != 1 {
		t.Fatalf("image turn result=%+v err=%v calls=%d", out, err, calls)
	}
	if len(out.GeneratedImage) == 0 || len(out.GeneratedImage) > attachment.GeneratedImageLimit || http.DetectContentType(out.GeneratedImage) != "image/jpeg" {
		t.Fatal("image turn did not return a bounded JPEG")
	}
	payload, _, _ := strings.Cut(imageJSON, ",\"usage\":")
	for _, suffix := range []string{"}", ",\"usage\":{\"total_input_tokens\":10}}"} {
		imageJSON = payload + suffix
		incomplete, err := e.Run(t.Context(), ports.Turn{
			Principal: "person", ProviderAPIKey: personKey, ImagePrompt: "Create an image of a puppy.",
		}, nil)
		if err != nil || len(incomplete.GeneratedImage) == 0 || incomplete.Usage == nil ||
			incomplete.Usage.Complete || !incomplete.Usage.IncludesImageGeneration {
			t.Fatalf("unmetered image lost its usage marker: %+v err=%v", incomplete.Usage, err)
		}
	}
}

func toolServer(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	for _, name := range []string{"read_message", "list_resources", "read_attachment", "ungranted_tool"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			calls.Add(1)
			if req.Params.Name != "read_message" || !bytes.Contains(req.Params.Arguments, []byte(`"messageId":"m"`)) {
				t.Errorf("unexpected native call %+v", req.Params)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "admitted resource content"}}}, nil
		})
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer "+localToken {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	return httpServer.URL + "/mcp", calls
}

func readRequest(t *testing.T, r *http.Request) string {
	t.Helper()
	defer r.Body.Close() //nolint:errcheck // fixture
	data, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertRequest(t *testing.T, r *http.Request, host, path, header, value string) {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.Scheme != "https" || r.URL.Host != host || r.URL.Path != path || r.Header.Get(header) != value {
		t.Fatalf("unexpected provider request routing: %s %s %s", r.Method, r.URL.Host, r.URL.Path)
	}
}

func assertContains(t *testing.T, content string, expected ...string) {
	t.Helper()
	for _, word := range expected {
		if !strings.Contains(content, word) {
			t.Errorf("expected fixture value %q in provider request %s", word, content)
		}
	}
}

func reply(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func geminiText(message string) string {
	return fmt.Sprintf(`{"status":"completed","model":"`+models.TestCarbon+`","steps":[{"type":"model_output","content":[{"type":"text","text":%q}]}],"usage":{"total_input_tokens":10,"total_cached_tokens":3,"total_output_tokens":2,"total_thought_tokens":2}}`, message)
}

func deepSeekText(message string) string {
	return fmt.Sprintf(`{"model":"`+models.TestDeepSeekPro+`","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%q,"reasoning_content":"fixture-private-reasoning"}}],"usage":{"prompt_tokens":10,"prompt_cache_hit_tokens":3,"completion_tokens":4}}`, message)
}
