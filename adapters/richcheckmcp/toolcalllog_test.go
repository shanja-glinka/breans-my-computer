package richcheckmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	tools "github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
)

// syncBuffer is a log sink that a handler goroutine and the test can both touch.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) records(t *testing.T) []map[string]any {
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
		out = append(out, record)
	}
	return out
}

// observed serves rich_check behind the call log and returns a client and the records the log wrote.
func observed(t *testing.T, o Options) (*mcp.ClientSession, *syncBuffer) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	sink := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(sink, nil))
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	srv.AddReceivingMiddleware(ObserveCallsWith("test_surface", NewCatalog(tools.OpRichCheck), logger))
	Add(srv, o)
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, sink
}

func TestACallOfTheToolWritesOneEventWithItsOutcome(t *testing.T) {
	session, sink := observed(t, Options{})
	secret := "SECRET-TEXT-OF-THE-MESSAGE"
	bad := "```chart\n{\"mark\":\"bar\",\"data\":{\"values\":[{\"m\":\"a\",\"v\":1}]},\"encoding\":{\"x\":{\"field\":\"m\",\"type\":\"ordinal\"},\"y\":{\"field\":\"missing\",\"type\":\"quantitative\"}}}\n```"
	call(t, session, map[string]any{"markdown": secret})
	call(t, session, map[string]any{"markdown": secret + "\n\n" + bad})
	call(t, session, map[string]any{"markdown": secret, "work_id": "w"})

	records := sink.records(t)
	if len(records) != 3 {
		t.Fatalf("one record per call, got %d: %v", len(records), records)
	}
	want := []struct {
		outcome string
		issues  any
	}{{OutcomeOK, float64(0)}, {OutcomeOK, float64(1)}, {OutcomeRefused, nil}}
	for i, record := range records {
		if record[logging.EventKey] != EventAgentToolCall || record["level"] != "INFO" || record["surface"] != "test_surface" ||
			record["tool"] != tools.OpRichCheck || record["outcome"] != want[i].outcome {
			t.Fatalf("record %d: %v", i, record)
		}
		if d, ok := record["durationMs"].(float64); !ok || d < 0 {
			t.Fatalf("record %d has no duration: %v", i, record)
		}
		if got := record["issueCount"]; got != want[i].issues {
			t.Fatalf("record %d issueCount %v, want %v", i, got, want[i].issues)
		}
	}
	if raw, _ := json.Marshal(records); strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "missing") {
		t.Fatalf("the record carries the content of the call: %s", raw)
	}
}

// Review IMPL-078 F02: the name of a tool that the surface does not serve is the agent's own text, and no record carries a part of it.
func TestAnUnknownToolIsAnErrorAndItsNameIsNotLogged(t *testing.T) {
	session, sink := observed(t, Options{})
	for _, hostile := range []string{"PRIVATE_MESSAGE_123", "no such tool\nwith " + strings.Repeat("x", 200), tools.OpRichCheck + "_PRIVATE", ""} {
		_, _ = session.CallTool(t.Context(), &mcp.CallToolParams{Name: hostile})
	}
	records := sink.records(t)
	if len(records) != 4 {
		t.Fatalf("records %v", records)
	}
	for _, record := range records {
		if record["outcome"] != OutcomeError || record["tool"] != UnknownTool {
			t.Fatalf("record %v", record)
		}
	}
	if raw, _ := json.Marshal(records); strings.Contains(string(raw), "PRIVATE") || strings.Contains(string(raw), "such") || strings.Contains(string(raw), "xxx") {
		t.Fatalf("the record carries the name the agent asked for: %s", raw)
	}
}

func TestACatalogNamesOnlyItsOwnTools(t *testing.T) {
	var none *Catalog
	if got := none.loggedName(tools.OpRichCheck); got != UnknownTool {
		t.Fatalf("a nil catalog knows no tool: %q", got)
	}
	c := NewCatalog("known_tool")
	c.Add("later.tool")
	for name, want := range map[string]string{"known_tool": "known_tool", "later.tool": "later.tool", "known_tool2": UnknownTool, "": UnknownTool, "other": UnknownTool} {
		if got := c.loggedName(name); got != want {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
}

func TestOtherMethodsWriteNothing(t *testing.T) {
	session, sink := observed(t, Options{})
	if _, err := session.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if records := sink.records(t); len(records) != 0 {
		t.Fatalf("only tools/call is an event: %v", records)
	}
}
