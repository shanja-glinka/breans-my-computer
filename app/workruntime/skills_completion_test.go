package workruntime

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestNativeMissingCompletionKeepsCorrectionSemanticsAndActionableNotice(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "completion-task", "completion-message")
	r.run(t)
	exec := r.execID(t)
	response := missingCompletionRecovery(completionReceipt(exec, work.CodeNativeCompletionMissing, "native CLI completed without preparing a Work action"))
	next, _, outgoing, err := nativeFailureCompletion(r.st.states[testWorkID], "missing-completion", exec, response)
	if err != nil {
		t.Fatal(err)
	}
	if len(outgoing) != 0 || len(next.Attempts) != 1 || next.Attempts[0].Outcome != work.OutcomeContinued || next.Attempts[0].Result != nil || next.Items[0].State != work.ItemReady {
		t.Fatalf("recovery changed the no-effect correction transition: attempts=%+v outgoing=%+v", next.Attempts, outgoing)
	}
	if response.Status != workskillv1.StatusRefused || response.Effect != workskillv1.EffectNone || response.Field != "action" || response.Code != work.CodeNativeCompletionMissing {
		t.Fatalf("missing completion lost its explicit refusal: %+v", response)
	}
	// The host carries Recovery into the next CLI's receipt notices; guidance only in Data would be lost there.
	session := workstate.SkillSession{Calls: []workstate.SkillCallReceipt{{RequestID: response.RequestID, Response: mustJSON(response)}}}
	notices := recentReceiptNotices(next, session, exec)
	if len(notices) != 1 || notices[0].Field != "action" || len(notices[0].Recovery) != 3 {
		t.Fatalf("next-turn notice omitted completion recovery: %+v", notices)
	}
	if !strings.Contains(notices[0].Recovery[0], "original_request_id="+response.RequestID) || !strings.Contains(notices[0].Recovery[1], "do not repeat completed external actions") {
		t.Fatalf("recovery does not first establish prior effects: %+v", notices[0])
	}
	last := notices[0].Recovery[2]
	start := strings.Index(last, "action={")
	end := strings.Index(last, "};")
	if start < 0 || end < 0 {
		t.Fatalf("recovery lacks an exact prepare action shape: %s", last)
	}
	var action struct {
		Action, Text string
		Evidence     []string
	}
	if err := json.Unmarshal([]byte(last[start+len("action="):end+1]), &action); err != nil || action.Action != "submit" || action.Text == "" {
		t.Fatalf("recovery's ordinary completion is malformed: %+v %v", action, err)
	}
	for _, expected := range []string{"work_prepare", "new request_id", "permitted by this turn", "End the CLI turn after pending", "final prose alone does not submit"} {
		if !strings.Contains(last, expected) {
			t.Fatalf("recovery omitted %q: %s", expected, last)
		}
	}
}

func TestNativeCompletionPlaceholderHasNoMissingActionGuidance(t *testing.T) {
	// Finalization also creates this placeholder before judging a pending action. Only the actual missing-action branch
	// adds its recovery; a successful prepared receipt must not inherit its field or instructions.
	for _, code := range []string{work.CodeNativeCompletionMissing, work.CodeNativeIntentStale} {
		response := completionReceipt("other-execution", code, "placeholder before pending action is judged")
		if response.Field != "" || len(response.Recovery) != 1 || response.Recovery[0] != workskillv1.OperationReceipt {
			t.Fatalf("completion placeholder inherited missing-action guidance: %+v", response)
		}
	}
}
