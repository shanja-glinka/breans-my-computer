package richcheckmcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	tools "github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// connect serves one server with the tool and returns a client of it.
func connect(t *testing.T, o Options) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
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
	return session
}

type answer struct {
	OK     bool `json:"ok"`
	Issues []struct {
		Code  string `json:"code"`
		Path  string `json:"path"`
		Line  int    `json:"line"`
		Chart int    `json:"chart"`
	} `json:"issues"`
	NotificationText string `json:"notificationText"`
	Sheet            *struct {
		OK       bool `json:"ok"`
		Problems []struct {
			Code string `json:"code"`
			Path string `json:"path"`
		} `json:"problems"`
	} `json:"sheet"`
}

func call(t *testing.T, s *mcp.ClientSession, args map[string]any) (*mcp.CallToolResult, answer) {
	t.Helper()
	res, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: tools.OpRichCheck, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var out answer
	if !res.IsError {
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatalf("answer %s: %v", res.Content[0].(*mcp.TextContent).Text, err)
		}
	}
	return res, out
}

func TestTheToolIsOneReadOnlyToolWithAStrictSchema(t *testing.T) {
	for name, o := range map[string]Options{"messages": {}, "work": {Sheet: true}} {
		t.Run(name, func(t *testing.T) {
			listed, err := connect(t, o).ListTools(t.Context(), nil)
			if err != nil || len(listed.Tools) != 1 {
				t.Fatalf("tools %v, err %v", listed, err)
			}
			tool := listed.Tools[0]
			raw, _ := json.Marshal(tool.InputSchema)
			var schema struct {
				Additional bool           `json:"additionalProperties"`
				Properties map[string]any `json:"properties"`
				Required   []string       `json:"required"`
			}
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			_, hasSheet := schema.Properties["sheet"]
			if tool.Name != tools.OpRichCheck || schema.Additional || hasSheet != o.Sheet || schema.Properties["markdown"] == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatalf("tool %+v schema %s", tool, raw)
			}
			if o.Sheet == (len(schema.Required) != 0) {
				t.Fatalf("required %v with a window %v", schema.Required, o.Sheet)
			}
			if strings.Contains(tool.Description, "sheet") != o.Sheet {
				t.Fatalf("the description of a surface %v: %q", o.Sheet, tool.Description)
			}
		})
	}
}

func TestTheToolAnswersASpoilerAndAChartThatFails(t *testing.T) {
	s := connect(t, Options{})
	_, out := call(t, s, map[string]any{"markdown": "Answer: ||42||."})
	if !out.OK || len(out.Issues) != 0 || out.NotificationText != "Answer: \u283f\u283f\u283f\u283f\u283f\u283f." {
		t.Fatalf("spoiler: %+v", out)
	}
	bad := "```chart\n{\"mark\":\"bar\",\"data\":{\"values\":[{\"m\":\"a\",\"v\":1}]},\"encoding\":{\"x\":{\"field\":\"m\",\"type\":\"ordinal\"},\"y\":{\"field\":\"missing\",\"type\":\"quantitative\"}}}\n```"
	res, out := call(t, s, map[string]any{"markdown": "text\n\n" + bad})
	if res.IsError || out.OK || len(out.Issues) != 1 || out.Issues[0].Code != "field" || out.Issues[0].Path != "encoding.y.field" || out.Issues[0].Line != 3 || out.Issues[0].Chart != 1 {
		t.Fatalf("a failing chart is a report, not an error: %+v", out)
	}
}

func TestTheToolRefusesFiveChartsAndTellsWhichOne(t *testing.T) {
	chart := "```chart\n{\"mark\":\"bar\",\"data\":{\"values\":[{\"m\":\"a\",\"v\":1}]},\"encoding\":{\"x\":{\"field\":\"m\",\"type\":\"ordinal\"},\"y\":{\"field\":\"v\",\"type\":\"quantitative\"}}}\n```\n\n"
	_, out := call(t, connect(t, Options{}), map[string]any{"markdown": strings.Repeat(chart, 5)})
	if out.OK || len(out.Issues) != 1 || out.Issues[0].Code != "too_many_charts" || out.Issues[0].Chart != 5 {
		t.Fatalf("out = %+v", out)
	}
}

func TestTheToolChecksAWindowOnlyWhereWorkTakesOne(t *testing.T) {
	broken := map[string]any{"button": "Answer", "title": "Details", "blocks": []any{map[string]any{"kind": "question", "id": "Bad Id", "header": "H", "text": "Which?", "type": "text"}}}
	res, out := call(t, connect(t, Options{Sheet: true}), map[string]any{"markdown": "I have a question.", "sheet": broken})
	if res.IsError || out.OK || out.Sheet == nil || out.Sheet.OK || len(out.Sheet.Problems) != 1 || out.Sheet.Problems[0].Code != "bad_id" || out.Sheet.Problems[0].Path != "blocks[0].id" {
		t.Fatalf("a window with an error: %+v sheet %+v", out, out.Sheet)
	}
	res, _ = call(t, connect(t, Options{}), map[string]any{"markdown": "x", "sheet": broken})
	if !res.IsError {
		t.Fatal("a surface without windows took one")
	}
}

func TestTheToolRefusesWhatTheSchemaDoesNot(t *testing.T) {
	s := connect(t, Options{Sheet: true})
	for name, args := range map[string]map[string]any{
		"unknown field": {"markdown": "x", "work_id": "w"},
		"nothing":       {},
		"not text":      {"markdown": 5},
		"too large":     {"markdown": strings.Repeat("x", tools.MaxRichCheckArgsBytes)},
	} {
		if res, _ := call(t, s, args); !res.IsError {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestTheToolStopsAnAgentThatLoopsOnIt(t *testing.T) {
	s := connect(t, Options{})
	for i := range tools.MaxRichChecks {
		if res, _ := call(t, s, map[string]any{"markdown": "x"}); res.IsError {
			t.Fatalf("call %d refused", i+1)
		}
	}
	if res, _ := call(t, s, map[string]any{"markdown": "x"}); !res.IsError {
		t.Fatal("the call over the bound was answered")
	}
}
