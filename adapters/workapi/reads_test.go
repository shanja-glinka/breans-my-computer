package workapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// textState returns a state whose texts are distinct, so a test can see whether an answer carries one of them.
func textState() work.State {
	return work.State{
		Work:  work.Work{ID: "w1", OwnerID: "owner"},
		Items: []work.Item{{ID: "i1", Goal: "ship the thing", State: work.ItemRunning, Revision: 2}},
		Attempts: []work.Attempt{{
			ID: "a1", ItemID: "i1", Generation: 1, ExecutionRequestID: "e1",
			Result: &work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "bob", Text: "done text", Evidence: []string{"ev1", "evidence-two"}},
		}},
		Questions: []work.Question{{ID: "q1", ItemID: "i1", AskedBy: "bob", Text: "which environment?"}},
		Messages:  []work.Message{{ID: "m1", AuthorID: "alice", Text: "hello world", AddressedTo: "bob", ItemID: "i1", Seq: 3}},
		NextSeq:   4,
	}
}

// clientOf serves st on a socket and returns a client of it.
func clientOf(t *testing.T, st work.State) *Client {
	t.Helper()
	deps := Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{st: st}, Catalog: &fakeCatalog{}}
	return NewClient(startServer(t, deps), 5*time.Second)
}

// TestStateProjectionCarriesLengthsAndNoText checks that the state answer keeps the counts, the lengths and the
// listed records, and that no text of the work appears in the answer.
func TestStateProjectionCarriesLengthsAndNoText(t *testing.T) {
	resp, err := clientOf(t, textState()).Do(context.Background(), workv1.Request{Op: workv1.OpLoad, WorkID: "w1"})
	if err != nil || resp.State == nil {
		t.Fatalf("load: %+v, %v", resp, err)
	}
	st := resp.State
	if st.Counts.Items != 1 || st.Counts.Attempts != 1 || st.Counts.Questions != 1 || st.Counts.Messages != 1 {
		t.Fatalf("counts: %+v", st.Counts)
	}
	if len(st.Items) != 1 || len(st.Attempts) != 1 || len(st.Questions) != 1 || st.Attempts[0].Result == nil {
		t.Fatalf("state lists: %+v", st)
	}
	if st.Items[0].GoalBytes != len("ship the thing") || st.Items[0].AttemptsTotal != 1 || st.Items[0].QuestionsTotal != 1 {
		t.Fatalf("item view: %+v", st.Items[0])
	}
	if st.Questions[0].TextBytes != len("which environment?") {
		t.Fatalf("question bytes: %d", st.Questions[0].TextBytes)
	}
	res := st.Attempts[0].Result
	if res.SubmittedBy != "bob" || res.TextBytes != len("done text") || res.EvidenceBytes != len("ev1")+len("evidence-two") {
		t.Fatalf("result view: %+v", res)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"hello world", "ship the thing", "which environment?", "done text", "evidence-two"} {
		if strings.Contains(string(raw), text) {
			t.Errorf("the state answer carries the text %q", text)
		}
	}
}

// TestMessageAndResultOperationsReadOneText checks the message and result operations and their refusals.
func TestMessageAndResultOperationsReadOneText(t *testing.T) {
	client := clientOf(t, textState())
	ctx := context.Background()

	msg, err := client.Do(ctx, workv1.Request{Op: workv1.OpMessage, WorkID: "w1", Payload: json.RawMessage(`{"message_id":"m1"}`)})
	if err != nil || msg.Error != nil || msg.Message == nil || msg.Message.ID != "m1" || msg.Message.Text != "hello world" {
		t.Fatalf("message: %+v, %v", msg, err)
	}
	res, err := client.Do(ctx, workv1.Request{Op: workv1.OpResult, WorkID: "w1", Payload: json.RawMessage(`{"execution_request_id":"e1"}`)})
	if err != nil || res.Error != nil || res.Result == nil || res.Result.ExecutionRequestID != "e1" || res.Result.Text != "done text" || len(res.Result.Evidence) != 2 || res.Result.Evidence[1] != "evidence-two" {
		t.Fatalf("result: %+v, %v", res, err)
	}

	cases := []struct {
		name string
		req  workv1.Request
		code string
	}{
		{"unknown message", workv1.Request{Op: workv1.OpMessage, WorkID: "w1", Payload: json.RawMessage(`{"message_id":"m9"}`)}, workv1.CodeNotFound},
		{"message without id", workv1.Request{Op: workv1.OpMessage, WorkID: "w1"}, workv1.CodeInvalidRequest},
		{"message with an undeclared field", workv1.Request{Op: workv1.OpMessage, WorkID: "w1", Payload: json.RawMessage(`{"message_id":"m1","extra":1}`)}, workv1.CodeInvalidRequest},
		{"result of a request without result", workv1.Request{Op: workv1.OpResult, WorkID: "w1", Payload: json.RawMessage(`{"execution_request_id":"e9"}`)}, workv1.CodeNotFound},
		{"result of an unknown work", workv1.Request{Op: workv1.OpResult, WorkID: "w9", Payload: json.RawMessage(`{"execution_request_id":"e1"}`)}, workv1.CodeUnknownWork},
	}
	for _, c := range cases {
		resp, err := client.Do(ctx, c.req)
		if err != nil || resp.Error == nil || resp.Error.Code != c.code {
			t.Errorf("%s: %+v, %v; want code %s", c.name, resp, err, c.code)
		}
	}
}

// TestItemAndQuestionOperationsReadTheirTexts checks the item and question operations: the goal of an item and
// the text of a question are read by their own ids, and an unknown id is not found.
func TestItemAndQuestionOperationsReadTheirTexts(t *testing.T) {
	client := clientOf(t, textState())
	ctx := context.Background()

	item, err := client.Do(ctx, workv1.Request{Op: workv1.OpItem, WorkID: "w1", Payload: json.RawMessage(`{"item_id":"i1"}`)})
	if err != nil || item.Error != nil || item.Item == nil || item.Item.ID != "i1" || item.Item.Goal != "ship the thing" {
		t.Fatalf("item: %+v, %v", item, err)
	}
	question, err := client.Do(ctx, workv1.Request{Op: workv1.OpQuestion, WorkID: "w1", Payload: json.RawMessage(`{"question_id":"q1"}`)})
	if err != nil || question.Error != nil || question.Question == nil || question.Question.Text != "which environment?" {
		t.Fatalf("question: %+v, %v", question, err)
	}

	cases := []struct {
		name string
		req  workv1.Request
		code string
	}{
		{"unknown item", workv1.Request{Op: workv1.OpItem, WorkID: "w1", Payload: json.RawMessage(`{"item_id":"i9"}`)}, workv1.CodeNotFound},
		{"item without id", workv1.Request{Op: workv1.OpItem, WorkID: "w1"}, workv1.CodeInvalidRequest},
		{"unknown question", workv1.Request{Op: workv1.OpQuestion, WorkID: "w1", Payload: json.RawMessage(`{"question_id":"q9"}`)}, workv1.CodeNotFound},
		{"question with an undeclared field", workv1.Request{Op: workv1.OpQuestion, WorkID: "w1", Payload: json.RawMessage(`{"question_id":"q1","item_id":"i1"}`)}, workv1.CodeInvalidRequest},
	}
	for _, c := range cases {
		resp, err := client.Do(ctx, c.req)
		if err != nil || resp.Error == nil || resp.Error.Code != c.code {
			t.Errorf("%s: %+v, %v; want code %s", c.name, resp, err, c.code)
		}
	}
}

// manyMessages returns a state with n kept messages m1 to mn, in seq order, each with its own text.
func manyMessages(n int) work.State {
	st := work.State{Work: work.Work{ID: "w1", OwnerID: "owner"}, NextSeq: int64(n) + 1}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("m%d", i)
		st.Messages = append(st.Messages, work.Message{ID: id, AuthorID: "alice", Text: "text of " + id, Seq: int64(i)})
	}
	return st
}

// TestMessagesPagesWalkEveryMessageOnce checks that the messages pages follow the cursor in seq order, that each
// message appears once, and that a page refuses an unknown cursor and a limit outside the bound.
func TestMessagesPagesWalkEveryMessageOnce(t *testing.T) {
	client := clientOf(t, manyMessages(5))
	ctx := context.Background()

	var seen []string
	after := ""
	for page := range 10 {
		payload := map[string]any{"limit": 2}
		if after != "" {
			payload["after"] = after
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpMessages, WorkID: "w1", Payload: raw})
		if err != nil || resp.Error != nil || resp.Messages == nil {
			t.Fatalf("page %d: %+v, %v", page, resp, err)
		}
		for _, m := range resp.Messages.Messages {
			seen = append(seen, m.ID)
			if m.TextBytes != len("text of "+m.ID) {
				t.Fatalf("message %s: text bytes %d", m.ID, m.TextBytes)
			}
		}
		if resp.Messages.NextAfter == "" {
			break
		}
		after = resp.Messages.NextAfter
	}
	if strings.Join(seen, ",") != "m1,m2,m3,m4,m5" {
		t.Fatalf("walk: %v", seen)
	}

	all, err := client.Do(ctx, workv1.Request{Op: workv1.OpMessages, WorkID: "w1"})
	if err != nil || all.Messages == nil || len(all.Messages.Messages) != 5 || all.Messages.NextAfter != "" {
		t.Fatalf("default page: %+v, %v", all, err)
	}

	refused := []string{
		`{"after":"m9"}`,
		`{"limit":501}`,
		`{"limit":-1}`,
		`{"cursor":"m1"}`,
		`{"after":"` + strings.Repeat("a", 129) + `"}`,
	}
	for _, payload := range refused {
		resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpMessages, WorkID: "w1", Payload: json.RawMessage(payload)})
		if err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest {
			t.Errorf("payload %s: %+v, %v; want invalid_request", payload, resp, err)
		}
	}
}

// itemsState returns a state with n ready items i1 to in. Item i1 has the highest accepted seq, so the state
// order is in, ..., i1, and item i5 has one attempt.
func itemsState(n int) work.State {
	st := work.State{Work: work.Work{ID: "w1", OwnerID: "owner"}, NextSeq: int64(n) + 1}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("i%d", i)
		st.Items = append(st.Items, work.Item{ID: id, Goal: "goal of " + id, State: work.ItemReady, AcceptedSeq: int64(n - i + 1)})
	}
	st.Attempts = []work.Attempt{{ID: "a5", ItemID: "i5", ExecutionRequestID: "e5", Generation: 1}}
	return st
}

// TestStatePagesWalkEveryItemOnce checks that the state pages follow the cursor in the order of the accepted
// seq, that each item appears once, that the attempts of a page are those of its items, and that the counts
// are the same on every page.
func TestStatePagesWalkEveryItemOnce(t *testing.T) {
	client := clientOf(t, itemsState(5))
	ctx := context.Background()

	var seen []string
	after := ""
	for page := range 10 {
		payload := map[string]any{"limit": 2}
		if after != "" {
			payload["after"] = after
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpLoad, WorkID: "w1", Payload: raw})
		if err != nil || resp.Error != nil || resp.State == nil {
			t.Fatalf("page %d: %+v, %v", page, resp, err)
		}
		if resp.State.Counts.Items != 5 {
			t.Fatalf("page %d: counts %+v", page, resp.State.Counts)
		}
		onPage := map[string]bool{}
		for _, it := range resp.State.Items {
			seen = append(seen, it.ID)
			onPage[it.ID] = true
		}
		for _, at := range resp.State.Attempts {
			if !onPage[at.ItemID] {
				t.Fatalf("page %d lists an attempt of item %s, which is not on the page", page, at.ItemID)
			}
		}
		if resp.State.NextAfter == "" {
			break
		}
		after = resp.State.NextAfter
	}
	if strings.Join(seen, ",") != "i5,i4,i3,i2,i1" {
		t.Fatalf("walk: %v", seen)
	}

	for _, payload := range []string{`{"after":"i9"}`, `{"limit":501}`} {
		resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpLoad, WorkID: "w1", Payload: json.RawMessage(payload)})
		if err != nil || resp.Error == nil || resp.Error.Code != workv1.CodeInvalidRequest {
			t.Errorf("payload %s: %+v, %v; want invalid_request", payload, resp, err)
		}
	}
}

// TestItemViewListsTheNewestRecordsWithTotals checks that an item view lists at most workv1.MaxListedPerItem
// dependency ids, attempts and questions, the newest ones, and gives the full totals beside them.
func TestItemViewListsTheNewestRecordsWithTotals(t *testing.T) {
	st := work.State{
		Work:  work.Work{ID: "w1", OwnerID: "owner"},
		Items: []work.Item{{ID: "i1", State: work.ItemRunning, DependsOn: []string{"d1", "d2", "d3", "d4", "d5"}}},
	}
	for n := 1; n <= 5; n++ {
		st.Attempts = append(st.Attempts, work.Attempt{ID: fmt.Sprintf("a%d", n), ItemID: "i1", ExecutionRequestID: fmt.Sprintf("e%d", n), Generation: int64(n)})
	}
	for n := 1; n <= 4; n++ {
		st.Questions = append(st.Questions, work.Question{ID: fmt.Sprintf("q%d", n), ItemID: "i1", Text: "question"})
	}
	resp, err := clientOf(t, st).Do(context.Background(), workv1.Request{Op: workv1.OpLoad, WorkID: "w1"})
	if err != nil || resp.State == nil || len(resp.State.Items) != 1 {
		t.Fatalf("load: %+v, %v", resp, err)
	}
	item := resp.State.Items[0]
	if item.AttemptsTotal != 5 || item.QuestionsTotal != 4 || item.DependsOnTotal != 5 {
		t.Fatalf("totals: %+v", item)
	}
	if strings.Join(item.DependsOn, ",") != "d3,d4,d5" {
		t.Fatalf("depends_on: %v", item.DependsOn)
	}
	var attempts, questions []string
	for _, at := range resp.State.Attempts {
		attempts = append(attempts, at.ID)
	}
	for _, q := range resp.State.Questions {
		questions = append(questions, q.ID)
	}
	if strings.Join(attempts, ",") != "a3,a4,a5" || strings.Join(questions, ",") != "q2,q3,q4" {
		t.Fatalf("listed attempts %v, questions %v", attempts, questions)
	}
}

// approvedFixState returns a work whose first item was rejected once and fixed: the fix is done with the approved result,
// and the original waits for the owner with its first draft.
func approvedFixState() work.State {
	return work.State{
		Work: work.Work{ID: "w1", OwnerID: "owner"},
		Items: []work.Item{
			{ID: "i1", Goal: "ship", State: work.ItemSubmitted, Revision: 6},
			{ID: "fix-1", Goal: "fix", ParentID: "i1", FixOf: "i1", State: work.ItemDone, Revision: 4},
		},
		Attempts: []work.Attempt{
			{ID: "a0", ItemID: "i1", Generation: 1, ExecutionRequestID: "e0", Result: nil},
			{ID: "a1", ItemID: "i1", Generation: 2, ExecutionRequestID: "e1", Result: &work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "bob", Text: "first draft"}},
			{ID: "a2", ItemID: "fix-1", Generation: 1, ExecutionRequestID: "e2", Result: &work.Result{ItemID: "fix-1", AttemptID: "a2", SubmittedBy: "bob", Text: "approved text", Evidence: []string{"go test ok"}}},
		},
		NextSeq: 9,
	}
}

// TestOriginalItemShowsTheApprovedResultOfItsFix checks that the owner who reads the result of the original item after the
// review approved its fix gets the approved result, and that the state view counts its size.
func TestOriginalItemShowsTheApprovedResultOfItsFix(t *testing.T) {
	client := clientOf(t, approvedFixState())
	ctx := context.Background()
	for _, id := range []string{"e1", "e2"} {
		res, err := client.Do(ctx, workv1.Request{Op: workv1.OpResult, WorkID: "w1", Payload: json.RawMessage(`{"execution_request_id":"` + id + `"}`)})
		if err != nil || res.Result == nil || res.Result.Text != "approved text" || res.Result.ExecutionRequestID != id || len(res.Result.Evidence) != 1 {
			t.Fatalf("result of %s: %+v, %v", id, res.Result, err)
		}
	}
	resp, err := client.Do(ctx, workv1.Request{Op: workv1.OpLoad, WorkID: "w1"})
	if err != nil || resp.State == nil {
		t.Fatalf("load: %+v, %v", resp, err)
	}
	for _, at := range resp.State.Attempts {
		if at.ExecutionRequestID == "e1" && (at.Result == nil || at.Result.TextBytes != len("approved text")) {
			t.Fatalf("the original shows %+v, want the size of the approved result", at.Result)
		}
	}
}

// TestEarlierResultsOfAnItemKeepTheirOwnText checks that only the newest result of the original item is replaced: an
// earlier attempt of the same item, and an item without an approved fix, answer with their own result.
func TestEarlierResultsOfAnItemKeepTheirOwnText(t *testing.T) {
	st := approvedFixState()
	st.Attempts = append(st.Attempts, work.Attempt{
		ID: "a3", ItemID: "i1", Generation: 3, ExecutionRequestID: "e3",
		Result: &work.Result{ItemID: "i1", AttemptID: "a3", SubmittedBy: "bob", Text: "later draft"},
	})
	client := clientOf(t, st)
	ctx := context.Background()
	res, err := client.Do(ctx, workv1.Request{Op: workv1.OpResult, WorkID: "w1", Payload: json.RawMessage(`{"execution_request_id":"e1"}`)})
	if err != nil || res.Result == nil || res.Result.Text != "first draft" {
		t.Fatalf("an earlier result: %+v, %v", res.Result, err)
	}
	st = approvedFixState()
	st.Items[1].State = work.ItemSubmitted
	res, err = clientOf(t, st).Do(ctx, workv1.Request{Op: workv1.OpResult, WorkID: "w1", Payload: json.RawMessage(`{"execution_request_id":"e1"}`)})
	if err != nil || res.Result == nil || res.Result.Text != "first draft" {
		t.Fatalf("a fix that is not approved: %+v, %v", res.Result, err)
	}
}
