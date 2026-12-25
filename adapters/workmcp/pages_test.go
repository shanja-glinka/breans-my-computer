package workmcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// payloadOf decodes the payload of a sent request into an object.
func payloadOf(t *testing.T, req workv1.Request) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(req.Payload, &m); err != nil {
		t.Fatalf("payload %s: %v", req.Payload, err)
	}
	return m
}

// TestPagingArgumentsReachTheWorkCore checks that the cursor and the limit of work_state reach the work core as the
// page payload, and that a call without them sends an empty page request.
func TestPagingArgumentsReachTheWorkCore(t *testing.T) {
	caller := &fakeCaller{answer: workv1.Response{State: &workv1.State{Work: workv1.WorkConfig{ID: "w1"}, NextSeq: 1}}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_state", map[string]any{"work_id": "w1", "after": "i4", "limit": 2})
	if res.IsError {
		t.Fatalf("state call failed: %s", text(t, res))
	}
	sent := caller.sent()
	if len(sent) != 1 || sent[0].Op != workv1.OpLoad || sent[0].V != workv1.Version {
		t.Fatalf("sent requests: %+v", sent)
	}
	if p := payloadOf(t, sent[0]); p["after"] != "i4" || p["limit"] != float64(2) {
		t.Fatalf("page payload: %v", p)
	}

	callTool(t, cs, "work_state", map[string]any{"work_id": "w1"})
	sent = caller.sent()
	if len(sent) != 2 {
		t.Fatalf("sent requests: %+v", sent)
	}
	if p := payloadOf(t, sent[1]); len(p) != 0 {
		t.Fatalf("a call without paging sent %v", p)
	}
}

// TestMessagesToolPagesTheMessages checks that work_messages sends the messages operation with its cursor and
// returns the page with its next cursor.
func TestMessagesToolPagesTheMessages(t *testing.T) {
	caller := &fakeCaller{answer: workv1.Response{Messages: &workv1.MessagePage{Messages: []workv1.Message{{ID: "m1", TextBytes: 3}}, NextAfter: "m1"}}}
	cs := connect(t, New(caller, fakeIDs{}))

	res := callTool(t, cs, "work_messages", map[string]any{"work_id": "w1", "after": "m0", "limit": 1})
	if res.IsError || !strings.Contains(text(t, res), `"next_after":"m1"`) {
		t.Fatalf("messages result: error=%v text=%s", res.IsError, text(t, res))
	}
	sent := caller.sent()
	if len(sent) != 1 || sent[0].Op != workv1.OpMessages {
		t.Fatalf("sent requests: %+v", sent)
	}
	if p := payloadOf(t, sent[0]); p["after"] != "m0" || p["limit"] != float64(1) {
		t.Fatalf("messages payload: %v", p)
	}
}

// TestItemAndQuestionToolsReadTheirTexts checks that work_item and work_question send their operations with the
// id they name and return the text.
func TestItemAndQuestionToolsReadTheirTexts(t *testing.T) {
	itemCaller := &fakeCaller{answer: workv1.Response{Item: &workv1.ItemBody{ID: "i1", Goal: "ship"}}}
	res := callTool(t, connect(t, New(itemCaller, fakeIDs{})), "work_item", map[string]any{"work_id": "w1", "item_id": "i1"})
	if res.IsError || !strings.Contains(text(t, res), `"goal":"ship"`) {
		t.Fatalf("item result: error=%v text=%s", res.IsError, text(t, res))
	}
	if sent := itemCaller.sent(); len(sent) != 1 || sent[0].Op != workv1.OpItem || payloadOf(t, sent[0])["item_id"] != "i1" {
		t.Fatalf("item request: %+v", sent)
	}

	questionCaller := &fakeCaller{answer: workv1.Response{Question: &workv1.QuestionBody{ID: "q1", Text: "which env"}}}
	res = callTool(t, connect(t, New(questionCaller, fakeIDs{})), "work_question", map[string]any{"work_id": "w1", "question_id": "q1"})
	if res.IsError || !strings.Contains(text(t, res), `"text":"which env"`) {
		t.Fatalf("question result: error=%v text=%s", res.IsError, text(t, res))
	}
	if sent := questionCaller.sent(); len(sent) != 1 || sent[0].Op != workv1.OpQuestion || payloadOf(t, sent[0])["question_id"] != "q1" {
		t.Fatalf("question request: %+v", sent)
	}
}
