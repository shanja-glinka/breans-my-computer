package codexcli_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

type instructionRunner struct {
	t          *testing.T
	text, path string
	fail       bool
}

func (r *instructionRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (r *instructionRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.t.Helper()
	for _, arg := range p.Argv {
		if strings.Contains(arg, r.text) {
			r.t.Fatal("raw system prompt in argv")
		}
		if value, ok := strings.CutPrefix(arg, "model_instructions_file="); ok {
			var err error
			r.path, err = strconv.Unquote(value)
			if err != nil {
				r.t.Fatal(err)
			}
		}
	}
	if r.path == "" {
		r.t.Fatal("instruction file setting absent")
	}
	data, err := os.ReadFile(r.path)
	if err != nil || string(data) != r.text {
		r.t.Fatal("instruction file bytes differ")
	}
	info, err := os.Stat(r.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		r.t.Fatal("instruction file not private")
	}
	if string(p.Stdin) != "original question" {
		r.t.Fatal("user stdin changed or system prefix retained")
	}
	if r.fail {
		return nil, context.Canceled
	}
	return []byte("{\"type\":\"thread.started\",\"thread_id\":\"t\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"answer\"}}\n{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}"), nil
}

func TestSystemPromptFileExactAndCleanedForSuccessFailureAndResume(t *testing.T) {
	t.Parallel()
	for _, mode := range []ports.TurnMode{ports.TurnStart, ports.TurnResume} {
		for _, fail := range []bool{false, true} {
			home := t.TempDir()
			r := &instructionRunner{t: t, text: "trusted role\nJSON quoted observations and application cue", fail: fail}
			turn := ports.Turn{Mode: mode, NativeHandle: "t", Home: home, Workdir: t.TempDir(), SystemPrompt: r.text, UserPrompt: "original question"}
			_, err := codexcli.New(codexcli.Config{Runner: r}).Run(context.Background(), turn, nil)
			if fail != (err != nil) {
				t.Fatalf("failure=%v err=%v", fail, err)
			}
			if _, err := os.Stat(r.path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("instruction file retained after completion/cancel")
			}
			entries, err := os.ReadDir(home)
			if err != nil || len(entries) != 0 {
				t.Fatal("private attempt directory retained")
			}
		}
	}
}

func TestSystemPromptRequiresPrivateHomeBeforeDispatch(t *testing.T) {
	t.Parallel()
	r := &instructionRunner{t: t, text: "private role"}
	_, err := codexcli.New(codexcli.Config{Runner: r}).Run(context.Background(), ports.Turn{Home: "relative", Workdir: filepath.Join(t.TempDir(), "work"), SystemPrompt: r.text}, nil)
	if !errors.Is(err, ports.ErrNotStarted) || r.path != "" {
		t.Fatal("missing private home dispatched")
	}
}

type channelRunner struct{}

func (channelRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/codex"}, nil
}

func (channelRunner) Run(context.Context, ports.Process) ([]byte, error) {
	return []byte("{\"type\":\"thread.started\",\"thread_id\":\"t\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"answer\"}}\n{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}"), nil
}

// TestSystemPromptChannelIsReportedOnlyWhereVerified: instructions delivered
// by model_instructions_file are reported as the system slot only for the
// bundled non-lite model; they are never reported as the user prefix.
func TestSystemPromptChannelIsReportedOnlyWhereVerified(t *testing.T) {
	t.Parallel()
	const operatorCatalog = `{"models":[{"slug":"` + models.TestLuna + `","display_name":"Luna","supported_reasoning_levels":[],"shell_type":"shell_command","visibility":"list","supported_in_api":true,"priority":0,"support_verbosity":false,"truncation_policy":{"mode":"bytes","limit":10000},"experimental_supported_tools":[],"use_responses_lite":false}]}`
	catalog := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(catalog, []byte(operatorCatalog), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		model, prompt, operator, want string
	}{
		"bundled luna reports system":   {models.TestLuna, "trusted role", "", codexcli.ChannelSystem},
		"lite model reports none":       {models.TestGPT6Sol, "trusted role", "", ""},
		"no instructions report none":   {models.TestLuna, "", "", ""},
		"operator catalog reports none": {models.TestLuna, "trusted role", catalog, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			turn := ports.Turn{Mode: ports.TurnStart, Tools: "product-read-v1", Model: tc.model, Home: t.TempDir(), Workdir: t.TempDir(), SystemPrompt: tc.prompt, UserPrompt: "question"}
			res, err := codexcli.New(codexcli.Config{Runner: channelRunner{}, ModelCatalogFile: tc.operator}).Run(context.Background(), turn, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.Channel != tc.want {
				t.Fatalf("channel=%q want=%q", res.Channel, tc.want)
			}
		})
	}
}
