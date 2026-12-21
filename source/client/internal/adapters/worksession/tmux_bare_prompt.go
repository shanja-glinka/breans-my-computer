package worksession

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	codexPlaceholder = "Ask Codex to do anything"
	barePromptFormat = "#{pane_id} #{session_attached} #{window_panes} #{pane_dead} #{pane_in_mode} #{cursor_flag} #{cursor_x} #{cursor_y}"
)

var (
	terminalRendition = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	codexBareLine     = regexp.MustCompile(`^( *)›(?:[ \x{00A0}](?:Ask Codex to do anything)?)?$`)
	codexStatusLine   = regexp.MustCompile(`^GPT [^\r\n]* · [~/][^\r\n]*$`)
	codexEmptyFooter  = regexp.MustCompile(`^(?:[^\r\n]{1,24} · )?\? for shortcuts(?: {2,}[^\r\n]*)?$`)
)

// BarePrompt verifies that a detached Codex pane has an empty input composer.
// It applies only before replacing a restored process and is stricter than Readiness.
func (t *Tmux) BarePrompt(ctx context.Context, key, executor string) (bool, error) {
	if executor != "codex" {
		return false, nil
	}
	n, err := name(key)
	if err != nil {
		return false, err
	}
	target := "=" + n + ":"
	capture, err := t.run(ctx, t.socketOf(key),
		"display-message", "-p", "-t", target, barePromptFormat, ";",
		"capture-pane", "-ep", "-t", target, ";",
		"display-message", "-p", "-t", target, barePromptFormat,
	)
	return err == nil && bareCodexCapture(string(capture)), err
}

func bareCodexCapture(capture string) bool {
	lines := strings.Split(strings.TrimSuffix(capture, "\n"), "\n")
	if len(lines) < 3 || lines[0] != lines[len(lines)-1] {
		return false
	}
	state := strings.Fields(lines[0])
	if len(state) != 8 || !strings.HasPrefix(state[0], "%") ||
		state[1] != "0" || state[2] != "1" || state[3] != "0" || state[4] != "0" || state[5] != "1" {
		return false
	}
	x, xErr := strconv.Atoi(state[6])
	y, yErr := strconv.Atoi(state[7])
	rows := lines[1 : len(lines)-1]
	if xErr != nil || yErr != nil || y < 0 || y >= len(rows)-1 {
		return false
	}
	plain := terminalRendition.ReplaceAllString(strings.Join(rows, "\n"), "")
	if ScreenReadiness(plain) != ports.InputReady {
		return false
	}
	match := codexBareLine.FindStringSubmatch(terminalRendition.ReplaceAllString(rows[y], ""))
	if len(match) != 2 || x != len(match[1])+2 {
		return false
	}
	if before, _, hasPlaceholder := strings.Cut(rows[y], codexPlaceholder); hasPlaceholder &&
		!strings.HasSuffix(before, "\x1b[2m") && !strings.HasSuffix(before, "\x1b[0;2m") {
		return false
	}
	// Codex suppresses the shortcuts hint with a draft, an attachment, or a
	// pending paste. Only accept that hint under the current composer's cursor.
	tail := strings.TrimSpace(terminalRendition.ReplaceAllString(strings.Join(rows[y+1:], "\n"), ""))
	footer, rest, more := strings.Cut(tail, "\n")
	if more {
		return codexStatusLine.MatchString(footer) && codexEmptyFooter.MatchString(strings.TrimSpace(rest))
	}
	return codexEmptyFooter.MatchString(footer)
}
