package workapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// historyBoundBytes is the bound of one history page of workv1.MaxPageLimit entries, computed in the doc comment of
// pages.go: 500 attempt views of 2010 bytes, and an envelope of less than 1 KiB.
const historyBoundBytes = 1_006_024

// historyState returns a state of work w1. Its item i1 has the given number of attempts e1 to en, four questions q1 to
// q4 and five dependencies d1 to d5; its item i2 has an attempt, a question and a dependency of its own, which the
// history of i1 must leave out.
func historyState(attempts int) work.State {
	st := work.State{
		Work: work.Work{ID: "w1", OwnerID: "owner"},
		Items: []work.Item{
			{ID: "i1", State: work.ItemRunning, DependsOn: []string{"d1", "d2", "d3", "d4", "d5"}},
			{ID: "i2", State: work.ItemRunning, DependsOn: []string{"d-other"}},
		},
		Questions: []work.Question{
			{ID: "q1", ItemID: "i1"},
			{ID: "q2", ItemID: "i1"},
			{ID: "q3", ItemID: "i1"},
			{ID: "q4", ItemID: "i1"},
			{ID: "q-other", ItemID: "i2"},
		},
		NextSeq: 1,
	}
	for g := range attempts {
		st.Attempts = append(st.Attempts, work.Attempt{
			ID: fmt.Sprintf("a%d", g+1), ItemID: "i1", Generation: int64(g + 1), ExecutionRequestID: fmt.Sprintf("e%d", g+1),
		})
	}
	st.Attempts = append(st.Attempts, work.Attempt{ID: "a-other", ItemID: "i2", Generation: 1, ExecutionRequestID: "e-other"})
	return st
}

func TestHistoryReportsLogicalSessionsAndMeasuredTokens(t *testing.T) {
	st := historyState(3)
	st.Attempts[0].Snapshot.SessionKey = "first-session"
	st.Attempts[0].Continuation = work.ContinuationReconstructed
	st.Attempts[0].StartedAtMs = 123
	st.Attempts[0].ContextTokens = 800
	st.Attempts[0].OutputTokens = 24
	st.Attempts[1].Snapshot.SessionKey = "first-session"
	st.Attempts[1].Continuation = work.ContinuationResumed
	st.Attempts[2].Snapshot.SessionKey = "second-session"
	deps := Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{st: st}, Catalog: &fakeCatalog{}}
	client := NewClient(startServer(t, deps), 5*time.Second)
	resp, err := client.Do(context.Background(), historyRequest(t, "i1", workv1.HistoryAttempts, "", 3))
	if err != nil || resp.Error != nil || resp.History == nil || len(resp.History.Attempts) != 3 {
		t.Fatalf("read attempts: %+v, %v", resp, err)
	}
	first, resumed, other := resp.History.Attempts[0], resp.History.Attempts[1], resp.History.Attempts[2]
	if len(first.TaskSession) != 64 || resumed.TaskSession != first.TaskSession || other.TaskSession == first.TaskSession {
		t.Fatalf("logical session identifiers don't reflect continuation: %+v", resp.History.Attempts)
	}
	if first.Continuation != work.ContinuationReconstructed || first.StartedAtMs != 123 || first.ContextTokens != 800 ||
		first.OutputTokens != 24 || resumed.Continuation != work.ContinuationResumed || resumed.ContextTokens != 0 {
		t.Fatalf("run metadata was changed: %+v", resp.History.Attempts)
	}
}

// historyRequest returns a history request of work w1 for the item and the kind, with the cursor and the limit when
// they are not empty and not zero.
func historyRequest(t *testing.T, item, kind, after string, limit int) workv1.Request {
	t.Helper()
	payload := map[string]any{"item_id": item, "kind": kind}
	if after != "" {
		payload["after"] = after
	}
	if limit != 0 {
		payload["limit"] = limit
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return workv1.Request{Op: workv1.OpHistory, WorkID: "w1", Payload: raw}
}

// entryIDs returns the ids of the entries of a history page, in order: the execution request ids of the attempts, the
// question ids, or the dependency ids. Only the list that the page names is set.
func entryIDs(h *workv1.HistoryPage) []string {
	var ids []string
	for _, at := range h.Attempts {
		ids = append(ids, at.ExecutionRequestID)
	}
	for _, q := range h.Questions {
		ids = append(ids, q.ID)
	}
	return append(ids, h.Dependencies...)
}

// walkHistory reads every page of one history with the given limit and returns the entry ids of each page, in order.
// It fails the test when the cursor does not end within ten pages.
func walkHistory(t *testing.T, client *Client, item, kind string, limit int) [][]string {
	t.Helper()
	var pages [][]string
	after := ""
	for range 10 {
		resp, err := client.Do(context.Background(), historyRequest(t, item, kind, after, limit))
		if err != nil || resp.Error != nil || resp.History == nil {
			t.Fatalf("history page after %q: %+v, %v", after, resp, err)
		}
		pages = append(pages, entryIDs(resp.History))
		if resp.History.NextAfter == "" {
			return pages
		}
		after = resp.History.NextAfter
	}
	t.Fatal("the history does not end within ten pages")
	return nil
}

// TestHistoryWalksEveryPageOnce checks that the pages of an item hold every entry of its list once, in stored order,
// and that the last page ends the cursor. The attempts are the seven of the item; the questions and the dependency ids
// are read the same way.
func TestHistoryWalksEveryPageOnce(t *testing.T) {
	client := clientOf(t, historyState(7))
	cases := []struct {
		name  string
		kind  string
		limit int
		want  [][]string
	}{
		{"attempts in pages of three", workv1.HistoryAttempts, 3, [][]string{{"e1", "e2", "e3"}, {"e4", "e5", "e6"}, {"e7"}}},
		{"attempts in one default page", workv1.HistoryAttempts, 0, [][]string{{"e1", "e2", "e3", "e4", "e5", "e6", "e7"}}},
		{"questions in pages of two", workv1.HistoryQuestions, 2, [][]string{{"q1", "q2"}, {"q3", "q4"}}},
		{"dependencies in pages of two", workv1.HistoryDependencies, 2, [][]string{{"d1", "d2"}, {"d3", "d4"}, {"d5"}}},
	}
	for _, c := range cases {
		if got := walkHistory(t, client, "i1", c.kind, c.limit); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: pages %v, want %v", c.name, got, c.want)
		}
	}
}

// TestHistoryRefusesBadCursorsItemsKindsAndLimits checks that a history request is refused with invalid_request when
// its cursor names no entry of its list, when its cursor is too long, when its kind or its limit is outside the
// protocol, or when it has an undeclared field; and that an unknown item is not found and an unknown work is unknown.
func TestHistoryRefusesBadCursorsItemsKindsAndLimits(t *testing.T) {
	client := clientOf(t, historyState(7))
	cases := []struct {
		name string
		req  workv1.Request
		code string
	}{
		{"cursor of another item", historyRequest(t, "i1", workv1.HistoryAttempts, "e-other", 3), workv1.CodeInvalidRequest},
		{"cursor that names no attempt", historyRequest(t, "i1", workv1.HistoryAttempts, "e99", 3), workv1.CodeInvalidRequest},
		{"cursor of a question for the attempts", historyRequest(t, "i1", workv1.HistoryAttempts, "q1", 3), workv1.CodeInvalidRequest},
		{"cursor too long", historyRequest(t, "i1", workv1.HistoryQuestions, strings.Repeat("q", workv1.MaxIDBytes+1), 2), workv1.CodeInvalidRequest},
		{"unknown item", historyRequest(t, "i9", workv1.HistoryAttempts, "", 3), workv1.CodeNotFound},
		{"unknown work", workv1.Request{Op: workv1.OpHistory, WorkID: "w9", Payload: json.RawMessage(`{"item_id":"i1","kind":"attempts"}`)}, workv1.CodeUnknownWork},
		{"unknown kind", historyRequest(t, "i1", "results", "", 3), workv1.CodeInvalidRequest},
		{"limit above the maximum", historyRequest(t, "i1", workv1.HistoryAttempts, "", workv1.MaxPageLimit+1), workv1.CodeInvalidRequest},
		{"item without id", historyRequest(t, "", workv1.HistoryAttempts, "", 3), workv1.CodeInvalidRequest},
		{"undeclared field", workv1.Request{Op: workv1.OpHistory, WorkID: "w1", Payload: json.RawMessage(`{"item_id":"i1","kind":"attempts","extra":1}`)}, workv1.CodeInvalidRequest},
	}
	for _, c := range cases {
		resp, err := client.Do(context.Background(), c.req)
		if err != nil || resp.Error == nil || resp.Error.Code != c.code {
			t.Errorf("%s: %+v, %v; want code %s", c.name, resp, err, c.code)
		}
	}
}

// TestHistoryWorstCaseFitsTheLimit builds an item with workv1.MaxPageLimit attempts, questions and dependency ids, each
// id as long as it may be and every character escaped, and reads each list in one page of the maximum limit through the
// socket. Every page holds all its entries, and each answer is smaller than historyBoundBytes and MaxResponseBytes.
func TestHistoryWorstCaseFitsTheLimit(t *testing.T) {
	quote := strings.Repeat(`"`, workv1.MaxIDBytes)
	st := work.State{
		Work:    work.Work{ID: "w1", OwnerID: quote, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1}},
		NextSeq: 1,
	}
	item := work.Item{ID: quote, State: work.ItemRunning}
	for i := range workv1.MaxPageLimit {
		// 120 quotes and 8 digits: a unique id of the longest length.
		id := strings.Repeat(`"`, workv1.MaxIDBytes-8) + fmt.Sprintf("%08d", i)
		item.DependsOn = append(item.DependsOn, id)
		st.Attempts = append(st.Attempts, work.Attempt{
			ID: id, ItemID: quote, Generation: int64(i + 1), ExecutionRequestID: id, ParticipantID: quote,
			Result: &work.Result{SubmittedBy: quote, Text: "t", Evidence: []string{"e"}},
		})
		st.Questions = append(st.Questions, work.Question{ID: id, ItemID: quote, AskedBy: quote, Text: "q", AnswerMessageID: quote})
	}
	st.Items = []work.Item{item}
	deps := Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{st: st}, Catalog: &fakeCatalog{}}
	client := NewClient(startServer(t, deps), 5*time.Second)

	for _, kind := range []string{workv1.HistoryAttempts, workv1.HistoryQuestions, workv1.HistoryDependencies} {
		resp, err := client.Do(context.Background(), historyRequest(t, quote, kind, "", workv1.MaxPageLimit))
		if err != nil || resp.Error != nil || resp.History == nil {
			t.Fatalf("worst-case %s page: %+v, %v", kind, resp, err)
		}
		if n := len(entryIDs(resp.History)); n != workv1.MaxPageLimit || resp.History.NextAfter != "" {
			t.Fatalf("worst-case %s page holds %d entries and next %q", kind, n, resp.History.NextAfter)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(resp); err != nil {
			t.Fatal(err)
		}
		if n := buf.Len(); n > historyBoundBytes || n > MaxResponseBytes {
			t.Fatalf("worst-case %s page is %d bytes; the bound is %d and the limit %d", kind, n, historyBoundBytes, MaxResponseBytes)
		}
		t.Logf("worst-case %s page: %d bytes of %d bound", kind, buf.Len(), historyBoundBytes)
	}
}
