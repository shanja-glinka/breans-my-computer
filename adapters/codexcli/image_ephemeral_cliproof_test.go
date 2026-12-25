//go:build cliproof

// Run with: go test -tags cliproof -run ImageTurnKeepsNoRollout -v ./adapters/codexcli/
// It needs the installed CLI and no network: the local server answers every request.

package codexcli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// TestCLICodexImageTurnKeepsNoRollout (IMPL-073 E4) proves with the installed codex that a turn that admits images, a turn of a task session
// included, runs with `codex exec --ephemeral` and leaves no rollout under CODEX_HOME/sessions, while the same text turn leaves one. The turn is marked
// as an image turn by WorkToolImages alone: the proof is about the CLI's own session file, not about a tool server.
func TestCLICodexImageTurnKeepsNoRollout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.Contains(r.URL.Path, "responses") {
			w.WriteHeader(404)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		message := map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "done", "annotations": []any{}}}}
		events := []map[string]any{
			{"type": "response.created", "response": map[string]any{"id": "resp_1", "status": "in_progress"}},
			{"type": "response.output_item.done", "output_index": 0, "item": message},
			{"type": "response.completed", "response": map[string]any{"id": "resp_1", "object": "response", "status": "completed", "model": models.TestGPT56Sol, "output": []any{message}, "usage": map[string]any{"input_tokens": 11, "output_tokens": 7, "total_tokens": 18, "input_tokens_details": map[string]int{"cached_tokens": 3}}}},
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			raw, _ := json.Marshal(e)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], raw)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	for _, images := range []bool{false, true} {
		home := t.TempDir()
		codexHome := filepath.Join(home, "codex")
		if err := os.MkdirAll(codexHome, 0o700); err != nil {
			t.Fatal(err)
		}
		cli := codexcli.New(codexcli.Config{
			Bin: "codex", Runner: proofRunner{}, CodexHome: codexHome, Isolated: true,
			Env: append(proofEnv(home), "CODEX_API_KEY=synthetic-not-a-real-key"), Overrides: []string{fmt.Sprintf("openai_base_url=%q", server.URL+"/v1")},
		})
		turn := ports.Turn{Mode: ports.TurnStart, UserPrompt: "look at the screen", Workdir: t.TempDir(), Home: home, CredentialHome: codexHome, TaskSession: true, Model: models.TestGPT56Sol, WorkToolImages: images}
		result, err := cli.Run(ctx, turn, nil)
		if err != nil {
			t.Fatalf("images=%t: %v", images, err)
		}
		rollouts, _ := filepath.Glob(filepath.Join(codexHome, "sessions", "*", "*", "*", "rollout-*.jsonl"))
		t.Logf("images=%t: answer %q, thread %q, rollouts %v", images, result.RawText, result.NativeHandle, rollouts)
		if images != (len(rollouts) == 0) {
			t.Fatalf("images=%t but the turn left %d rollouts", images, len(rollouts))
		}
	}
}
