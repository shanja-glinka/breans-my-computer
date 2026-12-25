package worksqlite

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestAQuestionWithoutOptionsHasNoMemberForThem: the payload that sends a question that offers nothing is what it was before
// the offers existed.
func TestAQuestionWithoutOptionsHasNoMemberForThem(t *testing.T) {
	prev, next := legacyPair()
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil || strings.Contains(string(raw), `"options"`) {
		t.Fatalf("a question with no offers has a member for them (%v):\n%s", err, raw)
	}
}

// TestOptionsTravelWithTheTextOfTheQuestionOnce: a new question carries its offers beside its text, in a transition and in a
// baseline snapshot; the same question answered later is sent without them, as without its text.
func TestOptionsTravelWithTheTextOfTheQuestionOnce(t *testing.T) {
	_, base := legacyPair()
	prev := base
	prev.Questions = nil
	next := base
	next.Questions = []work.Question{{ID: "q-new", ItemID: "i1", AskedBy: "p1", Text: "which database?", Options: []work.QuestionOption{{Label: "A", Value: "Use A."}, {Label: "B", Value: "Use B."}}}}
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	var p workbridgev1.Payload
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Questions) != 1 || p.Questions[0].Text == nil || !reflect.DeepEqual(p.Questions[0].Options, []workbridgev1.PayloadOption{{Label: "A", Value: "Use A."}, {Label: "B", Value: "Use B."}}) {
		t.Fatalf("a new question: %v %+v", err, p.Questions)
	}
	answered := next
	answered.Questions = append([]work.Question(nil), next.Questions...)
	answered.Questions[0].AnswerMessageID = "m-1"
	raw, err = encodeChanges(changedPayload(next, true, answered))
	if err != nil || strings.Contains(string(raw), `"options"`) || strings.Contains(string(raw), "which database?") {
		t.Fatalf("an answered question is sent again with its offers or text (%v):\n%s", err, raw)
	}
	chunks, err := snapshotChunks(next)
	if err != nil || !strings.Contains(string(chunks[0]), `"options":[{"label":"A","value":"Use A."},{"label":"B","value":"Use B."}]`) {
		t.Fatalf("the baseline lacks the offers (%v):\n%s", err, chunks[0])
	}
}
