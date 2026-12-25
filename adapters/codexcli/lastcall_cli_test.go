//go:build cliproof

// Run with: go test -tags cliproof -run TestCLICodexContextIsTheLastCallOfTheTurn -v ./adapters/codexcli/
// It needs the installed CLI and no network: the local server answers every request.

package codexcli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// TestCLICodexContextIsTheLastCallOfTheTurn (IMPL-072 A2, live check of 17 November) runs the installed codex against a local server in the format
// of the Responses API, so no request is paid. Every turn makes two calls to the model: the first answers with a call of a tool, the second with the
// final message. The n-th request reports input 1000n+7 (cached 500n) and output 10n+3, so the sum of a turn and its last call differ. The context the
// executor reports must be the input of the last call of the turn and its output the answer of that call, and its usage the calls of that turn alone,
// for the start and for the resume, whose turn.completed reports the sum of the whole thread.
func TestCLICodexContextIsTheLastCallOfTheTurn(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not installed")
	}
	version, _ := exec.Command(bin, "--version").Output()
	t.Logf("codex %s", strings.TrimSpace(string(version)))
	var mu sync.Mutex
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "responses") {
			w.WriteHeader(404)
			return
		}
		mu.Lock()
		requests++
		n := int64(requests)
		mu.Unlock()
		item := map[string]any{"type": "message", "id": fmt.Sprintf("msg_%d", n), "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "done", "annotations": []any{}}}}
		if n%2 == 1 {
			plan := `{"plan":[{"step":"look","status":"pending"}]}`
			item = map[string]any{"type": "function_call", "id": fmt.Sprintf("fc_%d", n), "call_id": fmt.Sprintf("call_%d", n), "name": "update_plan", "status": "completed", "arguments": plan}
		}
		usage := map[string]any{"input_tokens": 1000*n + 7, "output_tokens": 10*n + 3, "total_tokens": 1010*n + 10, "input_tokens_details": map[string]int64{"cached_tokens": 500 * n}}
		id := fmt.Sprintf("resp_%d", n)
		events := []map[string]any{
			{"type": "response.created", "response": map[string]any{"id": id, "status": "in_progress"}},
			{"type": "response.output_item.done", "output_index": 0, "item": item},
			{"type": "response.completed", "response": map[string]any{"id": id, "object": "response", "status": "completed", "model": models.TestGPT56Sol, "output": []any{item}, "usage": usage}},
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			raw, _ := json.Marshal(e)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], raw)
		}
	}))
	defer server.Close()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	cli := codexcli.New(codexcli.Config{
		Bin: "codex", Runner: proofRunner{}, CodexHome: filepath.Join(home, "codex"), Isolated: true,
		Env: append(proofEnv(home), "CODEX_API_KEY=synthetic-not-a-real-key"), Overrides: []string{fmt.Sprintf("openai_base_url=%q", server.URL+"/v1")},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	work := t.TempDir()
	turn := ports.Turn{Mode: ports.TurnStart, UserPrompt: "look, then answer", Workdir: work, Home: home, CredentialHome: filepath.Join(home, "codex"), Model: models.TestGPT56Sol}
	for i, name := range []string{"start", "resume"} {
		before := requestsSeen(&mu, &requests)
		res, err := cli.Run(ctx, turn, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		last := requestsSeen(&mu, &requests)
		u := res.Usage
		if u == nil || last-before != 2 {
			t.Fatalf("%s: %d requests, usage %+v: want a turn of two calls with usage", name, last-before, u)
		}
		first := before + 1
		t.Logf("%s (requests %d and %d): turn input=%d cached=%d output=%d; context=%d context output=%d", name, first, last, u.InputTokens, u.CachedTokens,
			u.OutputTokens, u.ContextTokens, u.ContextOutputTokens)
		// turn.completed of `exec resume` reports the whole thread (requests 1..4) on 0.169.0; the usage must be the calls of this turn only.
		if u.Scope != orch.UsageTurnDelta || u.InputTokens != 1000*(first+last)+14 || u.CachedTokens != 500*(first+last) || u.OutputTokens != 10*(first+last)+6 {
			t.Fatalf("%s: the usage is not the calls of the turn alone (%d and %d): %+v", name, first, last, u)
		}
		if u.ContextTokens != 1000*last+7 || u.ContextOutputTokens != 10*last+3 {
			t.Fatalf("%s: context %d / output %d, want the last call %d / %d (the sum would be %d)", name, u.ContextTokens, u.ContextOutputTokens,
				1000*last+7, 10*last+3, u.InputTokens)
		}
		if i == 0 {
			turn.Mode, turn.NativeHandle = ports.TurnResume, res.NativeHandle
		}
	}
}

// requestsSeen reads the number of requests the local server answered.
func requestsSeen(mu *sync.Mutex, n *int) int64 {
	mu.Lock()
	defer mu.Unlock()
	return int64(*n)
}
