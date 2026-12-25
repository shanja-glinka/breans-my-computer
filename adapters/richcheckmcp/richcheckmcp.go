// Package richcheckmcp adds the rich_check tool to an MCP server of the host: the tool with which an agent checks the look of its
// message (D-183 item 5, specification 09 section 5) before it sends it. The tool reads nothing of the product and writes
// nothing; it answers from the parser and the window checks of the product itself (app/richcheck.Check) and so needs no
// authority, no origin and no read budget. Both servers an agent can have (the product catalogue of a chat, a discussion or a
// session, and the participant skills of Work) register it here, so there is one description, one schema and one answer.
package richcheckmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	tools "github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/richcheck"
)

// Options says what the surface of the server takes.
type Options struct {
	// Sheet says whether the tool takes the window of a Work reply (D-183 item 4); without it the tool has no such field.
	Sheet bool
}

// MaxRequestBytes bounds one HTTP request that carries a call of the tool: its arguments ([tools.MaxRichCheckArgsBytes]) and the JSON-RPC
// envelope around them. It is the bound of this call alone: a server that offers the tool keeps its own, smaller bound for every other
// request ([IsCall] says which the request is), so the larger bound of the check is never the bound of a read or of a skill.
const MaxRequestBytes = tools.MaxRichCheckArgsBytes + 16<<10

// IsCall reports whether the body of an HTTP request is one JSON-RPC call of the tool rich_check (a tools/call that names it). A server asks
// it of a request that is over its ordinary bound and lets the request on only when it is: no other request may be as large. A body that
// is not one JSON object (a batch, a value of another shape, text that is not JSON) is not a call of the tool.
func IsCall(body []byte) bool {
	var request struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &request) != nil {
		return false
	}
	return request.Method == "tools/call" && request.Params.Name == tools.OpRichCheck
}

const (
	description = "Check the look of your message before you send it. Pass its markdown exactly as you will send it: the answer lists every problem with its place (a chart by its line, its number and the JSON path of the field), what the message spends of its bounds, and how a notification and a list row will read it. Send only after it reports no problems. Reads nothing, sends nothing."
	sheetNote   = " In Work pass the window too, as the sheet field of your reply: it is checked with the rules the product applies to it."
)

// Schema is the input schema of the tool for a surface that takes a window or not.
func Schema(o Options) map[string]any {
	properties := map[string]any{
		"markdown": map[string]any{"type": "string", "description": "The markdown of the message, exactly as you will send it."},
	}
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if o.Sheet {
		properties["sheet"] = map[string]any{"type": "object", "description": "The window, exactly as you will send it in the sheet field of your reply."}
		return schema
	}
	schema["required"] = []string{"markdown"}
	return schema
}

// Describe is the description of the tool for a surface that takes a window or not.
func Describe(o Options) string {
	if o.Sheet {
		return description + sheetNote
	}
	return description
}

// Add registers rich_check on srv. The calls of one server are counted: past [tools.MaxRichChecks] the tool refuses, so an agent
// that loops on it is stopped.
func Add(srv *mcp.Server, o Options) {
	check := richcheck.Check{AllowSheet: o.Sheet}
	var calls atomic.Int32
	destructive, openWorld := false, false
	srv.AddTool(&mcp.Tool{
		Name:        tools.OpRichCheck,
		Description: Describe(o),
		InputSchema: Schema(o),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: &destructive, IdempotentHint: true, OpenWorldHint: &openWorld},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if calls.Add(1) > tools.MaxRichChecks {
			return refusal("the check was called too many times in this turn; send your message as it is"), nil
		}
		in, err := decode(req.Params.Arguments, o)
		if err != nil {
			return refusal(err.Error()), nil
		}
		out, err := check.Execute(in)
		if err != nil {
			return refusal("nothing to check: pass the markdown of your message"), nil
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		problems := len(out.Issues)
		if out.Sheet != nil {
			problems += len(out.Sheet.Problems)
		}
		noteIssues(ctx, problems)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
	})
}

// AddRichCheck puts the name of the tool that [Add] registers in the catalog of the surface that logs its calls.
func (c *Catalog) AddRichCheck() { c.Add(tools.OpRichCheck) }

// decode reads the arguments strictly: a field the schema does not name, a second JSON value, or arguments over the bound refuse
// the call, as a schema with additionalProperties false does.
func decode(arguments json.RawMessage, o Options) (richcheck.Input, error) {
	if len(arguments) > tools.MaxRichCheckArgsBytes {
		return richcheck.Input{}, errors.New("the arguments are too large to check")
	}
	var args struct {
		Markdown string          `json:"markdown"`
		Sheet    json.RawMessage `json:"sheet"`
	}
	dec := json.NewDecoder(bytes.NewReader(arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil || dec.More() {
		return richcheck.Input{}, errors.New("the arguments do not match the schema of the tool")
	}
	if bytes.Equal(bytes.TrimSpace(args.Sheet), []byte("null")) {
		args.Sheet = nil
	}
	if len(args.Sheet) > 0 && !o.Sheet {
		return richcheck.Input{}, errors.New("the arguments do not match the schema of the tool: a window is only for a reply in Work")
	}
	return richcheck.Input{Markdown: args.Markdown, Sheet: args.Sheet}, nil
}

func refusal(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}
