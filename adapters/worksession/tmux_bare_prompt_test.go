package worksession

import (
	"strings"
	"testing"
)

func TestBareCodexCapture(t *testing.T) {
	t.Parallel()
	const (
		idleState = "%0 0 1 0 0 1 2 1"
		prompt    = "\x1b[1m› \x1b[0;2mAsk Codex to do anything\x1b[0m\n"
		footer    = "  ? for shortcuts\n"
	)
	tests := []struct {
		name, before, screen, after string
		bare                        bool
	}{
		{"empty styled composer", idleState, prompt + "\n" + footer, idleState, true},
		{"empty with status row", idleState, prompt + "  GPT medium · /tmp/x\n" + footer, idleState, true},
		{"empty with mode and status", idleState, prompt + "\n  GPT 5.6 medium · ~/workspace\n  Default mode · ? for shortcuts     right status\n", idleState, true},
		{"single line draft", idleState, "› unsent\n" + footer, idleState, false},
		{"typed placeholder words", idleState, "› Ask Codex to do anything\n" + footer, idleState, false},
		{"multiline draft", idleState, "› \n  second line of draft\n" + footer, idleState, false},
		{"footer hidden", idleState, prompt + "  GPT medium · /tmp/x\n", idleState, false},
		{"fake old footer with other rows below", idleState, prompt + footer + "\nmore text\n", idleState, false},
		{"cursor moved", "%0 0 1 0 0 1 4 1", prompt + footer, "%0 0 1 0 0 1 4 1", false},
		{"attached client", "%0 1 1 0 0 1 2 1", prompt + footer, "%0 1 1 0 0 1 2 1", false},
		{"copy mode", "%0 0 1 0 1 1 2 1", prompt + footer, "%0 0 1 0 1 1 2 1", false},
		{"multiple panes", "%0 0 2 0 0 1 2 1", prompt + footer, "%0 0 2 0 0 1 2 1", false},
		{"pane changed", idleState, prompt + footer, "%1 0 1 0 0 1 2 1", false},
		{"hidden cursor", "%0 0 1 0 0 0 2 1", prompt + footer, "%0 0 1 0 0 0 2 1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := strings.Join([]string{tt.before, "previous reply", tt.screen + tt.after, ""}, "\n")
			if got := bareCodexCapture(raw); got != tt.bare {
				t.Fatalf("empty composer = %v, want %v", got, tt.bare)
			}
		})
	}
}
