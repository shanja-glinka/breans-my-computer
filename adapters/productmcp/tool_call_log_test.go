package productmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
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

// TestEveryProductListenerLogsItsToolCalls pins the observability of the product tools: a call of rich_check or of a read on any
// listener writes one agent_tool_call record (surface, tool, outcome, durationMs) and nothing of the arguments.
func TestEveryProductListenerLogsItsToolCalls(t *testing.T) {
	sink := captureDefaultLog(t)
	read := func(context.Context, producttools.Call) (producttools.Result, error) {
		return producttools.Result{}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	chat, err := (Factory{}).Start(ctx, read)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chat.Close() })
	only, err := (Factory{}).StartRichCheck(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = only.Close() })
	main, err := (Factory{}).StartWork(ctx, "", "", read)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = main.Close() })
	for surface, session := range map[string]ports.ToolSession{"product": chat, "product_rich_check": only, "product_work": main} {
		cs := connectMCP(t, session.Address(), session.Token())
		callWorkerTool(t, cs, producttools.OpRichCheck, map[string]any{"markdown": "SECRET message text"})
		calls := sink.toolCalls(t)
		last := calls[len(calls)-1]
		if last["surface"] != surface || last["tool"] != producttools.OpRichCheck || last["outcome"] != "ok" || last["level"] != "INFO" ||
			last["issueCount"] != float64(0) || last["durationMs"] == nil {
			t.Fatalf("%s: record %v", surface, last)
		}
	}
	cs := connectMCP(t, chat.Address(), chat.Token())
	callWorkerTool(t, cs, "list_resources", map[string]any{})
	calls := sink.toolCalls(t)
	if last := calls[len(calls)-1]; last["surface"] != "product" || last["tool"] != "list_resources" || last["outcome"] != "ok" {
		t.Fatalf("a read is logged too: %v", last)
	}
	for _, call := range calls {
		if raw, _ := json.Marshal(call); strings.Contains(string(raw), "SECRET") {
			t.Fatalf("the message is in the log: %s", raw)
		}
	}
}
