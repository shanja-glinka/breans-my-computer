//go:build cliproof

// Run with: go test -tags cliproof -run TestCLIClaudeAttachesNoFileTheTextNames -v ./adapters/claudecli/
// It needs the installed CLI and no network: the local server answers every request.

package claudecli_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

// TestCLIClaudeAttachesNoFileTheTextNames runs the installed claude against a local server in the format of the Messages API: a text that
// names a file after an "@" must reach the model without the file, in a chat turn, in a turn of the personal profile and in a live
// assistant session. The control shows that this version attaches the file when nothing denies it, so a pass is conclusive.
func TestCLIClaudeAttachesNoFileTheTextNames(t *testing.T) {
	bin, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not installed")
	}
	const secret = "SECRET-OF-THE-OWNER-5c1"
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(file, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		proofSSE(w,
			map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-synthetic", "content": []any{}, "stop_reason": nil, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}},
			map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
			map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "done"}},
			map[string]any{"type": "content_block_stop", "index": 0},
			map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 1}},
			map[string]any{"type": "message_stop"},
		)
	}))
	defer server.Close()
	home := t.TempDir()
	env := append(proofEnv(home), "ANTHROPIC_API_KEY=synthetic-not-a-real-key", "ANTHROPIC_BASE_URL="+server.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	text := "What does @" + file + " say?"
	// seen runs one turn and reports whether the file reached the model; a turn that asked the model nothing proves nothing.
	seen := func(name string, run func() error) bool {
		t.Helper()
		mu.Lock()
		bodies = nil
		mu.Unlock()
		if err := run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(bodies) == 0 || !strings.Contains(strings.Join(bodies, ""), "secret.txt") {
			t.Fatalf("%s: the text did not reach the model", name)
		}
		return strings.Contains(strings.Join(bodies, ""), secret)
	}
	raw := func(args ...string) error {
		argv := append([]string{bin, "-p", "--output-format", "stream-json", "--verbose", "--tools", "", "--strict-mcp-config", "--permission-mode", "dontAsk", "--model", models.TestHaiku}, args...)
		_, err := processhost.Run(ctx, processhost.Config{Command: argv, Grace: time.Second, MaxOutput: 8 << 20, MaxRSSKB: 4 << 20, Env: env, Dir: t.TempDir()}, []byte(text))
		return err
	}
	if !seen("control", func() error { return raw() }) {
		t.Skip("this version attaches no file by itself: nothing to prove")
	}
	session, release, err := claudecli.AssistantSessionArgs(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()
	cli := claudecli.New(claudecli.Config{Bin: "claude", Runner: proofRunner{}, Env: env})
	turn := func(profile bool) func() error {
		return func() error {
			_, err := cli.Run(ctx, ports.Turn{Mode: ports.TurnStart, UserPrompt: text, Workdir: t.TempDir(), Home: home, CredentialHome: home, Tools: "none", ProfileRequired: profile, Model: models.TestHaiku}, nil)
			return err
		}
	}
	for name, run := range map[string]func() error{
		"live session": func() error { return raw(session...) }, "chat turn": turn(false), "personal profile": turn(true),
	} {
		if seen(name, run) {
			t.Errorf("%s: the file named in the text reached the model", name)
		}
	}
}
