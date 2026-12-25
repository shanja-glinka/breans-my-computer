//go:build providersmoke

package claudecli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/processenv"
)

// TestMain lets the test binary act as the stdio MCP server of the MCP name check below.
func TestMain(m *testing.M) {
	if os.Getenv("BP_MCP_STUB") == "1" {
		stubMCP()
		return
	}
	os.Exit(m.Run())
}

// stubMCP is a minimal stdio MCP server with the dotted tools of the host's catalogue and one plain tool.
func stubMCP() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	for in.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProtocolVersion string `json:"protocolVersion"`
				Name            string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		var result any
		switch m.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": m.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "stub", "version": "1"}}
		case "tools/list":
			tools := []map[string]any{}
			for _, n := range []string{"pm2.list", "nginx.list_sites", "docker.logs"} {
				tools = append(tools, map[string]any{"name": n, "description": "d", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}})
			}
			result = map[string]any{"tools": tools}
		case "tools/call":
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "CALLED " + m.Params.Name}}}
		default:
			result = map[string]any{}
		}
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
		_, _ = fmt.Fprintf(os.Stdout, "%s\n", raw)
	}
}

// TestSmokeClaudeNamesMCPToolsWithADotTheWayTheAllowListSpellsThem runs the real Claude Code with a local stdio MCP server whose
// tools have dotted names: the model sees them with "_", an allow-list built from that spelling lets the granted ones run, and a
// tool that is not granted is refused.
func TestSmokeClaudeNamesMCPToolsWithADotTheWayTheAllowListSpellsThem(t *testing.T) {
	bin, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not installed")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "folder")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	server := orch.WorkMCP{Name: "devops-mcp", Command: self, Env: []string{"BP_MCP_STUB=1"}, Tools: []string{"pm2.list", "nginx.list_sites"}}
	ws := orch.WorkspaceProfile{Mode: "none", MCP: []orch.WorkMCP{server}}
	settingsDir := filepath.Join(dir, "settings")
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings, mcp, cleanup, err := workFiles(settingsDir, ws, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	var mu sync.Mutex
	seen := map[string]string{}
	var offered []string
	turn := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		turn++
		n := turn
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(e map[string]any) {
			raw, _ := json.Marshal(e)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], raw)
		}
		start := map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_" + strconv.Itoa(n), "type": "message", "role": "assistant", "model": "claude-synthetic", "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}}
		var req struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		var blocks []struct {
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if len(req.Messages) > 0 {
			_ = json.Unmarshal(req.Messages[len(req.Messages)-1].Content, &blocks)
		}
		mu.Lock()
		results := false
		for _, b := range blocks {
			if strings.HasPrefix(b.ToolUseID, "toolu_") {
				results = true
				seen[b.ToolUseID] = fmt.Sprintf("error=%t %s", b.IsError, b.Content)
			}
		}
		first := !results && len(req.Tools) > 0 && len(offered) == 0
		if first {
			for _, tool := range req.Tools {
				offered = append(offered, tool.Name)
			}
		}
		mu.Unlock()
		emit(start)
		if first {
			for i, name := range []string{"mcp__devops-mcp__pm2_list", "mcp__devops-mcp__nginx_list_sites", "mcp__devops-mcp__docker_logs", "mcp__devops-mcp__pm2.list"} {
				emit(map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "tool_use", "id": "toolu_" + strconv.Itoa(i), "name": name, "input": map[string]any{}}})
				emit(map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"}})
				emit(map[string]any{"type": "content_block_stop", "index": i})
			}
			emit(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 1}})
			emit(map[string]any{"type": "message_stop"})
			return
		}
		emit(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		emit(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "done"}})
		emit(map[string]any{"type": "content_block_stop", "index": 0})
		emit(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 1}})
		emit(map[string]any{"type": "message_stop"})
	}))
	defer srv.Close()

	base := ports.Turn{UserPrompt: "run"}
	argv := append([]string{bin}, workArgs(base, "", true, ws, settings, mcp)...)
	env := processenv.Normalize([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "ANTHROPIC_BASE_URL=" + srv.URL, "ANTHROPIC_API_KEY=sk-ant-scripted", "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1",
		"HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "NO_PROXY=127.0.0.1,localhost",
		"DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdin = folder, env, strings.NewReader("run")
	out, _ := cmd.CombinedOutput()
	defer func() {
		if t.Failed() {
			t.Logf("cli output: %.1500s", out)
		}
	}()

	mu.Lock()
	defer mu.Unlock()
	slices.Sort(offered)
	t.Logf("tools offered to the model: %v", offered)
	for _, id := range []string{"toolu_0", "toolu_1", "toolu_2", "toolu_3"} {
		t.Logf("%s: %.140s", id, seen[id])
	}
	wantOffered := []string{"mcp__devops-mcp__docker_logs", "mcp__devops-mcp__nginx_list_sites", "mcp__devops-mcp__pm2_list"}
	for _, want := range wantOffered {
		if !slices.Contains(offered, want) {
			t.Errorf("%s is not offered: %v", want, offered)
		}
	}
	for id, wantRun := range map[string]bool{"toolu_0": true, "toolu_1": true, "toolu_2": false} {
		got := strings.Contains(seen[id], "CALLED")
		if got != wantRun {
			t.Errorf("%s ran=%t, want %t (%s)", id, got, wantRun, seen[id])
		}
	}
}
