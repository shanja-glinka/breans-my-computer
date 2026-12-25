//go:build cli

package claudecli_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

type runner struct{}

func (runner) Resolve(name string) (ports.Binary, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return ports.Binary{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ports.Binary{}, err
	}
	sum := sha256.Sum256(raw)
	return ports.Binary{Path: path, Digest: hex.EncodeToString(sum[:])}, nil
}

func (runner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	return processhost.Run(ctx, processhost.Config{Command: p.Argv, Grace: time.Second, MaxOutput: 8 << 20, MaxRSSKB: 4 << 20, Env: p.Env, Dir: p.Dir}, p.Stdin)
}

// guardedEnv sends any request that is not to the local synthetic server to
// a dead proxy, so a misconfigured CLI can never reach a paid provider.
func guardedEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home,
		"HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "ALL_PROXY=http://127.0.0.1:9",
		"https_proxy=http://127.0.0.1:9", "http_proxy=http://127.0.0.1:9", "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
		"DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	}
}

func sse(w http.ResponseWriter, events ...map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		raw, _ := json.Marshal(e)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], raw)
	}
}

func TestCLIClaudeAgainstSyntheticEndpoint(t *testing.T) {
	var requests atomic.Int32
	var lastBody atomic.Value
	lastBody.Store("")
	var mode atomic.Int32
	var mu sync.Mutex
	var bodies []string
	hang := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.WriteHeader(404)
			return
		}
		requests.Add(1)
		lastBody.Store(string(body))
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		if mode.Load() == 1 {
			select {
			case hang <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		var req struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		_ = json.Unmarshal(body, &req)
		block := map[string]any{"type": "text", "text": ""}
		delta := map[string]any{"type": "text_delta", "text": `{"reply":"synthetic"}`}
		stop := "end_turn"
		for _, tool := range req.Tools {
			if strings.Contains(strings.ToLower(tool.Name), "structured") || strings.Contains(strings.ToLower(tool.Name), "output") {
				block = map[string]any{"type": "tool_use", "id": "toolu_1", "name": tool.Name, "input": map[string]any{}}
				delta = map[string]any{"type": "input_json_delta", "partial_json": `{"reply":"synthetic"}`}
				stop = "tool_use"
			}
		}
		sse(w,
			map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-synthetic", "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": 13, "output_tokens": 1}}},
			map[string]any{"type": "content_block_start", "index": 0, "content_block": block},
			map[string]any{"type": "content_block_delta", "index": 0, "delta": delta},
			map[string]any{"type": "content_block_stop", "index": 0},
			map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 9}},
			map[string]any{"type": "message_stop"},
		)
	}))
	defer server.Close()
	home := t.TempDir()
	env := append(guardedEnv(home), "ANTHROPIC_API_KEY=synthetic-not-a-real-key", "ANTHROPIC_BASE_URL="+server.URL)
	cli := claudecli.New(claudecli.Config{Bin: "claude", Runner: runner{}, Bare: true, Env: env})
	caps, err := cli.Probe(t.Context())
	if err != nil || !clisupport.IsRunnable(clisupport.Claude, caps.CLIVersion) || caps.Blocked != "" {
		t.Fatalf("probe: %+v %v", caps, err)
	}
	t.Logf("claude %s blocked=%q", caps.CLIVersion, caps.Blocked)
	turn := ports.Turn{
		Mode: ports.TurnStart, SystemPrompt: "Reply as JSON.", UserPrompt: "Say hi", Model: models.TestHaiku, Effort: "low",
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"reply":{"type":"string"}},"required":["reply"],"additionalProperties":false}`),
		Workdir:      t.TempDir(), Home: home, CredentialHome: home,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	first, err := cli.Run(ctx, turn, nil)
	mu.Lock()
	for i, b := range bodies {
		t.Logf("request %d: %.600s", i, b)
	}
	mu.Unlock()
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Logf("first: output=%s raw=%q handle=%s usage=%+v", first.Output, first.RawText, first.NativeHandle, first.Usage)
	if !strings.Contains(string(first.Output), "synthetic") || first.NativeHandle == "" || first.Usage == nil {
		t.Fatalf("start result: %+v", first)
	}
	turn.Mode, turn.NativeHandle = ports.TurnResume, first.NativeHandle
	second, err := cli.Run(ctx, turn, nil)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if second.NativeHandle != first.NativeHandle {
		t.Logf("resume reported session %s after %s", second.NativeHandle, first.NativeHandle)
	}
	// Attachments: the fetched image and document reach the provider request.
	img := filepath.Join(t.TempDir(), "a.png")
	raw, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	if err := os.WriteFile(img, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	withFiles := turn
	withFiles.Mode, withFiles.NativeHandle = ports.TurnStart, ""
	withFiles.Prepared = []ports.PreparedAttachment{
		{Name: "a.png", Note: "Файл «a.png»: изображение передано полностью.", ImagePath: img, ImageMIME: "image/png"},
		{Name: "b.txt", Note: "Файл «b.txt»: текст документа передан полностью.", DocumentText: "секретный текст документа"},
	}
	before := requests.Load()
	if _, err := cli.Run(ctx, withFiles, nil); err != nil {
		t.Fatalf("turn with attachments: %v", err)
	}
	if requests.Load() == before || !strings.Contains(lastBody.Load().(string), `"type":"image"`) || !strings.Contains(lastBody.Load().(string), "секретный текст документа") {
		t.Fatalf("attachments missing from the provider request: %.800s", lastBody.Load())
	}
	mode.Store(1)
	turn.Mode, turn.NativeHandle = ports.TurnStart, ""
	hangCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { _, err := cli.Run(hangCtx, turn, nil); done <- err }()
	select {
	case <-hang:
	case <-time.After(60 * time.Second):
		t.Fatal("request never reached the synthetic endpoint")
	}
	stop()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled turn must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancel did not stop the CLI process group")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, b := range bodies {
		var req struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		_ = json.Unmarshal([]byte(b), &req)
		for _, tool := range req.Tools {
			if !strings.Contains(strings.ToLower(tool.Name), "structured") {
				t.Errorf("tool %q offered despite --tools \"\"", tool.Name)
			}
		}
	}
}
