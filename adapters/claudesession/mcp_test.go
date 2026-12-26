package claudesession

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// postMCP sends a loopback request directly to the MCP HTTP handler and returns its status and reply.
func postMCP(t *testing.T, srv *server, path, token, body string) (status int, text string) {
	t.Helper()
	return postMCPWithContext(t.Context(), srv, path, token, body)
}

func postMCPWithContext(ctx context.Context, srv *server, path, token, body string) (status int, text string) {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://"+srv.listener.Addr().String()+path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:43211"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	srv.serveMCP(rec, req)
	return rec.Code, rec.Body.String()
}

// toolReply is the result of a tools/call reply: whether it is an error, and its first text.
func toolReply(t *testing.T, reply string) (isError bool, text string) {
	t.Helper()
	var r struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(reply), &r); err != nil {
		t.Fatalf("reply %q: %v", reply, err)
	}
	if len(r.Result.Content) == 0 {
		return r.Result.IsError, ""
	}
	return r.Result.IsError, r.Result.Content[0].Text
}

func TestToolCallThroughMCPReportsSearchForItsTurn(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id, err := h.srv.StartThread(context.Background(), ports.ThreadSpec{Cwd: h.cwd, DynamicTools: []ports.DynamicTool{{Name: "say", Description: "speak"}}})
	if err != nil {
		t.Fatal(err)
	}
	h.startTurn(id, "u1", "hi")
	f := h.runner.session(t, 0)
	f.send(lifecycle("u1", "started"))
	f.send(assistantTool("toolu_9", toolPrefix+"say"))
	nextEventKind(t, h.srv.Events(), ports.AgentTurnStarted)
	nextEventKind(t, h.srv.Events(), ports.AgentUserMessageCompleted)
	nextEventKind(t, h.srv.Events(), ports.AgentToolCallStarted)
	path := "/t/" + id
	body := func(meta string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"say","arguments":{"x":1}` + meta + `}}`
	}

	status, reply := postMCP(t, h.srv, path, h.srv.token, body(`,"_meta":{"claudecode/toolUseId":"toolu_9"}`))
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, reply)
	}
	if isErr, text := toolReply(t, reply); isErr || text != "ok" {
		t.Fatalf("tool reply error=%v text=%q", isErr, text)
	}
	calls := h.toolCalls()
	if len(calls) != 1 {
		t.Fatalf("calls %d, want 1", len(calls))
	}
	c := calls[0]
	var args map[string]int
	if c.ThreadID != id || c.TurnID != "u1" || c.CallID != "toolu_9" || c.Tool != "say" || c.Searched || c.SearchedNow || json.Unmarshal(c.Arguments, &args) != nil || args["x"] != 1 {
		t.Fatalf("call %+v", c)
	}
	// A call after a web search says so although nobody has read the event of the search.
	f.send(assistantTool("toolu_s", "WebSearch"))
	f.send(assistantTool("toolu_20", toolPrefix+"say"))
	if status, reply = postMCP(t, h.srv, path, h.srv.token, body(`,"_meta":{"claudecode/toolUseId":"toolu_20"}`)); status != http.StatusOK || !h.toolCalls()[1].Searched || !h.toolCalls()[1].SearchedNow {
		t.Fatalf("status %d: %s, calls %+v", status, reply, h.toolCalls())
	}

	status, reply = postMCP(t, h.srv, path, h.srv.token, body(""))
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, reply)
	}
	if isErr, text := toolReply(t, reply); !isErr || text != "missing tool use id" {
		t.Fatalf("call without a tool use id: error=%v text=%q", isErr, text)
	}
	if len(h.toolCalls()) != 2 {
		t.Fatal("a call without a tool use id reached the host handler")
	}

	if status, _ := postMCP(t, h.srv, path, "", body(`,"_meta":{"claudecode/toolUseId":"toolu_10"}`)); status != http.StatusUnauthorized {
		t.Fatalf("call without the token: status %d", status)
	}
	if status, _ := postMCP(t, h.srv, path, "wrong", body(`,"_meta":{"claudecode/toolUseId":"toolu_10"}`)); status != http.StatusUnauthorized {
		t.Fatalf("call with a wrong token: status %d", status)
	}
	if status, _ := postMCP(t, h.srv, "/t/no-such-thread", h.srv.token, body(`,"_meta":{"claudecode/toolUseId":"toolu_11"}`)); status != http.StatusNotFound {
		t.Fatalf("call to an unknown thread: status %d", status)
	}
	if len(h.toolCalls()) != 2 {
		t.Fatal("a refused request reached the host handler")
	}

	h.mu.Lock()
	h.result = ports.ToolResult{Success: false, Text: "no such record"}
	h.mu.Unlock()
	f.send(assistantTool("toolu_12", toolPrefix+"say"))
	nextEventKind(t, h.srv.Events(), ports.AgentToolCallStarted)
	_, reply = postMCP(t, h.srv, path, h.srv.token, body(`,"_meta":{"claudecode/toolUseId":"toolu_12"}`))
	if isErr, text := toolReply(t, reply); !isErr || text != "no such record" {
		t.Fatalf("refused tool result: error=%v text=%q", isErr, text)
	}
	if got := h.toolCalls(); len(got) != 3 || got[2].CallID != "toolu_12" {
		t.Fatalf("calls %+v", got)
	}

	f.send(resultLine("success", false, 1, 0, 0, 1))
	untilCompleted(t, h.srv.Events())
	h.startTurn(id, "u2", "next")
	h.ackOpening(f, "u2")
	f.send(assistantTool("toolu_new", toolPrefix+"say"))
	nextEventKind(t, h.srv.Events(), ports.AgentToolCallStarted)
	status, reply = postMCP(t, h.srv, path, h.srv.token, body(`,"_meta":{"claudecode/toolUseId":"toolu_new"}`))
	if got := h.toolCalls(); status != http.StatusOK || len(got) != 4 || got[3].TurnID != "u2" || !got[3].Searched || got[3].SearchedNow {
		t.Fatalf("search mark in the next turn: status %d, reply %s, calls %+v", status, reply, got)
	}
}

func TestToolUseBoundToFirstTurnAcrossRespawn(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id, err := h.srv.StartThread(t.Context(), ports.ThreadSpec{
		Cwd: h.cwd, DynamicTools: []ports.DynamicTool{{Name: "say"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.writeReadyJournal(id, "")
	call := func(toolUseID string, wantError bool) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"say","arguments":{},"_meta":{"claudecode/toolUseId":"` + toolUseID + `"}}}`
		status, reply := postMCP(t, h.srv, threadPathPrefix+id, h.srv.token, body)
		if isErr, _ := toolReply(t, reply); status != http.StatusOK || isErr != wantError {
			t.Fatalf("tool %s: status=%d error=%v wantError=%v", toolUseID, status, isErr, wantError)
		}
	}
	h.startTurn(id, "u1", "first")
	first := h.runner.session(t, 0)
	h.ackOpening(first, "u1")
	first.send(assistantTool("toolu_old", toolPrefix+"say"))
	nextEventKind(t, h.srv.Events(), ports.AgentToolCallStarted)
	call("toolu_old", false)
	call("toolu_old", false)
	first.send(resultLine("success", false, 1, 0, 0, 1))
	untilCompleted(t, h.srv.Events())

	h.startTurn(id, "u2", "second")
	h.ackOpening(first, "u2")
	call("toolu_old", true)
	first.die()
	untilCompleted(t, h.srv.Events())

	h.startTurn(id, "u3", "third")
	second := h.runner.session(t, 1)
	h.ackOpening(second, "u3")
	second.send(assistantTool("toolu_old", toolPrefix+"say"))
	second.send(assistantTool("toolu_new", toolPrefix+"say"))
	nextEventKind(t, h.srv.Events(), ports.AgentToolCallStarted)
	call("toolu_old", true)
	call("toolu_new", false)
	calls := h.toolCalls()
	if len(calls) != 3 || calls[0].CallID != "toolu_old" || calls[1].CallID != "toolu_old" ||
		calls[0].TurnID != "u1" || calls[1].TurnID != "u1" || calls[2].CallID != "toolu_new" || calls[2].TurnID != "u3" {
		t.Fatalf("unexpected tool calls: %+v", calls)
	}
}

func TestToolCallWaitsForStdoutAnnouncement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, id, f := toolCorrelationHarness(t)
		reply := postUnannouncedTool(t.Context(), h.srv, id)
		assertToolCallWaiting(t, h, reply)

		f.send(lifecycle("opening", "started"))
		f.send(assistantTool("toolu_pending", toolPrefix+"say"))
		got := waitValue(t, reply)
		if isErr, msg := toolReply(t, got); isErr || msg != "ok" {
			t.Fatalf("correlated reply: error=%v text=%q", isErr, msg)
		}
		calls := h.toolCalls()
		if len(calls) != 1 || calls[0].CallID != "toolu_pending" || calls[0].TurnID != "opening" {
			t.Fatalf("correlated calls: %+v", calls)
		}
	})
}

func TestToolCallCorrelationStopsWithRequestTurnOrServer(t *testing.T) {
	for _, reason := range []string{"deadline", "request cancellation", "turn ended", "server closed"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, id, f := toolCorrelationHarness(t)
				h.ackOpening(f, "opening")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				started := time.Now()
				reply := postUnannouncedTool(ctx, h.srv, id)
				assertToolCallWaiting(t, h, reply)
				switch reason {
				case "request cancellation":
					cancel()
				case "turn ended":
					f.send(resultLine("success", false, 1, 0, 0, 1))
					untilCompleted(t, h.srv.Events())
					h.startTurn(id, "next", "new turn")
					f.send(assistantTool("toolu_pending", toolPrefix+"say"))
				case "server closed":
					closeWithinTest(t, h.srv)
				}
				select {
				case got := <-reply:
					if reason != "request cancellation" {
						if isErr, _ := toolReply(t, got); !isErr {
							t.Fatalf("uncorrelated tool replied with success: %s", got)
						}
					}
				case <-time.After(toolCorrelationTimeout + time.Second):
					t.Fatal("uncorrelated tool did not return")
				}
				if len(h.toolCalls()) != 0 {
					t.Fatal("uncorrelated tool reached the host")
				}
				if reason == "deadline" && time.Since(started) != toolCorrelationTimeout {
					t.Fatalf("correlation returned after %s, want %s", time.Since(started), toolCorrelationTimeout)
				}
				if reason != "deadline" && time.Since(started) >= toolCorrelationTimeout {
					t.Fatal("correlation waited until its deadline instead of stopping")
				}
			})
		})
	}
}

func toolCorrelationHarness(t *testing.T) (*harness, string, *fakeSession) {
	t.Helper()
	h := newHarness(t, 20*time.Millisecond)
	id, err := h.srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: h.cwd, DynamicTools: []ports.DynamicTool{{Name: "say"}}})
	if err != nil {
		t.Fatal(err)
	}
	h.startTurn(id, "opening", "hi")
	return h, id, h.runner.session(t, 0)
}

func postUnannouncedTool(ctx context.Context, srv *server, id string) <-chan string {
	reply := make(chan string, 1)
	go func() {
		const body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"say","arguments":{},"_meta":{"claudecode/toolUseId":"toolu_pending"}}}`
		_, text := postMCPWithContext(ctx, srv, threadPathPrefix+id, srv.token, body)
		reply <- text
	}()
	return reply
}

func assertToolCallWaiting(t *testing.T, h *harness, reply <-chan string) {
	t.Helper()
	synctest.Wait()
	select {
	case got := <-reply:
		t.Fatalf("tool call returned before its announcement: %s", got)
	default:
	}
	if len(h.toolCalls()) != 0 {
		t.Fatal("tool call reached the host before its announcement")
	}
}

func TestUnknownMCPPathOnlyReturnsNotFoundWithValidBearer(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	for _, path := range []string{threadPathPrefix + id, threadPathPrefix + "missing", "/missing"} {
		for _, token := range []string{"", "wrong-token"} {
			status, _ := postMCP(t, h.srv, path, token, "{}")
			if status != http.StatusUnauthorized {
				t.Fatalf("unauthorized %s returned %d", path, status)
			}
		}
	}
	for _, path := range []string{threadPathPrefix + "missing", "/missing"} {
		status, _ := postMCP(t, h.srv, path, h.srv.token, "{}")
		if status != http.StatusNotFound {
			t.Fatalf("authorized unknown path %s returned %d", path, status)
		}
	}
}
