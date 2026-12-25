package codexcli_test

import (
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

func TestParseCodexJSONL(t *testing.T) {
	t.Parallel()
	out := strings.Join([]string{
		`{"type":"thread.started","thread_id":"t-1"}`,
		`{"type":"error","message":"Reconnecting... 1/5"}`,
		`{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"{\"reply\":\"hi\"}"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":5,"cached_input_tokens":2,"output_tokens":3}}`,
	}, "\n")
	res, err := codexcli.Parse([]byte(out), nil)
	if err != nil || res.NativeHandle != "t-1" || string(res.Output) != `{"reply":"hi"}` || res.Usage.OutputTokens != 3 || res.Usage.CachedTokens != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := codexcli.Parse([]byte(`{"type":"turn.failed","error":{"message":"x"}}`), nil); err == nil {
		t.Fatal("turn.failed must fail")
	}
	if _, err := codexcli.Parse([]byte(`{"type":"thread.started","thread_id":"t"}`), nil); err == nil {
		t.Fatal("a stream without turn.completed must fail")
	}
}

func TestCodexArgsNeverUseLastOrPromptInArgv(t *testing.T) {
	t.Parallel()
	args := codexcli.Args(ports.Turn{Mode: ports.TurnResume, NativeHandle: "t-1", UserPrompt: "secret prompt"}, "", nil)
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "--last") || strings.Contains(joined, "secret prompt") || args[len(args)-1] != "-" || args[len(args)-2] != "t-1" {
		t.Fatalf("args %v", args)
	}
}

func TestCodexPassesImagesAndNotes(t *testing.T) {
	t.Parallel()
	turn := ports.Turn{UserPrompt: "вопрос", Prepared: []ports.PreparedAttachment{
		{Name: "a.png", Note: "note-a", ImagePath: "/w/a.png"}, {Name: "b.txt", Note: "note-b", DocumentText: "doc"},
	}}
	args := strings.Join(codexcli.Args(turn, "", nil), " ")
	prompt := string(codexcli.Prompt(turn))
	if !strings.Contains(args, "-i /w/a.png") || !strings.Contains(prompt, "## Вложения\nnote-a\nnote-b") || !strings.Contains(prompt, "### b.txt\ndoc") {
		t.Fatalf("args %q prompt %q", args, prompt)
	}
}
