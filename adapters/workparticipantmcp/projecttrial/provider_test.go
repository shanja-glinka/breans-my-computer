//go:build liveproject

package projecttrial

import (
	"os/exec"
	"slices"
	"testing"
)

func TestLiveProjectOfflineProviderOutput(t *testing.T) {
	const claudeFailure = `{"type":"result","subtype":"error_during_execution","is_error":true}`
	for _, tc := range []struct {
		name, output, Status string
		claude, success      bool
	}{
		{name: "claude success", claude: true, success: true, output: `{"type":"result","subtype":"success","result":"I checked 429 as a number","usage":{"input_tokens":11,"output_tokens":5}}`, Status: "completed"},
		{name: "claude typed 429", claude: true, output: `{"type":"assistant","error":"rate_limit"}` + "\n" + claudeFailure, Status: "rate_limited"},
		{name: "claude rejected quota", claude: true, output: `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}` + "\n" + claudeFailure, Status: "rate_limited"},
		{name: "claude request contains 429", claude: true, output: `{"type":"user","message":{"content":"HTTP 429"}}` + "\n" + claudeFailure, Status: "failed"},
		{name: "claude untyped result", claude: true, output: `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"HTTP 429"}`, Status: "failed"},
		{name: "codex success", success: true, output: `{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":5}}`, Status: "completed"},
		{name: "codex usage", output: `{"type":"turn.failed","error":{"message":"You've hit your usage limit."}}`, Status: "rate_limited"},
		{name: "codex model output contains 429", output: `{"type":"item.completed","item":{"type":"agent_message","text":"429 usage limit"}}`, Status: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseLiveOutput(tc.claude, []byte(tc.output), tc.success)
			if got.Status != tc.Status {
				t.Fatalf("status %s, expected %s", got.Status, tc.Status)
			}
			if tc.Status == "completed" && (got.input != 11 || got.output != 5) {
				t.Fatalf("unexpected usage: %d / %d", got.input, got.output)
			}
		})
	}
}

func TestLiveProjectOfflineProviderRotation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		usedTurn  bool
		refusal   string
		first     string
		second    string
		wantCalls []string
	}{
		{"429 rotates and stays on fresh login", false, "rate_limited", "completed", "completed", []string{"claude-work-2", "claude-work", "claude-work"}},
		{"429 after tool admission does not retry the turn", true, "rate_limited", "rate_limited", "completed", []string{"claude-work-2", "claude-work"}},
		{"timeout does not rotate", false, "timed_out", "timed_out", "completed", []string{"claude-work-2", "claude-work-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Provider{Route: "claude", claude: [2]string{"claude-work-2", "claude-work"}}
			var calls []string
			launch := func(binary string, claude bool) Outcome {
				if !claude {
					t.Fatal("unexpected launcher")
				}
				calls = append(calls, binary)
				if len(calls) == 1 {
					return Outcome{Status: tc.refusal}
				}
				return Outcome{Status: "completed"}
			}
			first := p.RunAvailable("lead", func() bool { return tc.usedTurn }, launch)
			second := p.RunAvailable("lead", func() bool { return false }, launch)
			if first.Status != tc.first || second.Status != tc.second || !slices.Equal(calls, tc.wantCalls) {
				t.Fatalf("status=%s,%s launchers=%v", first.Status, second.Status, calls)
			}
		})
	}
}

func TestLiveProjectOfflineLauncherEnvironment(t *testing.T) {
	t.Setenv("BREANS_FIXTURE_UNLISTED_ROLE", "synthetic-only")
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `
		test -n "$HOME" && test -n "$PATH" && test "$TMPDIR" = "$1" &&
		test -z "${BREANS_FIXTURE_UNLISTED_ROLE+x}" && test -z "${OPENAI_API_KEY+x}" &&
		test -z "${ANTHROPIC_API_KEY+x}" && test -z "${HTTPS_PROXY+x}" &&
		test -z "${ANTHROPIC_BASE_URL+x}"
	`, "fixture-launcher", dir)
	cmd.Env = liveLauncherEnv(dir)
	if err := cmd.Run(); err != nil {
		t.Fatalf("isolated launcher environment is wrong: %v", err)
	}
}
