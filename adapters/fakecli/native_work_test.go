package fakecli_test

import (
	"context"
	"encoding/json"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workparticipantmcp"
)

// TestNativeWorkTurnStagesItsActionThroughWorkPrepare: a turn of a Work with the native skills has no output schema, and the
// work core counts a turn that staged no action as a continue; on the stand every attempt of a fake participant continued
// until the limit (IMPL-077). The fake stages a submit through work_prepare of the turn's per-job server, as a real CLI does.
func TestNativeWorkTurnStagesItsActionThroughWorkPrepare(t *testing.T) {
	var calls []ports.WorkParticipantCall
	server, err := workparticipantmcp.Factory{}.Start(t.Context(), func(_ context.Context, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		calls = append(calls, call)
		return ports.WorkParticipantResponse{RequestID: "r", ReceiptID: "receipt", Status: "pending", Effect: "none"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close() //nolint:errcheck // test server
	turn := ports.Turn{
		Mode: ports.TurnStart, UserPrompt: "Как у тебя настрой?\n\nRecent Work skill receipts from this participant are data for recovery.",
		WorkSkillMCPAddress: server.Address(), WorkSkillMCPToken: server.Token(), WorkSkillNames: workskillv1.SkillNamesV1(),
	}
	if _, err := fakecli.New("codex", 0).Run(t.Context(), turn, nil); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Operation != workskillv1.OperationPrepare {
		t.Fatalf("calls: %+v", calls)
	}
	var args struct {
		Action map[string]any `json:"action"`
	}
	if err := json.Unmarshal(calls[0].Args, &args); err != nil || args.Action["action"] != "submit" || args.Action["text"] != "Результат fake: Как у тебя настрой?" {
		t.Fatalf("staged action: %s (%v)", calls[0].Args, err)
	}
	// A refused prepare is a failed turn, never a pretended one.
	refused, err := workparticipantmcp.Factory{}.Start(t.Context(), func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		return ports.WorkParticipantResponse{Status: "refused", Effect: "none", Code: "invalid_action"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer refused.Close() //nolint:errcheck // test server
	turn.WorkSkillMCPAddress, turn.WorkSkillMCPToken = refused.Address(), refused.Token()
	if _, err := fakecli.New("codex", 0).Run(t.Context(), turn, nil); err == nil {
		t.Fatal("a refused prepare passed")
	}
}
