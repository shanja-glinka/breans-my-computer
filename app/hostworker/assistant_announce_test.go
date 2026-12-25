package hostworker

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// The loop is announced for an executor only where the host runs its assistant sessions. A system host names Codex alone, so Claude is
// not announced there even at a version the registry serves a live session; a personal host announces both (IMPL-083 F01).
func TestAssistantLoopAnnouncedOnlyForTheExecutorsTheHostServes(t *testing.T) {
	const codexVersion, claudeVersion = clisupport.CodexFrom, clisupport.ClaudeFrom
	if !clisupport.AppServer(clisupport.Codex, codexVersion) || !clisupport.AppServer(clisupport.Claude, claudeVersion) {
		t.Fatal("precondition: both versions serve a live session")
	}
	serveCodex := func(name string) bool { return name == clisupport.Codex }
	cases := []struct {
		name     string
		cfg      Config
		executor string
		version  string
		want     bool
	}{
		{"personal host announces claude", Config{AssistantLoop: true}, clisupport.Claude, claudeVersion, true},
		{"personal host announces codex", Config{AssistantLoop: true}, clisupport.Codex, codexVersion, true},
		{"system host announces codex", Config{AssistantLoop: true, AssistantExecutor: serveCodex}, clisupport.Codex, codexVersion, true},
		{"system host does not announce claude", Config{AssistantLoop: true, AssistantExecutor: serveCodex}, clisupport.Claude, claudeVersion, false},
		{"loop off announces nothing", Config{AssistantExecutor: serveCodex}, clisupport.Codex, codexVersion, false},
		{"version outside the range", Config{AssistantLoop: true, AssistantExecutor: serveCodex}, clisupport.Codex, "0.1.0", false},
	}
	for _, tc := range cases {
		w := &Worker{cfg: tc.cfg}
		if got := w.assistantLoopAnnounced(tc.executor, tc.version); got != tc.want {
			t.Errorf("%s: announced = %v, want %v", tc.name, got, tc.want)
		}
	}
}
