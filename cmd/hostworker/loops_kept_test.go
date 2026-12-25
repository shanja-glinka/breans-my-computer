package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// What is kept after a process are the session files of the CLI alone: never the folder that held its login.
func TestKeptThreadsLieApartFromTheLogin(t *testing.T) {
	env := []string{"HOME=/owner", "CLAUDE_CONFIG_DIR=/owner/.claude-work"}
	for name, tc := range map[string]struct {
		ref  hostworker.ThreadRef
		want string
	}{
		"codex of the owner":  {hostworker.ThreadRef{Executor: clisupport.Codex, SessionKey: "s1"}, "/state/home/.codex-loop/sessions"},
		"codex of a login":    {hostworker.ThreadRef{Executor: clisupport.Codex, SessionKey: "s1", LoginID: "second", LoginGeneration: 3}, "/state/home/login/second/3/.codex-loop/sessions"},
		"claude of the owner": {hostworker.ThreadRef{Executor: clisupport.Claude, SessionKey: "s1"}, "/owner/.claude-work/projects/-state-loop-cwd-s1"},
		"another executor":    {hostworker.ThreadRef{Executor: "gemini", SessionKey: "s1"}, ""},
	} {
		var want []string
		if tc.want != "" {
			want = []string{tc.want}
		}
		if got := personalThreadRoots("/state", env, tc.ref); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	cfg, err := systemAssistantConfig(systemCLIs{}, nil, systemFakeRunner{}, nil, nil, "/root", "/sessions", nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for executor, folder := range map[string]string{clisupport.Codex: "sessions", clisupport.Claude: "projects"} {
		principal := "p"
		if executor == clisupport.Claude {
			principal = "p-claude"
		}
		want := filepath.Join(systemServerTree("/sessions", principal, "s1"), "journal", folder)
		if got := cfg.ThreadRoots(hostworker.ThreadRef{Executor: executor, Principal: principal, SessionKey: "s1"}); !slices.Equal(got, []string{want}) {
			t.Errorf("%s on a shared host: %v, want %s", executor, got, want)
		}
	}
}
