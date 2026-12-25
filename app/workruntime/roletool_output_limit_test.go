package workruntime

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// desktopCallOutputLimit is the largest stdout the tool desktop_call of the content curator prints as an answer
// (assemblies/content-curator/generate-package.cjs: a larger one is replaced by a short output_too_large error). It sits under the limit of
// Work, which cuts the output of a role tool by raw bytes, so a valid JSON answer is never cut into an invalid one.
const desktopCallOutputLimit = 32000

// TestADesktopCallAnswerAtItsLimitIsNotCutInWork is the guard of the accounting of Work for a text tool: the output is cut by raw bytes
// at MaxToolOutputToAgent, however it is escaped, so an answer of the size the adapter still prints, quote-heavy or plain, reaches the
// agent whole and as the valid JSON it is, and the outcome that carries it says it was not cut.
func TestADesktopCallAnswerAtItsLimitIsNotCutInWork(t *testing.T) {
	if desktopCallOutputLimit >= MaxToolOutputToAgent {
		t.Fatalf("the limit of the adapter %d is not under the limit of Work %d", desktopCallOutputLimit, MaxToolOutputToAgent)
	}
	for name, fill := range map[string]string{"plain": "x", "quotes": `"`, "markup": "&<>"} {
		wrap := len(`{"ok":true,"command":"snapshot","data":{"fixture":""}}`)
		unit, err := json.Marshal(fill) // what one repeat costs inside the answer once it is written as JSON
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Repeat(fill, (desktopCallOutputLimit-wrap)/(len(unit)-2))
		raw, err := json.Marshal(map[string]any{"ok": true, "command": "snapshot", "data": map[string]string{"fixture": text}})
		if err != nil {
			t.Fatal(err)
		}
		out := string(raw)
		if len(out) > MaxToolOutputToAgent {
			t.Fatalf("%s: the case is %d bytes, over the limit of Work", name, len(out))
		}
		got, cut := capToolOutput(out, false)
		if cut || got != out {
			t.Fatalf("%s: an answer of %d bytes was cut to %d (cut %v)", name, len(out), len(got), cut)
		}
		var outcome workskillv1.ToolOutcome
		if err := json.Unmarshal(workskillv1.ToolOutcome{ExitCode: 0, Output: got, Truncated: cut}.Encode(), &outcome); err != nil {
			t.Fatal(err)
		}
		if outcome.Truncated || outcome.Output != out || !json.Valid([]byte(outcome.Output)) {
			t.Fatalf("%s: the outcome of Work lost or cut the answer", name)
		}
	}
	// Above the limit of Work the answer is cut and marked: the reason the adapter must refuse it first.
	big := strings.Repeat("x", MaxToolOutputToAgent+1)
	if got, cut := capToolOutput(big, false); !cut || len(got) != MaxToolOutputToAgent {
		t.Fatalf("an answer above the limit: %d bytes, cut %v", len(got), cut)
	}
}
