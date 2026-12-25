package worksession_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

func TestCodexSettingsAfterCompletedTurnApplyOnlyToTheNextExactTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	lines := []string{
		`{"type":"session_meta","payload":{"id":"native-session","cli_version":"0.161.0"}}`,
		`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_id":"native-session","thread_settings":{"model":"requested-a","reasoning_effort":"low"}}}`,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-a","item":{"type":"UserMessage","content":[{"type":"text","text":"first input"}]}}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-a","last_agent_message":"first answer"}}`,
		`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_id":"native-session","thread_settings":{"model":"requested-b","reasoning_effort":"high"}}}`,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-b"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"turn-b","item":{"type":"UserMessage","content":[{"type":"text","text":"second input"}]}}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-b","last_agent_message":"second answer"}}`,
	}
	var offset int64
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range lines {
		if _, err := fmt.Fprintln(file, line); err != nil {
			if closeErr := file.Close(); closeErr != nil {
				t.Errorf("close journal after write error: %v", closeErr)
			}
			t.Fatal(err)
		}
		if i == 5 {
			offset += int64(len(line) + 1)
		} else if i < 5 {
			offset += int64(len(line) + 1)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	tracker, err := worksession.NewTracker(worksession.FormatCodex, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tracker.Read(); err != nil {
		t.Fatal(err)
	}
	turns := tracker.Turns()
	if len(turns) != 2 || turns[0].Runtime == nil || turns[1].Runtime == nil {
		t.Fatalf("expected exact runtime for both explicit turns: %+v", turns)
	}
	if turns[0].Runtime.Model != "requested-a" || turns[0].Runtime.Effort != "low" ||
		turns[1].Runtime.Model != "requested-b" || turns[1].Runtime.Effort != "high" {
		t.Fatalf("later settings rewrote or contaminated a native turn: first=%+v second=%+v", turns[0].Runtime, turns[1].Runtime)
	}

	// A host restart at the exact byte offset after the newer settings recovers
	// only that pre-boundary evidence for the next unread turn.
	recovered, err := worksession.NewTracker(worksession.FormatCodex, path, offset)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := recovered.Read(); err != nil {
		t.Fatal(err)
	}
	recoveredTurns := recovered.Turns()
	if len(recoveredTurns) != 1 || recoveredTurns[0].ID != "turn-b" || recoveredTurns[0].Runtime == nil ||
		recoveredTurns[0].Runtime.Model != "requested-b" || recoveredTurns[0].Runtime.Effort != "high" {
		t.Fatalf("bounded same-session prefix did not recover only the next turn: %+v", recoveredTurns)
	}
}

func TestClaudeSidechainCannotSupplyTheMainTurnRuntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	lines := []string{
		`{"type":"user","uuid":"turn-1","message":{"role":"user","content":"main input"},"version":"2.1.293","isSidechain":false}`,
		`{"type":"assistant","message":{"role":"assistant","model":"sidechain-model","content":[{"type":"text","text":"sidechain"}]},"version":"2.1.293","perTurnEffort":"max","isSidechain":true}`,
		`{"type":"assistant","message":{"role":"assistant","model":"main-model","content":[{"type":"text","text":"main answer"}]},"version":"2.1.293","perTurnEffort":"medium","effort":"medium","isSidechain":false}`,
		`{"type":"system","subtype":"turn_duration","version":"2.1.293","isSidechain":false}`,
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(file, line); err != nil {
			if closeErr := file.Close(); closeErr != nil {
				t.Errorf("close journal after write error: %v", closeErr)
			}
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	tracker, err := worksession.NewTracker(worksession.FormatClaude, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tracker.Read(); err != nil {
		t.Fatal(err)
	}
	turns := tracker.Turns()
	if len(turns) != 1 || !turns[0].Done || turns[0].Runtime == nil {
		t.Fatalf("main Claude turn lacks its explicit runtime: %+v", turns)
	}
	if turns[0].Runtime.Model != "main-model" || turns[0].Runtime.Effort != "medium" {
		t.Fatalf("runtime was taken from a sidechain rather than the main answer: %+v", turns[0].Runtime)
	}
}
