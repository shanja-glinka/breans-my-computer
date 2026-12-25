package workparticipantmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// logSink collects the JSON records of the default logger while a test runs.
type logSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

// captureDefaultLog makes the default logger write JSON into the returned sink until the test ends. It must not be used by a parallel
// test: the default logger is the one of the process.
func captureDefaultLog(t *testing.T) *logSink {
	t.Helper()
	sink := &logSink{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(sink, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return sink
}

// toolCalls returns the agent_tool_call records written so far.
func (s *logSink) toolCalls(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(s.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if record["event"] == "agent_tool_call" {
			out = append(out, record)
		}
	}
	return out
}

// TestTheWorkSkillsAndRichCheckLogTheirCalls pins the observability of the Work tools: a skill and rich_check each write one
// agent_tool_call record on the participant surface, a refused skill call says outcome refused, and nothing of the arguments is in it.
func TestTheWorkSkillsAndRichCheckLogTheirCalls(t *testing.T) {
	sink := captureDefaultLog(t)
	call := func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		return ports.WorkParticipantResponse{Status: "pending", Effect: "none"}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	server, err := (Factory{}).Start(ctx, call)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = server.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "work-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	for _, c := range []struct {
		tool    string
		args    map[string]any
		outcome string
	}{
		{producttools.OpRichCheck, map[string]any{"markdown": "SECRET message text"}, "ok"},
		{workskillv1.OperationWorkList, map[string]any{"request_id": "r1", "kind": "items"}, "ok"},
		{workskillv1.OperationWorkList, map[string]any{"request_id": "", "kind": "items"}, "refused"},
	} {
		if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args}); err != nil {
			t.Fatal(err)
		}
		calls := sink.toolCalls(t)
		last := calls[len(calls)-1]
		if last["surface"] != "work_participant" || last["tool"] != c.tool || last["outcome"] != c.outcome || last["level"] != "INFO" || last["durationMs"] == nil {
			t.Fatalf("%s: record %v", c.tool, last)
		}
	}
	for _, record := range sink.toolCalls(t) {
		if raw, _ := json.Marshal(record); strings.Contains(string(raw), "SECRET") {
			t.Fatalf("the message is in the log: %s", raw)
		}
	}
}
