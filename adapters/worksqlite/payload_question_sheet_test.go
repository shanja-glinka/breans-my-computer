package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const payloadSheet = `{"button":"Ответить","title":"Уточнения","blocks":[{"kind":"question","id":"a","header":"A","text":"Вопрос?","type":"text","required":true}]}`

// TestAQuestionWithoutAWindowHasNoMemberForIt: the payload that sends a question that opens no window is what it was before windows existed.
func TestAQuestionWithoutAWindowHasNoMemberForIt(t *testing.T) {
	prev, next := legacyPair()
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil || strings.Contains(string(raw), `"sheet"`) {
		t.Fatalf("a question with no window has a member for it (%v):\n%s", err, raw)
	}
}

// TestTheWindowTravelsWithTheTextOfTheQuestionOnce: a new question carries its window beside its text, in a transition and in a
// baseline snapshot; the same question answered later is sent without it, as without its text.
func TestTheWindowTravelsWithTheTextOfTheQuestionOnce(t *testing.T) {
	_, base := legacyPair()
	prev := base
	prev.Questions = nil
	next := base
	next.Questions = []work.Question{{ID: "q-new", ItemID: "i1", AskedBy: "p1", Text: "three answers", Sheet: payloadSheet}}
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	var p workbridgev1.Payload
	if err := json.Unmarshal(raw, &p); err != nil || len(p.Questions) != 1 || p.Questions[0].Text == nil || string(p.Questions[0].Sheet) != payloadSheet {
		t.Fatalf("a new question: %v %+v", err, p.Questions)
	}
	answered := next
	answered.Questions = append([]work.Question(nil), next.Questions...)
	answered.Questions[0].AnswerMessageID = "m-1"
	raw, err = encodeChanges(changedPayload(next, true, answered))
	if err != nil || strings.Contains(string(raw), `"sheet"`) || strings.Contains(string(raw), "three answers") {
		t.Fatalf("an answered question is sent again with its window or text (%v):\n%s", err, raw)
	}
	chunks, err := snapshotChunks(next)
	if err != nil || !strings.Contains(string(chunks[0]), `"sheet":{"button":"Ответить"`) {
		t.Fatalf("the baseline lacks the window (%v):\n%s", err, chunks[0])
	}
}
