package productmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestRichCheckIsAnsweredOnEveryProductListenerWithoutARead pins D-183 item 5 for the product catalogue: a chat or discussion turn
// (Start), a main session of a conversation (StartWork) and a work session with a profile (StartWorkServers) all offer rich_check,
// and none of them goes to the origin for it (the read callback is never called).
func TestRichCheckIsAnsweredOnEveryProductListenerWithoutARead(t *testing.T) {
	var reads atomic.Int32
	read := func(context.Context, producttools.Call) (producttools.Result, error) {
		reads.Add(1)
		return producttools.Result{}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	chat, err := (Factory{}).Start(ctx, read)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chat.Close() })
	main, err := (Factory{}).StartWork(ctx, "", "", read)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = main.Close() })
	profiled, err := (Factory{}).StartWorkServers(ctx, ports.WorkToolServerOptions{Mode: "read", Read: read})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = profiled.Close() })
	for name, session := range map[string]ports.ToolSession{"chat": chat, "main session": main, "work session": profiled} {
		cs := connectMCP(t, session.Address(), session.Token())
		if !slices.Contains(toolNames(t, cs), producttools.OpRichCheck) {
			t.Fatalf("%s: the tools %v omit rich_check", name, toolNames(t, cs))
		}
		res := callWorkerTool(t, cs, producttools.OpRichCheck, map[string]any{"markdown": "The code is ||4821|| today."})
		if res.IsError || len(res.Content) != 1 {
			t.Fatalf("%s: %+v", name, res)
		}
		var out struct {
			OK               bool   `json:"ok"`
			NotificationText string `json:"notificationText"`
		}
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatal(err)
		}
		if !out.OK || out.NotificationText != "The code is "+conversation.SpoilerMask+" today." {
			t.Fatalf("%s: answer %+v", name, out)
		}
		// A window is for Work participants only: this surface has no such field.
		refused := callWorkerTool(t, cs, producttools.OpRichCheck, map[string]any{"markdown": "x", "sheet": map[string]any{}})
		if !refused.IsError {
			t.Fatalf("%s: a window was taken by a product catalogue", name)
		}
	}
	if reads.Load() != 0 {
		t.Fatalf("rich_check reached the origin %d times", reads.Load())
	}
}

// TestRichCheckTakesAMessageOfTheLongestReply pins the transport bound: a reply of 16000 characters of a two-byte script is far
// over the 32 KiB the reads needed, and the check answers it instead of the transport refusing the request.
func TestRichCheckTakesAMessageOfTheLongestReply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	chat, err := (Factory{}).Start(ctx, noRead)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chat.Close() })
	cs := connectMCP(t, chat.Address(), chat.Token())
	res := callWorkerTool(t, cs, producttools.OpRichCheck, map[string]any{"markdown": strings.Repeat("я", 16000)})
	if res.IsError {
		t.Fatalf("a long reply was refused: %+v", res.Content)
	}
	var out struct {
		Usage struct {
			Characters int `json:"characters"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil || out.Usage.Characters != 16000 {
		t.Fatalf("usage %+v, err %v", out, err)
	}
}

// TestRichCheckOnlyListenerOffersTheCheckAlone pins the rich-check policy of the pool-setup cooperator, the role author and the
// reviewer of Work: the listener in this mode lists rich_check and nothing else (no read, no memory, no computer help), answers it
// as every other listener does, and refuses a request without its bearer.
func TestRichCheckOnlyListenerOffersTheCheckAlone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	session, err := (Factory{}).StartRichCheck(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	cs := connectMCP(t, session.Address(), session.Token())
	if names := toolNames(t, cs); !slices.Equal(names, []string{producttools.OpRichCheck}) {
		t.Fatalf("the tools of the check-only listener are %v, want [rich_check]", names)
	}
	res := callWorkerTool(t, cs, producttools.OpRichCheck, map[string]any{"markdown": "The code is ||4821|| today."})
	if res.IsError || len(res.Content) != 1 {
		t.Fatalf("%+v", res)
	}
	var out struct {
		OK               bool   `json:"ok"`
		NotificationText string `json:"notificationText"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil || !out.OK || out.NotificationText != "The code is "+conversation.SpoilerMask+" today." {
		t.Fatalf("answer %+v, error %v", out, err)
	}
	// The window is for Work participants only, here as on every product listener.
	if refused := callWorkerTool(t, cs, producttools.OpRichCheck, map[string]any{"markdown": "x", "sheet": map[string]any{}}); !refused.IsError {
		t.Fatal("the check-only listener took a window")
	}
	// A read the listener does not offer is not reachable by name either.
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "read_message", Arguments: map[string]any{"messageId": "m", "revision": 1}}); err == nil {
		t.Fatal("read_message answered on the check-only listener")
	}
}

// TestRichCheckOnlyListenerStillRequiresItsBearer keeps the capability: the listener of this mode is as private as the others.
func TestRichCheckOnlyListenerStillRequiresItsBearer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	session, err := (Factory{}).StartRichCheck(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, session.Address(), strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d without a bearer, want 401", resp.StatusCode)
	}
}
