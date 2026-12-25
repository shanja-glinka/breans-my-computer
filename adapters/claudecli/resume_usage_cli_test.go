//go:build cliproof

// Run with: go test -tags cliproof -run TestCLIClaudeResumeReportsTheUsageOfItsTurn -v ./adapters/claudecli/
// It needs the installed CLI and no network: the local server answers every request.

package claudecli_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// TestCLIClaudeResumeReportsTheUsageOfItsTurn (IMPL-072, live check of 17 November) runs the installed claude against a local server in the format of
// the Messages API, so no request is paid: a start and a --resume of its session. The n-th request reports input 1000n+7 and output 10n+3, so the
// usage of a turn and that of the session so far differ. The usage the executor reports for the resumed turn must be the requests of that turn only,
// not the session (Codex 0.169 reports the whole thread on resume; this checks that Claude does not).
func TestCLIClaudeResumeReportsTheUsageOfItsTurn(t *testing.T) {
	bin, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not installed")
	}
	version, _ := exec.Command(bin, "--version").Output()
	t.Logf("claude %s", strings.TrimSpace(string(version)))
	var mu sync.Mutex
	var inputs, outputs []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.WriteHeader(404)
			return
		}
		mu.Lock()
		n := len(inputs) + 1
		in, out := 1000*n+7, 10*n+3
		inputs, outputs = append(inputs, in), append(outputs, out)
		mu.Unlock()
		proofSSE(w,
			map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-synthetic", "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": in, "output_tokens": 1}}},
			map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
			map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "done"}},
			map[string]any{"type": "content_block_stop", "index": 0},
			map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": out}},
			map[string]any{"type": "message_stop"},
		)
	}))
	defer server.Close()
	home := t.TempDir()
	env := append(proofEnv(home), "ANTHROPIC_API_KEY=synthetic-not-a-real-key", "ANTHROPIC_BASE_URL="+server.URL)
	cli := claudecli.New(claudecli.Config{Bin: "claude", Runner: proofRunner{}, Bare: true, Env: env})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	work := t.TempDir()
	turn := ports.Turn{Mode: ports.TurnStart, UserPrompt: "answer", Workdir: work, Home: home, CredentialHome: home, TaskSession: true, Model: models.TestHaiku}
	for i, name := range []string{"start", "resume"} {
		mu.Lock()
		before := len(inputs)
		mu.Unlock()
		res, err := cli.Run(ctx, turn, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		mu.Lock()
		in, out := addAll(inputs[before:]), addAll(outputs[before:])
		session := addAll(inputs)
		requests := len(inputs) - before
		mu.Unlock()
		u := res.Usage
		if u == nil {
			t.Fatalf("%s: no usage", name)
		}
		t.Logf("%s: %d requests of the turn, their input %d, output %d, the session so far %d; result.usage input=%d output=%d context=%d", name,
			requests, in, out, session, u.InputTokens, u.OutputTokens, u.ContextTokens)
		if u.InputTokens != int64(in) || u.OutputTokens != int64(out) {
			t.Fatalf("%s: the usage is not that of the requests of the turn: %+v", name, u)
		}
		if i == 0 {
			turn.Mode, turn.NativeHandle = ports.TurnResume, res.NativeHandle
		}
	}
}

// addAll adds the numbers.
func addAll(xs []int) int {
	total := 0
	for _, x := range xs {
		total += x
	}
	return total
}
