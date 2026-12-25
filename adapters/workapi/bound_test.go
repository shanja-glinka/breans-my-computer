package workapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// pageBoundBytes is the bound of a state page of workv1.MaxPageLimit items, computed in the doc comment of
// pages.go: 500 items of 15 446 bytes and a header of 135 168 bytes, with the projection, the counts and the cursor.
const pageBoundBytes = 7_859_448

// TestStatePageWorstCaseFitsTheLimit builds a page of workv1.MaxPageLimit items in which every id is as long as
// it may be and every escaped character takes its widest encoding, each item has the maximum number of listed
// dependencies, attempts and questions, and the failure reason is the longest one. The page is loaded through
// the socket with the maximum limit. The test checks that the answer arrives, that it is smaller than
// MaxResponseBytes, and that it is smaller than the bound of pages.go.
func TestStatePageWorstCaseFitsTheLimit(t *testing.T) {
	quote := strings.Repeat(`"`, workv1.MaxIDBytes)
	reason := strings.Repeat(`"`, workv1.MaxReasonBytes)
	st := work.State{Work: work.Work{ID: "w1", OwnerID: quote, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1}}, NextSeq: 1}
	for i := range workv1.MaxPageLimit {
		// 120 quotes and 8 digits: a unique id of the longest length.
		id := strings.Repeat(`"`, workv1.MaxIDBytes-8) + fmt.Sprintf("%08d", i)
		st.Items = append(st.Items, work.Item{
			ID: id, AuthorID: quote, LeadID: quote, AssigneeID: quote, AddressedTo: quote, ParentID: quote,
			DependsOn:       []string{quote, quote, quote, quote},
			SourceMessageID: quote, HandoverTo: quote, State: work.ItemWaiting, WaitReason: work.WaitDependency,
			FailureReason: reason, Goal: "g", Revision: int64(i), AcceptedSeq: int64(i + 1), Generation: 3, Attempts: 3,
		})
		for a := range 4 {
			st.Attempts = append(st.Attempts, work.Attempt{
				ID: quote, ItemID: id, Generation: int64(a + 1), ExecutionRequestID: quote, ParticipantID: quote,
				Result:   &work.Result{SubmittedBy: quote, Text: "t", Evidence: []string{"e"}},
				Snapshot: work.Snapshot{SessionKey: quote}, Continuation: work.ContinuationReconstructed,
				StartedAtMs: math.MaxInt64, ContextTokens: math.MaxInt64, OutputTokens: math.MaxInt64,
			})
			st.Questions = append(st.Questions, work.Question{ID: quote, ItemID: id, AskedBy: quote, Text: "q", AnswerMessageID: quote})
		}
	}
	deps := Deps{Commands: &fakeCommands{}, Registrar: &fakeRegistrar{}, States: &fakeStates{st: st}, Catalog: &fakeCatalog{}}
	client := NewClient(startServer(t, deps), 5*time.Second)

	payload := json.RawMessage(fmt.Sprintf(`{"limit":%d}`, workv1.MaxPageLimit))
	resp, err := client.Do(context.Background(), workv1.Request{Op: workv1.OpLoad, WorkID: "w1", Payload: payload})
	if err != nil || resp.Error != nil || resp.State == nil {
		t.Fatalf("worst-case page: %+v, %v", resp, err)
	}
	if len(resp.State.Items) != workv1.MaxPageLimit || len(resp.State.Attempts) != 3*workv1.MaxPageLimit || len(resp.State.Questions) != 3*workv1.MaxPageLimit {
		t.Fatalf("page lists: %d items, %d attempts, %d questions", len(resp.State.Items), len(resp.State.Attempts), len(resp.State.Questions))
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resp); err != nil {
		t.Fatal(err)
	}
	if n := buf.Len(); n > pageBoundBytes || n > MaxResponseBytes {
		t.Fatalf("worst-case page is %d bytes; the bound is %d and the limit %d", n, pageBoundBytes, MaxResponseBytes)
	}
	t.Logf("worst-case page: %d bytes of %d bound", buf.Len(), pageBoundBytes)
}
