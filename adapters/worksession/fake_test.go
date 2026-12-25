package worksession

import (
	"bytes"
	"strings"
	"testing"
)

// TestFakeAgentTakesAPasteAsOneMessage: the host pastes a chat message with its scope note as one bracketed paste; the fake
// agent answered each line as its own turn, so the host never saw the answer to the message it typed (IMPL-077, the computer's
// chat on the stand). A paste is one message; its answer names the first line only.
func TestFakeAgentTakesAPasteAsOneMessage(t *testing.T) {
	in := strings.NewReader(pasteStart + "Что по состоянию моего пк?\n\nBreans scoped note." + pasteEnd + "\n/exit\n")
	var out bytes.Buffer
	if code := RunFake([]string{"--agent", "Кооператор"}, in, &out); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	got := out.String()
	if !strings.Contains(got, bracketedPasteOn) {
		t.Fatal("the fake did not ask for bracketed paste")
	}
	if strings.Count(got, "fake agent: received") != 1 || !strings.Contains(got, `fake agent: received "Что по состоянию моего пк?"`) {
		t.Fatalf("a paste answered as several turns: %q", got)
	}
}
