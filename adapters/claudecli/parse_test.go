package claudecli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
)

func TestParseClaudeStreamJSON(t *testing.T) {
	t.Parallel()
	out := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s-1","model":"m"}`,
		`{"type":"assistant","message":{}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"","structured_output":{"reply":"hi"},"session_id":"s-1","total_cost_usd":9.5,"usage":{"input_tokens":4,"output_tokens":2,"cache_read_input_tokens":1}}`,
	}, "\n")
	res, err := claudecli.Parse([]byte(out), nil)
	if err != nil || res.NativeHandle != "s-1" || string(res.Output) != `{"reply":"hi"}` || res.Usage.OutputTokens != 2 || res.Usage.CostMicroUSD != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := claudecli.Parse([]byte(`{"type":"result","subtype":"error_max_turns","is_error":true}`), nil); err == nil {
		t.Fatal("error result must fail")
	}
}

func TestClaudeArgsDisableToolsAndKeepPromptOutOfArgv(t *testing.T) {
	t.Parallel()
	args := claudecli.Args(ports.Turn{Mode: ports.TurnResume, NativeHandle: "s-1", UserPrompt: "secret", SystemPrompt: "private"}, "/w/sys.txt", false)
	i := slices.Index(args, "--tools")
	if i < 0 || args[i+1] != "" || !slices.Contains(args, "--strict-mcp-config") || strings.Contains(strings.Join(args, " "), "secret") ||
		strings.Contains(strings.Join(args, " "), "private") || args[len(args)-1] != "s-1" {
		t.Fatalf("args %v", args)
	}
}

// TestAResumedTaskTurnDoesNotReplayTheSnapshotOfTheSystemPrompt (finding P4): Claude Code reuses the system prompt recorded in the first request of a
// conversation on every resume unless --system-prompt-snapshot is off, so a resumed turn of a task session, whose shorter prompt is passed in a file,
// turns it off; a first turn, an ordinary resume and a turn without a prompt file leave the default.
func TestAResumedTaskTurnDoesNotReplayTheSnapshotOfTheSystemPrompt(t *testing.T) {
	t.Parallel()
	snap := func(turn ports.Turn, file string) string {
		args := claudecli.Args(turn, file, false)
		if i := slices.Index(args, "--system-prompt-snapshot"); i >= 0 {
			if args[i+1] != "off" || slices.Index(args, "--system-prompt-file") < 0 {
				t.Fatalf("args %v", args)
			}
			return args[i+1]
		}
		return ""
	}
	if got := snap(ports.Turn{Mode: ports.TurnResume, NativeHandle: "s-1", TaskSession: true}, "/w/sys.txt"); got != "off" {
		t.Fatalf("a resumed task turn: snapshot %q", got)
	}
	for name, turn := range map[string]ports.Turn{
		"first turn":       {Mode: ports.TurnStart, TaskSession: true},
		"ordinary resume":  {Mode: ports.TurnResume, NativeHandle: "s-1"},
		"resume no prompt": {Mode: ports.TurnResume, NativeHandle: "s-1", TaskSession: true},
	} {
		file := "/w/sys.txt"
		if name == "resume no prompt" {
			file = ""
		}
		if got := snap(turn, file); got != "" {
			t.Fatalf("%s: snapshot %q", name, got)
		}
	}
}

func TestClaudeInputCarriesAttachmentBlocks(t *testing.T) {
	t.Parallel()
	img := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(img, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	turn := ports.Turn{UserPrompt: "вопрос", Prepared: []ports.PreparedAttachment{
		{Name: "a.png", Note: "Файл «a.png»: изображение передано полностью.", ImagePath: img, ImageMIME: "image/png"},
		{Name: "b.txt", Note: "Файл «b.txt»: текст документа передан полностью.", DocumentText: "doc"},
	}}
	raw, err := claudecli.Input(turn)
	if err != nil {
		t.Fatal(err)
	}
	var msg struct {
		Type    string `json:"type"`
		Message struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Type != "user" || len(msg.Message.Content) != 3 ||
		msg.Message.Content[1]["type"] != "image" || msg.Message.Content[2]["type"] != "document" ||
		!strings.Contains(msg.Message.Content[0]["text"].(string), "## Вложения") {
		t.Fatalf("stream-json message: %s", raw)
	}
	if !slices.Contains(claudecli.Args(turn, "", false), "stream-json") {
		t.Fatal("attachments need --input-format stream-json")
	}
}
